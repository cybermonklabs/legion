# The go_notices filter's gate: what job lint reads.
#
# The boundary task, check:golangci-boundaries, is one of the two tasks of the root mise.toml's
# ci:lint-go, which lint's step LINT_GO_STEP runs under this filter, after the go-notices restore
# and the module step, which this filter gates too. The other, check:legion-release-paths, has a
# gate of its own on this filter (lint.go_notices.release-paths.py). The module step lists the deps
# of dispatch-modules, of the lint's patterns and of prove's extra real imports before the task
# runs with GOPROXY=off, and runs release-build-legion.sh's list mode for each legion target, whose
# Runs are the release-path gate's. Rule 4 of check-ci-filters.sh needs a Run for each of the
# step's own go commands, so their Runs are here and go_notices takes their Go closure. go list is
# outside the simple form: the module step is pinned whole, in build mode (golangci-lint's
# run.tests is false).
#
# lint's after-restore module step lists natsfloor's deps on every lint run, under no filter, before
# ci:lint-after-restore's check:nats-image builds it with GOPROXY=off. Rule 4 needs a Run for its go
# list too, so its Run is here, pinned whole for the same reason, and go_notices takes natsfloor's
# closure, which this gate's reads of every Go and module file already hold.
#
# The mode script runs in a preparation step of its own and reads whether the change edits the
# two generated outputs, .golangci-boundaries.yml and the package list. It and its fetch helper
# are reads of that step. The task reads the configuration and the list, the module notes,
# cmd/dispatch-modules with its baseline, and the root mise.toml and mise.lock, which hold the
# task and golangci-lint's pin and checksummed release asset, so a change to any of them selects
# it. The notices step and the release-path check are this filter's too, so a change to only a
# mise file or a module note also runs both: the cost of one filter for the notices step and the
# two tasks that share the go-notices restore.
GATE = gate("go_notices", "lint", step=NOTICES_STEP, runs=go_notices_runs(), exact=[
    pinned_step("lint", LINT_GO_MODULES_STEP, ".", LINT_GO_MODULES_SCRIPT, [
        (ENVOY, ["./cmd/dispatch-modules"],
         "go run builds the command that prints the lint's patterns", {"mode": "build"}),
        (ENVOY, BOUNDARY_PACKAGES,
         f"go list -deps of the lint's patterns from {ENVOY}/{BOUNDARY_PACKAGE_FILE}, without tests",
         {"mode": "build"}),
        (ENVOY, ["./internal/cipher/oauthwire", "./internal/explaintest"],
         "go list -deps of prove's extra real imports, in its standalone module context",
         {"mode": "build", "env": {"GOWORK": "off"}}),
    ]),
    pinned_step("lint", NATS_MODULES_STEP, ".", NATS_MODULES_SCRIPT, [
        (ENVOY, ["./natsversion/cmd/natsfloor"],
         "go list -deps of natsfloor, which ci:lint-after-restore's check:nats-image builds", {"mode": "build"}),
    ]),
], reads=reads(
    (NOTICES_LOOPS, f"{at('lint', NOTICES_STEP)} runs it; it holds the loops"),
    (NOTICES, f"{NOTICES_LOOPS} runs it once per release target"),
    (f"{SCRIPTS}/release-push.sh", f"{NOTICES_LOOPS} runs its legion-targets for the legion loop"),
    (GO_TARGETS, f"{NOTICES_LOOPS}: jq reads its envoy list, and release-push.sh's legion-targets its legion list"),
    (RELEASE_BUILD_LEGION, f"{NOTICES_LOOPS} runs its link mode for each legion target"),
    (CLIENT_TARGETS, f"{NOTICES_LOOPS}: jq reads it"),
    (INFRA_TARGETS, f"{NOTICES_LOOPS}: jq reads it"),
    (f"{ENVOY}/{BOUNDARY_PACKAGE_FILE}", f"{at('lint', LINT_GO_MODULES_STEP)}: patterns reads the committed package list, "
                                         f"and {at('lint', LINT_GO_STEP)}: dispatch-modules' check holds it to the notes"),
    (f"{ENVOY}/.golangci-boundaries.yml", f"{at('lint', DISPATCH_MODULES_MODE_STEP)}: the mode script tests whether the change edits it, "
                                          f"and {at('lint', LINT_GO_STEP)} runs golangci-lint with it"),
    (DISPATCH_MODULES_MODE, f"{at('lint', DISPATCH_MODULES_MODE_STEP)} runs it to choose check or check --exact"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh", f"{DISPATCH_MODULES_MODE} runs it to fetch the first parent"),
    (".dispatch/architecture/**", f"{at('lint', LINT_GO_STEP)}: dispatch-modules' check and prove read the module notes"),
    (f"{ENVOY}/cmd/dispatch-modules/**", f"{at('lint', LINT_GO_STEP)} runs dispatch-modules, and its check and prove read baseline.txt"),
    ("mise.toml", f"{at('lint', LINT_GO_STEP)} runs its ci:lint-go tasks, check:golangci-boundaries with the golangci-lint "
                  "it pins, whose release dispatch-modules' prove holds, and check:legion-release-paths"),
    ("mise.lock", f"{at('lint', LINT_GO_STEP)} runs the golangci-lint of this lock's checksummed release asset, which "
                  "install-mise installs"),
))
GATE = with_reads(GATE, [
    Read('**/*.go', "filter go_notices held **/*.go by hand before the filters were computed: it selected 945 file(s) no other read of this gate declares", but=('**/*_test.go', 'tools/**')),
    Read('**/go.mod', "filter go_notices held **/go.mod by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('tools/**',)),
    Read('**/go.sum', "filter go_notices held **/go.sum by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('tools/**',)),
    Read('packages/daemon/internal/daemon/**', "filter go_notices held packages/daemon/internal/daemon/** by hand before the filters were computed: it selected 7 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/pmdoc/**', "filter go_notices held packages/envoy/internal/dispatch/pmdoc/** by hand before the filters were computed: it selected 24 file(s) no other read of this gate declares", but=('**/*_test.go', 'packages/envoy/internal/**/*.md')),
    Read('packages/envoy/infra/aws/**', "filter go_notices held packages/envoy/infra/aws/** by hand before the filters were computed: it selected 5 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
