# The tests of this module the plugin-pack job runs: the plugin pack test and the tests
# of agentmodels_omp_test.go (another that loads a plugin on the real Oh My Pi,
# promptreferences_omp_test.go's prompt reference probe, reads no file of the repository and stays
# in the race step). They run once per run of the router, in the plugin-pack job, and the race
# step that runs their package skips them by name:
#   * `packages/daemon/internal/daemon/promptreferences_omp_test.go#TestTheRealPluginsOnTheRealOhMyPi` and `packages/daemon/internal/daemon/promptreferences_omp_test.go#packedPlugin` packs
#     packages/pi-envoy and packages/pi-legion with `bun pm pack`, and each pack runs that
#     package's prepack, which reads bun.lock and builds the bundle from the installed workspace;
#   * `packages/daemon/internal/daemon/agentmodels_omp_test.go#TestTheAgentModelCheckOnTheRealOhMyPi` and `packages/daemon/internal/daemon/agentmodels_omp_test.go#shippedPromptPlugin`
#     probes the prompts this checkout ships, laid out as the release lays them out:
#     packages/pi-legion/agents copied and each plugin's partition of skills/ staged with
#     scripts/pi-plugin-prepack.sh itself;
#   * `packages/daemon/internal/daemon/agentmodels_omp_test.go#TestTheImageProbeResolvesTheAgentsTheDaemonsPromptsName` probes a
#     plugin it writes itself and reads no file of the repository. It is here because it is the
#     other test of agentmodels_omp_test.go, and RULES is keyed on the source file rather than on
#     the test: with both of that file's tests in this job, no test of that file runs outside this
#     job, so what the plugin-pack gate declares below is the whole truth about the file.
#     `.github/scripts/ci_job_reads.py#hold_plugin_pack_tests` is what holds that, rather than a reader noticing: it
#     refuses a test of that file this list does not name, and a name this list holds that the
#     package no longer declares.
# Their reads - the lockfile, the two plugin packages, what their prepack reads, and skills/ - are
# inputs of this one job rather than of the daemon's whole Go suite, so a lockfile-only change, or
# a change to one skill, runs these tests and no other daemon Go test (dispatch://INFRA-1413, A4).
# Both step texts are built from this one list, and check-ci-filters.sh pins each step's whole
# script, so the -skip and the -run cannot come to name different tests.
PLUGIN_PACK_TESTS = ["TestTheRealPluginsOnTheRealOhMyPi", "TestTheAgentModelCheckOnTheRealOhMyPi",
                     "TestTheImageProbeResolvesTheAgentsTheDaemonsPromptsName"]
PLUGIN_PACK_PACKAGE = "internal/daemon"
PLUGIN_PACK_JOB = "plugin-pack"
PLUGIN_PACK_STEP = "Pack the plugin releases and run the prompt probes on the real Oh My Pi"
PLUGIN_PACK_PATTERN = names_pattern(PLUGIN_PACK_TESTS)
PLUGIN_PACK_SCRIPT = f"{gotestsum_prefix('plugin-pack')} -count=1 -timeout 15m -run {PLUGIN_PACK_PATTERN} ./{PLUGIN_PACK_PACKAGE}/"
PLUGIN_PACK_SOURCE = f"{DAEMON}/{PLUGIN_PACK_PACKAGE}"
# The one file of that package this job took whole, so the list above speaks for the file and not
# only for the tests it happens to name.
PLUGIN_PACK_WHOLE_FILE = f"{PLUGIN_PACK_SOURCE}/agentmodels_omp_test.go"
# The plugin-pack job: the three tests of internal/daemon in PLUGIN_PACK_TESTS, which the
# daemon-go race step skips by name - the one that packs the two plugin releases and loads
# them, and the two prompt probes of agentmodels_omp_test.go, one of which stages the prompts
# this checkout ships as the release stages them. The step runs those tests alone,
# and compiles the package they are in to do it, so this filter is that package's whole test
# closure as well as what the three read: the two plugin packages, what their prepack builds
# each bundle from, skills/, and the lockfile the frozen install reads. The job exists for
# those reads: with the tests here, a change to the lockfile or to one skill runs them
# instead of the daemon's whole Go suite (dispatch://INFRA-1413).
GATE = gate("plugin_pack", PLUGIN_PACK_JOB, exact=[
    pinned_step(PLUGIN_PACK_JOB, PLUGIN_PACK_STEP, DAEMON, PLUGIN_PACK_SCRIPT, [
        (DAEMON, [f"./{PLUGIN_PACK_PACKAGE}/"], "go test -run over the package the three tests are in", {}),
    ]),
], reads=[
    Read(g, f"{at(PLUGIN_PACK_JOB, PLUGIN_PACK_STEP)}: "
            "`packages/daemon/internal/daemon/promptreferences_omp_test.go#TestTheRealPluginsOnTheRealOhMyPi` and `packages/daemon/internal/daemon/promptreferences_omp_test.go#packedPlugin` "
            "packs packages/pi-envoy and packages/pi-legion with `bun pm pack`, which runs their prepack")
    for g in PACK_READS
] + reads(
    ("packages/envoy-client/scripts/build-dispatch-cli.sh",
     "`scripts/pi-plugin-prepack.sh#$root/packages/envoy-client/scripts/build-dispatch-cli.sh`, run by the pack "
     "in `packages/daemon/internal/daemon/promptreferences_omp_test.go#packedPlugin`"),
    # The prompts this checkout ships, laid out for the agent-model probe as the release lays
    # them out: these were a RULES row of agentmodels_omp_test.go while the daemon-go race
    # step ran that test, which put skills/ on that job's filter and ran 1,083 s of Go tests
    # that could not see a skill (dispatch://INFRA-1413).
    ("packages/pi-legion/agents/**", f"{at(PLUGIN_PACK_JOB, PLUGIN_PACK_STEP)}: "
                                     "`packages/daemon/internal/daemon/agentmodels_omp_test.go#shippedPromptPlugin` copies it with copyDir"),
    ("scripts/pi-plugin-prepack.sh", f"{at(PLUGIN_PACK_JOB, PLUGIN_PACK_STEP)}: "
                                     "`packages/daemon/internal/daemon/agentmodels_omp_test.go#stageSkills` runs it with --stage-skills"),
    ("skills/**", f"{at(PLUGIN_PACK_JOB, PLUGIN_PACK_STEP)}: `packages/daemon/internal/daemon/agentmodels_omp_test.go#stageSkills`, "
                  "whose prepack stages skills/<name>"),
) + install_omp(PLUGIN_PACK_JOB)
  + setup_go(PLUGIN_PACK_JOB, f"{DAEMON}/go.mod") + bun_job(PLUGIN_PACK_JOB)
  + install_gotestsum(PLUGIN_PACK_JOB) + go_test_events(PLUGIN_PACK_JOB))
GATE = with_reads(GATE, [
    Read('packages/daemon/**', "filter plugin_pack held packages/daemon/** by hand before the filters were computed: it selected 865 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/delivery/**', "filter plugin_pack held packages/envoy/internal/dispatch/delivery/** by hand before the filters were computed: it selected 2 file(s) no other read of this gate declares", but=('**/*_test.go',)),
    Read('packages/envoy/internal/dispatch/pmdoc/**', "filter plugin_pack held packages/envoy/internal/dispatch/pmdoc/** by hand before the filters were computed: it selected 277 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
