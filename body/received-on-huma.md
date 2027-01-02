feat(dispatch): serve what arrived of a keyed body from one declaration on Huma (INFRA-10462)

**Outcome:** `GET /api/v2/request-keys/{key}/received` is declared once, in `packages/envoy/dispatchops/requestkeys`. The server, the published documents and a Go client read that declaration. No answer changes, at /api/v2 or at /api/v1.

**Why:** every /api/v2 route moves from the route table to an operation on Huma by 5 January (INFRA-10462).

**Change:**

- The operation states the address, the policy, the input and the answer. `api/platform` keeps the handler and binds it. The row of the route table is deleted.
- The server's own decoder still reads the request (`Served` in `app/modules.go`), so each refusal stays as it was.
- The operation serves both versions, so it states the refusal of an undeclared query key itself. `Declare` adds that one only to an operation of /api/v2 alone.
- Three tests took a refusal code from a variable that only the old row used. They now name the code, `apicode.KeyInvalid`.

**Proven by:** the comparison of old and new code (`packages/envoy/cmd/dispatch-side-by-side`), held to this route at both versions.

- **The form that lands**, in which the server's decoder reads the request: 0 differences.
- **A trial in which Huma reads the request of /api/v2 itself**, which this change does not turn on: 8 differences in 3 requests. Each answer is a 400 on both sides, and only the code or the words differ:

|Request|Today|Huma alone|
|---|---|---|
|`?session=%00`|`NUL_CHARACTER`|`INVALID_INPUT`|
|`?session=%FF`|`INVALID_UTF8`|`INVALID_INPUT`|
|`?session=` given twice|`INVALID_QUERY`, "it names one session"|`INVALID_INPUT`, "it takes one value"|

The count of a body that is still arriving is proven by the route's own tests, which send half of an upload and then read it.

**Not proven:** the comparison sent no request of production's mix and ran with this route alone. `access_test_shard_2` is red on the base alone: one test waits for four minutes, and the tests after it run out of time. #22583 has repaired it on main. `rest_test_shard_2` still looks for `GET /api/v2/priorities` in the route table, and the newer head of #22047 repairs it. `sight_test_shard_1` fails in the setup of one test, `TestEventAnswersNameNothingThatTheListenerLeavesOut`.

## Contract change census

No parameter, refusal, answer or committed OpenAPI file changes, so no reader has to change.

- Producer: `GET /api/v2/request-keys/{key}/received` and the same route at /api/v1.
- Reader: the dashboard, `packages/dispatch/web/src/api/client.ts`.
- Rollout: the server alone, no migration.

## Verification

|Check|Run|Result|
|---|---|---|
|Gazelle, vet, dead code, formatting, both OpenAPI checks, the contracts' `bun_test`, the operations' own tests|`20270102T093925Z-be3f3e00666b-658d`|14 of 14|
|The route's own tests, `plain`, access|`20270102T093925Z-be3f3e00666b-1fdf`|14 of 15; `access_test_shard_2` is red on the base alone (`20270102T082431Z-bf7fe22f6826-02b3`)|
|`tests/routes`|`20270102T102351Z-be3f3e00666b-46cf`, `20270102T093925Z-be3f3e00666b-dbc6`, `20270102T093925Z-be3f3e00666b-c465`, `20270102T100510Z-be3f3e00666b-7e73`, `20270102T100511Z-be3f3e00666b-5822`, `20270102T100511Z-be3f3e00666b-4bba`|82 of 82. The first job's earlier run `20270102T093925Z-be3f3e00666b-adc9` was red for time alone: two tests took 78 s and 66 s, and the limit is 60 s|
|`tests/rest`, the sight walk|`20270102T104745Z-be3f3e00666b-2a7c`|7 of 9; `rest_test_shard_2` and `sight_test_shard_1` are red in the same tests on the base alone (`20270102T091818Z-bf7fe22f6826-6b23`, `20270102T104709Z-bf7fe22f6826-0acc`)|
|Old code beside new|`20270102T100637Z-be3f3e00666b-e201`|0 differences in the form that lands|
|Red control: the length is one too many|`20270102T094302Z-b28917c29b07-3ec0`|2 of 3 tests fail, as intended|

**Checks:** `dispatch results --issue INFRA-10462`, at head `be3f3e00666bf4a86c06491b2d2cca5ba93c8f92`.
