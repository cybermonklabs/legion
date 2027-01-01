# Dispatch's HTTP API

The web page, the `dispatch` command, the plugins and people's scripts use `/api/v2`, and it grows with Dispatch's features.
It stays easy to use where every kind of thing works the same way: whoever can read issues can guess how to read priorities.

Addresses start at `/api/v2`, and paths at `packages/envoy/internal/dispatch/` unless they begin with `packages/`.

## What a good one looks like

Priorities are a small one, whole: `api/issues/route_api_v2_priorities+get.go`, with `POST`, `PATCH` and `DELETE` beside it.

| To | Use |
| --- | --- |
| find things | `GET /priorities`, with a filter for each question: `GET /asks?project=CORE&state=open` |
| read one | `GET /issues/CORE-1`, and `include=children` for a part that only some callers need |
| create one | `POST /priorities` |
| change, move, close or assign one | `PATCH /issues/CORE-1` with `{"assignee":"ada@example.com"}` |
| remove one | `DELETE /priorities/{id}` |

## Where your feature goes

- **A new question about things that are there:** a filter on their list.

- **Something new about a thing:** a field of it, and of its `PATCH` if people change it.
  A part that is slow or changes every few seconds gets a small read of its own, as `GET /agents/states` beside `GET /agents`.

- **A new kind of thing,** which people create, find or open by itself: a list and an address of its own.
  Votes on an issue would be `/votes` and `/votes/{id}`, and `GET /votes?issue=CORE-1` would find those of one issue.

- **An act with its own right or its own answer:** an address of its own below the thing.
  `PUT /projects/{key}/access` stands beside `PATCH /projects/{key}`, since fewer people may do it.

- **Several things that have to change together:** the `PATCH` of their list, as `PATCH /me/marks`.
  Else one call for each.

- **Only a program that we deploy with the server calls it:** an address under `/api/internal`.

`packages/contracts/schemas/dispatch-openapi-v2/paths/` has a file for each address that is there.
A route with a file in `routes/v2/going/` is being replaced, and the file says by what.

## Add a route

1. **Copy a route file near yours.**
   Its `core.RouteRow` says who may call, what they see, what goes in and out, and which errors it answers.
   Priorities belong to no project.
   For a thing in a project, `api/issues/lists/route_api_v2_issues+get.go` is a list with pages, which package `platform/keyset` explains, and `api/documents/route_api_v2_artifacts_{id}+patch.go` a change.
   The comment at `SightPath` in `platform/routing/policy.go` says what a new kind in a project needs first, and `store/README.md` what a new table needs.

2. **Join the newest `main` and write the published description:** `go run -tags testhooks ./cmd/dispatch openapi` in `packages/envoy`, and commit what it writes.
   Do both again shortly before you push, since two changes can each be green and fail together.

3. **Give the tests a request that works.**
   In `api/apitest/testserver/`, that is a step beside those of a near route in `routes_v2_tour_….go`, and for a read also a line of `ReadRowDrives` in `module_….go`.
   Then run the tests that go over all routes, in `packages/envoy`; they name whatever else is missing:

   ```sh
   go test -tags testhooks -p 1 -timeout 20m ./internal/dispatch/api/tests/{routes,access,rest}/
   go test -tags testhooks -timeout 20m -run TestEachTextOfAReadHasATreeOrAReason ./internal/dispatch/api/tests/issues/
   ```

   They need a PostgreSQL in `DISPATCH_TEST_DATABASE_URL`; without one most of them skip, and `go test` still prints `ok`.
   A green `ci` has run only a part of them.

4. **Test what the route does** in `api/tests/<subject>/`.
   Then `bazel run //:gazelle`, and a changelog entry in `packages/envoy/.changes/unreleased/`.

## Who may see what

A project can be hidden from people and agents, and then nothing tells them of it, an error or a count included.
`Sight` in the row says how your route keeps that: `SightPath` for one thing, `SightFiltered` for a list, `SightOwn` for the caller's own things.
The comments at these constants say what each asks of you, and the one at `core.SnapshotViewerOf` has the code for a list.
A good first test asks for a thing that the caller may not see and for one that does not exist, and gets the same answer.

## Change or remove a route

A new field or filter that callers may leave out breaks none of them.
The `dispatch` command and the plugins can meet a server that is older than they are.
Most of its writes ignore a new field of the body without a word, so let them use it once production serves it.

To rename or remove one, serve the new one beside the old, move the callers, then take the old one away: `packages/envoy/ARCHITECTURE.md`, "Remove a route only when nothing calls it".
