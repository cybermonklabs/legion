---
title: Envoy MCP server and Slack poster
parent: envoy
depends_on:
  contracts: build
  envoy: build
  envoy-client: runtime
  envoy-command: build
  envoy-listener: runtime
paths: [.dispatch/architecture/envoy-mcp-server.md, packages/envoy/envoytools, packages/envoy/envoytools/envoytoolstest, packages/envoy/slackpost/slackposttest]
---
`envoy mcp serve` serves the tool catalogue of `envoytools` to one Model Context Protocol client on stdin and stdout, for an agent without a shell.
Each tool runs the `envoyops` operation that its `envoy` command runs, under the same settings, session, credential and retry rules.
`envoytools` links no command framework and no NATS client, so a harness can serve the same tools itself.
`envoytools/envoytoolstest` reads today's TypeScript tool contract from `packages/envoy-client` for the tests that compare the catalogue with it.

`envoy slack-poster serve` is the child that `agent-secrets` runs for `slack_post` and `envoy slack message send`.
The bot token reaches only this child, which posts through `slackpost` and answers with one line on stdout.
`slackpost/slackposttest` holds the fake Slack Web API and the fake `agent-secrets` that test a post.

The commands of both leaves are in `packages/envoy/cmd/envoy`, and `slackpost` is in `packages/envoy/slackpost`; the Envoy command component holds both.
