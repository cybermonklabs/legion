# The go_notices filter's gate: what job lint reads in its notices step, which lint's called file
# holds in its go-notices job (NOTICES_JOB, of LINT_FILE), so each citation of that step names that
# job and that file. The gate stays on ci.yaml's job lint, which runs every job of the file.
#
# The lint job's quality report builds tools/quality/cmd/quality in its step QUALITY_BUILD_STEP, which
# runs on every pull-request run and which no filter gates. Rule 4 of check-ci-filters.sh needs a Run
# of a gate on job lint to claim that go command, and this file holds one of the job's two go_notices
# gates, so the Run is here: that filter gains the command's own closure, and a change to it also runs
# the notices step. The tools module's unit tests run in the text-checks job (text-checks.py), and
# its integration tests in this job, behind a filter of their own (lint.quality_tools.py).
#
# The boundary step BOUNDARY_STEP, which the go-notices job holds after the notices step, runs under
# the notices step's condition, so its gate is this filter too, and its go commands are claimed here,
# cited at NOTICES_JOB of LINT_FILE as the notices step is: an exact entry, since its version read,
# install and run are outside the simple form. Its Run stands for what golangci-lint loads, a build
# of Dispatch's server: its packages without their tests, which run.tests false leaves out, nothing
# run. The gate reads the configuration and the pin file the step reads, so a change to either
# selects it (.github/ci-notes/ci.md#dispatch-reaches-envoy-through-public-packages).
GATE = gate("go_notices", "lint", step=NOTICES_STEP, runs=go_notices_runs() + [
    step_run("lint", QUALITY_BUILD_STEP, "go -C tools/quality/cmd/quality build .", "tools/quality/cmd/quality", ["."], mode="build"),
], exact=[
    pinned_step(NOTICES_JOB, BOUNDARY_STEP, ENVOY, BOUNDARY_SCRIPT, [
        (ENVOY, BOUNDARY_PACKAGES,
         f"golangci-lint run over {' '.join(BOUNDARY_PACKAGES)}, which loads and type-checks those packages "
         f"and everything they import, their tests aside ({BOUNDARY_CONFIG} sets run.tests to false)", {"mode": "build"}),
    ], LINT_FILE),
], reads=reads(
    (NOTICES_LOOPS, f"{at(NOTICES_JOB, NOTICES_STEP, LINT_FILE)} runs it; it holds the loops"),
    (NOTICES, f"{NOTICES_LOOPS} runs it once per release target"),
    (f"{SCRIPTS}/release-push.sh", f"{NOTICES_LOOPS} runs its legion-targets for the legion loop"),
    (GO_TARGETS, f"{NOTICES_LOOPS}: jq reads its envoy list, and release-push.sh's legion-targets its legion list"),
    (RELEASE_BUILD_LEGION, f"{NOTICES_LOOPS} runs its link mode for each legion target"),
    (CLIENT_TARGETS, f"{NOTICES_LOOPS}: jq reads it"),
    (INFRA_TARGETS, f"{NOTICES_LOOPS}: jq reads it"),
    (BOUNDARY_CONFIG, f"{at(NOTICES_JOB, BOUNDARY_STEP, LINT_FILE)} runs golangci-lint with it"),
    (GOLANGCI_PIN, f"{at(NOTICES_JOB, BOUNDARY_STEP, LINT_FILE)} reads golangci-lint's version from its GolangciVersion line"),
))
GATE = with_reads(GATE, [
    Read('**/*.go', "filter go_notices held **/*.go by hand before the filters were computed: it selected 945 file(s) no other read of this gate declares", but=('**/*_test.go', 'tools/**')),
    Read('**/go.mod', "filter go_notices held **/go.mod by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('tools/**',)),
    Read('**/go.sum', "filter go_notices held **/go.sum by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('tools/**',)),
    Read('packages/daemon/internal/daemon/**', "filter go_notices held packages/daemon/internal/daemon/** by hand before the filters were computed: it selected 7 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/pmdoc/**', "filter go_notices held packages/envoy/internal/dispatch/pmdoc/** by hand before the filters were computed: it selected 24 file(s) no other read of this gate declares", but=('**/*_test.go', 'packages/envoy/internal/**/*.md')),
    Read('packages/envoy/infra/aws/**', "filter go_notices held packages/envoy/infra/aws/** by hand before the filters were computed: it selected 5 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
