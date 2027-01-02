# Dispatch's HTTP API

The web page, the `dispatch` command, the plugins and people's own scripts all use `/api/v2`, and it grows with Dispatch's features.
It is easy to use where every kind of thing works the same way: whoever can read issues can guess how to read priorities.
This page helps you to find the place for your feature, and then to build it.

Paths below start at `packages/envoy/internal/dispatch/` unless they begin with `packages/`, and addresses at `/api/v2`.

## How the API is built

Most kinds of thing have one list, and one address for each thing in it.

| To | Use | Example |
| --- | --- | --- |
| find things | the list, with a filter for each question | `GET /asks?project=CORE&state=open` |
| read one | its address, and `include` for a part that costs more to read | `GET /issues/CORE-1?include=children` |
| create one | `POST` to the list | `POST /priorities` |
| change, move, close or assign one | `PATCH` with the fields that change | `PATCH /issues/CORE-1` with `{"assignee":"ada@example.com"}` |
| remove one | `DELETE` | `DELETE /priorities/{id}` |

Some words mean the same wherever they stand, so callers know them already: `total` for a count, `sort=-created_at` for another order, `limit` and `offset` for a page, `as_of` for an earlier moment, and `dry_run` for a write that is only tried.

## Where your feature goes

Look first at what is there, since a list may already answer your question: `packages/contracts/schemas/dispatch-openapi-v2/paths/` has one file for each address, with its description and its filters; the fields of the answers stand in `components/schemas/` beside that folder.
A list that answers one more question is less to learn for callers, and less to build and test for you.
An act is different: with an address of its own it keeps its own callers, refusals and answer, and the address next to it stays simple.

- **It asks something new about things that are there:** add a filter to their list.
  Access and pages are there already, and every other reader of the list gets the filter too.
  Where a second SQL query does the counting, it needs the filter as well.

- **It tells something new about a thing:** add a field to the thing, in the list and at its own address, and to its `PATCH` if people change it.
  If that part is slow to get, comes from another system or changes much more often than the thing, give it a small read of its own: `GET /agents/states` stands beside `GET /agents`, so a page can ask it every few seconds.

- **It is a new kind of thing,** which people create, find or open by itself: give it a list and an address of its own.
  For votes on an issue that is `/votes` and `/votes/{id}`.
  With the issue as a filter, `GET /votes?issue=CORE-1`, the same list can also show a person all of theirs, which `/issues/{key}/votes` could not.
  With a list of their own, people can filter votes, count them and open each by itself, which a field of the issue would not let them do.

- **It is an act, and more than a new value in a field,** such as stopping an agent or sending a message again: give it an address of its own below the thing that it acts on.
  `PUT /projects/{key}/access` stands beside `PATCH /projects/{key}` for that reason, and `POST /artifacts/{id}/edits` beside `PATCH /artifacts/{id}`.
  It is the better home when other people may do it than may change the thing, since the handler would else read the body to know who may send it, and when it answers something else than the thing.
  If it leaves something that people open later, such as a report, that is a new kind of thing, as above.

- **It acts on many things at once:** one call for each thing is often best, because each can be refused by itself and the page can say which.
  Where all of them have to change together, let the `PATCH` of the list take them, as `PATCH /me/marks` does.

- **Only the daemon or another program that we deploy with the server calls it:** give it an address under `/api/internal`, in a file `route_api_internal_<path>+<method>.go`.

Some older routes have another shape, such as `GET /issues/{key}/asks`, which is a filter of `GET /asks`, or `PUT /asks/{id}/state`, where the state is one field of the ask.
They are being replaced, and `routes/v2/going/` has a file for each that says what takes its place.
A look there shows whether the route that you copy or build on is staying.
If the route that takes its place does not exist yet, your feature is its first use: search Dispatch for who builds it, or build it yourself.

## Add a route, step by step

