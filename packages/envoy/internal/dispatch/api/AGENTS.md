# Dispatch's HTTP API

The web page, the `dispatch` command, the plugins and people's own scripts all use `/api/v2`, and it grows with Dispatch's features.
It is easy to use where every kind of thing works the same way: whoever can read issues can guess how to read priorities.
This page helps you to find the place for your feature, and then to build it.

Paths below start at `packages/envoy/internal/dispatch/`, and addresses at `/api/v2`.

## How the API is built

A kind of thing has one list, and one address for each thing in it.

| To | Use | Example |
| --- | --- | --- |
| find things | the list, with a filter for each question | `GET /asks?project=CORE&state=open` |
| read one | its address, and `include` for a part that costs more to read | `GET /issues/CORE-1?include=children` |
| create one | `POST` to the list | `POST /priorities` |
| change, move, close or assign one | `PATCH` with the fields that change | `PATCH /issues/CORE-1` with `{"assignee":"ada@example.com"}` |
| remove one | `DELETE` | `DELETE /priorities/{id}` |

Some things work alike on every list or read that has them, so callers know them already: `total` for a count, `sort=-created_at` for another order, `limit` and `offset` for a page, `as_of` for an earlier moment, and `dry_run` for a try that writes nothing.

`/priorities` is a small kind to read as a whole: `api/issues/route_api_v2_priorities*.go`.

## Where your feature goes

Look first at what is there, since a list may already answer your question: `packages/contracts/schemas/dispatch-openapi-v2/paths/` has one file for each address, with its description, filters and fields inside.
One address that answers two questions is less to learn for callers, and less to build and test for you.

- **It asks something new about things that are there:** add a filter to their list.
  Access, pages and the count work at once, and every other reader of the list gets the filter too.

- **It tells something new about a thing:** add a field to what its address answers, and to its `PATCH` if people change it.

- **It is a new kind of thing,** which people create, find and change by itself: give it a list and an address of its own.
  For votes on an issue that is `/votes` and `/votes/{id}`.
  With the issue as a filter, `GET /votes?issue=CORE-1`, the same list can also show a person all of theirs, which `/issues/{key}/votes` could not.
  A new kind squeezed into another one, such as a vote as a field of the issue, soon limits what people can do with it.

- **It acts on many things at once:** one call for each thing is often best, because each can be refused by itself and the page can say which.
  Where all of them have to change together, let the `PATCH` of the list take them, as `PATCH /me/marks` does.

- **Only a program of this repository calls it,** such as the daemon: give it an address under `/api/internal`, in a file `route_api_internal_<path>+<method>.go`.

Some older routes have another shape, such as `GET /issues/{key}/asks` or `PUT /asks/{id}/state`.
They are being replaced, and `routes/v2/going/` has a file for each with the address that takes its place.
So look there before you copy a route or build on one.

## Add a route, step by step

1. **Write the route file** in the folder of its subject, such as `api/issues/` or `api/documents/`.
   Good ones to copy are `api/graph/route_api_v2_definitions+get.go` for a list and `api/documents/route_api_v2_artifacts_{id}+patch.go` for a change.
   The row says who may call (`Caller`), what a caller sees who may not see every project (`Sight`), what goes in (`Query`, `Body`) and out (`Shape`), and each way the handler can refuse (`Refusals`).
   Callers act on the code of a refusal, so a shared one such as `core.ProjectMissingRefusal` is worth more to them than a new one.

2. **Write the published description:** in `packages/envoy`, `go run ./cmd/dispatch openapi`, and the same with `-tags testhooks` after `run`.
   Then `bun run gen:api` in `packages/contracts` gives the web page its types.

3. **Let the tests tell you what is missing.**
   Several tests go over all routes and need an example of yours: a request that works, what each kind of caller gets, what somebody gets who may not see the project.
   Each failure names the missing row and its file, or prints the command that writes it.
   In `packages/envoy`:

   ```sh
   go test -tags testhooks -timeout 20m ./internal/dispatch/api/tests/routes/
   go test -tags testhooks -timeout 20m ./internal/dispatch/api/tests/access/
   go test -tags testhooks -timeout 20m ./internal/dispatch/api/tests/rest/
   ```

   They need a database and some minutes (`packages/envoy/AGENTS.md`, "Local checks").

   These tests pass over a route that they have no request for, so look for the name of yours in their output.

4. **Test what the route does** in the folder of its subject below `api/tests/`.

5. **Finish:** `bazel run //:gazelle` from the repository root, and a changelog entry in `packages/envoy/.changes/unreleased/`.

## Who may see what

People and agents can lack access to a project, and a route must not tell them what is in it.
Two habits get this right from the start:

- **Somebody who may not see a thing gets the answer for a thing that does not exist,** with the same status, code and words.
  A test that sends one request for a hidden and one for a missing id, and compares the two answers, is a good first test: it shows in which order the handler has to ask.

- **Read what the caller may see in the transaction that reads the rows.**
  `ctx, _, err := core.SnapshotViewerOf(ctx, tx)` gives the context to go on with.
  With a view that was read earlier, somebody who loses access in between still gets the rows.

## What costs people time here

- **A green `ci` has not tested your route.**
  It runs the small tests, and the ones in step 3 are medium, so they would first fail on `main`.
  Run them before you push.

- **`go test` without `-tags testhooks` prints `ok` and has left most of these tests out.**

- **Two changes can each be green and fail together,** because the tests look at all routes at once, and Git shows no conflict.
  Git can also bring back a row that you had deleted from a list of examples.
  Join the newest `main` shortly before you push, write the descriptions again (step 2), and run `bazel test //packages/envoy/internal/dispatch/api/tests/routes:no_database_test`.

- **A read that takes long ends with `503`.**
  Give it its own bound in the first line of the handler, with `httpanswer.DeclareReadBound`.

- **A new filter reaches the server before everybody has it.**
  The `dispatch` command and the plugins can talk to a server that is older than they are, and it refuses a filter that it does not know.
  So let them use it once production serves it.

## Change or remove a route

A new field or filter breaks nobody.
To rename or remove one, serve the new one beside the old, move the callers, and then take the old one away; that works without a new version of the API.
When a route goes, its callers get `410` with the address to use instead: `packages/envoy/ARCHITECTURE.md`, "Remove a route only when nothing calls it", says how.
