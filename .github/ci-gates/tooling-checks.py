# The test job's other half, which a pull request runs (ci-job-test.yaml's tooling-checks
# job): the Claude Code plugin build, the changelog fold, the guides' layout, and the lint and
# typecheck of the script directories that are no workspace. No go command runs here. The
# typechecks' programs are check-ts-filters.sh's to list (ci_ts_programs.py); what is declared
# here is what a step reads outside any program.
GATE = gate("tooling_checks", TOOLING_JOB, reads=CLAUDE_ENVOY_BUILD + reads(
    (CONTRACTS_SRC, f"`scripts/dispatch/ask-census.ts#ArtifactReviewEventPayload` ({at(TOOLING_JOB, 'Typecheck the Dispatch census script')}); "
                    f"`scripts/e2e/lib/envoy-bridge.ts#EnvelopeSchema` and `scripts/e2e/lib/envoy-bridge.ts#githubSubject` ({at(TOOLING_JOB, 'Typecheck the e2e scripts and their tests')})"),
    (TEST_FIXTURES_SRC, f"{at(TOOLING_JOB, 'Typecheck the Dispatch census script')} and "
                        f"{at(TOOLING_JOB, 'Typecheck the e2e scripts and their tests')} compile tests that import "
                        "@legion/test-fixtures"),
    ("scripts/dispatch/**", f"{at(TOOLING_JOB, 'Lint the Dispatch census script')} and typecheck"),
    # The census builds the browser's schema through the proof editor's headless entry, with the
    # typed blocks of the engine's manifest, and rebuilds each tree with the editor's own builder,
    # so its typecheck compiles them, and the upstream declarations in place of the upstream sources.
    ("packages/proof-editor/src/**", "`scripts/dispatch/display-read-census.ts#createHeadlessProof` and `scripts/dispatch/display-read-census.ts#documentFromJSON` "
                                     "import packages/proof-editor/src/lib-headless.ts and packages/proof-editor/src/document-json.ts by path, and "
                                     f"{at(TOOLING_JOB, 'Typecheck the Dispatch census script')} compiles them with the modules of that directory the first imports"),
    ("packages/proof-editor/upstream/**", f"{at(TOOLING_JOB, 'Typecheck the Dispatch census script')} compiles these declarations in place of the upstream "
                                          "modules packages/proof-editor/src/lib-headless.ts imports, which scripts/dispatch/tsconfig.json paths map here"),
    (f"{ENVOY}/internal/dispatch/pmdoc/schema/blocks.json", "`scripts/dispatch/display-read-census.ts#blockManifest` imports it, and "
                                                             f"{at(TOOLING_JOB, 'Typecheck the Dispatch census script')} compiles it (resolveJsonModule)"),
    ("scripts/github-apps/**", f"{at(TOOLING_JOB, 'Lint the GitHub App registration script')} and typecheck"),
    ("scripts/sessions/**", f"{at(TOOLING_JOB, 'Lint the session message-wait script')} and typecheck; the suite "
                            f"itself is {SESSIONS_JOB}'s"),
    ("scripts/approval-eval/**", f"{at(TOOLING_JOB, 'Lint the approval-eval statistics')} and typecheck"),
    ("scripts/e2e/lib/**", f"{at(TOOLING_JOB, 'Typecheck the e2e scripts and their tests')}: scripts/e2e/lib/tsconfig.json"),
    ("scripts/e2e/*.ts", f"{at(TOOLING_JOB, 'Typecheck the e2e scripts and their tests')}: scripts/e2e/lib/tsconfig.json "
                         "includes the drivers beside it (../*.ts)"),
    ("packages/dispatch/e2e/**", "`scripts/e2e/plan-pointer-drive.ts#createHandoff` imports packages/dispatch/e2e/api.ts, and "
                                 f"{at(TOOLING_JOB, 'Typecheck the e2e scripts and their tests')} compiles it with the harness "
                                 "modules of that directory it imports"),
    ("packages/dispatch/web/src/api/types.ts", "`packages/dispatch/e2e/api.ts#Actor` and `packages/dispatch/e2e/api.ts#GatedStep` import it"),
    ("packages/dispatch/web/src/api/paths.ts", "`packages/dispatch/e2e/api.ts#PathsOf` imports its path types and route helpers from it"),
    ("packages/pi-envoy/src/dispatch-session.ts", "`scripts/e2e/dispatch-broker-clients.ts#sessionDispatchClient` imports it, and "
                                                  f"{at(TOOLING_JOB, 'Typecheck the e2e scripts and their tests')} compiles that driver"),
    ("packages/pi-legion/scripts/skill-scenarios/daemon-pane.ts", "`scripts/e2e/plan-pointer-drive.ts#workerPane` imports it, and "
                                                                  f"{at(TOOLING_JOB, 'Typecheck the e2e scripts and their tests')} "
                                                                  "compiles that driver"),
    ("packages/pi-legion/scripts/skill-scenarios/rig-world.ts", "`packages/pi-legion/scripts/skill-scenarios/daemon-pane.ts#RIG_WORLD` imports it, and "
                                                                 f"{at(TOOLING_JOB, 'Typecheck the e2e scripts and their tests')} "
                                                                 "compiles daemon-pane.ts, which `scripts/e2e/plan-pointer-drive.ts#workerPane` imports"),
    ("packages/envoy-client/test/fake-dispatch.ts", f"`scripts/e2e/lib/agent-replay.test.ts#startFakeDispatch` imports it by path, and "
                                                    f"{at(TOOLING_JOB, 'Typecheck the e2e scripts and their tests')} compiles that test"),
    ("packages/envoy-client/test/keyed-layer.ts", "`scripts/dispatch/__tests__/moved-approval-production-check.test.ts#keyedLayer` "
                                                  f"imports it by path, and {at(TOOLING_JOB, 'Typecheck the Dispatch census script')} "
                                                  "compiles that test"),
    ("packages/envoy-client/test/route-answers.ts", "`scripts/dispatch/__tests__/moved-approval-production-check.test.ts#routeAnswer` "
                                                    f"imports it by path, and {at(TOOLING_JOB, 'Typecheck the Dispatch census script')} "
                                                    "compiles that test"),
    ("packages/pi-shared/src/**", "packages/claude-envoy's build bundles it; scripts/sessions and scripts/dispatch typecheck against it; "
                                  "`scripts/e2e/completion-head.ts#paneHandoffReport` imports packages/pi-shared/src/handoff-record.ts, "
                                  f"which {at(TOOLING_JOB, 'Typecheck the e2e scripts and their tests')} compiles"),
    (".github/actions/install-changie/**", at(TOOLING_JOB, "./.github/actions/install-changie")),
    (".github/ci-tools.yaml", "`.github/actions/install-changie/action.yml#ci_tools_field` and `.github/actions/install-changie/action.yml#ci_tools_fetch` installs the tarball of the changie row, "
                              "or of changie-aarch64 on an arm64 runner"),
    (".github/scripts/ci-tools.sh", "`.github/actions/install-changie/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` sources it, and ci_tools_fetch "
                                    "reads that row's two sources"),
    (".github/changelog-packages", f"{at(TOOLING_JOB, FOLD_CHECK_STEP)}: the step reads it as the package list"),
    ("packages/*/.changie.yaml", f"{at(TOOLING_JOB, FOLD_CHECK_STEP)}: fold-check renders each listed package's fragments with that package's own changie configuration"),
    ("packages/*/.changes/unreleased/**", f"{at(TOOLING_JOB, FOLD_CHECK_STEP)}: fold-check renders every fragment a listed package holds"),
) + envoy_client_dep("`scripts/dispatch/ask-census.ts#DispatchClient` (tsc -p scripts/dispatch)")
  + dispatch_api_types(at(TOOLING_JOB, "Typecheck the Dispatch census script"))
  + biome(at(TOOLING_JOB, "Lint the Dispatch census script")) + bun_job(TOOLING_JOB)
  + bun_test_run(TOOLING_JOB, BUILD_INPUTS_STEP))
