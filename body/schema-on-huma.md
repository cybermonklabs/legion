feat(dispatch): serve the schema of a document from one declaration on Huma (INFRA-10462)

**Outcome:** `GET /api/v2/schema` is declared once, in `packages/envoy/dispatchops/schema`. The server, the published document and a Go client read that declaration. No answer changes.

**Why:** every /api/v2 route moves from the route table to an operation on Huma by 5 January (INFRA-10462). The next release asks this route in place of `/block-schema`, `/limit-set` and `/lens-kinds`, so it moves first.

**Change:**

- The operation states the address, the policy, the input and the answer. `api/documents` keeps the handler and binds it. The row of the route table is deleted.
- The server's own decoder still reads the request (`Served` in `app/modules.go`), so each refusal stays as it was.
- The answer's types have moved: the schema's parts stand beside the operation, and the lens kinds in `displaymodel`. Their names stay, and so do the schemas' names in the document.
- The pass over Huma's schemas puts the required members in the order of the Go fields. Huma puts those of an embedded struct last, and the table's emitter does not. Without this the schema `DispatchLimitSet`, which the row of `/limit-set` names too, would change in the committed document. `PriorityRow` and `PrioritiesV2` get that order too: their entries list the same required members in another order, the one they had before their routes moved.

**Proven by:** the comparison of old and new code (`packages/envoy/cmd/dispatch-side-by-side`), held to this route.

- **The form that lands**, in which the server's decoder reads the request: 0 differences.
- **A trial in which Huma reads the request itself**, which this change does not turn on: 8 differences in 3 requests. Each answer is a 400 on both sides, and only the code or the words differ:

|Request|Today|Huma alone|
|---|---|---|
|`?session=%00`|`NUL_CHARACTER`|`INVALID_INPUT`|
|`?session=%FF`|`INVALID_UTF8`|`INVALID_INPUT`|
|`?session=` given twice|`INVALID_QUERY`, "it names one session"|`INVALID_INPUT`, "it takes one value"|

**Not proven:** the comparison sent no request of production's mix. A second run sent the requests of every route (`20270102T094856Z-acd357afe908-a35d`) and shows no difference on this one. It does show differences on 255 other routes, nearly all in table rows, and 69 of its steps failed. I have not traced those, and I have no run of the base against itself to compare with. `rest_test_shard_2` is red on the base alone (run `20270102T091818Z-bf7fe22f6826-6b23`): it still looks for `GET /api/v2/priorities` in the route table. The newer head of #22047 repairs that test. `access_test_shard_2` is red on the base alone too, and #22583 has repaired it on main, so it has not run with this change. `sight_test_shard_1` is red on the base alone as well, in one test, `TestEventAnswersNameNothingThatTheListenerLeavesOut`: its own setup stores an event with a key that is taken.

## Contract change census

No parameter, refusal or answer changes. Of the committed OpenAPI files, `PriorityRow.json` and `PrioritiesV2.json` alone change, in the order of their required members, which says nothing to a reader.

- Producer: `GET /api/v2/schema` alone.
- Rollout: the server alone, no migration.

## Verification

|Check|Run|Result|
|---|---|---|
|Gazelle, vet, dead code, formatting, both OpenAPI checks, the contracts' `bun_test`, the operations' own tests|`20270102T092640Z-acd357afe908-6cdd`|14 of 14|
|`tests/rest`, access, the dashboard's build, the router's own tests|`20270102T095007Z-acd357afe908-26d1`|13 of 14; `rest_test_shard_2` is red on the base alone. `access_test_shard_2` was left out: it is red on the base alone too (`20270102T082431Z-bf7fe22f6826-02b3`)|
|The graph's tests, which use the schema's types|`20270102T102722Z-acd357afe908-208b`|10 of 10|
|`tests/routes`|`20270102T102723Z-acd357afe908-f61f`, `20270102T095007Z-acd357afe908-849f`, `20270102T095012Z-acd357afe908-3c80`, `20270102T102143Z-acd357afe908-e328`, `20270102T102203Z-acd357afe908-8289`, `20270102T102138Z-acd357afe908-ea69`|82 of 82|
|The sight walk|`20270102T104746Z-acd357afe908-463d`|1 of 2; `sight_test_shard_1` is red in the same one test on the base alone (`20270102T104709Z-bf7fe22f6826-0acc`)|
|Old code beside new|`20270102T094855Z-acd357afe908-e6b9`|0 differences in the form that lands|
|Red control: the operation and the order of members broken on purpose|`20270102T081139Z-7891c2e88ecd-7261`|3 of 3 tests fail, as intended. It ran at `7891c2e88ecd`, which breaks this change's earlier head `46c628d26311`. Since then only the base and the two OpenAPI entries have moved|

**Checks:** `dispatch results --issue INFRA-10462`, at head `acd357afe90849285e82fca789f0860003f63f08`.
