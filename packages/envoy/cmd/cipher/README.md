# agent-secrets

## Build

```sh
cd packages/envoy
go build -o bin/agent-secrets ./cmd/cipher
go build -o bin/agent-secrets-helper ./cmd/cipher-helper
```

On macOS, build `agent-secrets` alone: the helper builds for Linux only. Each
`legion-envoy-v*` GitHub release ships both binaries for Linux, as `agent-secrets-amd64.tar.gz` and
`agent-secrets-arm64.tar.gz`, and `agent-secrets` alone for macOS, as
`agent-secrets-darwin-amd64.tar.gz` and `agent-secrets-darwin-arm64.tar.gz`.

The hidden value prompt is available on Linux and macOS for amd64 and arm64. Other targets,
including Windows, FreeBSD and other Linux architectures, build without a prompt and require
the value on stdin, for example `agent-secrets secret set DEMO_API_KEY < value.txt`.

## Deploy

For Legion's daemon-authorized GitHub CLI sessions, see [How the daemon launcher gets tokens](../../../../docs/deployment.md#how-the-daemon-launcher-gets-tokens).

## Test

```sh
cd packages/envoy
go test -tags testhooks ./cmd/cipher/... ./cmd/cipher-helper/...
```

On Linux, Bazel starts PostgreSQL and runs both pinned GitHub CLI releases:

```sh
bazel test //packages/envoy/cmd/cipher:cipher_github_session_test
```

For a native Go run on Linux, set `GH_PILOT_TEST_BIN` to the absolute paths of both stock
clients (`/path/to/gh-2.98.0:/path/to/gh-2.106.0`) and `BROKER_TEST_DATABASE_URL` to a test
PostgreSQL server, then run from `packages/envoy`:

```sh
go test -tags testhooks ./cmd/cipher -run '^TestGitHubSession' -count=1 -v
```
