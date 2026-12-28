# lib/host-records-model.ts

`Model` is the scripted Messages API backend for real Claude Code and Oh My Pi sessions in the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
It replaces the model service, not the host executable or packed plugin.

The constructor takes an evidence path and optional bind and advertised hostnames, then listens on a kernel-selected port.
Only POST paths ending in `/messages` are served.
Requests are retained in memory and as JSONL evidence.
Between a call of `summarize()` and the function it returns, only each request's time, message count and byte length are recorded.
A receipt replay needs this, because each turn sends the whole conversation again.
The response is a fixed acknowledgement, or an offered `envoy_subscribe` or `envoy_unsubscribe` tool call when the latest user message asks for `HOST-RECORDS-FOLLOW:<topic>` or `HOST-RECORDS-UNFOLLOW:<topic>` (loading `mcp__legion__envoy_subscribe` through `ToolSearch` first when Claude Code defers it).
Both streamed and non-streamed Messages responses are supported.

`hold(marker)` keeps a matching response open until `release(marker)` is called.
`stop()` releases all holds and stops the server.
Callers own its lifetime and must retain the evidence privately because it contains model inputs.
