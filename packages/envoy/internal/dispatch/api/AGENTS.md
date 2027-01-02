# Dispatch's HTTP API

`/api/v2` has a fixed set of routes, with one file for each in `internal/dispatch/routes/v2/final/`.
Do not add a route, and do not start a new version.

- Find the route in `final/` for that kind of thing, and give it the filter, the field or the parameter that you miss.
  If that route is not served yet, serve it.

- What a thing belongs to is a filter of its one list: `GET /asks?issue=…`, never `GET /issues/{key}/asks`.

- To close, move or assign a thing, `PATCH` it.
  Its state is a field, never an address such as `/close`.

- These are parameters, never routes: a count, a part of a thing (`include`), many things at once, another order, an earlier moment, a try that writes nothing, a live stream.

- Many routes of today break these rules.
  They stand in `routes/v2/going/` and get deleted, so copy none of them and add nothing to them.

A test refuses a route that is in neither folder.
Do not add a file to get past it.
If no route in `final/` can carry the need, show in the pull request which ones come nearest and why each of them fails.
Without that, its reviewer refuses the route.
