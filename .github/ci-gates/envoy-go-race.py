# The lane's three jobs: each step's text and packages come from ENVOY_RACE_LANE, which the
# envoy-go unit legs and its plain companion are built from or held to too. No step is a plain
# go test line any more, and each gate pins its whole line: envoy-go-race's runs in the legs of
# envoy-go-race-legs, each over the packages .github/go-legs.yaml lists for it (ENVOY_RACE_SCRIPT,
# whose packages hold_envoy_legs holds to the lane's), the forced-order steps in the last leg, and
# the cold migration's timing in leg 5 (COLD_MIGRATION_SCRIPT); envoy-go-race-api's runs its
# package through database-skips.sh (RACE_API_SCRIPT), which counts that run's skips, and
# envoy-go-race-docs' runs the package under .github/scripts/race_memory.py
# (dispatch://INFRA-1085), so its gate pins that whole line while the lane table still names
# the package, which is what keeps it out of the unit legs. ci-ok reads envoy-go-race's legs
# through the result of ci.yaml's envoy-go-race, and no job of the file carries that id, so the
# gate names ci.yaml as the file that holds it (`workflow=CI`) and each citation names
# envoy-go-race-legs (ENVOY_RACE_FILE).
# The forced-order steps of the last leg.
ENVOY_FORCED_ORDER_RUNS, ENVOY_FORCED_ORDER_READS = forced_order_steps(
    ENVOY_RACE_LEGS_JOB, ENVOY_FORCED_ORDER_PKGS, ENVOY, workflow=ENVOY_RACE_FILE)
# The step of leg 5 that times one cold migration of Dispatch's migration set on an empty
# database: a script that builds the command with `go build -race`, prints the binary's build
# settings with `go version -m`, whose `build -race=true` line shows in the log that the time is a
# -race build's, and runs the binary, so pinned whole, and the Run stands for the command it
# compiles. `go version` compiles nothing, so no Run stands for it.
COLD_MIGRATION_STEP = "Time a cold migration of Dispatch's whole set on an empty database (bound 20 s)"
COLD_MIGRATION_SCRIPT = "\n".join([
    'go build -race -o "$RUNNER_TEMP/coldmigration" ./internal/dispatch/store/cmd/coldmigration',
    'go version -m "$RUNNER_TEMP/coldmigration"',
    '"$RUNNER_TEMP/coldmigration" --database-url "$DISPATCH_TEST_DATABASE_URL" --bound 20s',
])
# The step of legs 5 and 6 that installs PostgreSQL 18's client for the store's schema dumps: it
# runs no go command, and reads the worker image's Dockerfile for the SHA-256 it holds
# apt.postgresql.org's signing key to.
PG_CLIENT_STEP = "Install the PostgreSQL 18 client (the store's schema dumps)"
# The step of legs 5 and 6 that fetches the base the store's apply-order test compares with and
# hands it to the race step as DISPATCH_MIGRATION_BASE: it runs no go command, and runs
# EDITED_MIGRATIONS_BASE, which fetches through fetch-depth-if-shallow.sh.
APPLY_ORDER_BASE_STEP = "Fetch the base the apply-order test compares with"
GATE = gate("envoy_go_race", "envoy-go-race", workflow=CI,
     runs=[ceiling_run(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_FILE)]
     + [forced_order_run(ENVOY_RACE_LEGS_JOB, ENVOY_FORCED_ORDER_TEST_STEP, ENVOY, ENVOY_FORCED_ORDER_TEST_PKGS,
                         ENVOY_RACE_FILE)]
     + ENVOY_FORCED_ORDER_RUNS,
     exact=[
         # check-ci-filters.sh reduces only a one-line go test, so the legs' race step is pinned
         # whole: its packages come from .github/scripts/go_legs.py through xargs. The Run names
         # every package of every race leg, as go-legs.yaml lists them: each leg runs the step over
         # its own share, so the legs together compile and run those packages, each once.
         pinned_step(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_STEP, ENVOY, ENVOY_RACE_SCRIPT, [
             (ENVOY, [f"./{p}/" for p in ENVOY_RACE_LEG_PACKAGES],
              f"go test -race over each race leg's packages of {GO_LEGS}", {"race": True}),
         ], workflow=ENVOY_RACE_FILE),
         pinned_step(ENVOY_RACE_LEGS_JOB, COLD_MIGRATION_STEP, ENVOY, COLD_MIGRATION_SCRIPT, [
             (ENVOY, ["./internal/dispatch/store/cmd/coldmigration"],
              "go build -race of ./internal/dispatch/store/cmd/coldmigration, whose binary the step then "
              "runs to time one cold migration of Dispatch's set", {"mode": "build", "race": True}),
         ], workflow=ENVOY_RACE_FILE),
     ],
     reads=CI_SELF + job_self("envoy-go-race") + ceiling_reads(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_FILE) + service_settings_reads(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_FILE)
     + reads((FORCED_ORDER_TEST, f"{at(ENVOY_RACE_LEGS_JOB, ENVOY_FORCED_ORDER_TEST_STEP, ENVOY_RACE_FILE)} runs it"),
             (GO_LEGS_SCRIPT, at(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_STEP, ENVOY_RACE_FILE)),
             (GO_LEGS, f"{GO_LEGS_SCRIPT} reads each leg's packages from it"),
             (f"{GO_LEGS_GROUPS}/**", f"{GO_LEGS_SCRIPT} reads the groups of a split package's tests from "
                                      f"{GO_LEGS_GROUPS}/<module>/<package>.yaml, one per leg that runs a share of it "
                                      f"({at(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_STEP, ENVOY_RACE_FILE)}, cmd/listener)"),
             (f"{DAEMON}/docker/worker.Dockerfile", f"{at(ENVOY_RACE_LEGS_JOB, PG_CLIENT_STEP, ENVOY_RACE_FILE)} "
                                                    "reads ARG PGDG_KEY_SHA256, the SHA-256 it holds apt.postgresql.org's "
                                                    "signing key to before apt reads an index that key signs"),
             (EDITED_MIGRATIONS_BASE, f"{at(ENVOY_RACE_LEGS_JOB, APPLY_ORDER_BASE_STEP, ENVOY_RACE_FILE)} runs it for the "
                                      "base the store's apply-order test compares with"),
             (".github/scripts/fetch-depth-if-shallow.sh",
              f"{at(ENVOY_RACE_LEGS_JOB, APPLY_ORDER_BASE_STEP, ENVOY_RACE_FILE)}: edited-migrations-base.sh fetches the "
              "base through it"))
     + forced_order_reads(ENVOY_RACE_LEGS_JOB, ENVOY_FORCED_ORDER_TEST_STEP, ENVOY_RACE_FILE)
     + ENVOY_FORCED_ORDER_READS
     + setup_go(ENVOY_RACE_LEGS_JOB, f"{ENVOY}/go.mod", ENVOY_RACE_FILE)
     + install_gotestsum(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_FILE) + go_test_events(ENVOY_RACE_LEGS_JOB, ENVOY_RACE_FILE))
GATE = with_reads(GATE, [
    Read('packages/envoy/**', "envoy_go_race held packages/envoy/** by hand before the filters were computed. "
         "Leave out .md files: the job's tests read only the Markdown their //ci:reads lines name, "
         "including the Dispatch store's search corpus.", but=('**/*_test.go', '**/*.md')),
])
