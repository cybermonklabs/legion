## What changes

Editing the Dispatch domain model reruns tests that only use the document parser. The parser now imports a small package with the typed block attribute value and the reserved graph edge kinds. The parser's host-Go coverage test stages the same smaller source dependency. The wire encoding, edge-kind list, and assertions are unchanged.

The skill-scenario parser compiles against both current and historical Dispatch source. It now passes block attributes through to JSON without naming their Go type, and still omits the field when the slice is empty. The wire-only test now runs in `blockwire_test` instead of `model_test`; the model's production import of the wire package remains.

This serves [INFRA-9347, narrowing Legion's test inputs](https://dispatch.tail12ec1c.ts.net/issues/INFRA-9347).

## Verification

- Bazel's declared graph for `model.go` reaches **341 → 261** labels within the original 344-label replay cohort at base `6ac1341446a` and model migration commit `dc87b7bd6b91`: **80 fewer**. The Go-library-only graph drops **326 → 245**; the two counts differ because the file can also be supplied as data. The graph check rejects the baseline (all five document-parser test labels still reach `model.go`) and passes on the migration. The model package's own test and the Dispatch API test still reach `model.go`. The reproduction below can also be run at the current review head.
- All 80 labels freed from `model.go` still reach the new `blockwire` library, so the graph retains their dependency on the moved declarations.
- The block attribute JSON test, the document parser's directive and issue-attribute round trips, and the document read-cache accounting test passed. `go run ./cmd/dispatch-modules check --exact` passed. Gazelle was run for the five affected packages; its follow-up diff showed only the known local generator's stale `pgerrcode` resolution, which this patch does not change.
- `go run -p 2 ./cmd/dispatch openapi --check` passed: the command's fresh render matched the committed OpenAPI entries for both API versions.
- The focused API run passed both the structural-edge test and the catalogue's invalid-edge control with the full API test package compiled.
- `go vet` passed on the wire, model, parser, and docs packages and on the API's 867 production Go files. Vetting the API test package together with production timed out.
- A local Go cache control warmed both a test that imports the model (`TestCommentDeliveryDoesNotNotifyRoutesForHumanAuthors`) and a parser test. Both were cached with no change; a non-behavioral edit to `model.go` via Go's source overlay reran the event test and left the parser test cached. This is not the Bazel replay.
- After moving the wire cases, `go test -count=1 -v ./internal/dispatch/blockwire` passed `TestBlockAttributeValueWire` with all its existing cases. The generated Bazel rule embeds `blockwire`, not `model`.
- The scenario parser's actual Go overlay built against both the pre-move source and the corrected source tree. Both binaries omitted the attribute field for an untyped block and returned the same typed `steps` attribute. A separate serialization check exercised nil and empty slices and kept the JSON number for a typed minutes attribute on both.
- The original overlay source failed against the same corrected Envoy sources with `undefined: model.BlockAttributeValue`, so the compatibility check reproduces the review finding.
- At `45df7ee44dca`, Gazelle in diff mode checked nine affected packages. The raw run produced only five substitutions from the prebuilt binary's known stale `pgerrcode` resolution. With the committed `:pgerrcode` label supplied through a temporary resolve directive, the same command exited zero and produced an empty diff. No resolve directive or generated dependency correction is in the pull request.

**Replay measurement: pending a Job.** On base `6ac1341446a` and this head, append the replay tool's Go edit to `packages/envoy/internal/dispatch/model/model.go`: `var reachReplayNonce string` and `func init() { reachReplayNonce = "<job nonce>" }`, then revert it. Use the same nonce, test population selection, unchanged check, and forced-rerun check in both arms. In a separate arm, apply the same edit to `packages/envoy/internal/dispatch/blockwire/blockwire.go` at head, to measure reach of the new source itself.

## Merge order

The simulated merge against [#8145, “refactor(testhelpers): share fixture helpers across Go modules”](https://github.com/cybermonklabs/legion/pull/8145), conflicts in the Dispatch API `BUILD.bazel`, `going_catalogue.go`, `going_catalogue_test.go`, and `model/model.go`. The API build file also conflicts on bare main against that head. Neither pull request is in this branch; whichever lands second reconciles with main.
