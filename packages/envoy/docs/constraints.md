# Constraints

## Hard rules

- No more AWS changes from envoy work without explicit approval

- All envoy services run in Docker containers

- Do not install anything on hosts except Docker on `example-host-gw`

- Do not disturb the Ghost Whisper app on the Raspberry Pi

- Do not commit, print, or push secrets

- Use `agent-secrets <NAME> -- <command>` for runtime secret injection

## Deployment posture

The Pulumi components of `packages/envoy/infra` deploy Envoy.

## Source integration model

- Envoy has two ingestion paths: dedicated webhook receivers, which the listener serves (`internal/webhook/github.go`, `slack.go`), and `POST /v1/messages/publish` for a source that calls the listener itself.
  Both are valid patterns.

- Building a dedicated receiver adds maintenance burden.
  It's justified for well-known webhook standards (GitHub, Slack), but consider whether the maintenance cost justifies the benefit before adding more.
