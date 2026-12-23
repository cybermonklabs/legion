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

# `jetstream-api-catalogue.json`

The catalogue of the JetStream API counter bank's compiled tables (`../jsapi.go`): each series the
bank and the process lifetime register, with its type, its label names and each label's values;
the origins, the callers, and the operation kinds and outcomes the bank counts under; the family
each operation of the family table is served as; the cause each native refusal error is counted
under; the code list, as the pinned server's error codes, `none` and `other`, and the values a
`DIRECT.GET` answer takes from its `Status` header; and the `cut_valid` value of a valid cut and
of each kind of cut that is not.
It also holds its provenance: the commit and the test binary it was read from, and the server
versions of the compiled code list and of the load harness's cluster.
The load harness reads it by the schema
`../../../loadtest/envoyload/testdata/api-catalogue-v1.schema.json` and binds each label value of
the bank's series to it.
`TestCaptureAPIObservationCatalogue` (`../jsapi_catalogue_capture_test.go`) holds every table of
this file equal to the tables the package compiles, and its provenance to a 40-digit commit and
that test's name, so a change to a table changes this file in the same commit.

Under `-capture` the test compares nothing: it writes the compiled tables, with the commit
`git rev-parse HEAD` names and the test binary's SHA-256, to this file, or, where
`ENVOY_API_PROOF_DIR` is set, as a capture Job sets it, to `catalogue.json` in that directory.
Captured from `packages/envoy` with `ENVOY_API_PROOF_DIR` unset and the first command below; the
second lays the file out as Biome lays out JSON for the lint job, which changes no value:

```sh
go test -count=1 -run '^TestCaptureAPIObservationCatalogue$' ./internal/bus -capture
bunx --package @biomejs/biome@2.5.15 biome format --write internal/bus/testdata/jetstream-api-catalogue.json
```
