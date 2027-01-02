# Dispatch's HTTP API

New routes of `/api/v2` are plain [Huma](https://huma.rocks), whose guide covers that part; this page covers ours.
Paths here start in `packages/envoy/`, unless they begin with `packages/`.

## Does it need a new address?

`packages/contracts/schemas/dispatch-openapi-v2/paths/` has a file for each address, with its filters.

Often a filter or field there is enough:

- A new question about existing things is a filter of their list, whose `total` says how many there are.

- A new fact about a thing is a field of its type.
  Moving, closing or assigning it is a change, through its `PATCH`.

Some things need one:

- A new kind of thing gets a list and an address for each one: `/votes`, where `GET /votes?issue=CORE-1` finds those of one issue.

- An act with an answer of its own gets an address below its thing: `POST /projects/{key}/architecture-syncs`.

- A call that only a program deployed with the server makes goes under `/api/internal`.

## One route: `PATCH /priorities/{id}`

**1. Declare it,** in `dispatchops/priorities/priorities.go`, a good file to copy for a new kind:

```go
var Change = routing.Declare(Operations, routing.Operation[ChangeInput, Answer]{
	Huma: huma.Operation{
		Method:      http.MethodPatch,
		Path:        "/priorities/{id}",
		Description: "…",
	},
	Policy: priority.WriteOne(inputInvalid, rankInvalid, changedSinceRead),
})
```

`routing.Chain` in the input tells the handler who calls, and the names in `WriteOne(…)` are this route's own errors, beside the 404 of `Missing`.
Huma counts before trimming, so a rule that trims stays in the handler.
The priorities are older than Huma here, so the old decoder fills their input, and their list counts with `offset`.
A new list takes its pages, errors and policy's `Orders` from `internal/dispatch/platform/resource/paging.go`.

**2. Say who may use it.**
The routes of a kind share most of this:

```go
var priority = resource.Kind{
	Policy: routing.Policy{
		Resource:     "priorities",
		Caller:       routing.Caller{Kind: routing.CallerSignedIn},
		Sight:        routing.SightOpenOnly,
		Scope:        routing.ScopeDeployment,
		…
	},
```

`priority.List`, `Create` and `WriteOne` (a `PATCH` or a `DELETE`) make each policy from it; a route that differs gets a `routing.Policy` of its own.
`Scope` says what a token must be allowed to write: here the deployment, and `ScopeProject` where the address names something in a project.
Where a body names it, as in a create, take `ScopeProjectInBody`: the handler checks that the caller sees it and the token reaches it, and answers a hidden one like a missing one.

`Sight` matters most: a project can be hidden, and then nothing may tell of it, not even a count or error.
A full member can be outside it too; a restricted member sees only projects shared with them.

| The route serves | `Sight` |
| --- | --- |
| a list of things in projects | `SightOpenOnly` for full members, `SightFiltered` for restricted ones too (reason in `filteredSights`). Either way, the handler neither lists nor counts what the caller may not see |
| one thing in a project | `SightPath`: the server answers as if it did not exist, once `internal/dispatch/api/core/sightkit/sight.go` can find its project |
| the caller's own things | `SightOwn`: the handler reads the caller's alone |
| anything else for full members alone | `SightOpenOnly` |
| facts about Dispatch itself | `SightDeployment` |

**3. Write the handler,** in `internal/dispatch/api/issues/priority_operations.go`.
An error is `apicode.Refuse(apicode.PriorityInput, "title is required")`, and the SQL is in `internal/dispatch/prioritystore`.
Ask `s.StoreOf(ctx)` or `s.Begin(ctx)` for the store, never `s.Deps.Store`: that silently passes the database's row policies.

**4. Join the two** in the same file:

```go
		routing.Bind(priorities.Change, handle.change, routing.Hooks{}),
```

A new kind also gets, in `internal/dispatch/app`, a build function like the one in `priorities.go`, a line in `modules.go` that names it, and a line in `humadoc/sets.go`.

**5. Test it** with the same types, as `internal/dispatch/app/priorities_test.go` does:

```go
	changed, err := apptest.Call(t.Context(), priorities.Change, client, address, rename)
```

Try a thing that the caller may not see and one that does not exist: both answer the same.

**6. Before you push,** join the newest `main`.
Then, in `packages/envoy`, write the API document and run the tests over all routes:

```sh
go run -tags testhooks ./cmd/dispatch openapi
go test -tags testhooks -p 1 -timeout 20m ./internal/dispatch/app/... ./internal/dispatch/api/tests/{routes,requests,access,rest}/
```

Without a PostgreSQL in `DISPATCH_TEST_DATABASE_URL` most skip, and `go test` still prints `ok`.

## Change or remove a route

Add the new field beside the old one, move the callers, then remove the old one.
The `dispatch` command and the plugins can be newer than the server, so they use a new field once production serves it.
`ARCHITECTURE.md`, "Remove a route only when nothing calls it", says how a whole route goes.
