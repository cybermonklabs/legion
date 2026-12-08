# The fixtures of database_cost.py

These files are the inputs of the harness rows M5 of the db-cost plan of #7215 (its Appendix B, items 1 to 11), which `.github/scripts/database_cost.test.sh` holds.
Each section below names a directory, where its files came from, the exact command that made them, and what was cut or changed.
The last section lists every file.

## What differs from the sources

- Cut: the go test events of merge-group run 47304795518 keep only the packages the M5 rows read (the table under run-47304795518 below). A kept package keeps every event of that package, so each of its executions is whole. A file that held only other packages is dropped, and so is each wrapper row whose `cwd` names another package.
- Escaped: in every `.json` and `.jsonl` file, a colon between a file name's extension and a line number is written `\u003a`, and a hash between an extension and a name is written `\u0023`, 3237 colons and 4 hashes in all. Such text stands only inside a JSON string, where the escape is the same character, so a JSON reader reads the same events, rows and spans. The escape is there because `.github/scripts/ci_citations.py` reads every tracked file under .github as text, and refuses the name of a tracked file followed by a colon and a number, or by a hash and a name, which the test output that go test events carry holds thousands of times. The members of run-47502597145/attempts.tar.gz are not escaped where the cut kept them whole: ci_citations.py reads no packed file, and the cut escaped what it wrote (it found none to escape).
- Scrubbed: no line holds a URL with userinfo, or the word password followed by an equals sign, but for the subtest names of TestCitedIssuesAgreesWithTheDefaultBranch (internal/dispatch/delivery) in run-47502597145/attempts.tar.gz, which hold the test's own made-up citations such as `https://user@github.com/acme/widgets/issues/7` and name no account. No kept line of a source held another; the build removed none.
- Rewritten: the `cwd` of each wrapper row made in the pod (pod-b4, pod-b6, pod-b8) is written as `.github/scripts/go-cpu-exec.py` writes it on CI: relative to the repository root, which is GITHUB_WORKSPACE there, in place of the pod's workspace path (47 rows). The three rows of the `deleted` control of pod-b8, which ran in a temporary checkout that `mktemp -d` made, name that checkout under /tmp, where `mktemp -d` puts it on a GitHub runner, in place of the pod's /legion/scratch/tmp. Pod rows keep `job` and `step` null, as a run outside Actions writes them. Every pid, time and id is as captured.
- Absolute pod paths remain in the text that test output, requests and answers hold, as the binaries printed them.
- Redacted: the pod's workspace directory was named for a private issue key. In pod-b8's `timeout` control (database-skips-yk6Vgn.jsonl), the two output events whose stack frames name a file under that directory write that one path element as `acme-7830`. Only that deployment-key path text is redacted: every other byte of both events, their times, actions, package and test included, and every other event of the file are as captured.
- Anonymized: each disposition of run-47502597145/dispositions.tsv that names the pull request carrying a cost named that pull request's issue too, whose key, of a private project, is written with the neutral project key `ACME` here: `carried by #7111 (ACME-7856)` and `carried by #6073 (ACME-6363)`. The pull request numbers, and every package, job, cost, part and line, are as proposed, but the file is not a byte-exact copy of the proposed dispositions. golden/database-cost-m5ak.md, which the reader writes with that file, holds the same two dispositions.

## Historical reader trees

Historical reports read their workflow graph, local actions and module paths from the tree that the run tested, not from the current checkout. The harness unpacks each run's `tree.tar.gz` into its scratch directory and uses it as `--repo` for that run's reports, checks and collection. Synthetic runs still use the current checkout.

- `run-47304795518/tree.tar.gz`: every member is copied byte-for-byte with `git show f3f6e061f920ef824361ed5f8a89dcd0a8d0f435:<path>`, from that merge-group run's head tree.
- `run-47502597145/tree.tar.gz`: every member is copied byte-for-byte with `git show 371cd2dc2e15ed011109042f84af6819ff0663bb:<path>`. That tree is the clean result of `git merge-tree --write-tree 600918f74c58ded2a1a087812bc1ab1ac8c289af 762c16fec856a42d052e5bb61207ac46e4c3af20`, the main tip and head that the pull-request run tested (the checkout log is described under main-tip below).

Each archive contains only the inputs that the `Repo` class and its callers read in `.github/scripts/database_cost.py`. These are `.github/workflows/ci.yaml` and every local workflow its jobs call; the action.yml of every local action (`uses: ./<dir>`) a step of those workflows uses, and of every local action one of those uses in turn, which restore_steps reads for the cache restores among a composite's steps; the module files `packages/daemon/go.mod` and `packages/envoy/go.mod`, with `packages/envoy/infra/go.mod` and `tools/go.mod`; `.github/ci-gates/pi-legion.py` and `.github/scripts/ci_job_reads.py` for the gate's package list; `packages/pi-legion/scripts/skill-scenarios/rig.test.ts` for the batch inventory; and `packages/envoy/internal/dispatch/legionfacts/plans_test.go` for the seed inventory. The first archive also holds `packages/envoy/scripts/backend-count.sh`, from the same head, for the harness's planted unlisted-script case. Workflow scripts that contain no `go-test-events` marker cannot affect the unlisted-script check and are omitted; probes for `go.mod` in non-module directories find no file in the source trees either.

The action.yml members were added on 2026-12-08, each `git show <the archive's commit>:.github/actions/<name>/action.yml`, byte for byte, beside the members already there, which are unchanged: 24 in the first archive (architecture-check, bun-test-reports-upload, ci-ok-report, go-cpu-report, go-cpu-start, go-test-events-check, go-test-events-upload, harness-times-upload, install-changie, install-claude-code, install-crane, install-docker-plugin, install-elan, install-gotestsum, install-helm, install-jj, install-model-tools, install-omp, install-pulumi, install-uv, private-names-packed-plugin, pull-test-images, setup-bun, spec-check), 26 in the second (those and install-tmux and install-zsh), and 2 in b14-exact's (ci-ok-report and setup-bun). Each is every local action its workflows reach, but those that `ci-job-tool-fallback.yaml` uses as `./base/.github/actions/<name>`: they name a second checkout the job makes at run time, which no tree holds, so the reader reads them as unknown local actions.

The coherent fixture is deliberately a combination of historical job metadata and instrumented pod captures, as the harness header describes. Only its scratch copy of the first tree overlays `packages/envoy/internal/dispatch/legionfacts/plans_test.go` with the existing `plans_test.seed-spans.go.txt`: source commit `1bc551a4be300810e9be52a76733701d20704421`, Git blob `c5eae32198ac91a048d7eaa3fbe3052e73d5ca6b`. This preserves the eight seed rows measured by the pod captures. The untouched historical-run cases keep the file from `f3f6e061`; neither archive contains the overlay.

Archive members have their source bytes, sorted by path, with uid/gid 0 and mtime `2026-12-05 00:00:00Z`; GNU tar format and `gzip -n -9` make the packing reproducible. They are packed so checks over the current tree do not interpret historical workflow citations and module files as current code.

The full `golden/database-cost.md` is a historical output, not the current reader's expected output.
Its missing counter windows and failed-envelope assumptions do not establish completed measurements.
The harness checks its retained inputs through current consumer-visible assertions instead of re-pinning old prose.
For `golden/database-cost-m5ak.md`, the harness compares tables, not incidental wording.
`bash .github/scripts/database_cost.test.sh --historical-reader-controls` replays M5au and M5ak using retained inputs without the native harnesses.
M5ak compares every parsed table cell, column and row order with the immutable golden, including numeric cost shares and S6 outcomes.
Both historical checks still fail on missing evidence.
The controls require exact agreement with their `Lacks` tables.
They also require explicit witnesses for missing jobs, restores, actual counter windows and request/outcome gaps.
The historical mode also runs M5au's actual basic-regex job/step matcher and a different-leg negative control.

The graph regression is in the called workflows: #7113 removed the trailing `private-names` jobs and their `needs` edges from `docs-site.yaml` and `ci-job-claude-envoy.yaml`.
Replacing only the fixture's caller `ci.yaml` does not replace those called workflows.
Historical reports must use the pinned called workflows too, or their work paths lose those jobs.

## Constructed statement and window controls

`database_cost.test.sh`'s embedded `tools.py` constructs current rows, ordered statement arrays and actual-shaped read windows through its existing `synth` helper.
These values are constructed control data, never additions to a retained capture.
The unfiltered harness includes the `retained-controls` command.
It can also be run without the native harness dependencies.
The producer base already contains `pod-b3/pg16.2-nonzero.json` and `pod-b3/pg17.5-nonzero.json`:

```sh
bash .github/scripts/database_cost.test.sh --retained-controls
```

The controls exercise helper failure after a successful CREATE, two refused DROPs followed by success, not-run and nonreturning statements, known and unknown strategies, renames and absent lifetimes.
Every one of the 44 source-bound sites is checked on both supported exact build strings, with an adjacent-line negative control.
Unknown builds, missing or mismatched file/routine/line, post-checkpoint locations and unverified package builds remain gaps.
Other controls cover finite request bounds, union de-duplication, two-server attribution, per-server overlaps, disjoint counter sums, resets, wrong instances, regressions, invalid/non-finite values, missing read windows and explicit empty server sets.
The own-server controls use the producer's `attrs.reading.read_start` and `read_end` fields, including attempted readings marked `unread`.
They refuse a copy that retains only the later span `start`, while preserving known attempted intervals in diagnostics.
The phase controls isolate API leg 3, seed unions and complete migration-test windows.
The WAL controls retain names missing from either side.
Historical B15 stays unchanged: its invocation rows neither overlap nor identify their servers.
The separate two-server overlap control is constructed and proves reader behavior only.

The same command also runs `diagnostic-cut-controls` through the existing reader's `report` and `check` commands.
Run that group alone with `bash .github/scripts/database_cost.test.sh --diagnostic-cut-controls`.
It accepts an ordinary cut recorded as unmeasured and a valid one-attempt comparison without inventing second-run times.
It still refuses fabricated figures, missing source metadata, failed measured jobs and lost tests.
Design trials keep their matched two-run requirement, and one-attempt diagnosis supplies no replacement for R2's paired work-selection evidence.

