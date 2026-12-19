### Census fixture

| Client | Site | Where the query goes | Sends a key twice? |
| --- | --- | --- | --- |
| Web | `packages/dispatch/web/src/client.ts` | `GET /api/v1/items` | `kind` and `limit` are repeated. |
| Go | `packages/envoy-client/client.go` | `GET /api/v1/items` | No. |
