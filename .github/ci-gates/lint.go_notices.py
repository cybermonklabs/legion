# The go_notices filter's gate: what job lint reads.
#
# The boundary task runs on every lint run under no filter. Its preparation step lists the deps of
# dispatch-modules, of the lint's patterns and of prove's extra real imports before the task runs
# with GOPROXY=off. Rule 4 of check-ci-filters.sh needs a Run for each of those go commands, so
# their Runs are here and go_notices takes their Go closure. go list is outside the simple form:
# the module step is pinned whole, in build mode (golangci-lint's run.tests is false).
#
# The mode script runs in a preparation step of its own and reads whether the change edits the
# two generated outputs, .golangci-boundaries.yml and the package list. It and its fetch helper
# are reads of that step, not of the mise command. No gate reads mise.toml for the ungated task,
# so a change to a tool pin alone does not cross-build the release notices.
GATE = gate("go_notices", "lint", step=NOTICES_STEP, runs=go_notices_runs(), exact=[
    pinned_step("lint", BOUNDARY_MODULES_STEP, ".", BOUNDARY_MODULES_SCRIPT, [
        (ENVOY, ["./cmd/dispatch-modules"],
         "go run builds the command that prints the lint's patterns", {"mode": "build"}),
        (ENVOY, BOUNDARY_PACKAGES,
         f"go list -deps of the lint's patterns from {ENVOY}/{BOUNDARY_PACKAGE_FILE}, without tests",
         {"mode": "build"}),
        (ENVOY, ["./internal/cipher/oauthwire", "./internal/explaintest"],
         "go list -deps of prove's extra real imports, in its standalone module context",
         {"mode": "build", "env": {"GOWORK": "off"}}),
    ]),
], reads=reads(
    (NOTICES_LOOPS, f"{at('lint', NOTICES_STEP)} runs it; it holds the loops"),
    (NOTICES, f"{NOTICES_LOOPS} runs it once per release target"),
    (f"{SCRIPTS}/release-push.sh", f"{NOTICES_LOOPS} runs its legion-targets for the legion loop"),
    (GO_TARGETS, f"{NOTICES_LOOPS}: jq reads its envoy list, and release-push.sh's legion-targets its legion list"),
    (RELEASE_BUILD_LEGION, f"{NOTICES_LOOPS} runs its link mode for each legion target"),
    (CLIENT_TARGETS, f"{NOTICES_LOOPS}: jq reads it"),
    (INFRA_TARGETS, f"{NOTICES_LOOPS}: jq reads it"),
    (f"{ENVOY}/{BOUNDARY_PACKAGE_FILE}", f"{at('lint', BOUNDARY_MODULES_STEP)}: patterns reads the committed package list"),
    (f"{ENVOY}/.golangci-boundaries.yml", f"{at('lint', DISPATCH_MODULES_MODE_STEP)}: the mode script tests whether the change edits it"),
    (DISPATCH_MODULES_MODE, f"{at('lint', DISPATCH_MODULES_MODE_STEP)} runs it to choose check or check --exact"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh", f"{DISPATCH_MODULES_MODE} runs it to fetch the first parent"),
))
GATE = with_reads(GATE, [
    Read('**/*.go', "filter go_notices held **/*.go by hand before the filters were computed: it selected 945 file(s) no other read of this gate declares", but=('**/*_test.go', 'tools/**')),
    Read('**/go.mod', "filter go_notices held **/go.mod by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('tools/**',)),
    Read('**/go.sum', "filter go_notices held **/go.sum by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('tools/**',)),
    Read('packages/daemon/internal/daemon/**', "filter go_notices held packages/daemon/internal/daemon/** by hand before the filters were computed: it selected 7 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/pmdoc/**', "filter go_notices held packages/envoy/internal/dispatch/pmdoc/** by hand before the filters were computed: it selected 24 file(s) no other read of this gate declares", but=('**/*_test.go', 'packages/envoy/internal/**/*.md')),
    Read('packages/envoy/infra/aws/**', "filter go_notices held packages/envoy/infra/aws/** by hand before the filters were computed: it selected 5 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
