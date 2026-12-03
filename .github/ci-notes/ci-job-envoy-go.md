# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`. Two of its steps, the unit step and the
backend count, point here: each one's `# why:` line names the section below that holds the
derivation it rests on. The workflow's other `# why:` lines name `.github/ci-notes/ci.md` or
`docs/testing.md`. A value's own arithmetic stays beside the value. The legs themselves, and the
rows that run alone, are `.github/ci-notes/ci.md#why-envoys-go-tests-run-in-legs`.

## What the unit step counts and skips

Each leg runs its reached targets of the `envoy-go/legs` unit through `.github/actions/bazel-test`
(which sets `-test.v=test2json` under `--config=ci` and uploads each target's `test.log` in
`bazel-bep-envoy-go-legs-*`). Once the legs finish, the summary job `envoy-go` downloads their
`test.log` files, converts each reached table package's log with `go tool test2json`, and feeds the
combined events to `packages/envoy/scripts/database-skips.sh --count-table --report`: this answers
c8's ask that the database broker suites run with `BROKER_TEST_DATABASE_URL` set and that none
skips (`./internal/cipher/...`, `./cmd/cipherd/`, and `./internal/holdrecord/`), failing on any
skip there except the airlock's model comparisons named in `EXPECTED_SKIPS` (each needs a built
Lean model of the airlock, and the airlock-lean job runs them). The auth service's `natscallout`
is included in `envoy-go/legs` as well as in `envoy-go-race`, since its hold rows open the
broker's Postgres and skip without it: this step counts their skips. A report that shows no run of
a reached table package prints `database_skips=UNKNOWN` and fails too, a run that reached none of
them prints `database_skips=NONE`, and a failed test of any package fails its leg.

Each package's `go_test` target skips the tests that another unit runs as a `go_test_part` target,
and `.github/scripts/go_name_lists.py` (rules 1 and 4) holds every `-test.run` and `-test.skip`
pair in step:

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file;
  envoy-go-build runs both as a `go_test_part`, the first with `--check`;
- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which envoy-go-skips' count
  step runs in the same build and environment
  ([What the backend count counts](#what-the-backend-count-counts));
- the rows whose bound is on time, which envoy-go-alone runs on a runner nothing else loads.

## What the backend count counts

Each named test runs once on each store the registry holds, as its subtest of that store (`aws`,
`gcp`, `memory`), and each store's rows run that store's own code: the store forms against the GCP
fake, the in-process AWS store and a memory secrets file (`onEachStore`), and the use chain against
a broker whose settings name each store, each row that runs the command reading the injection line
that names its store's kind (`source.withSettings`), all in `./cmd/cipher/`; and
`GET /v1/settings` answering each store's own fields beside the Google exchange audience, in
`./internal/cipher/api/`. The step runs only those tests in only those two packages and counts the
passes of each on every store the registry's files name, so a test whose half on one store was
skipped or removed, or that lives in neither package, reads 0 there and fails, as the
verification's check c8 requires.
