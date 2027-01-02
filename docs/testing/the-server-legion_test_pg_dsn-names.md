# The server `LEGION_TEST_PG_DSN` names

The daemon's Go tests run against the server `LEGION_TEST_PG_DSN` names.
In CI, a test target that names `services = ["postgres"]` starts its own server, `//bazel/postgres:server` (PostgreSQL 18 with `pg_textsearch` preloaded, `bazel/postgres/pg_server.sh`), which gives it `LEGION_TEST_PG_DSN`.
The load tool's Postgres tests (`//packages/envoy/loadtest:loadtest_postgres_test`) name `services = ["postgres_commit_ts"]` instead:
the same server with `track_commit_timestamp=on` (`//bazel/postgres:server_commit_ts`), which the editors' durable probe reads each marker's store commit through.
That target sets `LOADTEST_PG_TESTS=required`, so a test of it fails rather than skips when the server is missing or keeps no commit times;
`loadtest_test_shard_1` of the same package skips those tests, saying why.
The tests of Dispatch's store and API on a database without `pg_textsearch` name `services = ["postgres17"]`, whose variables name a PostgreSQL 17 without it ([Optional servers for a target](bazel-test-services.md)).
For a plain `go test`, use a PostgreSQL 18 test server with pgvector and `pg_textsearch`.
The daemon's skip message (`testdb.SkipMessage`) gives a pinned image and its startup command when `LEGION_TEST_PG_DSN` is unset.
Under Bazel (`TEST_SRCDIR` is set) or on GitHub Actions (`GITHUB_ACTIONS=true`), `testdb.ServerDSN` fails the test if `LEGION_TEST_PG_DSN` is unset.
The broker contract tests also fail if `BROKER_TEST_DATABASE_URL` is unset in either environment.
Otherwise a missing server could make the test pass without running, and Bazel could cache that result.

In a Legion pod with a test database, `LEGION_TEST_PG_DSN` names the pod's own PostgreSQL 18 with `pgvector` 0.8.7 and `pg_textsearch` 1.5.1.
The launcher preloads `pg_textsearch` and installs both extensions in `template1`, so new test databases already have them.

A server of another major is not the same test: it can plan a statement another way.
`internal/record`'s `TestSessionOfTreeReadsTheClaimsAndTheirSessionsByTheirIndexes` passes on 18.6 and fails on 16.16 and 17.11, whose planner has no B-tree skip scan and reads `claim_sessions` whole at the test's size.
Of the daemon's four other tests that read a plan, three pass on all three servers, and `internal/store`'s `TestTheUnfinishedReadReachesEachIssuesNewestReleaseByAnIndexFrom20261205224500`, which reads each scan's shared blocks from `explain (analyze, buffers)`, has run on 18.6 in CI and 18.7 in a Legion pod, and on no other major.

The session client's owned-server proofs start the pinned PostgreSQL 16.16 and PostgreSQL 18.7 of `//bazel/postgres` as child processes of the test ([Running tests with Bazel](running-tests-with-bazel.md)).
The complete `TestTheClientHoldsUnderEveryLeftSetting` matrix runs on both servers, directly and behind PgBouncer 1.25.2.
The cross-major reopen and real-psql tests use both servers, directly.
The opening-order test uses 18.7 alone, directly, and the pooled-timer test uses it alone, behind PgBouncer.
Only the matrix's pooled runs and the pooled-timer test start a PgBouncer in front of their server (`startLeftPool`).
None reads its server through `LEGION_TEST_PG_DSN`.
Each fixture owns its superuser, a private same-uid socket directory and a JSON log in that directory with `logging_collector=on`, `log_min_duration_statement=0` and `log_min_error_statement=error`.
No test enables logging on the shared server that `LEGION_TEST_PG_DSN` names or reads a CI service's stderr as JSON log output.
The task progress bounds rows of `internal/dispatch/docs` time the moment a bound ended a session by the line the ending backend writes to the server's log, since a reader of `pg_stat_activity` that stalls reads that end late.
`docs_test`'s env names that log in `DISPATCH_TEST_POSTGRES_LOG`, by its `postgres_dispatch` service's port: `postgres-<port>.log` under `$TEST_UNDECLARED_OUTPUTS_DIR`, where `pg_server.sh` writes the server's stderr with the default prefix `%m [%p] ` in UTC.
Where the variable is unset, as on a development box, the rows read each end from their sampler alone.

