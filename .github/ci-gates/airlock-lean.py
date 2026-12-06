# This job's exact memberships in shared Go-test exceptions, keyed by package/functions.
GO_TEST_STEPS = {
    ('github.com/sjawhar/envoy/internal/cipher/proxyrules', ('FuzzAirlock',)): frozenset({
        ('.github/workflows/ci-job-airlock-lean.yaml', 'Compare the Go airlock with the model over the seed corpus'),
        ('.github/workflows/ci-job-airlock-lean.yaml', 'Fuzz the Go airlock against the model'),
    }),
    ('github.com/sjawhar/envoy/internal/cipher/proxyrules', ('TestModelAgreesOnHostShapes',)): frozenset({
        ('.github/workflows/ci-job-airlock-lean.yaml', 'Compare the Go airlock with the model over the seed corpus'),
    }),
    ('github.com/sjawhar/envoy/internal/cipher/proxyrules', ('TestTheModelRefusesAHostlessEntry',)): frozenset({
        ('.github/workflows/ci-job-airlock-lean.yaml', 'Compare the Go airlock with the model over the seed corpus'),
    }),
}
# The airlock-lean job's two runs of the model comparison. `-run`, `-fuzz` and `-fuzztime` are no
# flags the simple form reduces, so each step is pinned whole; they move no closure, since both
# runs compile the proxyrules package's tests, whichever cases they then drive.
AIRLOCK_JOB = "airlock-lean"
AIRLOCK_LEAN = f"{ENVOY}/internal/cipher/proxyrules/lean"
AIRLOCK_PKGS = ["./internal/cipher/proxyrules/"]
AIRLOCK_SEED_STEP = "Compare the Go airlock with the model over the seed corpus"
AIRLOCK_SEED_SCRIPT = (f"{gotestsum_prefix('airlock-seed', verbose=True)} "
                       "-v -run '^(FuzzAirlock|TestModelAgreesOnHostShapes|TestTheModelRefusesAHostlessEntry)$' ./internal/cipher/proxyrules/")
AIRLOCK_FUZZ_STEP = "Fuzz the Go airlock against the model"
AIRLOCK_FUZZ_SCRIPT = f"{gotestsum_prefix('airlock-fuzz')} -fuzz FuzzAirlock -fuzztime=120s -run FuzzAirlock ./internal/cipher/proxyrules/"
AIRLOCK_BUILD_STEP = "Build the Lean model"
AIRLOCK_AXIOMS_STEP = "Print the theorems' axioms"
AIRLOCK_AXIOMS_SCRIPT = f"{ENVOY}/scripts/airlock-lean-axioms.sh"
# The airlock_lean filter's gate: what job airlock-lean reads.
GATE = gate("airlock_lean", AIRLOCK_JOB, exact=[
    pinned_step(AIRLOCK_JOB, AIRLOCK_SEED_STEP, ENVOY, AIRLOCK_SEED_SCRIPT, [
        (ENVOY, AIRLOCK_PKGS, "the proxyrules package's model comparisons: FuzzAirlock over the committed seed corpus, TestModelAgreesOnHostShapes and TestTheModelRefusesAHostlessEntry", {}),
    ]),
    pinned_step(AIRLOCK_JOB, AIRLOCK_FUZZ_STEP, ENVOY, AIRLOCK_FUZZ_SCRIPT, [
        (ENVOY, AIRLOCK_PKGS, "the same tests, fuzzed against the model for 120 seconds", {}),
    ]),
], reads=reads(
    (".github/actions/install-elan/**", at(AIRLOCK_JOB, "./.github/actions/install-elan")),
    (".github/ci-tools.yaml", "`.github/actions/install-elan/install.sh#ci_tools_fetch` installs the tarball of the elan row, or "
                              "of elan-aarch64 on an arm64 runner"),
    (".github/scripts/ci-tools.sh", "`.github/actions/install-elan/install.sh#source` sources it, and ci_tools_fetch "
                                    "reads that row's two sources"),
    (f"{AIRLOCK_LEAN}/**", f"{at(AIRLOCK_JOB, AIRLOCK_BUILD_STEP)}: lake build reads the model's whole project, and "
                           f"{at(AIRLOCK_JOB, AIRLOCK_AXIOMS_STEP)} runs Axioms.lean over the library it builds"),
    (f"{AIRLOCK_LEAN}/lean-toolchain", f"{at(AIRLOCK_JOB, 'elan-cache')}: the elan cache's key is hashFiles of it"),
    (AIRLOCK_AXIOMS_SCRIPT, f"{at(AIRLOCK_JOB, AIRLOCK_AXIOMS_STEP)} is one line running it, and check k15 of "
                            f"{ENVOY}/scripts/airlock-check.sh runs the same script, so the two cannot drift"),
) + setup_go(AIRLOCK_JOB, f"{ENVOY}/go.mod") + install_gotestsum(AIRLOCK_JOB) + go_test_events(AIRLOCK_JOB))
GATE = with_reads(GATE, [
    Read('packages/envoy/internal/cipher/proxyrules/**', "filter airlock_lean held packages/envoy/internal/cipher/proxyrules/** by hand before the filters were computed: it selected 3 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
