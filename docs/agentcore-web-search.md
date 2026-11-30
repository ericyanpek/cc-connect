# AgentCore Web Search

To make Amazon Bedrock AgentCore the default public web search provider for
all Codex and Claude Code projects launched by cc-connect, set this once in
`config.toml`:

```toml
[web_search]
provider = "agentcore"
gateway_url = "https://my-gateway-id.gateway.bedrock-agentcore.us-east-1.amazonaws.com/mcp"
```

- Reuse an existing AgentCore Gateway configured for **AWS_IAM** inbound
  authentication with the `websearch___WebSearch` tool. The signing region
  comes from the Gateway URL. No Gateway resources are created by cc-connect.
- Run cc-connect on EC2 with IMDSv2 accessible to the agent processes. Grant
  the instance role `bedrock-agentcore:InvokeGateway` scoped to the
  [specific gateway ARN](https://docs.aws.amazon.com/bedrock-agentcore/latest/devguide/gateway-inbound-auth.html).
  The bridge does not read AWS keys, credential profiles, or model provider
  credentials; it uses rotating instance-role credentials directly.
- Restart cc-connect and start an agent session. Ask for a public search and
  verify the `agentcore-websearch` tool is used. Gateway requests are made only
  when the search tool is called, not when cc-connect starts or tools are listed.
- If you get HTTP 403, verify the instance role can invoke that gateway and that
  the URL points to the expected gateway. If credential retrieval fails, check
  the instance profile and IMDSv2 access from the agent process.

The setting only affects sessions launched by cc-connect. It works with Codex
exec and locally spawned app-server, and with Claude Code. It disables their
native web search tools for those sessions and leaves unrelated MCP servers and
model settings alone. It is a routing default, not a restriction on all
network access. Without `[web_search]`, cc-connect keeps the existing behavior.

## 中文说明

在 `config.toml` 加一段 `[web_search]` 即可接入已有的 AWS IAM AgentCore
Gateway。给 EC2 实例角色授予该网关的 `bedrock-agentcore:InvokeGateway`，不需要
配置 Access Key。重启 cc-connect 后，Codex 和 Claude Code 的新会话都会优先通过
该网关搜索公开网页；不配置则保持原有行为。
