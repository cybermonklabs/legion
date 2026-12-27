# A Dispatch request keeps its index search

Every test binary whose `TestMain` runs through `packages/envoy/internal/dispatch/store/storetest` (`Main`, `Run` and their `Eager` and `Built` forms) records each SQL statement that a request pool sends as `store.RequestRole` and compares its plans as the tables' owner and as `store.RequestRole` once the tests end (`checkRequestIndexes`).
It exits 1 if a statement reads a protected table whole only as `store.RequestRole`, searches it without a column of the owner's `Index Cond`, reads or writes a closed server-only table directly, calls an owner-run function whose body reads a protected table whole, or cannot be judged.
On a server older than PostgreSQL 18.7, which keeps index searches that production loses, the process judges nothing, writes no evidence and says so.
A single test judges its own statements with `storetest.WithOwnRequestStatements` and `(*RequestStatements).LostIndexes`.

Each protected table gets at least 100 seeded rows before plans are compared, except a table whose schema permits at most one row (a single-column boolean primary key with a validated check constraint admitting one value), which keeps one row under normal statistics.
One of the seeded projects is private: while nothing is private, `dispatch_viewer_projects()` reads every project for each function that asks for the viewer's projects.
That function and `dispatch_privacy_active()` are judged by their own calls alone, and a function that asks them by its other reads.
A direct use of a table whose `dispatch_app` policy is `false` is reported as `CLOSED` whether PostgreSQL plans it or refuses it with SQLSTATE `42501`.

Set `TEST_INDEX_EVIDENCE_DIR` to a writable directory to keep the checker's JSON evidence.
Each judging process creates one mode-`0700` subdirectory (`<binary>-<pid>-<random>/`) and writes mode-`0600` files there, because calls to owner-run functions record their arguments:

- `process.json`: the end-of-process judgement, when the process sent at least one request statement to PostgreSQL 18.7 or newer.

- `test-<n>.json`: one file for each `LostIndexes` call.

Each file records the calibration controls, PostgreSQL planner settings, protected-table row counts, schema-bounded single-row tables, closed tables, every observed statement with its routes, call site, plans as both roles, owner-run function arguments and scan counters, and every fault.
Failure to create the directory, encode an argument, or write a file fails the test or process.