1. **Write the route file** in the folder of its subject, such as `api/issues/` or `api/documents/`.
   The operations of a kind of thing can stand together on Huma instead, in one file under `packages/envoy/dispatchops/`.
   The example is `packages/envoy/dispatchops/priorities/priorities.go`, a small kind that belongs to no project, and `platform/resource` holds what each kind repeats.
   Such a file needs two lines elsewhere: its module in `app/modules.go`, which binds the operations to their handlers, and its set in `app/humadoc/sets.go`, which puts them in the published document.
   Copy one that is near:

   - a list of a person's own things, without pages: `api/graph/route_api_v2_definitions+get.go`

   - a list of things in projects: `api/issues/route_api_v2_issues+get.go` for the row, and the block of code below for the read

   - a change of one thing: `api/documents/route_api_v2_artifacts_{id}+patch.go`

   The file declares the route as one `core.RouteRow`, called its row in this page.
   It says who may call (`Caller`), what a caller gets to see (`Sight`, see below), what goes in (`Query`, `Body`) and out (`Shape`), and each way the handler can refuse (`Refusals`).
   Unless its `Sight` is `SightOpenOnly` or `SightDeployment`, set `OnRequestPool` too, and ask `s.StoreOf(r.Context())` for the store in the handler.
   The row policies of the database then hold what the handler reads and writes.
   Many routes that you may copy still ask `s.Deps.Store`, which gets around those policies without an error.
   Only a route that takes an `Idempotency-Key` leaves the field out for now, and gets an empty file in `api/testdata/owner-pool-routes/`.
   For a page, put `core.PageQuery` into the type of the query and answer `core.NewPage`.
   Callers act on the code of a refusal, so a shared one such as `core.ProjectMissingRefusal` is worth more to them than a new one.
   For a token that may do one thing and nothing else, look at `DeploysScope` in `api/delivery/route_api_v2_deploys+post.go`.

2. **Write the published description:** `go run -tags testhooks ./cmd/dispatch openapi` in `packages/envoy`, and commit what it writes.
   `bun run gen:api` in `packages/contracts` then gives the web page its types, which Git ignores.

3. **Let the tests tell you what is missing.**
   Several tests go over all routes and need an example of yours: a request that works, what each kind of caller gets, what somebody gets who may not see the project.
   The examples of a subject stand in files that carry its name, so for a route in `api/issues/` they are `module_issues.go` and `module_issues_test.go`.

   Begin with the request that works, since many other tests use it.
   It has two places in `api/apitest/testserver/`: for a read a line of `ReadRowDrives` in `module_issues.go`, and for each route a step of the tour, in the `routes_v2_tour_….go` that has the routes beside yours.
   After that the failures name the list that misses your route, or print the command that writes the line; most lists are in `module_issues_test.go` of the package that failed.
   A text in an answer also needs a line in `plainTextFields` or `storedTextRegistry`, in `api/tests/issues/display_trees_routes_test.go`; `TestEachTextOfAReadHasATreeOrAReason` there says which.

   In `packages/envoy`:

   ```sh
   go test -tags testhooks -p 1 -timeout 20m ./internal/dispatch/api/tests/{routes,access,rest}/
   go test -tags testhooks -timeout 20m -run TestEachTextOfAReadHasATreeOrAReason ./internal/dispatch/api/tests/issues/
   ```

   The first three take some minutes each, and all need a PostgreSQL in `DISPATCH_TEST_DATABASE_URL`; without it most of them skip, and `go test` still prints `ok`.

4. **Test what the route does** in the folder of its subject below `api/tests/`.

5. **Finish:** `bazel run //:gazelle` from the repository root, and a changelog entry like those in `packages/envoy/.changes/unreleased/`.

A new table needs a few things more, which the beginning of `store/README.md` lists.

## Who may see what

People and agents can lack access to a project, and then it stays hidden from them, also in an error or a count.
`Sight` says how your route keeps that:

- `SightPath`: the address names a thing, and somebody who may not see it gets the answer for a thing that does not exist.
  The server checks that by itself, once `ProjectOf` in the row says what the address names.
  A new kind of thing in a project first needs its `ProjectPath` in `platform/routing/policy.go`, and its row and statement in `api/core/sight.go` beside those of the results.

- `SightFiltered`: a list leaves out what its caller may not see, and its `total` does not count it.

- `SightOwn`: the caller gets their own things alone, which the handler sees to.

- `SightDeployment`: the answer is about the deployment, and holds nothing of a project.

