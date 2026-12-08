# The step-models-chain job runs the two e2e-tagged tests of internal/daemon that
# STEP_MODELS_CHAIN_TESTS names, and after them SESSIONS_NATS_TEST. Its steps share
# .github/workflows/ci-job-plugin-pack.yaml with plugin-pack (the
# `.github/workflows/ci.yaml#uses:` of the job). TestStepModelsLive runs the pinned Oh My Pi and the
# pinned Claude Code behind the real shim and the real daemon, over two issues. It judges each
# step record's set model and counts against the agents' own transcripts.
# TestTheStandInGivesEachResponseItsOwnID holds the stand-ins those counts rest on to one id per
# response. The chain's step joins -tags e2e with -run, so it runs those two tests alone. The
# package's untagged tests stay the daemon-go race step's, as this file's TAG_RUNS declares and
# check-ci-filters.sh's rule 15 holds.
#
# The job's second go test step runs SESSIONS_NATS_TEST alone, with -tags e2e and -run too. That
# test holds that the URL part two's setup of the approved-version-news proof hands out
# (startSessionsNATS) reaches the natsd it started, on the loopback address natsd claims for
# itself. No other job compiles internal/daemon under the e2e tag, and this one already does for
# the chain, so the step reuses that compile through Go's build cache. It records test2json events;
# the next step requires a pass event for this exact test and its actual package. A renamed,
# skipped or unfinished test has no such event and fails the job. The steps are separate because
# the CI step readers read one go test per line.
#
# The reads the three tests make are declared where the tests are, in the //ci: lines of
# internal/daemon/step_models_live_test.go, live_agent_proof_test.go and
# approved_version_news_sessions_nats_live_test.go, whose line names the natsd build its test
# starts through testbuild.EnvoyBinary. The job compiles all three under the e2e tag. What is
# declared here is what the job's own steps read. That is the two harness installs and the jj
# install, the test images the package's broker pulls, and the Postgres checks of every lane that
# starts a Dispatch process. It is also the Bun install, Go setup, gotestsum install and event upload.
SESSIONS_NATS_TEST = "TestSessionsNATSURLNamesNatsdsOwnAddress"
SESSIONS_NATS_STEP = "Test that part two's NATS setup hands out natsd's own address"
SESSIONS_NATS_SCRIPT = (
    f"{gotestsum_prefix('sessions-nats', verbose=True)} -tags e2e -count=1 -timeout 5m -v "
    f"-run {names_pattern([SESSIONS_NATS_TEST])} ./{STEP_MODELS_CHAIN_PACKAGE}/"
)
SESSIONS_NATS_PASS_STEP = "Fail where part two's NATS setup test has no pass event"
SESSIONS_NATS_PASS_SCRIPT = rf'''package="$(go list -tags e2e ./{STEP_MODELS_CHAIN_PACKAGE}/)"
if ! jq -e --arg package "$package" \
  'select(.Action == "pass" and .Package == $package and .Test == "{SESSIONS_NATS_TEST}")' \
  "$RUNNER_TEMP/go-test-events/sessions-nats.jsonl" >/dev/null; then
  printf '%s\n' 'FAIL: no pass event for {SESSIONS_NATS_TEST}' >&2
  exit 1
fi'''
GATE = gate("step_models_chain", STEP_MODELS_CHAIN_JOB, runs=[
    # The chain starts a Dispatch process, so the job checks that its Postgres service allows one,
    # as daemon-go-race does.
    ceiling_run(STEP_MODELS_CHAIN_JOB),
], exact=[
    # check-ci-filters.sh reduces no go line that carries -run (ci_filter_coverage.py's
    # reduce_line): -run is no flag the simple form takes, and its quoted pattern holds characters
    # the form refuses. So each step's whole script is pinned. What each compiles is every test file
    # of internal/daemon the e2e tag builds. A -run leaves a test out of the run, never out of the
    # build.
    pinned_step(STEP_MODELS_CHAIN_JOB, STEP_MODELS_CHAIN_STEP, DAEMON, STEP_MODELS_CHAIN_SCRIPT, [
        (DAEMON, [f"./{STEP_MODELS_CHAIN_PACKAGE}/"], "go test -tags e2e -run over the package the two tests are in",
         {"tags": "e2e"}),
    ]),
    pinned_step(STEP_MODELS_CHAIN_JOB, SESSIONS_NATS_STEP, DAEMON, SESSIONS_NATS_SCRIPT, [
        (DAEMON, [f"./{STEP_MODELS_CHAIN_PACKAGE}/"],
         f"go test -tags e2e -run over the package {SESSIONS_NATS_TEST} is in", {"tags": "e2e"}),
    ]),
    pinned_step(STEP_MODELS_CHAIN_JOB, SESSIONS_NATS_PASS_STEP, DAEMON, SESSIONS_NATS_PASS_SCRIPT, [
        (DAEMON, [f"./{STEP_MODELS_CHAIN_PACKAGE}/"],
         f"go list -tags e2e of the package {SESSIONS_NATS_TEST} is in", {"tags": "e2e", "mode": "vet"}),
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
  + setup_go(STEP_MODELS_CHAIN_JOB, f"{DAEMON}/go.mod") + bun_job(STEP_MODELS_CHAIN_JOB)
  + install_gotestsum(STEP_MODELS_CHAIN_JOB) + go_test_events(STEP_MODELS_CHAIN_JOB))
# Each of the job's two go test steps joins -tags e2e with -run, so it runs tagged tests of
# internal/daemon alone. That package's untagged tests are the race step's, in the legs of
# daemon-go-race-legs, whose results ci-ok reads through ci.yaml's daemon-go. It is the one run of
# them (docs/testing.md), and daemon_go_tests is its filter (ci_job_reads.py's docstring says what
# TAG_RUNS holds).
TAG_RUNS = [
    TagRun("step_models_chain", STEP_MODELS_CHAIN_JOB, step, "daemon_go_tests", DAEMON_RACE_LEGS_JOB,
           f"the \"{DAEMON_RACE_STEP}\" step of {DAEMON_RACE_LEGS_JOB}, whose legs ci-ok reads through "
           f"daemon-go, runs ./{STEP_MODELS_CHAIN_PACKAGE}'s untagged tests",
           job_file(STEP_MODELS_CHAIN_JOB))
    for step in (STEP_MODELS_CHAIN_STEP, SESSIONS_NATS_STEP)
]