The retained command also includes `--phase-peer-controls` and `--reader-correction-controls`, each available on its own.
The phase group ingests no-test-files and cached siblings without inventing peer binaries, while actually-run siblings with missing rows, missing spans or unknown servers still refuse phase credit.
The correction group reads actual resolved service plans and rows with no invented image field, checks malformed physical outcomes, and exercises R2 work selection across 480 seconds using a complete paired measurement.
Wrong, ambiguous, remote or unpinned service sources remain gaps.
The unfiltered harness records a failed group through its normal summary and continues to the independent corpus group.

`--population-peer-controls` is also included in the retained command and is available alone.
It checks a non-database peer with real-shaped wrapper readings and no recorder/open file, while preserving its overlap count.
The full-population files in these controls are constructed inputs for synthetic heads, not generated R1 snapshots of this checkout.
Filtered cohorts, wrong source heads, lost user spans, missing rows and omitted `postgres` fields remain negative controls.
Real trial records require the operator's complete R1 population at each source pin.
The reader records that provenance without inventing or generating it.

`--enumeration-controls` is included in the retained command and is available alone.
It places a second service on each binary explicitly, reverses CPU-row creation order, and compares the reader's per-binary/per-server tables, physical overlaps and logical request bounds.
Unnamed work on two services still refuses attribution.
The shared retained fixture's row mutation selects the first row by filename, matching the reader's existing row order rather than depending on filesystem enumeration.

`database_cost_pg_sites.json`, beside the reader, is the small runtime projection of the source companion table.
Its source artifact digest and package-source bindings are retained separately from its three runtime observations.
The source-established build entries are admitted by exact build or pinned-image identity; excluded candidates are not promoted.
The inferred 18.6 spelling is labelled as inferred.
All 44 rows match the ereport start line, never `errcode_line` or `end_line`.


## run-47304795518

Merge-group run 47304795518 of the CI workflow, attempt 1, head f3f6e061f920ef824361ed5f8a89dcd0a8d0f435 (Appendix B items 1, 5 and 7).
Downloaded on 2026-12-05 (GitHub keeps the artifacts 90 days from 2026-12-04).

- run.json: the run itself, `gh api repos/cybermonklabs/legion/actions/runs/47304795518/attempts/1 --jq '{id, name, event, head_sha, head_branch, run_attempt, status, conclusion, created_at, run_started_at, updated_at}'`, read on 2026-12-05: the fields database_cost.py collect keeps of it, in the order it writes them.
- jobs-page-1.json to jobs-page-4.json, the 107 jobs of the run: each page as `gh api 'repos/cybermonklabs/legion/actions/runs/47304795518/attempts/1/jobs?per_page=30&page=<p>'` gives it, for each page 1 to 4. Each job is cut to `id`, `run_id`, `run_attempt`, `name`, `head_sha`, `status`, `conclusion`, `started_at`, `completed_at` and `steps`, and each step to `name`, `status`, `conclusion`, `number`, `started_at` and `completed_at`; the page keeps `total_count`. Each page is one line of JSON, as GitHub sends it.
- go-test-events-JOB: `gh run download 47304795518 -R cybermonklabs/legion -n go-test-events-JOB -D <dir>`, cut as this table says. `cpu/` holds the wrapper rows the job wrote, and `cpu/runner/` the runner's facts, kept whole but for sampler.pid, which the repository's .gitignore keeps out (`*.pid`) and nothing here reads.

