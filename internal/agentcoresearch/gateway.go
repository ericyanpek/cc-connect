package agentcoresearch

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
)

type gateway struct {
	endpoint    string
	region      string
	credentials aws.CredentialsProvider
	signer      *v4.Signer
	http        *http.Client
	sessionID   string
	protocol    string
	seq         uint64
}

func newGateway(endpoint string) (*gateway, error) {
	region, err := gatewayRegion(endpoint)
	if err != nil {
		return nil, err
	}
	metadataTransport := http.DefaultTransport.(*http.Transport).Clone()
	metadataTransport.Proxy = nil
	metadata := imds.New(imds.Options{
		Endpoint:       "http://169.254.169.254",
		EnableFallback: aws.FalseTernary,
		HTTPClient: &http.Client{
			Transport:     metadataTransport,
			CheckRedirect: noRedirect,
		},
	})
	return &gateway{
		endpoint: endpoint,
		region:   region,
		credentials: aws.NewCredentialsCache(ec2rolecreds.New(func(options *ec2rolecreds.Options) {
			options.Client = metadata
		})),
		signer: v4.NewSigner(),
		http:   &http.Client{CheckRedirect: noRedirect},
	}, nil
}

func noRedirect(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }

func (gw *gateway) search(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	if gw.protocol == "" {
		if err := gw.initialize(ctx); err != nil {
			return nil, err
		}
	}
	result, err := gw.post(ctx, "tools/call", params, false)
	if err != nil {
		gw.sessionID, gw.protocol = "", ""
	}
	return result, err
}

func (gw *gateway) initialize(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			gw.sessionID, gw.protocol = "", ""
		}
	}()
	params := json.RawMessage(fmt.Sprintf(`{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"cc-connect","version":"1.0.0"}}`, protocolVersion))
	result, err := gw.post(ctx, "initialize", params, false)
	if err != nil {
		return err
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	if err := json.Unmarshal(result, &init); err != nil || init.ProtocolVersion == "" {
		return fmt.Errorf("AgentCore gateway returned an invalid initialize result")
	}
	gw.protocol = init.ProtocolVersion
	_, err = gw.post(ctx, "notifications/initialized", nil, true)
	return err
}

func (gw *gateway) post(ctx context.Context, method string, params json.RawMessage, notification bool) (json.RawMessage, error) {
	rpc := rpcRequest{JSONRPC: "2.0", Method: method, Params: params}
	if !notification {
		gw.seq++
		rpc.ID = json.RawMessage(strconv.FormatUint(gw.seq, 10))
	}
	body, err := json.Marshal(rpc)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, gw.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if gw.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", gw.sessionID)
	}
	if gw.protocol != "" {
		req.Header.Set("MCP-Protocol-Version", gw.protocol)
	}
	credentials, err := gw.credentials.Retrieve(ctx)
	if err != nil {
		return nil, fmt.Errorf("AgentCore search could not get EC2 instance role credentials via IMDSv2")
	}
	digest := sha256.Sum256(body)
	if err := gw.signer.SignHTTP(ctx, credentials, req, hex.EncodeToString(digest[:]), "bedrock-agentcore", gw.region, time.Now()); err != nil {
		return nil, fmt.Errorf("AgentCore search could not sign the request")
	}
	response, err := gw.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("AgentCore gateway request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("AgentCore gateway returned HTTP %d for %s", response.StatusCode, method)
	}
	if sessionID := response.Header.Get("Mcp-Session-Id"); sessionID != "" {
		gw.sessionID = sessionID
	}
	if notification {
		return nil, nil
	}
	return readRPCResult(response, rpc.ID)
}

func readRPCResult(response *http.Response, id json.RawMessage) (json.RawMessage, error) {
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	limited := io.LimitReader(response.Body, maxMessageSize+1)
	var reply rpcResponse
	var err error
	if contentType == "text/event-stream" {
		reply, err = readSSE(limited, id)
	} else {
		var body []byte
		body, err = io.ReadAll(limited)
		if err == nil && len(body) <= maxMessageSize {
			err = json.Unmarshal(body, &reply)
		} else if err == nil {
			err = fmt.Errorf("response too large")
		}
	}
	if err != nil || !bytes.Equal(reply.ID, id) || reply.JSONRPC != "2.0" {
		return nil, fmt.Errorf("AgentCore gateway returned an invalid MCP response")
	}
	if reply.Error != nil {
		return nil, fmt.Errorf("AgentCore gateway returned MCP error %d: %s", reply.Error.Code, reply.Error.Message)
	}
	if len(reply.Result) == 0 {
		return nil, fmt.Errorf("AgentCore gateway returned no MCP result")
	}
	return reply.Result, nil
}

func readSSE(input io.Reader, id json.RawMessage) (rpcResponse, error) {
	lines := bufio.NewScanner(input)
	lines.Buffer(make([]byte, 4096), maxMessageSize)
	var data strings.Builder
	for lines.Scan() {
		line := lines.Text()
		if line == "" {
			var reply rpcResponse
			if data.Len() > 0 && json.Unmarshal([]byte(data.String()), &reply) == nil && bytes.Equal(reply.ID, id) {
				return reply, nil
			}
			data.Reset()
		} else if value, ok := strings.CutPrefix(line, "data:"); ok {
			data.WriteString(strings.TrimPrefix(value, " "))
			data.WriteByte('\n')
		}
	}
	if err := lines.Err(); err != nil {
		return rpcResponse{}, err
	}
	return rpcResponse{}, io.ErrUnexpectedEOF
}
