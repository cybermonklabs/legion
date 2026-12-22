# JetStream publish replies

From `packages/envoy`, run this command to regenerate all five fixtures:

```sh
bash internal/bus/testdata/acks/capture.sh
```

The script builds `natsd` against the `github.com/nats-io/nats-server/v2` that [`go.mod`](../../../../go.mod) pins, v2.15.4 at this writing; the fixtures here were captured on v2.15.1.
It starts a fresh JetStream server and reads its client port from its log.
The script runs the following command with that port:

```sh
go run ./internal/bus/testdata/acks/capture -url "nats://127.0.0.1:$port" -out internal/bus/testdata/acks
```

Use the capture program only with a fresh, disposable server.
It creates and deletes streams named `ENVOY_NOTIFICATIONS` and `OTHER`.
The program writes one file for each reply, in this order:

| Fixture | Request that produced the reply |
| --- | --- |
| `notification-stream.json` | Publish to `notifications.agent.ack-capture` while `ENVOY_NOTIFICATIONS` captures `notifications.agent.>`. |
| `duplicate.json` | Repeat the publish with the same `Nats-Msg-Id`. |
| `other-stream.json` | Replace `ENVOY_NOTIFICATIONS` with `OTHER` over the same subjects and repeat the publish. |
| `expected-stream-refused.json` | Repeat the publish to `OTHER` with `Nats-Expected-Stream: ENVOY_NOTIFICATIONS`. |
| `no-responders.json` | Delete `OTHER` and publish to the same subject with no stream or subscriber. |

Each file preserves the first reply's `Status` header value, all headers, and the original body as a string.
The program sorts the outer JSON keys and header names but does not re-encode the reply body.
`biome.json` excludes this directory, so Biome's formatter leaves each fixture as the program wrote it.
No fixture values are expected to change between captures with the pinned version and a fresh store.
Each stream starts at sequence `1`, the request uses a fixed message ID, and the random reply inbox does not appear in the fixture.
