# A test of what a Dispatch read hides changes its reader's access during the read

Some Dispatch reads choose their rows by the caller's access and also hide names in those rows by it.
The caller's access can change while the request runs, so both must follow one reading of it.
A read that follows two readings is still right for every reader whose access stays the same.
A test with only such readers therefore passes, and so does a comparison with a build that has the same fault.

A test of such a read changes the reader's access between the two, as `TestTheAskListsShowAStatusCommentByTheGrantsThatChoseTheirAsks` (`packages/envoy/internal/dispatch/api/tests/routes/snapshot_grants_test.go`) does:

- The test server's `Tracer` is an `AfterTheViewerRead` (`packages/envoy/internal/dispatch/api/apitest/snapshot_grants.go`).
  Once it is `Armed`, it runs its `Act` right after the next statement that reads which projects the caller sees.

- `Act` takes one project from the reader and opens another to them (`swapTheProjectsOfTheReader`).
  A row of the opened project names an issue of the taken one, so an answer that shows the row with that name mixes two readings.

- The test requires the row without that name, and it requires that `Act` ran (`Ran`).
  Without the second condition, a read that sends no such statement passes with its reader's access unchanged.

`AfterTheViewerRead` acts once for each time it is armed.
`GET /api/v1/inbox` and `GET /api/v2/asks?include=thread` read everything again when PostgreSQL refuses their look-up of the agent sessions, and that second try has an access of its own.
A `HeldSnapshot` (`packages/envoy/internal/dispatch/api/apitest/testserver/held_snapshot.go`) runs its `Act` during the first try of these two, as `TestTheAskListsShowAStatusCommentByTheGrantsOfTheTryThatAnswers` does.