- `SightOwner`: the query or the JSON body names the one thing that the operation works on, which can be of several kinds, as `?issue=`, `?project=` or `?agent=`.
  `Owner` in the policy says which keys those are and what each names, and the server does the rest before your handler runs (`api/usecases/owner_gate.go`):

  - It refuses a request that names none of them or two, with `400 INVALID_INPUT`. With `OrNone` a request may name none.
  - It refuses a key that was sent and is empty, also with `OrNone`: a client that has no owner leaves the key out.
  - It answers one `404` for a thing that is not there and for one that the caller may not see. A session is never missing, since Dispatch cannot tell one that never existed from one that has gone.
  - With `Scope: routing.ScopeOwner` it holds a write to the project of that thing, or to the session.

  Your handler takes what was decided from `in.Owner()`, a method of the `routing.Chain` that its input embeds: the key, the id and the project.
  A key with `HandlerChecks` is counted as one of them, and your handler judges each row that it gives.
  With `Repeats` too, a request may send that key several times: `in.Owner().ID` is the first value, and your handler reads them all from a field of its input with the tag `query:"<key>,explode"`.
  This works only for an operation whose request Huma reads, so for a new address of `/api/v2`.

- `SightOpenOnly`: only full members get an answer, and a restricted member gets `403`.
  The handler still leaves out the rows of a project that the caller does not see.

A filter that takes one issue, project or document, as `GET /votes?issue=CORE-1` does, answers `404` when that thing does not exist, and the same code and words when the caller may not see it.
So somebody who mistypes a key learns that, and does not read an empty list as "no votes".
A filter that takes several leaves such a thing out, and a person, an agent or a label that nobody knows gives an empty page.

Where the body of a write names an issue, ask `core.IssuesVisibleTo` in the transaction that writes, with the `caller` that `s.CallerProject(r)` answers.
It says for each key whether the issue exists, the caller sees it and their token reaches it.
It learns from the `Sight` of the route who asks.
Under `SightOwn` and `SightDeployment` it does not know that and returns an error; under each other class it does.
`s.RequireIssueV2` is for the issue that the address names.
`Scope: routing.ScopeProjectInBody` in the row says that the handler checks the project itself, also for a token that holds one project, as in `api/issues/route_api_v2_issues+post.go`.

In a list over several projects, the handler reads what the caller may see in the transaction that reads the rows:

```go
query := core.V2Query[votesQuery](r)
err := s.StoreOf(r.Context()).Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
	ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `select v.id, v.issue from votes v
		where `+access.ProjectClause("v.project_key", "$1")+`
		order by v.created_at desc, v.id limit $2 offset $3`,
		access.VisibilityArgument(viewer), query.Limit, query.Offset)
```

For a filter that takes one issue, this stands between `SnapshotViewerOf` and the query, in the same transaction, and the `where` takes the issue too:

```go
	if query.Issue != "" {
		named := core.StepPath{"key": query.Issue}
		found, sees, err := core.ReadCallerRow(ctx, tx, routing.ProjectPathIssue, named, viewer)
		if err != nil {
			return err
		}
		if !found || !sees {
			return core.IssueNotFoundV2(query.Issue)
		}
	}
```

So the rows and the right to see them are of one moment.

A good first test sends one request for a hidden thing and one for a missing one, and compares status, code and words.

## What costs people time here

- **A green `ci` has tested only a part.**
  It runs the small tests.
  The larger ones of step 3 run in `Larger package tests / ci`, if at all: when the pull request opens or is marked ready, and after a later push only with the label `full-ci`.
  A merge can come before their result, and the command of step 3 shows you beforehand what they would find.

- **Two changes can each be green and fail together,** because the tests look at all routes at once, and Git shows no conflict.
  Git can also bring back a row that you had deleted from a list of examples.
  Join the newest `main` shortly before you push, and write the descriptions again (step 2).
  `bazel test //packages/envoy/internal/dispatch/api/tests/routes:no_database_test` is then the quick look; an example that is missing shows only in the tests of step 3.

- **A read that takes long ends with `503`.**
  `Deadline` in its row gives it a bound of its own, as in `api/graph/route_api_v2_nodes+get.go`.

- **A new filter or field does not reach every server at once.**
  The `dispatch` command and the plugins can talk to a server that is older than they are, and it refuses a filter that it does not know.
  A new field in a body it ignores without a word, so the write succeeds and lacks that part.
  So let them use it once production serves it.

## Change or remove a route

A new field or filter breaks no caller that is there already.
To rename or remove one, serve the new one beside the old, move the callers, and then take the old one away; that works without a new version of the API.
When a route goes, its callers get `410` with the address to use instead: `packages/envoy/ARCHITECTURE.md`, "Remove a route only when nothing calls it", says how.