The retained `pg16-opening-status.txt` and `pg18-opening-status.txt` files in `internal/ompsessions/testdata` record real startup `ParameterStatus("server_version")` values that agreed with `SHOW server_version` on PostgreSQL 16.16 and 18.6.
Their `# Producer:` headers name `captureOpeningFixtures`, whose source, commands and raw captures are retained in the immutable historical proof packets, not in the current repository.
The live matrix requires the server log's recognized opening count, recorded per backend, to equal the client's sent count exactly; other windows' statements cannot cover a missing opening.

## The settings of CI's PostgreSQL servers

`//bazel/postgres:server`, the `postgres` service of Bazel's tests, starts through `bazel/postgres/pg_server_in_memory.sh`, which runs `bazel/postgres/pg_server.sh` with the data in memory or on disk.
The other servers of `//bazel/postgres` run the same scripts with arguments, a snapshot or SQL of their own.
legion-remote-test starts its PostgreSQL sidecars from the image of the `ci_pgvector_textsearch` row of `bazel/images/images.MODULE.bazel`, with the `settings=(...)` line of `.github/scripts/postgres-service-settings.sh` on their command line.
That image is `//bazel/images/postgres:index`, which packages the PostgreSQL of `//bazel/postgres`.
The daemon's Go Job (`scripts/e2e/daemon-go-job.sh`), the load-test Jobs of `packages/envoy/loadtest/job` and the GitHub-verified end-to-end run take the same settings from `.github/scripts/postgres-service-settings.sh --command`.
The skew end-to-end run, its Docker test and the daemon rollback check start the same image with settings of their own, such as `max_connections=1039`.

Each other file that starts PostgreSQL from an image for a test, an end-to-end run or development names that row's image.
A script that can read the checkout sources `scripts/e2e/lib/postgres-image.sh`, which reads the row; a compose file, a Dockerfile, a help text and a script that runs outside the checkout hold the digest itself.
`//bazel/images:postgres_image_pins_test` scans every file of the repository for PostgreSQL image references, by digest, by tag, in Dockerfile `FROM` lines and in `oci.pull` rows, without a list of files.
A digest counts when the line, list item or block that declares it names PostgreSQL, or when `bazel/images/postgres_image_pin_scan.py` knows the digest as an image that holds PostgreSQL.
It fails on each reference that is not the row's image and is not in `bazel/images/postgres_image_pin_exceptions.tsv` with its reason, and on an exception that matches no reference.
The exceptions are production database clients, recorded fixtures and test inputs, the image that `docker-entrypoint.sh` is taken from, and the development worker image of `packages/envoy/scripts/dev-stack-pod.sh` and Dispatch's preview Jobs, which packages a PostgreSQL of its own.

