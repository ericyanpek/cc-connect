package agentcoresearch

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

const testGateway = "https://my-gateway.gateway.bedrock-agentcore.us-east-1.amazonaws.com/mcp"

func TestGatewayURL(t *testing.T) {
	if region, err := gatewayRegion(testGateway); region != "us-east-1" || err != nil {
		t.Fatalf("region = %q, error = %v", region, err)
	}
	for _, endpoint := range []string{"", "http://" + strings.TrimPrefix(testGateway, "https://"),
		testGateway + "?token=private", strings.ReplaceAll(testGateway, ".com", ".com.example.org"),
		strings.ReplaceAll(testGateway, "https://", "https://user:secret@"), testGateway + "/extra"} {
		if _, err := gatewayRegion(endpoint); err == nil {
			t.Errorf("invalid endpoint accepted: %q", endpoint)
		}
	}
}

func TestLauncherConfig(t *testing.T) {
	launcher := Launcher{Executable: `C:\Program Files\cc-connect.exe`, GatewayURL: testGateway}
	args := launcher.CodexArgs()
	var config map[string]any
	if _, err := toml.Decode(args[1]+"\n"+args[3], &config); err != nil {
		t.Fatal(err)
	}
	server := config["mcp_servers"].(map[string]any)[ServerName].(map[string]any)
	if config["web_search"] != "disabled" || server["command"] != launcher.Executable || server["enabled"] != true {
		t.Fatalf("unexpected Codex config: %v", config)
	}
	claude, err := launcher.ClaudeConfig()
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(claude), &decoded); err != nil {
		t.Fatal(err)
	}
	if server := decoded.MCPServers[ServerName]; server.Command != launcher.Executable ||
		len(server.Args) != 2 || server.Args[0] != Subcommand || server.Args[1] != testGateway {
		t.Fatalf("unexpected Claude MCP config: %+v", server)
	}
}

func TestServeExposesOnlySearch(t *testing.T) {
	input := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"other"}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"websearch___WebSearch","arguments":{"query":"test","maxResults":1}}}`)
	var output bytes.Buffer
	calls := 0
	if err := serve(context.Background(), input, &output, func(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
		calls++
		if !bytes.Contains(params, []byte(`"query":"test"`)) {
			t.Fatalf("unexpected search params: %s", params)
		}
		return json.RawMessage(`{"content":[{"type":"text","text":"test result"}]}`), nil
	}); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("found %d gateway calls; expected only the valid tools/call", calls)
	}
	decoder := json.NewDecoder(&output)
	for _, wantID := range []string{"1", "2", "3", "4"} {
		var reply rpcResponse
		if err := decoder.Decode(&reply); err != nil || string(reply.ID) != wantID {
			t.Fatalf("response %s: %+v, %v", wantID, reply, err)
		}
		if wantID == "3" && (reply.Error == nil || reply.Error.Code != -32602) {
			t.Fatalf("unexpected unsupported search tool response: %+v", reply)
		}
		if wantID == "4" && !bytes.Contains(reply.Result, []byte("test result")) {
			t.Fatalf("did not forward search result: %+v", reply)
		}
	}
}

func TestGatewaySignedSessionAndSSE(t *testing.T) {
	requests := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var call rpcRequest
		if err := json.NewDecoder(req.Body).Decode(&call); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- call.Method
		if !strings.Contains(req.Header.Get("Authorization"), "/us-east-1/bedrock-agentcore/aws4_request") || req.Header.Get("X-Amz-Security-Token") != "test-token" {
			t.Error("request missing expected SigV4 scope or session token")
		}
		if call.Method != "initialize" && (req.Header.Get("Mcp-Session-Id") != "test-session" || req.Header.Get("MCP-Protocol-Version") != protocolVersion) {
			t.Error("request missing MCP session headers")
		}
		switch call.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "test-session")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":%q}}`, call.ID, protocolVersion)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/call":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\n")
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\ndata: \"result\":{\"content\":[]}}\n\n", call.ID)
		}
	}))
	defer server.Close()
	gw := gateway{
		endpoint: server.URL,
		region:   "us-east-1",
		credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test-key", SecretAccessKey: "test-secret", SessionToken: "test-token"}, nil
		}),
		signer: v4.NewSigner(),
		http:   server.Client(),
	}
	for range 2 {
		result, err := gw.search(context.Background(), json.RawMessage(`{"name":"websearch___WebSearch","arguments":{"query":"test"}}`))
		if err != nil || string(result) != `{"content":[]}` {
			t.Fatalf("search: %s, %v", result, err)
		}
	}
	close(requests)
	var methods []string
	for method := range requests {
		methods = append(methods, method)
	}
	if got := strings.Join(methods, " "); got != "initialize notifications/initialized tools/call tools/call" {
		t.Fatalf("unexpected Gateway calls: %s", got)
	}
}
