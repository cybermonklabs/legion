# Kept reads the script harnesses here without adding this job to spread/factors or Go CPU.
CPU_REPORT = {
    "jobs": (("test / test", "test", None, False),),
    "bindings": {},
    "direct_harness_steps": (
        (3, ".github/scripts/gh-read.test.sh",
         "Test the wait for a spent API budget and the retry ladder (a stand-in GitHub)"),
        (4, ".github/scripts/dispatch-browser-run-reads.test.sh", "Test the browser lane's run reads"),
        (5, ".github/scripts/harness-pool.test.sh", "Test the harness pool"),
    ),
}

# The test job's run of the live proofs' libraries, cited by its step id: the root package.json's
# test:e2e-lib (`bun test --parallel=8 --timeout 200000 scripts/e2e/lib`), which every runner
# uses, under bun_test_run.py, which keeps its JUnit report. It leaves out
# scripts/e2e/lib/nats-image.test.ts and scripts/e2e/lib/worker-tar.test.ts: lint runs both on
# every run (no filter gates lint), so the natsfloor build nats-image.test.ts starts is not a
# read of this job.
E2E_LIB_TESTS = "e2e-lib-tests"
# What is left of the test job once the daemon's Go suite and the private-name port harness
# have jobs of their own, and its builds, lints and typechecks are tooling-checks' (the
# tooling-checks.py file beside this one): the script harnesses - each behind a gate of its own
# (the test.<filter>.py files beside this one), whose reads this job's filter carries too, since
# the job must be selected for the step to run in it (ci_filter_coverage.gate_read_sets adds
# them) - and the Bun suites of scripts/, all but three harnesses queued through the harness pool.
# One go command is left, the build a Bun test starts: the listener's. This job's bun test of
# scripts/e2e/lib leaves out nats-image.test.ts and worker-tar.test.ts (E2E_LIB_TESTS): lint
# runs both on every run, so the natsfloor build that nats-image.test.ts starts is lint's.
GATE = gate("test", "test", runs=[
    script_run("scripts/e2e/lib/held-port.test.ts", 'const build = Bun.spawnSync(["go", "build", "-o", listener, "./cmd/listener"], {',
               at("test", E2E_LIB_TESTS), ENVOY, ["./cmd/listener"], mode="build"),
], reads=reads(
    # Every harness step but three queues its harness through the pool, and the wait step is the
    # verdict on them, so a change to the pool must start this job whatever gate it hits.
    (".github/scripts/harness-pool.sh",
     f"{at('test', HARNESS_POOL_WAIT_STEP)}, and each harness step above it but three queues its harness through it"),
    (".github/scripts/harness_line_times.py",
     f"{at('test', HARNESS_POOL_WAIT_STEP)}: .github/scripts/harness-pool.sh starts it beside each harness it runs, on that harness's log"),
    (".github/actions/harness-times-upload/**", at("test", "Upload the harness case times")),
    ("scripts/third-party-notices.test.ts", at("test", "Test third-party notices")),
    ("packages/dispatch/web/src/fonts/inter/**",
     "`scripts/third-party-notices.test.ts#lists the typeface the Dispatch web app ships, with the SIL Open Font License's text` "
     "resolves the font file's path, lists that directory and reads the package.json and LICENSE.txt in it"),
    ("scripts/third-party-notices.ts", "`scripts/third-party-notices.test.ts#thirdPartyNotices` and `scripts/third-party-notices.test.ts#the command lists every package any of its metafiles names, one bundle's alone included` imports it and runs it"),
    ("scripts/semantic-line-breaks.test.ts", at("test", "Test the semantic line-break checker")),
    ("scripts/semantic-line-breaks.ts", "`scripts/semantic-line-breaks.test.ts#Bun.spawnSync` spawns it as `scripts/semantic-line-breaks.test.ts#SCRIPT`"),
    ("scripts/e2e/**", f"{at('test', E2E_LIB_TESTS)}; "
                       f"{at('test', 'Test the e2e proof selector')}: the selector reads scripts/e2e/*.sh"),
    (CONTRACTS_SRC, "`scripts/e2e/lib/session-settings-services.ts#agentStreamControlSubject`; "
                    "`scripts/dispatch/ask-census.ts#ArtifactReviewEventPayload`, "
                    f"which {at('test', 'Test the Dispatch census script')} loads"),
    (TEST_FIXTURES_SRC, f"{at('test', E2E_LIB_TESTS)} and the other bun test steps import @legion/test-fixtures"),
    # The envoy-client sources, and cipher-client's with them, are the shared read below:
    # `scripts/e2e/lib/operator-dispatch.ts#sessionDispatchSettings` and
    # `scripts/dispatch/ask-census.ts#DispatchClient` import @legion/envoy-client/*.
    ("packages/envoy-client/test/fake-dispatch.ts", "`scripts/e2e/lib/agent-replay.test.ts#startFakeDispatch` imports it by path"),
    ("packages/envoy-client/test/route-answers.ts", "`scripts/dispatch/__tests__/moved-approval-production-check.test.ts#routeAnswer` and "
                                                    "`scripts/e2e/lib/dispatch-keyed-comment.test.ts#routeAnswer` import it by path"),
    ("packages/envoy-client/test/keyed-layer.ts", "`scripts/dispatch/__tests__/moved-approval-production-check.test.ts#keyedLayer` and "
                                                  "`scripts/e2e/lib/dispatch-keyed-comment.test.ts#keyedLayer` import it by path"),
    ("packages/contracts/schemas/dispatch-openapi.json", "`scripts/dispatch/__tests__/moved-approval-production-check.test.ts#routeAnswer` and "
                                                         "`scripts/e2e/lib/dispatch-keyed-comment.test.ts#routeAnswer` import "
                                                         "packages/envoy-client/test/route-answers.ts, whose `packages/envoy-client/test/route-answers.ts#document` reads it"),
    ("scripts/dispatch/**", at("test", "Test the Dispatch census script")),
    ("scripts/approval-eval/**", at("test", "Test the approval-eval statistics")),
    ("scripts/search-measure/**", f"{at('test', 'Test the search-measure helpers')}: pg_test.py imports pg.py; stream_test.py imports harvest.py, load_fixture.py, corpus.py, dispatch_read.py and pg.py; measure_test.py runs run_search.py and analyze.py against a stand-in Dispatch; quality_set_test.py checks score_set.py and the frozen-set reader; quality_run_test.py checks saved runs against a stand-in Dispatch; quality_score_test.py checks measures, comparisons and item exclusions; quality_judge_test.py checks judge prompts, gateway calls and judgments versions; quality_outcome_test.py checks the production command, baseline comparisons and date exclusions; quality_gate_test.py checks both modes, verdict thresholds, rank losses and record history; quality_candidates_test.py runs quality_candidates.py against a stand-in Dispatch and a stand-in dispatch command"),
    (f"{ENVOY}/scripts/fixtures/pg-url.json", f"{at('test', 'Test the search-measure helpers')}: `scripts/search-measure/pg_test.py#CORPUS` reads it"),
    ("skills/approval-review/references/never-decide.md",
     f"{at('test', 'Test the approval-eval statistics')}: `scripts/approval-eval/never-decide.ts#neverDecideDefinition` reads "
     "it, through `scripts/approval-eval/refusals.ts#refusalRun`, which `scripts/approval-eval/__tests__/refusals.test.ts#the refusal run` runs"),
    (f"{DAEMON}/docker/worker.Dockerfile",
     f"{at('test', E2E_LIB_TESTS)}: `scripts/e2e/lib/tar-pin-verdict.test.ts#workerDockerfile` parses its three ARG TAR_ lines"),
    (f"{DAEMON}/internal/daemon/approved_version_news_sessions_live_test.go",
     "`scripts/e2e/lib/approved-version-news-runs.test.ts#newsMarks` reads its news marks, and `scripts/e2e/lib/approved-version-news-runs.test.ts#sessionsFile` names it among the files the test copies into the scratch checkout"),
    (f"{DAEMON}/internal/daemon/approved_version_news_live_test.go",
     "`scripts/e2e/lib/approved-version-news-runs.test.ts#partOneDriverFiles` names it among the files the test copies into the scratch checkout"),
    (f"{DAEMON}/internal/daemon/approved_version_news_part_one_steps_live_test.go",
     "`scripts/e2e/lib/approved-version-news-runs.test.ts#partOneDriverFiles` names it among the files the test copies into the scratch checkout"),
    (f"{DAEMON}/internal/daemon/approved_version_news_seed_live_test.go",
     "`scripts/e2e/lib/approved-version-news-runs.test.ts#partOneDriverFiles` names it among the files the test copies into the scratch checkout"),
    (".github/actions/install-changie/**", f"{at('test', './.github/actions/install-changie')}, which "
                                           "release-push.test.sh's fold-notes cases render with"),
    (".github/ci-tools.yaml", "`.github/actions/install-changie/action.yml#ci_tools_field` and `.github/actions/install-changie/action.yml#ci_tools_fetch` installs the tarball of the changie row, "
                              "or of changie-aarch64 on an arm64 runner"),
    (".github/scripts/ci-tools.sh", "`.github/actions/install-changie/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` sources it, and ci_tools_fetch "
                                    "reads that row's two sources"),
) + envoy_client_dep("`scripts/e2e/lib/operator-dispatch.ts#sessionDispatchSettings`, "
                     "`scripts/dispatch/ask-census.ts#DispatchClient`")
  + setup_go("test", f"{DAEMON}/go.mod") + bun_job("test") + bun_test_run("test", "Test the Dispatch census script"))
