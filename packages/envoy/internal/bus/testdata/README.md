# `jetstream-error-codes-v2.15.1.json`

Every numeric `err_code` of the JetStream API errors of nats-server v2.15.1, the server the
module pins (`go.mod`), from that release's error schema, `server/errors.json`, sorted with each
code once.
The JetStream API counter bank's code list (`../jsapi.go`) holds each of them, and
`TestTheAnswerCodesAreThePinnedServersErrorCodes` (`../jsapi_test.go`) holds the list, this file
and the pinned server's own table (`server.ApiErrors`) equal, so a new pin that changes the codes
changes this file and the list in the same commit.

Captured from `packages/envoy` with the command below (run with jaq 3.1.1, which answers to `jq`),
then laid out as Biome lays out a JSON array of numbers, the lint job's layout, which changes no
value:

```sh
jq '[.[].error_code] | unique | sort' \
  "$(go env GOMODCACHE)/github.com/nats-io/nats-server/v2@v2.15.1/server/errors.json" \
  > internal/bus/testdata/jetstream-error-codes-v2.15.1.json
```
