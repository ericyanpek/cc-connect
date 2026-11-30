package agentcoresearch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"
)

const (
	protocolVersion = "2025-03-26"
	maxMessageSize  = 4 << 20
	searchTimeout   = 60 * time.Second
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

const searchTool = `{"name":"` + ToolName + `","title":"AWS AgentCore Web Search",` +
	`"description":"Search the public web for current information and sources via Amazon Bedrock AgentCore.",` +
	`"inputSchema":{"type":"object","required":["query"],"properties":{"query":{"type":"string"},` +
	`"maxResults":{"type":"integer","minimum":1,"maximum":25,"default":10}}},` +
	`"annotations":{"readOnlyHint":true,"openWorldHint":true}}`

type searchFunc func(context.Context, json.RawMessage) (json.RawMessage, error)

func Serve(ctx context.Context, endpoint string, input io.Reader, output io.Writer) error {
	client, err := newGateway(endpoint)
	if err != nil {
		return err
	}
	return serve(ctx, input, output, client.search)
}

func serve(ctx context.Context, input io.Reader, output io.Writer, search searchFunc) error {
	lines := bufio.NewScanner(input)
	lines.Buffer(make([]byte, 4096), maxMessageSize)
	encoder := json.NewEncoder(output)
	for lines.Scan() {
		line := bytes.TrimSpace(lines.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
			if err := encoder.Encode(rpcResponse{JSONRPC: "2.0", Error: &rpcError{-32600, "invalid request"}}); err != nil {
				return err
			}
			continue
		}
		if len(req.ID) == 0 {
			continue
		}
		result, rpcErr := handleRequest(ctx, req, search)
		if err := encoder.Encode(rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr}); err != nil {
			return err
		}
	}
	return lines.Err()
}

func handleRequest(ctx context.Context, req rpcRequest, search searchFunc) (json.RawMessage, *rpcError) {
	switch req.Method {
	case "initialize":
		return json.RawMessage(fmt.Sprintf(`{"protocolVersion":%q,"capabilities":{"tools":{}},"serverInfo":{"name":%q,"version":"1.0.0"},"instructions":%q}`,
			protocolVersion, ServerName, Guidance)), nil
	case "ping":
		return json.RawMessage(`{}`), nil
	case "tools/list":
		return json.RawMessage(`{"tools":[` + searchTool + `]}`), nil
	case "tools/call":
		var params struct {
			Name      string `json:"name"`
			Arguments struct {
				Query      string `json:"query"`
				MaxResults *int   `json:"maxResults"`
			} `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name != ToolName || params.Arguments.Query == "" ||
			(params.Arguments.MaxResults != nil && (*params.Arguments.MaxResults < 1 || *params.Arguments.MaxResults > 25)) {
			return nil, &rpcError{-32602, "expected the AgentCore Web Search tool, a query and optionally maxResults (1-25)"}
		}
		callCtx, cancel := context.WithTimeout(ctx, searchTimeout)
		defer cancel()
		result, err := search(callCtx, req.Params)
		if err != nil {
			return nil, &rpcError{-32000, err.Error()}
		}
		return result, nil
	default:
		return nil, &rpcError{-32601, "method not found"}
	}
}
