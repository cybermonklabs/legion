# Dispatch's HTTP API

The routes of `/api/v2` are plain [Huma](https://huma.rocks), and its guide covers that part.
This page covers what is ours.
Paths here start in `packages/envoy/`, unless they begin with `packages/`.

## Does it need a new address?

`packages/contracts/schemas/dispatch-openapi-v2/paths/` has a file for each address, with its filters.

Often a filter or a field there is enough:

- A new question about things that are there is a filter of their list, which also answers how many there are (`total`).

- A new fact about a thing is a field of its type.
  Moving, closing or assigning it is a change, through its `PATCH`.

Some things need one:

- A new kind of thing, which people create and find by itself, gets a list and an address for each one: `/votes`, where `GET /votes?issue=CORE-1` finds those of one issue.

- An act with an answer of its own gets an address below its thing: `POST /projects/{key}/architecture-syncs`.

- A call that only a program deployed with the server makes goes under `/api/internal`.

## One route: `PATCH /priorities/{id}`

**1. Declare it,** in `dispatchops/priorities/priorities.go`, a good file to copy for a new kind:

```go
var Change = routing.Declare(Operations, routing.Operation[ChangeInput, Answer]{
	Huma: huma.Operation{
		Method:      http.MethodPatch,
		Path:        "/priorities/{id}",
		Description: "Write each of title, description, owner and rank that the body names, and leave the others alone. …",
	},
	Policy: priority.WriteOne(inputInvalid, rankInvalid, changedSinceRead),
})
```

`ChangeInput` and `Answer` stand in the same file.
`routing.Chain` in the input tells the handler who calls, and the names in `WriteOne(…)` are the errors that a caller can get.
Huma counts a text before it is trimmed, so a rule that trims stays in the handler.
The priorities are older than Huma here, so for now the old decoder fills their input and the handler checks it.

**2. Say who may use it.**
Dispatch adds this to Huma, and the routes of a kind share most of it:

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

`priority.List`, `Create` and `WriteOne` (a `PATCH` or a `DELETE`) make each route's policy from it.
Where a route differs, give it a `routing.Policy` of its own.
`Scope` says what a token must be allowed to write: here the deployment, for most things a project.

`Sight` matters most, because a project can be hidden from people and agents, and then nothing tells them of it, not even a count or error.
A kind in projects needs two of these:

| The route serves | `Sight` |
| --- | --- |
| a list of things in projects | `SightFiltered`: the handler neither lists nor counts what the caller may not see |
| one thing in a project | `SightPath`: the server answers as if it did not exist, once `internal/dispatch/api/core/sightkit/sight.go` can find its project |
| the caller's own things | `SightOwn`: the handler reads the caller's alone |
| full members alone | `SightOpenOnly` |
| facts about Dispatch itself | `SightDeployment` |

**3. Write the handler,** in `internal/dispatch/api/issues/priority_operations.go`:

```go
func (h priorityHandlers) change(ctx context.Context, in *priorities.ChangeInput) (*priorities.Answer, error) {
```

An error of yours is `apicode.Refuse(apicode.PriorityInput, "title is required")`, and the SQL is in `internal/dispatch/prioritystore`.

**4. Join the two** in the same file:

```go
		routing.Bind(priorities.Change, handle.change, routing.Hooks{}),
```

A new kind also gets a line in `internal/dispatch/app/humadoc/sets.go` and one in `internal/dispatch/app/modules.go`, where `Served` lists such older addresses.

**5. Test it** with the same types, as `internal/dispatch/app/priorities_test.go` does:

```go
	changed, err := apptest.Call(t.Context(), priorities.Change, client, address, rename)
```

Try a thing that the caller may not see and one that does not exist: both answers are the same.

**6. Before you push,** join the newest `main`.
Then, in `packages/envoy`, write the API document and run the tests that go over all routes:

```sh
go run -tags testhooks ./cmd/dispatch openapi
go test -tags testhooks -p 1 -timeout 20m ./internal/dispatch/app/... ./internal/dispatch/api/tests/{routes,requests,access,rest}/
```

They name what is missing.
Without a PostgreSQL in `DISPATCH_TEST_DATABASE_URL` most of them skip, and `go test` still prints `ok`.
`bazel run //:gazelle` and a changelog entry in `.changes/unreleased/` finish it.

## Change or remove a route

Add the new field beside the old one, move the callers, then remove the old one.
The `dispatch` command and the plugins can be newer than the server, so they use a new field once production serves it.
`ARCHITECTURE.md`, "Remove a route only when nothing calls it", says how a whole route goes.
