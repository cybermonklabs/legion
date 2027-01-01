# Dispatch's HTTP API

`/api/v2` is the public API.
Each kind of thing gets one list and one address, and each change gets one way.
Many of today's routes do not follow these rules, so take none of them as a pattern.

## Before you add a route

- The folder `internal/dispatch/routes/v2/final/` holds the routes that this API is meant to have.
  The folder `going/` beside it holds the routes that will disappear, and it takes no new one.
  `TestTheServedV2RoutesAreTheListedOnes` refuses a route that is in neither folder.
  A new route in `final/` needs a person's yes, and the code owner's review of its new file there is that yes.
  Nothing new goes under `/api/v1` either: `going-allowed.txt`, beside the two folders, names each old route that may stay until it goes, and `TestNoV1RouteIsNew` refuses any other.

- Look in `final/` first.
  Build the route there that fits, or give it the filter or the field that you miss.
  A route in `going/` gets nothing new.

- What a thing belongs to is a filter of its one list: `GET /asks?issue=…`, never `GET /issues/{key}/asks`.

- A change is a `PATCH` of the thing, its state included, and a new thing is a `POST` to its list.
  What a person decides, such as an answer, an approval or a request for changes, is a `POST` to `/answers` and no state of the thing.
  A `PUT` creates or replaces a thing whose name the caller gives, such as `PUT /projects/{key}/people/{email}`, or one of which there is only one, such as `PUT /projects/{key}/access`.
  No address holds a command.

- These are parameters and not routes: a count, many things at once, another order, a part of a thing, an earlier moment, a try that writes nothing, and a live stream.

- What only a program of ours calls, such as the daemon or the secrets broker, is no public route: it goes under `/api/internal`, and its row names that program in `Internal.Programs`.

- A new field needs no new route.
  Where its loss would change what a write does, follow `docs/site/src/content/docs/dispatch/server/processes.md`, "Two builds at once".

- Before you add a new kind of thing, say in the pull request which existing kind comes nearest, and why it does not fit.

## Before you remove a route

Both must hold.

- In the code: no program on the default branch of this repository, or of another repository of this project, calls it.
  The same pull request may move the web app off it, and an open page does not hold it.
  This search is also the proof for the calls that the server makes inside itself, because the access log does not show all of them.

- In what runs: no copy that runs makes the call, and nothing starts or wakes a copy that does, such as a pinned image or the image of a stopped session.
  Production's access log of the last 24 hours names the programs to check.

When the route goes, move its file from `going/` to `ended/` beside it: its address then answers `410` with what the line in that file says, and each route that the line names must be served already.
The file of an `/api/v1` route moves from `testdata/v1-routes/` to `testdata/v1-ended/` and stays empty.
