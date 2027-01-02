refactor(dispatch): the lists read from the routes name the operations on Huma (INFRA-7486)

**Outcome:** a route that moves from the route table to an operation on Huma stays in the access log's words, in the request metrics, in `route-declarations`, in `problem-types` and in the OpenAPI documents, with no line of its own. No route moves here, and no answer changes.

**Why:** these lists were read from package `api`'s table, which holds no operation that a module serves. So each conversion carried the same repairs. They now land once, before the conversions of INFRA-7486, INFRA-10462, INFRA-10469 and INFRA-10583. The lines are those of #22047, unchanged, so that it joins without a conflict.

**Change:**

- `app.DeclaredRoutes`, `app.DryRunRoutes`, `app.RouteDeclarations` and `app.V2RowRefusals` read the composed routes of the module list, and `routes.TimedRoutes` takes the first two. A server's router takes the words of its access log from the routes that the server mounted (`Background.DeclaredRoutes`).
- `api.RenderOpenAPI`, `api.SchemaSets` and `docbuild.Part` take the composed routes. A row whose /api/v2 successor is an operation can read from it, for example whether it admits a limited token.
- `Declare` adds the refusal of an undeclared query key to an operation that /api/v1 does not serve.
- The pass over Huma's schemas keeps a schema that a type states in place, such as `TextScope`, and reads the tag `description`. The document writes `null` first for a value that can be null, as the table's emitter does. The table's emitter reads the tag `doc`, as Huma does.
- The walk over the authorization gates serves an operation through the server that mounted it.

**Proven by:** `TestEachListReadFromTheRoutesNamesAnOperation` serves a made-up operation with a dry run and looks for it in each list. `TestTheDocumentIsWrittenWhereAModuleServesAComputation` puts an operation in the place of a row and holds the /api/v1 document to its old bytes. `TestThePassReadsTheGoField` and `TestDeclareAddsTheRefusalOfAnUndeclaredQueryKey` hold the pass and `Declare`. With the lines taken back, the tests of the lists, of `Declare` and of the pass are red: "route-declarations does not list {POST /api/v2/scratch-trials}" (run `20270102T055332Z-04db9e4cd2b3-9053`).

**Not proven:** no route is converted here, so no answer of a converted route was compared. `null` written first has no test of its own: the OpenAPI check of the first conversion holds it.

## Contract change census

No route, parameter, refusal, answer or committed OpenAPI file changes.

- Producer: none changes.
- Rollout: the server alone, no migration.

## Verification

|Check|Run|Result|
|---|---|---|
|Gazelle, `go vet`, dead code, unused code, the two OpenAPI checks, the served document, gofmt, and the tests of `app`, `app/humadoc` and `platform/routing`|`20270102T063206Z-91c3719a009e-42c7`|`Executed 11 out of 11 tests: 11 tests pass.`|
|Control: the lists, `Declare` and the pass without these lines|`20270102T055332Z-04db9e4cd2b3-9053`|2 of 2 tests fail for the reasons above|

**Checks:** `dispatch results --issue INFRA-7486`, at head `91c3719a009e3e55819f02b4ec317116c33e3c81`.
