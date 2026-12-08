# The dashboard's and the proof editor's fast checks
# (.github/ci-notes/ci.md#the-dashboards-and-the-proof-editors-lint-typecheck-unit-tests-build-and
# says what they are). No go command runs here.
# ci.yaml's dispatch-ui calls a file of two jobs, which run at once: dispatch-ui, whose id is the
# caller's, and dispatch-ui-harness, which holds the dashboard's typecheck, the census of the
# programs CI typechecks and its e2e/__tests__ lane; a citation of a step of the second names it
# and the file (DISPATCH_UI_FILE).
# why: .github/ci-notes/ci-job-dispatch-ui.md#why-the-checks-run-as-two-jobs
DISPATCH_UI_FILE = job_file("dispatch-ui")
DISPATCH_UI_HARNESS = at("dispatch-ui-harness", "Test dispatch harness", DISPATCH_UI_FILE)
DISPATCH_UI_TYPECHECK = at("dispatch-ui-harness", "Typecheck dispatch dashboard", DISPATCH_UI_FILE)
DISPATCH_UI_PROGRAMS = at("dispatch-ui-harness", "Check every TypeScript file is a root of exactly one program", DISPATCH_UI_FILE)
CENSUS = at("dispatch-ui", "Check the web package's guides and scripts")
SCRIPTS_GROUP = "`packages/dispatch/web/scripts/census/groups/scripts.ts#WORKFLOW` reads its steps"
CITING = "`packages/dispatch/web/scripts/census/groups/guidance.ts#citingFiles` lists it, since it"
TEST_DESIGN = at("dispatch-ui", "Test design")
BUILD_CONSUMER = at("dispatch-ui", "Build the design consumer")
CHECK_CONSUMER = at("dispatch-ui", "Check the design consumer")
DASHBOARD_FONT = at("dispatch-ui", "Check the dashboard's font")
COPY_SEARCH = at("dispatch-ui", "Search the dashboard and the design consumer for copies of the design package")
TYPECHECK_DESIGN = at("dispatch-ui-harness", "Typecheck design", DISPATCH_UI_FILE)
TYPECHECK_CONSUMER = at("dispatch-ui-harness", "Typecheck the design consumer", DISPATCH_UI_FILE)
GATE = gate("dispatch_ui", "dispatch-ui", reads=reads(
    # install-zsh sources .github/scripts/ci-tools.sh, which bun_job already lists.
    (".github/actions/install-zsh/**", at("dispatch-ui-harness", "Install zsh", DISPATCH_UI_FILE)),
    ("packages/dispatch/**", f"{DISPATCH_UI_TYPECHECK}, {DISPATCH_UI_PROGRAMS}, test, build, check:classes, check:asset-sizes and check:clones in packages/dispatch"),
    ("packages/proof-editor/**", f"{at('dispatch-ui', 'Typecheck proof editor')}, {at('dispatch-ui', 'Check proof editor copies')} and test; build:web bundles the sources `packages/proof-editor/package.json#exports` names; {at('dispatch-ui', 'Check the dashboard, proof editor and design package for new copies of code')} scans its src for copies of code"),
    # packages/design/src is no read of this gate's either: which of its modules this job compiles
    # is what its programs list - the dashboard's four, the design package's own and its
    # consumer's - so the changes job lists them into the filter's listed block beside contracts'
    # (ci_ts_programs.py, LISTED). What no program compiles is read here.
    ("packages/design/css/**", f"build:web ({at('dispatch-ui', 'Build dispatch dashboard')}) and check:classes compile the package stylesheets "
                               f"`packages/dispatch/web/src/styles.css` imports; {BUILD_CONSUMER} compiles the ones "
                               f"`packages/design/consumer/src/styles.css` imports; {TEST_DESIGN} reads them for the token and "
                               f"stylesheet rows, and {COPY_SEARCH} indexes their tokens"),
    ("packages/design/fonts/**", f"build:web ships the Inter subset the package's base stylesheet names, which {DASHBOARD_FONT} hashes; "
                                 f"{CHECK_CONSUMER} hashes the consumer build's copy; {TEST_DESIGN} runs the subset and font-hash rows "
                                 f"over it; {COPY_SEARCH} indexes the subset's hash and subset.sh's source hash"),
    ("packages/design/tests/**", f"{TEST_DESIGN} runs them and {TYPECHECK_DESIGN} compiles them; "
                                 f"`packages/design/consumer/package.json#test` preloads tests/preload, which {CHECK_CONSUMER} runs"),
    ("packages/design/consumer/**", f"{BUILD_CONSUMER}, {CHECK_CONSUMER} and {COPY_SEARCH} build, test and search it, "
                                    f"and {TYPECHECK_CONSUMER} compiles it"),
    ("packages/design/package.json", f"its `exports` resolve every `@legion/design` import of the dashboard's and the consumer's "
                                     f"programs and builds, and {TEST_DESIGN} runs its `test` script"),
    ("packages/design/bunfig.toml", f"{TEST_DESIGN}: bun test reads the package's `[test]` settings from it"),
    ("packages/design/tsconfig.json", f"{TYPECHECK_DESIGN} and {DISPATCH_UI_PROGRAMS} read the package's program from it"),
    (EDITED_MIGRATIONS_BASE, f"{at('dispatch-ui', 'Check the dashboard, proof editor and design package for new copies of code')}: "
                             "on a merge group the clone gate runs it for the base its ratchet reads; "
                             "packages/dispatch/web/src/__tests__/clone-gate.test.ts copies it into its merge-group row, "
                             f"and {at('dispatch-ui', 'Test dispatch dashboard')} runs that test"),
    (".github/scripts/fetch-depth-if-shallow.sh",
     f"{at('dispatch-ui', 'Check the dashboard, proof editor and design package for new copies of code')}: "
     "edited-migrations-base.sh fetches the base through it, and the clone gate's test copies it beside that script"),
    (".github/scripts/ci_ts_programs.py", "`packages/dispatch/scripts/check-programs.ts#ciTable` reads its dispatch_ui entries of PROGRAMS with python3, "
                                          f"and {DISPATCH_UI_PROGRAMS} runs that census, which fails unless they are exactly the programs whose files it holds"),
    # packages/contracts/src is no read of this gate's: which of its modules this job compiles is
    # what its five tsc programs list, so the changes job lists them into the filter's listed block
    # and check-ts-filters.sh holds the block to them (ci_ts_programs.py, LISTED).
    # why: .github/ci-notes/ci.md#dispatch_ui-the-script-whose-references-arm-lists-the-references-lanes-spec-files
    (".github/scripts/dispatch-browser-shard-suite.sh",
     f"`packages/dispatch/web/src/__tests__/reference-lane.ts#laneArm` reads each lane's arm at `packages/dispatch/web/src/__tests__/reference-lane.ts#LANE_SCRIPT` and `packages/dispatch/web/src/__tests__/reference-lane.ts#laneValue` an arm's assignments; `packages/dispatch/web/src/__tests__/reference-lane.ts#referencesLaneFiles` supplies the reference spec list to the reading walk test that {DISPATCH_UI_HARNESS} runs and the surface list test that {at('dispatch-ui', 'Test dispatch dashboard')} runs; "
     f"packages/dispatch/e2e/__tests__/pull-request-lane.test.ts reads the full and pull-request arms through laneArm and laneValue for the containment check that {DISPATCH_UI_HARNESS} runs; "
     f"`packages/dispatch/e2e/__tests__/shard-split.test.ts#shardSuiteScript` reads it at a new URL and holds it to naming no bus project, and {DISPATCH_UI_HARNESS} runs that suite"),
    (".github/workflows/dispatch-browser.yaml",
     "`packages/dispatch/e2e/__tests__/shard-split.test.ts#shardLegs` reads the shard job's matrix out of it at a new URL, the leg count "
     f"that file's listings prove the split over, and {DISPATCH_UI_HARNESS} runs it"),
    # why: .github/ci-notes/ci.md#dispatch_references-the-reference-rows-preview-dispatch-references-the-eleven-spec-files
    (".github/ci-gates/dispatch-references.py", f"`packages/dispatch/web/src/features/refs/surface-lists.test.ts#referenceFilter` reads the dispatch_references filter's hand-kept patterns out of it, at the path `packages/dispatch/web/src/features/refs/surface-lists.test.ts#REFERENCE_GATE` names, patterns every covered box's file must match, and {at('dispatch-ui', 'Test dispatch dashboard')} runs it"),
    (f"{FIX}/live/**", "`packages/dispatch/web/src/features/delivery/lib/applyDelta.test.ts#fixtures/live/` and `packages/dispatch/e2e/__tests__/delivery-live-probe.test.ts#fixtures/live/` import the frames under it"),
    (f"{FIX}/decision-blocks/**", "`packages/dispatch/web/src/features/doc/decision-blocks.test.ts#fixture` and `packages/dispatch/web/src/features/inbox/AskCard.test.tsx#decisionBlockFixture` read the fixtures under it"),
    (f"{FIX}/agent-stream-stop.json",
     f"{DISPATCH_UI_TYPECHECK} reads the shared Stop stream fixture through `packages/dispatch/web/src/features/agent-view/conversation.test.ts#stop`"),
    (f"{ENVOY}/internal/dispatch/pmdoc/schema/**", "`packages/dispatch/web/src/features/doc/schema.ts#manifest`, `packages/dispatch/web/src/features/refs/markdown-engine.test.ts#manifest` and `packages/dispatch/web/src/features/doc/ProofDocument.admission.test.tsx#manifest` import blocks.json, and `packages/proof-editor/tests/manifest-schema.test.ts#manifest`, `packages/proof-editor/tests/block-schema-fixture.ts#serverBlockSchema` and `packages/proof-editor/tests/nested-directive.test.ts#serverBlockSchema` read it; `packages/proof-editor/tests/ask-concurrent-edit.test.ts#serverBlockNodeTypes` reads block-node-types.json of the same directory"),
    (f"{ENVOY}/internal/dispatch/pmdoc/testdata/fixtures.json", "read by `packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts#pmdocFixtures` and `packages/dispatch/web/src/__tests__/pmdoc-fixtures.ts#TABLE_PATH`, the second the new URL of its path, for the three suites this job runs over the one table: features/refs/fixture-table-readings.test.ts, markdown-engine.test.ts and markdown-surfaces.test.tsx; "
     f"and by `packages/proof-editor/tests/live-headless-parity.test.ts#fixtures` at a new URL, the live editor's `setMarkdown` held to each reading of the table, which {at('dispatch-ui', 'Test proof editor')} runs"),
    (f"{ENVOY}/internal/dispatch/pmdoc/gen/tsconfig.json", f"`packages/dispatch/e2e/__tests__/manifest-resolution.test.ts#tsconfigs` reads it as tsc does, which holds the generator's program to no path map of a package it resolves through that package's manifest, and {DISPATCH_UI_HARNESS} runs that suite"),
    (f"{FIX}/short-thumbprint.json", f"`packages/dispatch/web/src/features/credentials/logic/signins.test.ts#fixturePath` reads the key labels shared with the CLI, and {at('dispatch-ui', 'Test dispatch dashboard')} runs that test"),
    (f"{ENVOY}/internal/dispatch/pmdoc/heavybodies/testdata/shared-bodies.json", f"`packages/dispatch/e2e/__tests__/heavy-bodies-digests.test.ts#TABLE_PATH` reads it, and {DISPATCH_UI_HARNESS} runs that suite: the digest table holding e2e/heavy-bodies.ts's bodies to the Go shapes that spell the same bytes"),
    (f"{ENVOY}/internal/dispatch/specgraph/schema/**", f"`packages/dispatch/e2e/__tests__/spec-node-schema.test.ts#validate` compiles spec-node.schema.json under it, at the URL of `packages/dispatch/e2e/__tests__/spec-node-schema.test.ts#specgraphPath`, and {DISPATCH_UI_HARNESS} runs that suite"),
    (f"{ENVOY}/internal/dispatch/specgraph/testdata/schema-cases.json", f"`packages/dispatch/e2e/__tests__/spec-node-schema.test.ts#cases` reads it at the URL of `packages/dispatch/e2e/__tests__/spec-node-schema.test.ts#specgraphPath`, and {DISPATCH_UI_HARNESS} runs that suite"),
    (f"{ENVOY}/internal/dispatch/specgraph/testdata/nodes/**", f"`packages/dispatch/e2e/__tests__/spec-node-schema.test.ts#specgraph` reads each YAML node and its .decoded.json under it, and {DISPATCH_UI_HARNESS} runs that suite"),
    (f"{ENVOY}/internal/dispatch/specgraph/testdata/fixtures.decoded.json", f"`packages/dispatch/e2e/__tests__/spec-node-schema.test.ts#decoded` reads it at the URL of `packages/dispatch/e2e/__tests__/spec-node-schema.test.ts#specgraphPath`, and {DISPATCH_UI_HARNESS} runs that suite"),
    (f"{ENVOY}/internal/dispatch/specgraph/testdata/**/*.yaml", f"`packages/dispatch/e2e/__tests__/spec-node-schema.test.ts#fixtures` lists each *.yaml under testdata and reads it, and {DISPATCH_UI_HARNESS} runs that suite"),
    (f"{ENVOY}/internal/dispatch/text/testdata/head-refs.json", f"`packages/dispatch/web/src/features/refs/head-refs.test.ts#HEAD_ROWS` reads it at a new URL: the head table the Go text package's HeadRefs is held to as well, and {at('dispatch-ui', 'Test dispatch dashboard')} runs it"),
    (f"{ENVOY}/internal/dispatch/api/testdata/visual-shot-reads.json", f"read at module load by packages/dispatch/e2e/visual-guard.ts, the new URL of SHOT_READS_FILE, which e2e/__tests__/visual-guard.test.ts, a test {DISPATCH_UI_HARNESS} runs, imports: the routes a visual row's page may read"),
    (f"{ENVOY}/scripts/fixtures/shell-quote.json", "`packages/dispatch/e2e/__tests__/local-instance-support.test.ts#quoteCases` reads it at a new URL"),
    ("packages/contracts/schemas/dispatch-openapi.json",
     "`packages/dispatch/e2e/__tests__/stub-recordings.test.ts#documentPath` reads it at a new URL: the generated API "
     f"document every committed recording's body is held to, which {DISPATCH_UI_HARNESS} runs"),
    (f"{ENVOY}/internal/dispatch/api/testdata/status-change/*.json", "`packages/dispatch/web/src/features/issue/parent-status/status-change-fixtures.ts#recorded` reads each of them under `packages/dispatch/web/src/features/issue/parent-status/status-change-fixtures.ts#FIXTURES`: the answers of POST /api/v1/issues/{key}/status-change that packages/envoy/internal/dispatch/api's TestStatusChangeAnswersMatchTheirFixtures writes, which the parent-status question's unit tests and the board's answer with"),
    (f"{ENVOY}/going/testdata/**", "`packages/proof-editor/tests/going-answer-no-link.test.ts#fixturePath`"),
    ("scripts/third-party-notices.ts", "`packages/dispatch/web/vite.config.ts#thirdPartyNotices` (build:web writes dist/THIRD_PARTY_NOTICES.txt); "
                                       f"packages/dispatch/web/tsconfig.scripts.json lists it in its files, so {DISPATCH_UI_TYPECHECK} compiles it"),
    ("biome.json", "`packages/dispatch/e2e/__tests__/editor-import-rule.test.ts#BIOME_CONFIG` copies it into each tree the editor import rule's rows lint, "
                   f"and {DISPATCH_UI_HARNESS} runs that suite"),
    ("scripts/e2e/lib/process-tree.sh", "`packages/dispatch/e2e/acceptance/replace-blocks.sh#$repo_root/scripts/e2e/lib/process-tree.sh` sources it, and "
                                        f"e2e/__tests__/replace-blocks-guard.test.ts, which {DISPATCH_UI_HARNESS} runs, runs that script"),
    (f"{ENVOY}/internal/dispatch/githubapi/testdata/proxy-contract.json",
     "`packages/dispatch/e2e/__tests__/stub-recordings.test.ts#proxyContract` reads it at a new URL: the GitHub "
     "proxy's contract (its prefix, forwarded paths, workflow-runs query, error codes and trimmed fields, which "
     "githubapi/contract_test.go holds to proxy.go) that every committed GitHub entry is held to, which "
     f"{DISPATCH_UI_HARNESS} runs"),
    (".github/workflows/dispatch-unit-repeat.yaml",
     "`packages/dispatch/e2e/__tests__/unit-repeat-budgets.test.ts#each budget of the repeat workflow is exactly its rule over the measurement beside it` reads it at a new URL and holds the workflow's "
     "budgets to the measurements beside them, and `packages/dispatch/e2e/__tests__/unit-repeat.test.ts#a step the run cancels names its running row, as GitHub's runner signals it` runs the test step's own "
     f"text as GitHub's runner cancels it, and {DISPATCH_UI_HARNESS} runs both"),
    (f"{ENVOY}/scripts/lib/pg-url.sh", "`packages/dispatch/e2e/__tests__/psql-password.test.ts#../../envoy/scripts/lib/pg-url.sh` sources it, and "
                                       "`packages/dispatch/e2e/acceptance/replace-blocks.sh#pg-url.sh` does, which e2e/__tests__/replace-blocks-guard.test.ts runs; "
                                       f"{DISPATCH_UI_HARNESS} runs both"),
    (f"{ENVOY}/scripts/fixtures/pg-url.json", "`packages/dispatch/e2e/__tests__/psql-password.test.ts#corpus` reads it at a new URL"),
    ("scripts/e2e/lib/held-port.py", "`packages/dispatch/e2e/__tests__/psql-password.test.ts#serverSignIns` runs packages/dispatch/e2e/run-server.sh, "
                                     f"which holds its server's port through it (`packages/dispatch/e2e/run-server.sh#held_port`); {DISPATCH_UI_HARNESS} runs that file"),
    ("packages/envoy-client/test/fake-dispatch.ts", f"`packages/dispatch/e2e/__tests__/delivery-live-probe.test.ts#startFakeDispatch` and `packages/dispatch/e2e/__tests__/local-instance-support.test.ts#startFakeDispatch` import @legion/envoy-client/test/fake-dispatch, and {DISPATCH_UI_HARNESS} runs both"),
    (TEST_FIXTURES_SRC, f"packages/dispatch's web and e2e/__tests__ suites import @legion/test-fixtures, and {at('dispatch-ui', 'Test dispatch dashboard')} and {DISPATCH_UI_HARNESS} run them; packages/proof-editor/tests/build-upstream-tarball.test.ts imports its temporary-directories fixture, and {at('dispatch-ui', 'Test proof editor')} runs it"),
    # The census groups read files outside the two packages: the scripts group each workflow's
    # steps, each shell script of .github/scripts that a step runs and each rule of the testing
    # guide (docs/testing/*.md), and the guidance group each tracked file that names the package
    # README's path. Each file below holds a place or a citation now; the daily run of every job
    # finds a new one.
    ("docs/testing/*.md", f"`packages/dispatch/web/scripts/census/groups/scripts.ts#SHARED_GUIDE_RULES` reads each as a guide of both packages, and the commands each names are places that {CENSUS} prints"),
    (".github/workflows/ci-job-dispatch-two-builds.yaml", f"{SCRIPTS_GROUP}, which run build:web and e2e:multiprocess:run in packages/dispatch, places that {CENSUS} prints"),
    (BROWSER_NIGHTLY, f"{SCRIPTS_GROUP}, which run build:web and e2e/tools/compare-recordings.ts in packages/dispatch, places that {CENSUS} prints"),
    (DOCS_SITE, f"{SCRIPTS_GROUP}, one of which runs build:web in packages/dispatch, a place that {CENSUS} prints"),
    (".github/scripts/dispatch-browser-reading-rows.sh", f"`packages/dispatch/web/scripts/census/groups/scripts.ts#CI_SCRIPTS` holds it: dispatch-browser.yaml's step runs it, and it runs e2e/tools/leg-rows.ts, a place that {CENSUS} prints"),
    ("docs/site/src/content/docs/dispatch/running-dispatch.md", f"{CITING} cites a section of the package README, which {CENSUS} holds to that README's headings"),
    (f"{ENVOY}/cmd/dispatch/README.md", f"{CITING} cites a section of the package README, which {CENSUS} holds to that README's headings"),
    (f"{ENVOY}/deploy/compose/dispatch.acceptance.compose.yml", f"{CITING} names the package README, and {CENSUS} reads what follows the name"),
    ("docs/solutions/infra/the-postgres-18-image-mounts-its-data-one-level-up-so-move-the-mount-with-the-image-pr2364.md", f"{CITING} names the package README, and {CENSUS} reads what follows the name"),
    ("docs/superpowers/plans/2026-09-10-dispatch-proof-editor.md", f"{CITING} names the package README, and {CENSUS} reads what follows the name"),
) + envoy_client_dep("`packages/envoy-client/test/fake-dispatch.ts#DispatchServiceError` imports ../src/dispatch-http, which the two suites "
                     "above import, and `packages/dispatch/e2e/read-token-live.ts#brokerCredential` imports "
                     "@legion/envoy-client/broker-credential, so this job's program holds envoy-client's sources "
                     "(check-ts-filters.sh measures it)")
  + dispatch_api_types(DISPATCH_UI_TYPECHECK) + bun_job("dispatch-ui")
  + biome(f"{at('dispatch-ui', 'Check proof editor copies')} formats both sides of each copy with Biome")
  + bun_test_run("dispatch-ui", "Test dispatch dashboard"))
GATE = with_reads(GATE, [
    Read('packages/envoy-client/test/**', "filter dispatch_ui held packages/envoy-client/test/** by hand before the filters were computed: it selected 10 file(s) no other read of this gate declares"),
])
