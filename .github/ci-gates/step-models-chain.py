# ---------------------------------------------------------------- the step-models chain
# Two tests of internal/daemon carry the e2e build tag. They drive both real harnesses behind the
# real shim and the real daemon. TestStepModelsLive runs the pinned Oh My Pi and the pinned Claude
# Code over two issues. It judges each step record's set model and counts against the agents' own
# transcripts. TestTheStandInGivesEachResponseItsOwnID holds the stand-ins those counts rest on to
# one id per response. They are a job of their own because nothing else of ci.yaml runs the
# daemon's e2e tag. The step joins -tags with -run, so it runs those two alone. The package's
# untagged tests stay the daemon-go race step's (the TAG_RUNS entry of the job's gate file).
STEP_MODELS_CHAIN_TESTS = ["TestStepModelsLive", "TestTheStandInGivesEachResponseItsOwnID"]
STEP_MODELS_CHAIN_PACKAGE = "internal/daemon"
STEP_MODELS_CHAIN_JOB = "step-models-chain"
STEP_MODELS_CHAIN_STEP = "Run the step-models chain on the real harnesses"
STEP_MODELS_CHAIN_PATTERN = names_pattern(STEP_MODELS_CHAIN_TESTS)
STEP_MODELS_CHAIN_SCRIPT = (f"go test -tags e2e -count=1 -timeout 40m -v -run {STEP_MODELS_CHAIN_PATTERN} "
                            f"./{STEP_MODELS_CHAIN_PACKAGE}/")
# The step-models-chain job runs the two e2e-tagged tests of internal/daemon that
# STEP_MODELS_CHAIN_TESTS names. Its steps share .github/workflows/ci-job-plugin-pack.yaml with
# plugin-pack (the `.github/workflows/ci.yaml#uses:` of the job). TestStepModelsLive runs the pinned Oh My Pi and the
# pinned Claude Code behind the real shim and the real daemon, over two issues. It judges each
# step record's set model and counts against the agents' own transcripts.
# TestTheStandInGivesEachResponseItsOwnID holds the stand-ins those counts rest on to one id per
# response. The step joins -tags e2e with -run, so it runs those two tests alone. The package's
# untagged tests stay the daemon-go race step's, as this file's TAG_RUNS declares and
# check-ci-filters.sh's rule 15 holds.
#
# The reads the two tests make are declared where the tests are, in the //ci: lines of
# internal/daemon/step_models_live_test.go and live_agent_proof_test.go. The job compiles both
# under the e2e tag. What is declared here is what the job's own steps read. That is the two
# harness installs and the jj install, the test images the package's broker pulls, and the
# Postgres checks of every lane that starts a Dispatch process. It is also the Bun install and the
# Go setup the step is built on.
GATE = gate("step_models_chain", STEP_MODELS_CHAIN_JOB, runs=[
    # The chain starts a Dispatch process, so the job checks that its Postgres service allows one,
    # as daemon-go-race does.
    ceiling_run(STEP_MODELS_CHAIN_JOB),
], exact=[
    # check-ci-filters.sh reduces no go line that carries -run (ci_filter_coverage.py's
    # reduce_line): -run is no flag the simple form takes, and its quoted pattern holds characters
    # the form refuses. So the step's whole script is pinned. What it compiles is every test file
    # of internal/daemon the e2e tag builds. A -run leaves a test out of the run, never out of the
    # build.
    pinned_step(STEP_MODELS_CHAIN_JOB, STEP_MODELS_CHAIN_STEP, DAEMON, STEP_MODELS_CHAIN_SCRIPT, [
        (DAEMON, [f"./{STEP_MODELS_CHAIN_PACKAGE}/"], "go test -tags e2e -run over the package the two tests are in",
         {"tags": "e2e"}),
    ]),
], reads=reads(
    (".github/actions/install-claude-code/**", at(STEP_MODELS_CHAIN_JOB, "./.github/actions/install-claude-code")),
    (".claude-code-pin", "`.github/actions/install-claude-code/action.yml#pin=$(<.claude-code-pin)`, the release "
                         "the chain's tester panes run"),
    (".github/actions/pull-test-images/**", at(STEP_MODELS_CHAIN_JOB, "Pull the NATS test container images")),
    (f"{DAEMON}/internal/testnats/nats.go", f"{at(STEP_MODELS_CHAIN_JOB, 'Pull the NATS test container images')} "
                                            f"const Image, the image of the package's own broker"),
) + ceiling_reads(STEP_MODELS_CHAIN_JOB) + service_settings_reads(STEP_MODELS_CHAIN_JOB) + install_jj(STEP_MODELS_CHAIN_JOB)
  + install_omp(STEP_MODELS_CHAIN_JOB)
  + setup_go(STEP_MODELS_CHAIN_JOB, f"{DAEMON}/go.mod") + bun_job(STEP_MODELS_CHAIN_JOB))
# The chain's step joins -tags e2e with -run, so it runs the two tagged tests of internal/daemon
# alone. That package's untagged tests are the race step's, in the legs of daemon-go-race-legs,
# whose results ci-ok reads through ci.yaml's daemon-go. It is the one run of them
# (docs/testing.md), and daemon_go_tests is its filter (ci_job_reads.py's docstring says what
# TAG_RUNS holds).
TAG_RUNS = [
    TagRun("step_models_chain", STEP_MODELS_CHAIN_JOB, STEP_MODELS_CHAIN_STEP, "daemon_go_tests", DAEMON_RACE_LEGS_JOB,
           f"the \"{DAEMON_RACE_STEP}\" step of {DAEMON_RACE_LEGS_JOB}, whose legs ci-ok reads through "
           f"daemon-go, runs ./{STEP_MODELS_CHAIN_PACKAGE}'s untagged tests",
           job_file(STEP_MODELS_CHAIN_JOB)),
]
