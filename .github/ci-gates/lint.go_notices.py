# ---------------------------------------------------------------- GATES
NOTICES_STEP = "Check every Go release archive's third-party notices can be written and the cross-built commands compile"
RELEASE_PATHS_STEP = "Check the legion release's version paths cover every package the binary links"
RELEASE_PATHS_CHECK = ".github/scripts/check-legion-release-paths.sh"
RELEASE_BUILD_LEGION = ".github/scripts/release-build-legion.sh"
# lint's boundary step: golangci-lint, at the version the quality report installs
# (`tools/quality/internal/tools/golangci.go#GolangciVersion`, the one pin), with the envoy
# module's boundary configuration, over Dispatch's server
# (.github/ci-notes/ci-job-lint.md#dispatch-reaches-envoy-through-public-packages). Its version read, its
# install and its run are outside the simple form, so .github/ci-gates/lint.go_notices.py pins the
# step whole. The install names a version, so go builds golangci-lint outside the workspace and
# reads no file of this repository. It installs into the directory the quality report later in
# the job installs that version into (`tools/quality/internal/tools/golangci.go#golangciInstall`),
# so the report finds the binary there and builds none. The run loads BOUNDARY_PACKAGES without
# their tests: BOUNDARY_CONFIG sets run.tests to false.
BOUNDARY_STEP = "Dispatch reaches Envoy through public packages"
BOUNDARY_CONFIG = f"{ENVOY}/.golangci-boundaries.yml"
GOLANGCI_PIN = "tools/quality/internal/tools/golangci.go"
BOUNDARY_PACKAGES = ["./internal/dispatch/...", "./cmd/dispatch/..."]
BOUNDARY_SCRIPT = r"""version=$(sed -n 's/^const GolangciVersion = "\(v[0-9][0-9.]*\)"$/\1/p' ../../tools/quality/internal/tools/golangci.go) || true
[ -n "$version" ] || { echo "::error file=tools/quality/internal/tools/golangci.go::this step reads golangci-lint's version from the line const GolangciVersion = \"v<version>\" of this file, and found none"; exit 1; }
GOBIN="$RUNNER_TEMP/quality-cache/golangci-lint-$version" go install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$version"
"$RUNNER_TEMP/quality-cache/golangci-lint-$version/golangci-lint" run -c .golangci-boundaries.yml """ + " ".join(BOUNDARY_PACKAGES)
QUALITY_BUILD_STEP = "Build the quality report"
# The go_notices filter's gate: what job lint reads.
#
# The lint job's quality report builds tools/quality/cmd/quality in its step QUALITY_BUILD_STEP, which
# runs on every pull-request run and which no filter gates. Rule 4 of check-ci-filters.sh needs a Run
# of a gate on job lint to claim that go command, and this file holds one of the job's two gates, so
# the Run is here: the go_notices filter gains the command's own closure, and a change to it also runs
# the notices step. The tools module's tests run in the text-checks job (text-checks.py).
#
# The lint job's boundary step BOUNDARY_STEP runs under the notices step's condition, so its gate is
# this filter too, and its go commands are claimed here: an exact entry, since its version read,
# install and run are outside the simple form. Its Run stands for what golangci-lint loads, a build
# of Dispatch's server: its packages without their tests, which run.tests false leaves out, nothing
# run. The gate reads the configuration and the pin file the step reads, so a change to either
# selects it (.github/ci-notes/ci-job-lint.md#dispatch-reaches-envoy-through-public-packages).
GATE = gate("go_notices", "lint", step=NOTICES_STEP, runs=go_notices_runs() + [
    step_run("lint", QUALITY_BUILD_STEP, "go -C tools/quality/cmd/quality build .", "tools/quality/cmd/quality", ["."], mode="build"),
], exact=[
    pinned_step("lint", BOUNDARY_STEP, ENVOY, BOUNDARY_SCRIPT, [
        (ENVOY, BOUNDARY_PACKAGES,
         f"golangci-lint run over {' '.join(BOUNDARY_PACKAGES)}, which loads and type-checks those packages "
         f"and everything they import, their tests aside ({BOUNDARY_CONFIG} sets run.tests to false)", {"mode": "build"}),
    ]),
], reads=reads(
    (NOTICES_LOOPS, f"{at('lint', NOTICES_STEP)} runs it; it holds the loops"),
    (NOTICES, f"{NOTICES_LOOPS} runs it once per release target"),
    (f"{SCRIPTS}/release-push.sh", f"{NOTICES_LOOPS} runs its legion-targets for the legion loop"),
    (GO_TARGETS, f"{NOTICES_LOOPS}: jq reads its envoy list, and release-push.sh's legion-targets its legion list"),
    (RELEASE_BUILD_LEGION, f"{NOTICES_LOOPS} runs its link mode for each legion target"),
    (CLIENT_TARGETS, f"{NOTICES_LOOPS}: jq reads it"),
    (INFRA_TARGETS, f"{NOTICES_LOOPS}: jq reads it"),
    (BOUNDARY_CONFIG, f"{at('lint', BOUNDARY_STEP)} runs golangci-lint with it"),
    (GOLANGCI_PIN, f"{at('lint', BOUNDARY_STEP)} reads golangci-lint's version from its GolangciVersion line"),
))
GATE = with_reads(GATE, [
    Read('**/*.go', "filter go_notices held **/*.go by hand before the filters were computed: it selected 945 file(s) no other read of this gate declares", but=('**/*_test.go', 'tools/**')),
    Read('**/go.mod', "filter go_notices held **/go.mod by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('tools/**',)),
    Read('**/go.sum', "filter go_notices held **/go.sum by hand before the filters were computed: it selected 1 file(s) no other read of this gate declares", but=('tools/**',)),
    Read('packages/daemon/internal/daemon/**', "filter go_notices held packages/daemon/internal/daemon/** by hand before the filters were computed: it selected 7 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/pmdoc/**', "filter go_notices held packages/envoy/internal/dispatch/pmdoc/** by hand before the filters were computed: it selected 24 file(s) no other read of this gate declares", but=('**/*_test.go', 'packages/envoy/internal/**/*.md')),
    Read('packages/envoy/infra/aws/**', "filter go_notices held packages/envoy/infra/aws/** by hand before the filters were computed: it selected 5 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