`//bazel/postgres:pg_server_service_settings_test` reads what the `postgres_server` declaration of `//bazel/postgres:server` gives its launch, its arguments and its `postgres`, and fails if that declaration names `init_sql` or a snapshot.
It runs `pg_server_in_memory.sh` and `pg_server.sh` with those arguments as the server's target runs them, once with the data in memory and once on disk, with stand-ins for `initdb` and `postgres`, and checks that `postgres` gets the data directory each way names.
The stand-in `initdb` writes PostgreSQL's own sample configuration files, so a script that edits one of their lines is seen.
For each published platform of the sidecars' image, it runs the image's entrypoint on an empty data directory with legion-remote-test's command line and environment, with stand-ins for `initdb`, `pg_ctl`, `psql` and `postgres`.
It runs each script of that chain with Bash, and first requires BusyBox `sh -n` to accept a script whose interpreter is `sh`.
That check reads syntax alone: BusyBox accepts a few forms that dash refuses, such as `function f { :; }`, and neither sees a Bash command such as `shopt` or `[[`, which parses as any other command.
It requires a `postgresql.conf.sample` in the image and compares every `postgresql.conf.sample`, `pg_hba.conf.sample` and `pg_ident.conf.sample` with the corresponding server archive file byte for byte after applying the image's layers and resolving links.
It also requires the `initdb` that the entrypoint runs, found with the `PATH` in effect at that point and followed through any link as PostgreSQL follows it, in the directory of the `postgres` it runs, and all three samples in that build's `share` directory, where `initdb` reads them.
It compares the settings that reach `postgres` on each side, from its command line and its configuration files; the time zone, locale, encoding, superuser and authentication that `initdb` gets; the rules each side adds to `pg_hba.conf`; and the `PGDATESTYLE` and `PGCLIENTENCODING` that `postgres` inherits.
It fails on an argument, a configuration line or a locale variable that it does not read, on a `settings=(...)` line from which legion-remote-test reads no `max_connections`, and on a `--command` whose output is not that line byte for byte.
It does not compare `listen_addresses` and `unix_socket_directories`, where a test connects; `dynamic_shared_memory_type` and `max_wal_size`, which follow where the data is; `backtrace_functions`, `log_error_verbosity` and legion-remote-test's `log_checkpoints=off`, which change only the server's log; or what `initdb` picks from the machine it runs on, such as `shared_buffers`.
The sidecars stand in for `//bazel/postgres:server` alone, so the servers with arguments, a snapshot or SQL of their own are not compared.

`//bazel/postgres:service_image_version_test` follows the entrypoint of each published platform of the image, on an empty data directory and with legion-remote-test's command line, through `pg-fixture.sh`, `docker-entrypoint.sh` and `gosu` to the `postgres` it runs, found with the `PATH` in effect at that point.
It fails while that binary and the one `//bazel/postgres:server` declares are different PostgreSQL versions.
It also fails while the entrypoint gives `postgres` settings other than those of legion-remote-test's command line, apart from those the settings test leaves out, of which it still compares `log_checkpoints`.

- `fsync`, `full_page_writes` and `synchronous_commit` are off.
  A test server's data does not outlive its run, so a crash, the one thing these settings guard against, loses nothing that a later step reads.
  PostgreSQL's guide lists all three for such a server (<https://www.postgresql.org/docs/current/non-durability.html>).
  With them on, the tests wait on the disk: the daemon's tests clone each database from a template with `strategy file_copy` (`packages/daemon/internal/testpg/testdb/template.go`), which forces a checkpoint before and after the copy and another at the drop.

- `max_connections` is 1255, above `testlimits.FullSizeServerConnections` plus the superuser reserve of 3 ([The test connection budget](the-test-connection-budget.md)).
  The rest is room for a job whose `go test -p` runs several package binaries against one server at once, each with pools of its own.

- `max_prepared_transactions` is 10.
  `TestAnObservationFindsAnEventWriterThatPreparesDuringItsRead` in `packages/envoy/internal/dispatch/events` prepares a transaction, and it skips on a server that allows none, which is PostgreSQL's default.
  One test prepares one transaction at a time, so 10 is room enough.

- `shared_preload_libraries` is `pg_textsearch`, which must load when the server starts.
  Both lists name it, so no server depends on whether its image's own configuration preloads it.

- `pg_textsearch.compress_segments` is off; production sets no such flag.
  pg_textsearch 1.5.1's compressed posting reader reads a fixed 898 bytes from where a posting block starts, past the segment's end for a block near it.
  An index that holds such a block then refuses every read and vacuum of it with XX000 "Invalid logical page" until a `REINDEX` (timescale/pg_textsearch#584).