| Job | Name | Kept |
| --- | --- | --- |
| 144949692132 | envoy-go-race-api (leg 3) | no file: its database-skips-8TFPs0.jsonl (internal/dispatch/api whole, 48663 events, 19570302 bytes) was dropped, since no row reads it: M5g reads the API's parallel phase from the pod's api-pause-cont pair (pod-b4). The job keeps its entry in the jobs page |
| 144949692270 | envoy-go (leg 5) | the internal/dispatch/legionfacts events of database-skips-bEb0FJ.jsonl (875 of 126 packages' events), its one wrapper row, and cpu/runner |
| 144949691807 | envoy-go-race (leg 5) | envoy-race.jsonl whole: its one package, internal/dispatch/store |
| 144949691689 | envoy-go-race (leg 6) | envoy-race.jsonl whole (internal/dispatch/store); the three forced-order files, of internal/testnats/hooktest and cmd/listener, dropped |
| 144949691160 | daemon-go (leg 2) | the internal/blockers and internal/store events of daemon-unit.jsonl (7513 of 91 packages' events); session-client-left-settings.jsonl, race-impossible-internal-launcher.jsonl and the two forced-order files dropped |
| 144949691690 | text-checks | the whole artifact: dispatch-api-source-guards.jsonl beside the job's other five files, so a row can take that one file away (M5z) |
| 144949692324 | dispatch-memory | the whole artifact |
| 144949692073 | envoy-go (race-impossible) | both runs of internal/dispatch/api (race-impossible-internal-dispatch-api.jsonl and race-impossible-internal-dispatch-api-pg-stat.jsonl), their two wrapper rows and cpu/runner; the files and rows of internal/bus, internal/dispatch/docs and the connections report dropped |
| 144949691747 | envoy-go (skip counter) | the whole artifact: its 30 wrapper rows, backend-count-mcoVVQ.jsonl, route-adopter.jsonl and cpu/runner |

- log-144949691747.txt: the log of the skip counter's job, downloaded on 2026-12-05 with its escape sequences (`gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/144949691747/logs`, the call Appendix B and S4.1 name), copied byte for byte, its leading byte order mark kept. It is named as `.github/scripts/testdata/go-cpu/` names its logs, since the repository's .gitignore keeps out `*.log`; database_cost.test.sh copies it into each run it puts together as job-144949691747.log, the name database_cost.py collect writes and its report reads.
- restore-JOB.txt, one for each of the 13 jobs 144949690855, 144949691160, 144949691239, 144949691689, 144949691807, 144949692005, 144949692014, 144949692043, 144949692073, 144949692132, 144949692203, 144949692270 and 144949692324: the group of that job's actions/cache/restore step, cut on 2026-12-08 from its log as `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/JOB/logs` served it, from its `##[group]Run actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9` line to its `Cache restored from key:` line, byte for byte, as lines 488 to 515 of log-144949691747.txt are the skip counter's: lines 732-760 of 144949690855's log, 505-539 of 144949691160's, 508-538 of 144949691239's, 482-505 of 144949691689's, 475-500 of 144949691807's, 446-475 of 144949692005's, 442-475 of 144949692014's, 443-467 of 144949692043's, 487-513 of 144949692073's, 446-470 of 144949692132's, 438-466 of 144949692203's, 448-478 of 144949692270's and 464-494 of 144949692324's. Each job's page shows that step ran, and each restored an entry of a restore key. database_cost.test.sh puts each into the coherent run, and historical_job into its run of the job, as job-JOB.log: a job the reader measures needs its cache restore read, and each log holds no checkout, so it names no main tip.
- bun-test-reports-144949690855/packages/pi-legion/test.xml: from `gh run download 47304795518 -R cybermonklabs/legion -n bun-test-reports-144949690855 -D <dir>` (job 144949690855, pi-legion), the report cut to the kept-notice testcase (its `line` attribute is 6448), the testsuite "a kept notice" around it, the testsuite of rig.test.ts around that with its properties, and the root. The attributes of the root and of the outer testsuite, such as `tests`, keep the whole report's figures. The report's other files (test.xml.exit, test.xml.run and the score report) are not kept.

## pr6868-skip-counter

The skip counter's fixture of #6868 (Appendix B item 5): go-test-events-143658482325/, captured from a real run of job 143658482325 by that pull request, with its wrapper rows, its `controls/database-skips.test.sh/` tree, backend-count-XYieQF.jsonl and route-adopter.jsonl. It is .github/scripts/testdata/go-cpu/go-test-events-143658482325 on that pull request's head branch until it merges (`gh api 'repos/cybermonklabs/legion/contents/<path>?ref=<branch>'`, `<branch>` the head branch of #6868); downloaded on 2026-12-05 and copied whole.

## pod-b3

The counters of three PostgreSQL releases (Appendix B items 3 and 11).

- pg18.7-pg-counters.jsonl: the line that `pg-counters LEGION_TEST_PG_DSN` printed on 2026-12-05 against the pod's own PostgreSQL 18.7 server, with pg-counters built by `cd packages/envoy && go build -o <path> ./testdbcost/pgcounters`.
- pg18.7-psql.tsv and pg18.7-version.tsv: the same server's answers, the same day, to `psql "$LEGION_TEST_PG_DSN" -AtX -F $'\t' -c "<query>"`, with S3's query (`select (select system_identifier from pg_control_system()), num_timed, num_requested, num_done, write_time, sync_time, buffers_written, stats_reset from pg_stat_checkpointer`) and `select current_setting('server_version_num'), to_regclass('pg_catalog.pg_stat_checkpointer') is not null`.
- pg16.2-pg-counters.jsonl, pg16.2-version.tsv, pg16.2-bgwriter.tsv, pg16.2-start.tsv and pg16.2-version-text.txt: a real PostgreSQL 16.2 server started on 2026-12-05 from the binaries of the PyPI package pgserver 0.1.4, which `uv run --no-project --python 3.12 --with 'pgserver==0.1.4'` fetched, with `initdb -D <dir>/data -U postgres --auth=trust --no-sync` and `pg_ctl -D <dir>/data -o "-p 15433 -k <dir> -c listen_addresses=''" -w start`, all under the pod's TMPDIR; then `LEGION_TEST_PG_DSN='postgres:///postgres?host=<dir>&port=15433&user=postgres&sslmode=disable' pg-counters LEGION_TEST_PG_DSN`, the psql queries of Appendix B item 3 (`select current_setting('server_version_num'), to_regclass('pg_catalog.pg_stat_checkpointer') is not null`, `select (select system_identifier from pg_control_system()), checkpoints_timed, checkpoints_req, checkpoint_write_time, checkpoint_sync_time, buffers_checkpoint, stats_reset from pg_stat_bgwriter`, `select pg_postmaster_start_time(), current_setting('data_directory')`) and `select version()`. The data directory in pg16.2-start.tsv is written `<dir>/data`. The server was stopped and its directory removed.
- plan-pg16.2-*.tsv, plan-pg17.5-*.json and plan-pg18.7-psql.tsv: the answers Appendix B item 3 writes out, from the planner's captures of 2026-12-04, as the plan gives them: PostgreSQL 16.2 through pgserver as above, PostgreSQL 17.5 as PGlite 0.3.14 runs it (`bun add @electric-sql/pglite@0.3.14`, then a Bun script that queries a new PGlite(): the version query above, `select exists (select 1 from pg_attribute where attrelid = 'pg_catalog.pg_stat_checkpointer'::regclass and attname = 'num_done')`, and `select num_timed, num_requested, write_time, sync_time, buffers_written, stats_reset from pg_stat_checkpointer`), and the psql answer of the pod's PostgreSQL 18.7 to S3's query that day.

The two non-zero captures below supply `TestOlderServersAreReadFromTheViewsTheyHave` in `packages/envoy/testdbcost/pgcounters/main_test.go`.
Each JSON string is one tab-separated row as `psql -AtX -F $'\t' -c "<query>"` printed it.
Their five counters are distinct and non-zero, so swapping any two counter scan destinations fails the test.

- pg16.2-nonzero.json (199 bytes): captured on 2026-12-08 from real PostgreSQL 16.2, using the binaries of PyPI `pgserver==0.1.4`, fetched with `uv run --no-project --python 3.12 --with 'pgserver==0.1.4'`.
  The server started under the pod's TMPDIR with `initdb -D <dir>/data -U postgres --auth=trust --no-sync` and `pg_ctl -D <dir>/data -l <dir>/pg.log -o "-p 15434 -k <dir>/sock -c listen_addresses='' -c checkpoint_timeout=30s -c fsync=on" -w start`.
  Its psql connection arguments were `-h <dir>/sock -p 15434 -U postgres -d postgres`.
  `bgwriter` holds the system identifier, then checkpoints_timed, checkpoints_req, checkpoint_write_time, checkpoint_sync_time and buffers_checkpoint: `1, 2, 26, 34, 502`, then stats_reset and the WAL insertion position.
  The capture is unchanged except that its temporary data directory, whose path included a private issue key, is written `<dir>/data`.
  After capture, `pg_ctl -D <dir>/data -m immediate stop` stopped the server and its directory was removed.

- pg17.5-nonzero.json (211 bytes): captured on 2026-12-08 from real PostgreSQL 17.5 in a Kubernetes Job, using `mirror.gcr.io/library/postgres@sha256:fbcea1bd13b6a882cd6caa6b58db3ae5c102efe50ec625b3e2a5cbc50db5bfe4`.
  The server answered `17.5 (Debian 17.5-1.pgdg120+1)` for server_version.
  The Job ran `initdb -D /scratch/data -U postgres --auth=trust --no-sync` and `pg_ctl -D /scratch/data -l /scratch/pg.log -o "-p 15435 -k /scratch/sock -c listen_addresses='' -c checkpoint_timeout=30s -c fsync=on" -w start` as postgres, on an empty scratch volume.
  Its psql connection arguments were `-h /scratch/sock -p 15435 -U postgres -d postgres`.
  `checkpointer` holds num_timed, num_requested, write_time, sync_time and buffers_written: `1, 2, 84, 37, 503`, then stats_reset and the WAL insertion position.
  Only the source JSON's image, job, pod and cluster metadata fields were cut; the three server answers are unchanged.
  The image digest is kept above; private deployment names are not kept.
  The Job registered `pg_ctl -D /scratch/data -m immediate stop` on exit.
  This is not the PGlite capture of item 3: that capture's checkpoint counters were all zero.

Both servers ran `create table c(i int); insert into c select generate_series(1,50000); checkpoint; insert into c select generate_series(1,50000); checkpoint; insert into c select generate_series(1,50000);`, then waited 33 seconds before the reads.
This differs from item 11's 10,000-row workload: 50,000 rows per insert, a third insert, fsync on and a 30-second checkpoint_timeout produced one timed checkpoint as well as two requested checkpoints.
The `probe` query was `testdbcost.ProbeQuery` from `packages/envoy/testdbcost/counters.go`; `ident` was `select (select system_identifier::text from pg_control_system()), extract(epoch from pg_postmaster_start_time())::text, current_setting('data_directory'), current_setting('server_version')`.
The PG 16 counter query was `select (select system_identifier::text from pg_control_system()), checkpoints_timed, checkpoints_req, checkpoint_write_time, checkpoint_sync_time, buffers_checkpoint, stats_reset::text, pg_current_wal_insert_lsn()::text from pg_stat_bgwriter`.
The PG 17 counter query was `select num_timed, num_requested, write_time, sync_time, buffers_written, stats_reset::text, pg_current_wal_insert_lsn()::text from pg_stat_checkpointer`.

## pod-b4

A coherent set of go test events, wrapper rows and span files, written in the pod by the real writers (Appendix B item 4), on the pod's PostgreSQL 18.7 server, each capture on a scratch database made for it with `createdb -h 127.0.0.1 -p 5433 -U legion_test <name>` and dropped after with `dropdb`.
Each capture's directory holds its go test events (`<name>.jsonl`), its wrapper rows (`cpu/`) and its span files (`database-cost/`).
pod-b4/commands.txt holds each command as it ran, the database URLs written `postgres://HOST:5433/<database>?sslmode=disable` (the pod's URLs name the login `legion_test` and no password).

Every capture ran from packages/envoy or packages/daemon, with `.github/scripts/go-cpu-exec.py` by its absolute path, as this command shows for the first:

```sh
env -u LEGION_TEST_PG_DSN -u DISPATCH_TEST_DATABASE_URL -u BROKER_TEST_DATABASE_URL -u DISPATCH_BENCH_DATABASE_URL \
  RUNNER_TEMP=<dir>/runner GO_CPU_DIR=<dir>/cpu DATABASE_COST_DIR=<dir>/database-cost \
  DISPATCH_TEST_DATABASE_URL='postgres://HOST:5433/<scratch database>?sslmode=disable' \
  go test -json -count=1 -exec <repo>/.github/scripts/go-cpu-exec.py \
  -run '^(TestMigrate0015BackfillsIssueRanksByProjectCreationOrder|TestTheRefsFormsSeedOwesTextStoredBeforeIt|TestTheAnyRoleMigrationKeepsTheStoredHoldersAndTakesTheRoleGrammar)$' \
  ./internal/dispatch/store/ > <dir>/store.jsonl
```

RUNNER_TEMP held the pg-counters built from this tree, which the wrapper ran before and after each test binary.
The other captures change only the variable that names the scratch database, the directory and the go test arguments:

| Capture | Row | Module | Variable | go test arguments |
| --- | --- | --- | --- | --- |
| store | M5g, M5m, M5q | envoy | DISPATCH_TEST_DATABASE_URL | as above |
| api-pause-cont | M5g | envoy | DISPATCH_TEST_DATABASE_URL | `-run '^(TestIssueDetailCarriesOpenAsks\|TestIssueDetailOpenAsksCarryLastReply)$' ./internal/dispatch/api/` |
| legionfacts | M5g | envoy | DISPATCH_TEST_DATABASE_URL | `-timeout 45m -run '^(TestReadClosedInReadsTheClosedFactsIndex\|TestEachDeletionOfStaleFactsReadsItsListOnce)$' ./internal/dispatch/legionfacts/` |
| storetest-past-end | M5v | envoy | DISPATCH_TEST_DATABASE_URL | `-run '^TestATestsAdminStatementPastTheConnectEndStillRuns$' ./internal/dispatch/store/storetest/` |
| store-census | M5r | envoy | DISPATCH_TEST_DATABASE_URL | `-run '^TestCensusAdmitsTheBackfillIndexes$' ./internal/dispatch/store/` |
| daemon-store | M5r | daemon | LEGION_TEST_PG_DSN | `-run '^TestMigrateAppliesALowerMigrationADatabaseAlreadyPastItLacks$' ./internal/store/` |
| cipher-store | M5s | envoy | BROKER_TEST_DATABASE_URL | `-run '^(TestExistingSignInsReadApproveFalseAfterTheMigration\|TestMigrationFiveHandlesPreexistingLauncherCredentialsRow)$' ./internal/cipher/store/` |
| delivery-history | M5aj | envoy | DISPATCH_TEST_DATABASE_URL | `-run '^TestTheDeliveryHistoryAnswersTheDeliveryRoutes$' ./internal/dispatch/api/` |
| launcher-testpg | M5x | daemon | LEGION_TEST_PG_DSN | `-run '^TestPGDiskUnderTheFloorResetsAServerThatAnswersAndNamesWhatItHeld$' ./internal/launcher/` |
| cipher-storetest-own-servers | M5x | envoy | BROKER_TEST_DATABASE_URL, and PATH starting with /usr/lib/postgresql/18/bin | `-run '^(TestABuilderBehindAHeldTemplateLockGivesUpNamingIt\|TestTheTemplateLockIsTheServersWhateverDatabaseTheURLNames)$' ./internal/cipher/store/storetest/` |

The legionfacts capture has `-timeout 45m`: its first run ended at go test's default timeout of 10 minutes inside the seed of TestEachDeletionOfStaleFactsReadsItsListOnce, which took 784 s in envoy-go (leg 5) of run 47304795518 (pod-b4/commands.txt keeps that run too). In the capture kept here that test took 1159.69 s, its seed span 1158.67 s. While it ran, the size of the largest database the run made was read every 3 s: it reached 173151935 bytes, far below the pod's 2 GiB (pod-b4/legionfacts/sizes.txt).
launcher-testpg starts the PostgreSQL 18 server of the rig itself, whose readings are in its span file beside the wrapper's readings of the pod's server.
cipher-storetest-own-servers starts the two parallel servers of the cipher storetest, each from a copy of one untouched data directory; its span files are the parent's and that of the copy of the test binary that TestABuilderBehindAHeldTemplateLockGivesUpNamingIt starts.

backend-count (M5ae) ran the backend-count step of ci-job-envoy-go.yaml, its packages and tests as that step names them, under the wrapper:

```sh
cd packages/envoy && env -u LEGION_TEST_PG_DSN -u DISPATCH_TEST_DATABASE_URL -u DISPATCH_BENCH_DATABASE_URL \
  RUNNER_TEMP=<dir>/runner GO_CPU_DIR=<dir>/cpu DATABASE_COST_DIR=<dir>/database-cost \
  BROKER_TEST_DATABASE_URL='postgres://HOST:5433/<scratch database>?sslmode=disable' \
  GOFLAGS=-exec=<repo>/.github/scripts/go-cpu-exec.py \
  ./scripts/backend-count.sh ./cmd/cipher/ ./internal/cipher/api/ -- TestEverySecretFormNamesTheSourceItUses TestNoSecretFormAsksTheBrokerForACredential TestUseCommandOutsideASessionReachesTheMachineSource TestTheChainSkipsAbsenceAndStopsOnABrokenSource TestSettingsNameTheGoogleExchangeAudienceOnEitherStore \
  > <dir>/backend-count.stdout.txt
```

It keeps backend-count-4v5wKK.jsonl, the copy of its events that the script tees into RUNNER_TEMP's go-test-events, its stdout, its two wrapper rows (cipher.test and api.test) and their span files.
Every capture passed.

## pod-b6

The runs of label-texts.sh for each of the two batches, positive and control (Appendix B item 6): build, which runs TestRigWorld, TestRigLaunch and TestRigPlanCheck, then world, launch and plan-check, which run one each, so six test binary runs a batch. They were made in the pod on 2026-12-05 by an earlier step of the plan's S3, with this script, run from the repository root as `run.sh <repository root>` with LEGION_TEST_PG_DSN naming the pod's own server:

```sh
set -uo pipefail
repo=$1
dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
entry=$repo/packages/pi-legion/scripts/skill-scenarios/label-texts.sh
export RUNNER_TEMP=$dir LABEL_TEXTS_EVENTS=$dir/go-test-events RIG_TEXTS_BIN=$dir/label-texts
export GO_CPU_PG_COUNTERS=$dir/pg-counters
mkdir -p "$dir/answers" "$dir/logs"
status=0
for batch in positive control; do
  export LABEL_TEXTS_BATCH=$batch
  for verb in build world launch plan-check; do
    case $verb in
      build) args=() ;;
      world) args=("$dir/requests/world-request.json" "$dir/answers/$batch-world-answer.json") ;;
      launch) args=("$dir/requests/launch-request.json" "$dir/answers/$batch-launch-answer.json") ;;
      plan-check) args=("$dir/requests/plan-request.json" "$dir/answers/$batch-plan-answer.json") ;;
    esac
    echo "== $batch $verb: label-texts.sh $verb ${args[*]}"
    bash "$entry" "$verb" "${args[@]}" >"$dir/logs/$batch-$verb.out" 2>"$dir/logs/$batch-$verb.err"
    code=$?
    echo "== $batch $verb: exit $code"
    cat "$dir/logs/$batch-$verb.out"
    [ "$code" -eq 0 ] || status=1
  done
done
exit "$status"
```

It keeps go-test-events/ (the twelve event files, named for their batch, package and test, the wrapper rows and the span files), requests/, answers/ and the script's stdout.txt. The compiled test binaries, the launch files and the logs are not kept.

## pod-b8

The skip counter run in the pod after S3 step 6 (Appendix B item 8), on 2026-12-05 by an earlier step, from the repository root, with BROKER_TEST_DATABASE_URL and DISPATCH_TEST_DATABASE_URL naming two scratch databases of the pod's server, made with `createdb` and dropped after:

```sh
RUNNER_TEMP=<dir> GOFLAGS=-exec=<repo>/.github/scripts/go-cpu-exec.py \
  BROKER_TEST_DATABASE_URL='postgres://HOST:5433/<scratch database>?sslmode=disable' \
  DISPATCH_TEST_DATABASE_URL='postgres://HOST:5433/<scratch database>?sslmode=disable' \
  DATABASE_COST_DIR=<dir>/go-test-events/database-cost GO_CPU_DIR=<dir>/go-test-events/cpu GO_CPU_PG_COUNTERS=<dir>/pg-counters \
  bash packages/envoy/scripts/database-skips.test.sh > <dir>/stdout.txt 2> <dir>/stderr.txt
```

It exited 0, printing that the harness passed, after 530 s.

- job-log.txt: its stdout, each line prefixed by a time in the form of a GitHub job log (`2026-12-05T01:38:06.3347912Z `, then the line), after the byte order mark such a log starts with. The run printed no times, so each is derived from the control events: a line that names a case with events is 0.05 s before that case's first event, any other line 0.05 s after the last event of the latest case with events, and each line at least 0.1 ms after the one before it. database_cost.test.sh puts it into its coherent run as the skip counter job's job-144949691747.log (the .gitignore keeps out `*.log`), after lines 488 to 515 of run-47304795518/log-144949691747.txt, that job's own cache restore step's group, byte for byte, so the job's log shows its restore as the run did.
- go-test-events/controls/database-skips.test.sh/: each control case's go test events and span files, as the run wrote them.
- go-test-events/cpu/: the run's 26 wrapper rows.

## b14-exact

The exact cache hit of fixture B14: job 147136319002, `docs / build`, of pull-request run 47964434462, attempt 1, head 1f286a743b18257bc0c3dd0a20a271f80b9170ac, read on 2026-12-08.

- log-147136319002.txt: lines 1 and 683 to 708 of `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/147136319002/logs`, byte for byte: the log's first line, with its byte order mark, and the group of its `actions/cache/restore@55cc8345863c7cc4c66a329aec7e433d2d1c52a9` step to its `Cache restored from key:` line, whose key is the step's `key:`.
- jobs-page-1.json: that job alone, as `gh api repos/cybermonklabs/legion/actions/jobs/147136319002` gave it, cut to the fields under run-47304795518 above, with `total_count` 1. Its own `started_at` is 1 s before its first step and its `completed_at` 4 s after its last.
- run.json: `gh api repos/cybermonklabs/legion/actions/runs/47964434462/attempts/1`, cut to the fields collect keeps, with `head_branch` written `legion/ACME-7830`: the branch is named for a private issue key.
- tree.tar.gz: `.github/workflows/ci.yaml` and `.github/workflows/docs-site.yaml`, and the two local actions they reach, `.github/actions/ci-ok-report/action.yml` and `.github/actions/setup-bun/action.yml`, each `git show 1f286a743b18257bc0c3dd0a20a271f80b9170ac:<path>`, the run's head (its merge commit is not reproduced), packed as the trees above are, with files alone and no directory members.

B14's hit on a fallback key is run-47304795518/log-144949691747.txt, and its job with no restore step is text-checks (144949691690) in the coherent run. database_cost.test.sh makes its other restore logs (a miss, a miss under fail-on-cache-miss, no restore line, no restore group) from that log with tools.py restore-variant, from the text of src/restoreImpl.ts of actions/cache at 55cc8345: no CI run printed them, and no captured log shows a miss. It makes too, from the same job's page and log, the cases no CI run gave it: the job cancelled in its restore step (the job and that step cancelled, each later step but its post steps and `Complete job` skipped, as a jobs page shows a cancelled job), with that step's lines whole or with no restore line; the log gone, with no collected.json; and the restore step taken off the page.

## run-47502597145

The two runs of the measured head H0″ (762c16fec856a42d052e5bb61207ac46e4c3af20): attempts 1 and 2 of pull-request run 47502597145 (Appendix B item 9), which row M5ak reads with attempt 2 as the document's run (`--into`) and attempt 1 as its second attempt (`--second`).

- attempts.tar.gz: the two directories `attempt-1/` and `attempt-2/` packed in one file (453 files, 52 MB unpacked), which database_cost.test.sh unpacks into its own directory. They are packed because unpacked they pass 6 MB. The sources, both read on 2026-12-05:
  - attempt 2: `.github/scripts/database_cost.py collect --run 47502597145 --attempt 2 --into <dir>`, which printed `collect: run 47502597145 attempt 2: 105 jobs, 40 go test events artifacts`; the same directory is packed as h0pp-run-47502597145-attempt-2.tar.gz on the measurement's Dispatch issue.
  - attempt 1: its jobs pages alone, `gh api 'repos/cybermonklabs/legion/actions/runs/47502597145/attempts/1/jobs?per_page=30&page=<p>'` for each page 1 to 4, kept as jobs-a1-page-<p>.json. The reader takes only each job's work time from a second attempt, from its first step's start to its last step's end.
- What was cut: each jobs page keeps `total_count`, each job `id`, `run_id`, `run_attempt`, `name`, `head_sha`, `status`, `conclusion`, `started_at`, `completed_at` and `steps`, and each step `name`, `status`, `conclusion`, `number`, `started_at` and `completed_at`, as under run-47304795518. Attempt 2 keeps run.json, drops collected.json (so a job whose artifact is not kept is read as not collected), and keeps the artifacts of the jobs of S6's table in the plan, and of `envoy-go-race-docs (leg 3)`, which passes 480 s in attempt 2 alone, but for `daemon-go (leg 2)`, `envoy-go-race (leg 5)` and `envoy-go-race (leg 6)`: their span files (20.3, 11.5 and 14.5 MB, the stores' migrations) would take the packed file past 6 MB, and the document lists those jobs as not read. Each kept job keeps, of each of its event files, the events of the packages of users.txt below, or of every package where the file holds none of them (so each file and package its steps name is there), with no output event; the wrapper rows and span files of the packages it keeps; and, for pi-legion, its bun report's test.xml with the testcase of the reader's RIG_BATCHES alone. The skip counter's job (`envoy-go (skip counter)`) is kept whole with its log, since its steps name its control cases. Every kept event, row and span is as collected.
- Attempt 2 is a diagnostic fixture, incomplete on purpose: of the job logs it keeps the skip counter's alone (job-145628982745.log), so the cache restore of each other kept job, which its page shows ran, is required evidence it lacks, and `database_cost.py check` names each such restore as not read, beside the missing readings of the jobs whose artifacts it does not keep (row M5ak).
- users.txt: the lines of the users.txt that the run's document was written with (102 packages, from `.github/scripts/database-users.sh --rule`) whose package a kept job ran: 43, in its order.
- dispositions.tsv: the dispositions row M5ak gives, from the proposed dispositions of the cost candidates of database-cost.md version 1 (the artifact cut-candidates-tsv of the measurement's Dispatch issue): #7111 carries each cost of packages/daemon/internal/admit on `daemon-go (leg 3)`, in lines of four fields, which hold for every part; #6073 carries the `template` part of each cost of a packages/envoy package on `envoy-go (race-impossible)` and `envoy-go (alone)` (Open's template and the filled templates cloned from it, and not a corpus template that a storetest.OpenFrom callback builds), in lines of five fields.

The cut ran from the repository root as `python3 cut.py <attempt 2> <attempt 1's pages> <the run's users.txt> . <out>` followed by these job names: `daemon-go / daemon-go (leg 3)`, `daemon-go / daemon-go-race (leg 1)`, `daemon-go / daemon-go-race (leg 2)`, `daemon-go / daemon-go-race (leg 3)`, `envoy-go / envoy-go (alone)`, `envoy-go / envoy-go (leg 3)`, `envoy-go / envoy-go (race-impossible)`, `whole:envoy-go / envoy-go (skip counter)`, `envoy-go-race / envoy-go-race (leg 4)`, `envoy-go-race-api / envoy-go-race-api (leg 1)`, `envoy-go-race-api / envoy-go-race-api (leg 2)`, `envoy-go-race-api / envoy-go-race-api (leg 3)`, `envoy-go-race-docs / envoy-go-race-docs (leg 1)`, `envoy-go-race-docs / envoy-go-race-docs (leg 2)`, `envoy-go-race-docs / envoy-go-race-docs (leg 3)`, `dispatch-memory / dispatch-memory`, `pi-legion / pi-legion` and `dispatch-two-builds / dispatch-two-builds`. It printed `escapes: 0`. Then users.txt was taken as above, and the two directories packed with `tar -C <out> --sort=name --owner=0 --group=0 --numeric-owner --mtime='2026-12-05 00:00:00Z' -cf - attempt-1 attempt-2 | gzip -9n > attempts.tar.gz`. cut.py:

```python
"""cut.py <collected attempt 2> <attempt 1 jobs pages> <users.txt> <repository> <out> [whole:]<job name>...

The fixture of M5ak: both attempts' jobs pages, each job cut to the fields the reader reads, and
attempt 2's artifacts of the named jobs. A job named whole: keeps its artifact and its log as
collect wrote them. Any other keeps, of each of its event files, the events of the packages of
users.txt, or every package's where the file holds none, with no output event; the wrapper rows
and span files of the packages it keeps; and, for pi-legion, its bun report's test.xml with the
testcases of the reader's RIG_BATCHES alone."""
import json
import re
import shutil
import sys
import xml.etree.ElementTree as ElementTree
from pathlib import Path

source, pages_1, users_file, repo, out = (Path(arg) for arg in sys.argv[1:6])
sys.path.insert(0, str(repo / ".github/scripts"))
import database_cost  # noqa: E402

repo_ = database_cost.Repo(str(repo))
paths = set(database_cost.Users(str(users_file), repo_).dir_of)
JOB = ("id", "run_id", "run_attempt", "name", "head_sha", "status", "conclusion", "started_at", "completed_at")
STEP = ("name", "status", "conclusion", "number", "started_at", "completed_at")
ESCAPE = re.compile(rb"(\.[A-Za-z][A-Za-z0-9]*)(:)(\d)|(\.[A-Za-z][A-Za-z0-9]*)(#)([A-Za-z_])")
escapes = 0


def escaped(line: bytes) -> bytes:
    def one(found):
        global escapes
        escapes += 1
        if found.group(2):
            return found.group(1) + rb"\u003a" + found.group(3)
        return found.group(4) + rb"\u0023" + found.group(6)
    return ESCAPE.sub(one, line)


def cut_pages(pages: list[Path], into: Path) -> dict:
    into.mkdir(parents=True, exist_ok=True)
    jobs = {}
    pages = sorted(pages, key=lambda p: int(p.stem.rsplit("-", 1)[1]))
    for number, path in enumerate(pages, 1):
        page = json.loads(path.read_text())
        kept = []
        for job in page["jobs"]:
            cut = {field: job.get(field) for field in JOB}
            cut["steps"] = [{field: step.get(field) for field in STEP} for step in job.get("steps") or []]
            kept.append(cut)
            jobs[job["name"]] = job["id"]
        (into / f"jobs-page-{number}.json").write_text(
            json.dumps({"total_count": page["total_count"], "jobs": kept}, separators=(",", ":")) + "\n")
    return jobs


cut_pages(list(pages_1.glob("jobs-a1-page-*.json")), out / "attempt-1")
two = out / "attempt-2"
jobs = cut_pages(list(source.glob("jobs-page-*.json")), two)
shutil.copy(source / "run.json", two / "run.json")
run = database_cost.Run.__new__(database_cost.Run)
run.repo = repo_
for spec in sys.argv[6:]:
    whole = spec.startswith("whole:")
    name = spec[len("whole:"):] if whole else spec
    job_id = jobs[name]
    src = source / f"go-test-events-{job_id}"
    dest = two / f"go-test-events-{job_id}"
    if whole:
        shutil.copytree(src, dest)
        if (source / f"job-{job_id}.log").is_file():
            shutil.copy(source / f"job-{job_id}.log", two / f"job-{job_id}.log")
        continue
    (dest / "cpu").mkdir(parents=True)
    kept_packages = set()
    for path in sorted(src.glob("*.jsonl")):
        events = [(line, json.loads(line)) for line in path.read_bytes().split(b"\n") if line.strip()]
        held = {event.get("Package") for _, event in events} - {None}
        wanted = held & paths or held
        kept_packages |= wanted
        kept = [escaped(line) for line, event in events
                if event.get("Package") in wanted and event.get("Action") != "output"]
        if kept:
            (dest / path.name).write_bytes(b"\n".join(kept) + b"\n")
    for path in sorted(src.glob("cpu/*.json")):
        row = json.loads(path.read_text())
        if run.package_of_cwd(str(row.get("cwd") or "")) in kept_packages:
            (dest / "cpu" / path.name).write_bytes(escaped(path.read_bytes()))
    for path in sorted(src.glob("database-cost/*.jsonl")):
        lines = [line for line in path.read_bytes().split(b"\n") if line.strip()]
        if lines and all(json.loads(line).get("package") in kept_packages for line in lines):
            (dest / "database-cost").mkdir(exist_ok=True)
            (dest / "database-cost" / path.name).write_bytes(b"\n".join(escaped(line) for line in lines) + b"\n")
    bun = source / f"bun-test-reports-{job_id}"
    if bun.is_dir():
        tree = ElementTree.parse(bun / "packages/pi-legion/test.xml")
        tests = {row["test"] for row in database_cost.RIG_BATCHES}
        for parent in list(tree.getroot().iter()):
            for case in [child for child in parent if child.tag == "testcase" and child.get("name") not in tests]:
                parent.remove(case)
        target = two / f"bun-test-reports-{job_id}/packages/pi-legion"
        target.mkdir(parents=True)
        tree.write(target / "test.xml", encoding="utf-8", xml_declaration=True)
print(f"escapes: {escapes}")
```

## main-tip

The main tip each run of a cut merged its head into, which the reader holds equal across the cut's four runs (option B of the decision for db-cost, a comment on the measurement's Dispatch issue): two job logs in the form GitHub serves them, each line after a time, the first after the byte order mark such a log starts with.
Each holds the line `HEAD is now at <sha> Merge <head> into <base>` that actions/checkout prints when it checks out a pull request's merge commit, and the commit that `git log -1 --format=%H` prints after it.
database_cost.test.sh puts each into its runs as the log of a `changes` job (tools.py changes): on a pull request ci.yaml's changes job checks out the same merge commit with actions/checkout and no ref, and prints the same lines.
M5t serves the first to collect as the changes job's log.

- checkout-600918f7.txt: cut on 2026-12-05 from the skip counter's log in run-47502597145/attempts.tar.gz (attempt-2/job-145628982745.log, as collect wrote it), with `sed -n '1p;294,295p;337,357p' attempt-2/job-145628982745.log`: the log's first line; the checkout step's group line and its `git checkout --progress --force refs/remotes/pull/7215/merge`; and git's lines from `Note: switching to 'refs/remotes/pull/7215/merge'.` to the commit git log printed. The 41 `Updating files` lines between the command and the note are dropped. It merges head 762c16fec856a42d052e5bb61207ac46e4c3af20 (H0″) into main tip 600918f74c58ded2a1a087812bc1ab1ac8c289af.
- checkout-other-tip.txt: made from the first, the same head merged into another tip, with `sed -e 's/2f3b72bf/4c5d6e7f/g' -e 's/600918f74c58ded2a1a087812bc1ab1ac8c289af/d1ffe7e4b0a9c8f7e6d5c4b3a2918070f6e5d4c3/' checkout-600918f7.txt`. Another base makes another merge commit, so both change; the tip d1ffe7e4b0a9c8f7e6d5c4b3a2918070f6e5d4c3 and the merge commit 4c5d6e7fa5c4d0862276c08243c583112e9479f5 are made up and name no commit of the repository.

## c3a

The span file of a template's stock (Appendix B item 10), which row M5al reads: database-cost/none-12954.jsonl, as `DATABASE_COST_DIR=<an empty directory> go test -count=1 -run '^TestATemplateHandsItsSecondCloneMadeBeforeItWasAskedFor$' ./internal/testpg/testdb/`, run in packages/daemon on 2026-12-05 on the pod's PostgreSQL server, with RUNNER_TEMP and GO_CPU_PARENT unset, wrote it, copied whole. It holds the test process's open line; the template's create, with its migrate span; for each of the test's two prefixes, the inline create of its first clone, the producer's create of a clone before a test asked for it (`background=true`, no test), the take of that clone by the subtest that asked second, and the producer's create of a spare no test took; and the drop of each clone, the spares' at the template's Main, and of the template. The producer made the first prefix's spare while the background drop of the clone taken before it ran, inside that create's span. The run kept no go test events, so database_cost.test.sh writes them around the file's lines, as it does for c6a.

## c6a

The span file of a scratch Dispatch's first start (Appendix B item 11), which row M5am reads: database-cost/none-44491.jsonl, as `go test -count=1 -run '^TestAScratchDispatchsFirstStartIsOneSpanAndARestartIsNone$' ./internal/daemon/`, run in packages/daemon on 2026-12-05 on the pod's PostgreSQL server with DATABASE_COST_DIR set, wrote it, copied whole. It holds the test process's open line, and for each of the test's two subtests the create of the scratch Dispatch's database, the `migrate` span of key `daemon scratch dispatch` (process=child) around the child's first start, and the drop; the span of the first start that fails holds its error. Between the first subtest's create and its child's launch lie 9 s in which the test builds the Dispatch binary. The run kept no go test events, so database_cost.test.sh writes them around the file's lines, each test and subtest from just before its first span to just after its last.

## plans_test.seed-spans.go.txt

The coherent reader tree's instrumented `packages/envoy/internal/dispatch/legionfacts/plans_test.go`, read by M5g, from commit `1bc551a4be300810e9be52a76733701d20704421` of #7215, which only adds the seed spans.
Its source is `git show 1bc551a4be300810e9be52a76733701d20704421:packages/envoy/internal/dispatch/legionfacts/plans_test.go`, kept byte-for-byte as Git blob `c5eae32198ac91a048d7eaa3fbe3052e73d5ca6b`.

## golden

- database-cost.md: immutable historical output of row M5a over the coherent run assembled from the files above.
  It is retained evidence of that reader version, not a regenerated expectation for the current reader.
  Current controls read its inputs and check their retained facts.
- database-cost-m5ak.md: the golden file of row M5ak, the section "Suites over 8 minutes and each cost on them" of the document `database_cost.py report --into <attempt 2> --users run-47502597145/users.txt --run 47502597145 --second <attempt 1> --dispositions run-47502597145/dispositions.tsv --detail <dir>/m5ak-detail.txt` writes over run-47502597145, cut from the document as database_cost.test.sh cuts it.

## Every file

The size of each file in bytes.

- b14-exact/jobs-page-1.json (5356)
- b14-exact/log-147136319002.txt (1789)
- b14-exact/run.json (313)
- b14-exact/tree.tar.gz (21494)
- c3a/database-cost/none-12954.jsonl (6030)
- c6a/database-cost/none-44491.jsonl (2574)
- golden/database-cost-m5ak.md (53242)
- golden/database-cost.md (73797)
- main-tip/checkout-600918f7.txt (1622)
- main-tip/checkout-other-tip.txt (1622)
- plans_test.seed-spans.go.txt (39448)
- pod-b3/pg16.2-bgwriter.tsv (60)
- pod-b3/pg16.2-nonzero.json (199)
- pod-b3/pg16.2-pg-counters.jsonl (378)
- pod-b3/pg16.2-start.tsv (41)
- pod-b3/pg16.2-version-text.txt (106)
- pod-b3/pg16.2-version.tsv (9)
- pod-b3/pg17.5-nonzero.json (211)
- pod-b3/pg18.7-pg-counters.jsonl (393)
- pod-b3/pg18.7-psql.tsv (78)
- pod-b3/pg18.7-version.tsv (9)
- pod-b3/plan-pg16.2-bgwriter.tsv (60)
- pod-b3/plan-pg16.2-start.tsv (41)
- pod-b3/plan-pg16.2-version.tsv (9)
- pod-b3/plan-pg17.5-checkpointer.json (41)
- pod-b3/plan-pg17.5-num-done.json (10)
- pod-b3/plan-pg17.5-version.json (18)
- pod-b3/plan-pg18.7-psql.tsv (71)
- pod-b4/api-pause-cont/api-pause-cont.jsonl (11255)
- pod-b4/api-pause-cont/cpu/1796436102785627927-33169.json (1464)
- pod-b4/api-pause-cont/database-cost/1796436102785627927-33169-33174.jsonl (165007)
- pod-b4/backend-count/backend-count-4v5wKK.jsonl (97650)
- pod-b4/backend-count/backend-count.stdout.txt (360)
- pod-b4/backend-count/cpu/1796436200981248474-33749.json (1627)
- pod-b4/backend-count/cpu/1796436200983162124-33748.json (1624)
- pod-b4/backend-count/database-cost/1796436200981248474-33749-33759.jsonl (218)
- pod-b4/backend-count/database-cost/1796436200983162124-33748-33760.jsonl (208)
- pod-b4/cipher-store/cipher-store.jsonl (2499)
- pod-b4/cipher-store/cpu/1796436167242085256-33476.json (1502)
- pod-b4/cipher-store/database-cost/1796436167242085256-33476-33482.jsonl (25317)
- pod-b4/cipher-storetest-own-servers/cipher-storetest-own-servers.jsonl (7493)
- pod-b4/cipher-storetest-own-servers/cpu/1796436220199430205-34410.json (1518)
- pod-b4/cipher-storetest-own-servers/database-cost/1796436220199430205-34410-34416.jsonl (53806)
- pod-b4/cipher-storetest-own-servers/database-cost/1796436220199430205-34410-34475.jsonl (230)
- pod-b4/commands.txt (9914)
- pod-b4/daemon-store/cpu/1796436162916900621-33414.json (1433)
- pod-b4/daemon-store/daemon-store.jsonl (2562)
- pod-b4/daemon-store/database-cost/1796436162916900621-33414-33419.jsonl (87063)
- pod-b4/delivery-history/cpu/1796436174607971812-33543.json (1441)
- pod-b4/delivery-history/database-cost/1796436174607971812-33543-33550.jsonl (164636)
- pod-b4/delivery-history/delivery-history.jsonl (6245)
- pod-b4/launcher-testpg/cpu/1796436211357244583-34127.json (1447)
- pod-b4/launcher-testpg/database-cost/1796436211357244583-34127-34133.jsonl (4406)
- pod-b4/launcher-testpg/launcher-testpg.jsonl (2233)
- pod-b4/legionfacts/cpu/1796436870636299498-36956.json (1499)
- pod-b4/legionfacts/database-cost/1796436870636299498-36956-36962.jsonl (169251)
- pod-b4/legionfacts/legionfacts.jsonl (55283)
- pod-b4/legionfacts/sizes.txt (18656)
- pod-b4/store-census/cpu/1796436147956513842-33330.json (1431)
- pod-b4/store-census/database-cost/1796436147956513842-33330-33336.jsonl (163200)
- pod-b4/store-census/store-census.jsonl (1448)
- pod-b4/store/cpu/1796436069630312614-33066.json (1565)
- pod-b4/store/database-cost/1796436069630312614-33066-33072.jsonl (462401)
- pod-b4/store/store.jsonl (4438)
- pod-b4/storetest-past-end/cpu/1796436113121065964-33253.json (1464)
- pod-b4/storetest-past-end/database-cost/1796436113121065964-33253-33260.jsonl (494)
- pod-b4/storetest-past-end/database-cost/1796436113121065964-33253-33266.jsonl (3542)
- pod-b4/storetest-past-end/storetest-past-end.jsonl (2580)
- pod-b6/answers/control-launch-answer.json (2257)
- pod-b6/answers/control-plan-answer.json (134)
- pod-b6/answers/control-world-answer.json (878)
- pod-b6/answers/positive-launch-answer.json (2257)
- pod-b6/answers/positive-plan-answer.json (134)
- pod-b6/answers/positive-world-answer.json (878)
- pod-b6/go-test-events/cpu/1796435328833109652-29681.json (1330)
- pod-b6/go-test-events/cpu/1796435331849591228-29732.json (1331)
- pod-b6/go-test-events/cpu/1796435332719805079-29794.json (1327)
- pod-b6/go-test-events/cpu/1796435338093290011-29916.json (1331)
- pod-b6/go-test-events/cpu/1796435342922180798-30031.json (1331)
- pod-b6/go-test-events/cpu/1796435346338244057-30153.json (1327)
- pod-b6/go-test-events/cpu/1796435351640624820-30277.json (1332)
- pod-b6/go-test-events/cpu/1796435354521524429-30330.json (1332)
- pod-b6/go-test-events/cpu/1796435355459238047-30391.json (1328)
- pod-b6/go-test-events/cpu/1796435360698225741-30516.json (1331)
- pod-b6/go-test-events/cpu/1796435365589377089-30631.json (1331)
- pod-b6/go-test-events/cpu/1796435369082261755-30755.json (1328)
- pod-b6/go-test-events/database-cost/1796435328833109652-29681-29687.jsonl (93666)
- pod-b6/go-test-events/database-cost/1796435331849591228-29732-29738.jsonl (222)
- pod-b6/go-test-events/database-cost/1796435332719805079-29794-29799.jsonl (89945)
- pod-b6/go-test-events/database-cost/1796435338093290011-29916-29922.jsonl (91521)
- pod-b6/go-test-events/database-cost/1796435342922180798-30031-30037.jsonl (222)
- pod-b6/go-test-events/database-cost/1796435346338244057-30153-30159.jsonl (89185)
- pod-b6/go-test-events/database-cost/1796435351640624820-30277-30283.jsonl (93669)
- pod-b6/go-test-events/database-cost/1796435354521524429-30330-30336.jsonl (222)
- pod-b6/go-test-events/database-cost/1796435355459238047-30391-30397.jsonl (89948)
- pod-b6/go-test-events/database-cost/1796435360698225741-30516-30521.jsonl (91512)
- pod-b6/go-test-events/database-cost/1796435365589377089-30631-30638.jsonl (222)
- pod-b6/go-test-events/database-cost/1796435369082261755-30755-30761.jsonl (89182)
- pod-b6/go-test-events/pi-legion-control-api-TestRigPlanCheck-1796435354669461161-30184.jsonl (3300)
- pod-b6/go-test-events/pi-legion-control-api-TestRigPlanCheck-1796435368309630486-30661.jsonl (1331)
- pod-b6/go-test-events/pi-legion-control-daemon-TestRigLaunch-1796435353769944767-30184.jsonl (5545)
- pod-b6/go-test-events/pi-legion-control-daemon-TestRigLaunch-1796435364854389352-30538.jsonl (1813)
- pod-b6/go-test-events/pi-legion-control-workflow-TestRigWorld-1796435350861717569-30184.jsonl (9142)
- pod-b6/go-test-events/pi-legion-control-workflow-TestRigWorld-1796435359921983554-30421.jsonl (2968)
- pod-b6/go-test-events/pi-legion-positive-api-TestRigPlanCheck-1796435332008587454-27126.jsonl (3300)
- pod-b6/go-test-events/pi-legion-positive-api-TestRigPlanCheck-1796435345587778311-30060.jsonl (1331)
- pod-b6/go-test-events/pi-legion-positive-daemon-TestRigLaunch-1796435331116343071-27126.jsonl (5554)
- pod-b6/go-test-events/pi-legion-positive-daemon-TestRigLaunch-1796435342189011480-29939.jsonl (1814)
- pod-b6/go-test-events/pi-legion-positive-workflow-TestRigWorld-1796435327552706594-27126.jsonl (9142)
- pod-b6/go-test-events/pi-legion-positive-workflow-TestRigWorld-1796435337333077090-29822.jsonl (2967)
- pod-b6/requests/launch-request.json (832)
- pod-b6/requests/plan-request.json (223)
- pod-b6/requests/world-request.json (701)
- pod-b6/stdout.txt (1709)
- pod-b8/go-test-events/controls/database-skips.test.sh/deleted/database-cost/1796435092942520141-25020-25026.jsonl (220)
- pod-b8/go-test-events/controls/database-skips.test.sh/deleted/database-skips-QEQ1Jb.jsonl (30468)
- pod-b8/go-test-events/controls/database-skips.test.sh/events-ci/database-skips-kPI697.jsonl (282)
- pod-b8/go-test-events/controls/database-skips.test.sh/events-tee-fail/database-skips-VEZ6vH.jsonl (0)
- pod-b8/go-test-events/controls/database-skips.test.sh/kept/database-cost/1796435104253721072-25135-25141.jsonl (220)
- pod-b8/go-test-events/controls/database-skips.test.sh/kept/database-skips-TsUhuf.jsonl (30479)
- pod-b8/go-test-events/controls/database-skips.test.sh/leg-stale/database-cost/1796435174651199564-26432-26437.jsonl (219)
- pod-b8/go-test-events/controls/database-skips.test.sh/leg-stale/database-cost/1796435181891104082-26497-26498.jsonl (220)
- pod-b8/go-test-events/controls/database-skips.test.sh/leg-stale/database-skips-f2g1pq.jsonl (2532)
- pod-b8/go-test-events/controls/database-skips.test.sh/leg-unicode/database-cost/1796435191480599755-26671-26677.jsonl (218)
- pod-b8/go-test-events/controls/database-skips.test.sh/leg-unicode/database-cost/1796435198841862731-26736-26737.jsonl (220)
- pod-b8/go-test-events/controls/database-skips.test.sh/leg-unicode/database-skips-mUkNUX.jsonl (2537)
- pod-b8/go-test-events/controls/database-skips.test.sh/leg/database-cost/1796435157484998891-26262-26268.jsonl (220)
- pod-b8/go-test-events/controls/database-skips.test.sh/leg/database-cost/1796435164439259028-26331-26332.jsonl (220)
- pod-b8/go-test-events/controls/database-skips.test.sh/leg/database-skips-tMnkUa.jsonl (4308)
- pod-b8/go-test-events/controls/database-skips.test.sh/no-timeout/database-cost/1796434973894551038-22926-22931.jsonl (218)
- pod-b8/go-test-events/controls/database-skips.test.sh/no-timeout/database-skips-vjPtNO.jsonl (3379)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-cmd-cipherd-none/database-cost/1796434807438119577-20699-20705.jsonl (210)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-cmd-cipherd-none/database-skips-FTaQY9.jsonl (2073)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-cmd-cipherd/database-cost/1796434794024728272-20541-20547.jsonl (210)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-cmd-cipherd/database-skips-2sR5fn.jsonl (2943)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-cipher-api-none/database-cost/1796434697169440000-19436-19442.jsonl (1235)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-cipher-api-none/database-skips-2nVb6q.jsonl (2627)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-cipher-api/database-cost/1796434686484091766-19262-19268.jsonl (22451)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-cipher-api/database-skips-XvoLt7.jsonl (3528)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-dispatch-api-none/database-cost/1796434904188989004-21328-21334.jsonl (220)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-dispatch-api-none/database-skips-DAFF9U.jsonl (30400)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-dispatch-api/database-cost/1796434894098855445-21215-21221.jsonl (220)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-dispatch-api/database-skips-NeTLl1.jsonl (31338)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-holdrecord-none/database-cost/1796434824083489869-21053-21059.jsonl (217)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-holdrecord-none/database-skips-CT8g38.jsonl (1439)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-holdrecord/database-cost/1796434816336822326-20883-20889.jsonl (218)
- pod-b8/go-test-events/controls/database-skips.test.sh/planted-internal-holdrecord/database-skips-qprmBf.jsonl (2342)
- pod-b8/go-test-events/controls/database-skips.test.sh/table-counted/database-cost/1796435128040693518-25650-25656.jsonl (1236)
- pod-b8/go-test-events/controls/database-skips.test.sh/table-counted/database-skips-4AqXrR.jsonl (4268)
- pod-b8/go-test-events/controls/database-skips.test.sh/table-fail/database-cost/1796435138253433438-25850-25856.jsonl (1236)
- pod-b8/go-test-events/controls/database-skips.test.sh/table-fail/database-skips-sl14p2.jsonl (4109)
- pod-b8/go-test-events/controls/database-skips.test.sh/table-none-fail/database-skips-bVuenu.jsonl (1485)
- pod-b8/go-test-events/controls/database-skips.test.sh/table-none/database-skips-G6vwmd.jsonl (1435)
- pod-b8/go-test-events/controls/database-skips.test.sh/table-skip/database-cost/1796435116139147860-25451-25457.jsonl (1236)
- pod-b8/go-test-events/controls/database-skips.test.sh/table-skip/database-skips-m8o5jJ.jsonl (4052)
- pod-b8/go-test-events/controls/database-skips.test.sh/timeout/database-cost/1796434967828544889-22815-22820.jsonl (218)
- pod-b8/go-test-events/controls/database-skips.test.sh/timeout/database-skips-yk6Vgn.jsonl (9443)
- pod-b8/go-test-events/cpu/1796434686484091766-19262.json (1478)
- pod-b8/go-test-events/cpu/1796434697169440000-19436.json (1477)
- pod-b8/go-test-events/cpu/1796434794024728272-20541.json (1486)
- pod-b8/go-test-events/cpu/1796434807438119577-20699.json (1487)
- pod-b8/go-test-events/cpu/1796434816336822326-20883.json (1505)
- pod-b8/go-test-events/cpu/1796434824083489869-21053.json (1504)
- pod-b8/go-test-events/cpu/1796434894098855445-21215.json (2058)
- pod-b8/go-test-events/cpu/1796434904188989004-21328.json (2059)
- pod-b8/go-test-events/cpu/1796434967828544889-22815.json (1472)
- pod-b8/go-test-events/cpu/1796434973894551038-22926.json (1475)
- pod-b8/go-test-events/cpu/1796435092942520141-25020.json (2067)
- pod-b8/go-test-events/cpu/1796435104253721072-25135.json (2041)
- pod-b8/go-test-events/cpu/1796435113595874666-25430.json (1487)
- pod-b8/go-test-events/cpu/1796435116139147860-25451.json (1494)
- pod-b8/go-test-events/cpu/1796435125706939040-25630.json (1487)
- pod-b8/go-test-events/cpu/1796435128040693518-25650.json (1494)
- pod-b8/go-test-events/cpu/1796435136394437172-25826.json (1486)
- pod-b8/go-test-events/cpu/1796435138253433438-25850.json (1494)
- pod-b8/go-test-events/cpu/1796435143603645769-25995.json (1487)
- pod-b8/go-test-events/cpu/1796435148503044780-26117.json (1489)
- pod-b8/go-test-events/cpu/1796435157484998891-26262.json (1531)
- pod-b8/go-test-events/cpu/1796435164439259028-26331.json (474)
- pod-b8/go-test-events/cpu/1796435174651199564-26432.json (1528)
- pod-b8/go-test-events/cpu/1796435181891104082-26497.json (499)
- pod-b8/go-test-events/cpu/1796435191480599755-26671.json (1532)
- pod-b8/go-test-events/cpu/1796435198841862731-26736.json (474)
- pod-b8/job-log.txt (17676)
- pr6868-skip-counter/go-test-events-143658482325/backend-count-XYieQF.jsonl (360)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/deleted/database-skips-bI7vee.jsonl (23633)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/events-ci/database-skips-2IDzis.jsonl (282)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/events-tee-fail/database-skips-c7DWLd.jsonl (0)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/kept/database-skips-ebRvaY.jsonl (23642)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/leg-stale/database-skips-CSghkV.jsonl (2536)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/leg-unicode/database-skips-achiAJ.jsonl (2536)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/leg/database-skips-rOjqrP.jsonl (4058)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/no-timeout/database-skips-HDnioH.jsonl (3380)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/planted-cmd-cipherd-none/database-skips-HKqtRz.jsonl (2080)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/planted-cmd-cipherd/database-skips-tABpjT.jsonl (2749)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/planted-internal-cipher-api-none/database-skips-kpmu5f.jsonl (2625)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/planted-internal-cipher-api/database-skips-eisKfy.jsonl (3326)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/planted-internal-dispatch-api-none/database-skips-5Ff5N5.jsonl (23636)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/planted-internal-dispatch-api/database-skips-KLJ95U.jsonl (24347)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/planted-internal-holdrecord-none/database-skips-dmPfnX.jsonl (1438)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/planted-internal-holdrecord/database-skips-XW2bby.jsonl (2142)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/table-counted/database-skips-P7aTFw.jsonl (4065)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/table-fail/database-skips-Fh4C8A.jsonl (3887)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/table-none-fail/database-skips-tQsplE.jsonl (1260)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/table-none/database-skips-TfDang.jsonl (1241)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/table-skip/database-skips-EcHPmU.jsonl (3863)
- pr6868-skip-counter/go-test-events-143658482325/controls/database-skips.test.sh/timeout/database-skips-xrQBRT.jsonl (9754)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235097619328764-3085.json (400)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235103680479463-3394.json (756)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235103680479583-3393.json (751)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235111410469879-3961.json (553)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235113579411460-4069.json (555)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235118867912758-4282.json (564)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235121831371096-4407.json (564)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235125312288357-4597.json (581)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235126890472077-4698.json (581)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235164376027266-4981.json (1098)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235167533844451-5105.json (1097)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235177132563822-6500.json (547)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235179735723121-6627.json (551)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235237213166282-8841.json (1107)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235240352800482-8944.json (1081)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235241504895211-9223.json (558)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235242544150834-9231.json (571)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235243709540457-9399.json (560)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235244750596136-9407.json (571)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235246097910887-9603.json (563)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235247126845753-9609.json (568)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235247914202391-9747.json (558)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235248497336776-9857.json (563)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235251569751584-9988.json (606)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235254415427650-10052.json (484)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235257589418033-10178.json (608)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235260445555127-10244.json (506)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235263547187584-10407.json (612)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235266346645041-10495.json (483)
- pr6868-skip-counter/go-test-events-143658482325/cpu/1796235326691271704-37028.json (542)
- pr6868-skip-counter/go-test-events-143658482325/route-adopter.jsonl (257)
- run-47304795518/bun-test-reports-144949690855/packages/pi-legion/test.xml (1075)
- run-47304795518/go-test-events-144949691160/daemon-unit.jsonl (2006346)
- run-47304795518/go-test-events-144949691689/envoy-race.jsonl (585667)
- run-47304795518/go-test-events-144949691690/dispatch-api-source-guards.jsonl (180085)
- run-47304795518/go-test-events-144949691690/supervise-table.jsonl (2432)
- run-47304795518/go-test-events-144949691690/text-daemon.jsonl (97428)
- run-47304795518/go-test-events-144949691690/text-envoy.jsonl (126822)
- run-47304795518/go-test-events-144949691690/text-infra.jsonl (4851)
- run-47304795518/go-test-events-144949691690/tools.jsonl (1197309)
- run-47304795518/go-test-events-144949691747/backend-count-mcoVVQ.jsonl (97650)
- run-47304795518/go-test-events-144949691747/cpu/1796376714325157998-3019.json (401)
- run-47304795518/go-test-events-144949691747/cpu/1796376723592173158-3450.json (753)
- run-47304795518/go-test-events-144949691747/cpu/1796376723592173246-3451.json (757)
- run-47304795518/go-test-events-144949691747/cpu/1796376730809132154-4013.json (555)
- run-47304795518/go-test-events-144949691747/cpu/1796376732572472829-4118.json (554)
- run-47304795518/go-test-events-144949691747/cpu/1796376738336093986-4339.json (564)
- run-47304795518/go-test-events-144949691747/cpu/1796376742969413318-4472.json (564)
- run-47304795518/go-test-events-144949691747/cpu/1796376746240078223-4646.json (580)
- run-47304795518/go-test-events-144949691747/cpu/1796376749335479692-4826.json (579)
- run-47304795518/go-test-events-144949691747/cpu/1796376793876600571-5616.json (1134)
- run-47304795518/go-test-events-144949691747/cpu/1796376829908137237-5824.json (1135)
- run-47304795518/go-test-events-144949691747/cpu/1796376838426837870-7100.json (548)
- run-47304795518/go-test-events-144949691747/cpu/1796376840847761818-7201.json (551)
- run-47304795518/go-test-events-144949691747/cpu/1796376895441758007-9388.json (1144)
- run-47304795518/go-test-events-144949691747/cpu/1796376898527585874-9506.json (1119)
- run-47304795518/go-test-events-144949691747/cpu/1796376899505205214-9746.json (558)
- run-47304795518/go-test-events-144949691747/cpu/1796376900469299241-9752.json (571)
- run-47304795518/go-test-events-144949691747/cpu/1796376901458934989-9908.json (563)
- run-47304795518/go-test-events-144949691747/cpu/1796376902480928214-9923.json (569)
- run-47304795518/go-test-events-144949691747/cpu/1796376903605688457-10091.json (565)
- run-47304795518/go-test-events-144949691747/cpu/1796376904571136433-10098.json (573)
- run-47304795518/go-test-events-144949691747/cpu/1796376905271226719-10231.json (560)
- run-47304795518/go-test-events-144949691747/cpu/1796376905773202339-10338.json (560)
- run-47304795518/go-test-events-144949691747/cpu/1796376908629006707-10475.json (608)
- run-47304795518/go-test-events-144949691747/cpu/1796376911309726506-10538.json (484)
- run-47304795518/go-test-events-144949691747/cpu/1796376914288079519-10638.json (606)
- run-47304795518/go-test-events-144949691747/cpu/1796376916973636224-10701.json (509)
- run-47304795518/go-test-events-144949691747/cpu/1796376920003926072-10863.json (612)
- run-47304795518/go-test-events-144949691747/cpu/1796376922716584329-10926.json (484)
- run-47304795518/go-test-events-144949691747/cpu/1796376981270902925-37387.json (545)
- run-47304795518/go-test-events-144949691747/cpu/runner/cpuinfo.txt (1596)
- run-47304795518/go-test-events-144949691747/cpu/runner/lscpu.txt (2355)
- run-47304795518/go-test-events-144949691747/cpu/runner/postgres-service.cpu.stat (168)
- run-47304795518/go-test-events-144949691747/cpu/runner/proc-stat.tsv (7845)
- run-47304795518/go-test-events-144949691747/cpu/runner/runner.json (285)
- run-47304795518/go-test-events-144949691747/cpu/runner/stat-end.txt (519)
- run-47304795518/go-test-events-144949691747/cpu/runner/stat-start.txt (493)
- run-47304795518/go-test-events-144949691747/route-adopter.jsonl (48480)
- run-47304795518/go-test-events-144949691807/envoy-race.jsonl (1133726)
- run-47304795518/go-test-events-144949692073/cpu/1796376871482979945-4670.json (674)
- run-47304795518/go-test-events-144949692073/cpu/1796376955186186437-9706.json (738)
- run-47304795518/go-test-events-144949692073/cpu/runner/cpuinfo.txt (1596)
- run-47304795518/go-test-events-144949692073/cpu/runner/lscpu.txt (2355)
- run-47304795518/go-test-events-144949692073/cpu/runner/postgres-pg-stat-statements.cpu.stat (173)
- run-47304795518/go-test-events-144949692073/cpu/runner/postgres-service.cpu.stat (170)
- run-47304795518/go-test-events-144949692073/cpu/runner/proc-stat.tsv (11842)
- run-47304795518/go-test-events-144949692073/cpu/runner/runner.json (285)
- run-47304795518/go-test-events-144949692073/cpu/runner/stat-end.txt (535)
- run-47304795518/go-test-events-144949692073/cpu/runner/stat-start.txt (504)
- run-47304795518/go-test-events-144949692073/race-impossible-internal-dispatch-api-pg-stat.jsonl (770224)
- run-47304795518/go-test-events-144949692073/race-impossible-internal-dispatch-api.jsonl (18925)
- run-47304795518/go-test-events-144949692270/cpu/1796376929298862481-5599.json (3070)
- run-47304795518/go-test-events-144949692270/cpu/runner/cpuinfo.txt (1596)
- run-47304795518/go-test-events-144949692270/cpu/runner/lscpu.txt (2355)
- run-47304795518/go-test-events-144949692270/cpu/runner/postgres-service.cpu.stat (173)
- run-47304795518/go-test-events-144949692270/cpu/runner/proc-stat.tsv (24841)
- run-47304795518/go-test-events-144949692270/cpu/runner/runner.json (285)
- run-47304795518/go-test-events-144949692270/cpu/runner/stat-end.txt (533)
- run-47304795518/go-test-events-144949692270/cpu/runner/stat-start.txt (499)
- run-47304795518/go-test-events-144949692270/database-skips-bEb0FJ.jsonl (268585)
- run-47304795518/go-test-events-144949692324/dispatch-memory-cistore.jsonl (5460)
- run-47304795518/go-test-events-144949692324/dispatch-memory.jsonl (591729)
- run-47304795518/log-144949691747.txt (156950)
- run-47304795518/jobs-page-1.json (109162)
- run-47304795518/jobs-page-2.json (91460)
- run-47304795518/jobs-page-3.json (61908)
- run-47304795518/jobs-page-4.json (69149)
- run-47304795518/restore-144949690855.txt (2090)
- run-47304795518/restore-144949691160.txt (2601)
- run-47304795518/restore-144949691239.txt (2262)
- run-47304795518/restore-144949691689.txt (1720)
- run-47304795518/restore-144949691807.txt (1885)
- run-47304795518/restore-144949692005.txt (2239)
- run-47304795518/restore-144949692014.txt (2575)
- run-47304795518/restore-144949692043.txt (1803)
- run-47304795518/restore-144949692073.txt (2003)
- run-47304795518/restore-144949692132.txt (1803)
- run-47304795518/restore-144949692203.txt (2154)
- run-47304795518/restore-144949692270.txt (2323)
- run-47304795518/restore-144949692324.txt (2282)
- run-47304795518/run.json (367)
- run-47304795518/tree.tar.gz (365174)
- run-47502597145/attempts.tar.gz (4701608)
- run-47502597145/dispositions.tsv (3724)
- run-47502597145/tree.tar.gz (378929)
- run-47502597145/users.txt (1989)
