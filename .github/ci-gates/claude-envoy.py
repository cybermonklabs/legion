# The shared CLAUDE_ENVOY_BUILD, and what only this job reads: the Claude Code its live answer test
# runs, and the fixtures and modules of its other tests. The test job runs none of them.
CLAUDE_ENVOY_JOB = CLAUDE_ENVOY_BUILD + reads(
        (".github/actions/install-claude-code/**", at("claude-envoy", "./.github/actions/install-claude-code")),
        (".claude-code-pin", "`.github/actions/install-claude-code/action.yml#pin=$(<.claude-code-pin)`, the release "
                             "`packages/claude-envoy/tests/answers-claude.test.ts#print` and `packages/claude-envoy/tests/answers-claude.test.ts#streamSession` runs"),
        ("packages/envoy-client/test/**", "`packages/claude-envoy/tests/envoy-channel-stall.test.ts#@legion/envoy-client/test/envoy-stack` and tests/agent-stream-reply-grant.test.ts import modules of that directory, `packages/claude-envoy/tests/envoy-channel-server.test.ts#keyedLayer` imports keyed-layer.ts, and tsc puts them in the claude-envoy program"),
        ("packages/pi-shared/test/image-manifest.ts", "`packages/claude-envoy/tests/legion-tool.test.ts#withImageManifest` imports it from @legion/pi-shared/test/image-manifest"),
        (f"{FIX}/daemon-api/**", "`packages/claude-envoy/tests/legion-claim.test.ts#daemonFixture`, `packages/claude-envoy/tests/legion-pane-mcp.test.ts#daemonFixture` "
                                 "and `packages/claude-envoy/tests/legion-tool.test.ts#daemonFixture` read its responses; "
                                 "`packages/claude-envoy/tests/daemon-api-version.test.ts#package.json names no daemon API contract, and the plugin speaks this tree's` "
                                 "reads released-contracts.json and lists contracts/*.json; and `packages/contracts/src/daemon-contract.ts#lastReleased` "
                                 "and `packages/contracts/src/daemon-contract.ts#entryFixtures` read and list the same two for "
                                 "`packages/contracts/src/daemon-contract.ts#daemonContract` of the committed manifest, as "
                                 "`packages/claude-envoy/src/legion-claim.ts#PLUGIN_CONTRACT` and `packages/pi-shared/src/legion-phase-ops.ts#pluginBuildOf` "
                                 "for `packages/claude-envoy/src/legion-tool.ts#BUILD` take it when a test imports them, and as the "
                                 "tests' own PLUGIN_CONTRACT takes it"),
        (f"{FIX}/envelope-without-role.json", "`packages/claude-envoy/tests/envelope-role-field.test.ts#envelopeWithoutRole` imports it"),
        ("packages/pi-shared/test/daemon-state.ts", f"{at('claude-envoy', 'Typecheck Claude Envoy plugin')}: `packages/claude-envoy/tests/legion-tool.test.ts#stateAtPhase` imports it from @legion/pi-shared/test/daemon-state, so tsc compiles it in that program"),
        (".agents/plugins/marketplace.json", "`packages/claude-envoy/tests/envoy-channel-server.test.ts#codexMarketplace` imports it"),
        (".claude-plugin/marketplace.json", "`packages/claude-envoy/tests/envoy-channel-server.test.ts#marketplace` imports it"),
        (".github/scripts/release-claude-envoy-check-packed.sh", "packages/claude-envoy/tests/packed-skills.test.ts's test \"the release's "
                                                                 "check of the packed tarball passes a listing longer than a pipe holds\" "
                                                                 "copies it into a root of its own and runs it over a long listing"),
        (".github/scripts/release-codex-envoy-check-packed.sh", "packages/claude-envoy/tests/codex-packed.test.ts's tests \"the release's "
                                                                "check passes the tarball the build packed\" and the five that refuse a "
                                                                "copy of it copy it into a root of their own and run it"),
        (".github/scripts/release-claude-envoy-manifest-repository.sh", "packages/claude-envoy/tests/release-manifest-repository.test.ts's "
                                                                        "tests \"the publishing repository's url is written into both "
                                                                        "manifests\" and \"a manifest jq cannot parse fails the step before "
                                                                        "the next manifest is written\" copy it into a root of their own and "
                                                                        "run it"),
        (".github/scripts/release-claude-envoy-version.sh", "packages/claude-envoy/tests/release-version.test.ts's tests \"the release's "
                                                            "version is written into all five manifests\" and \"a manifest jq cannot "
                                                            "parse fails the step before the next manifest is written\" copy it into a "
                                                            "root of their own and run it"),
        ("scripts/daemon-contract.sh", "packages/claude-envoy/tests/release-version.test.ts's releaseRoot copies it beside "
                                       ".github/scripts/release-claude-envoy-version.sh, which runs it in the test \"the "
                                       "release's version is written into all five manifests\""),
        (".github/scripts/repo-paths.sh", "packages/claude-envoy/tests/packed-skills.test.ts's test \"the release's check of the "
                                          "packed tarball passes a listing longer than a pipe holds\" runs it for the repository "
                                          "url, and copies it beside the release's check, which runs it, and release-manifest-repository.test.ts "
                                          "and codex-packed.test.ts copy it beside the scripts that run it"),
        (".github/actions/private-names-packed-plugin/**",
         at("private-names", "./.github/actions/private-names-packed-plugin", job_file("claude-envoy"))),
        (".github/scripts/check-private-names.sh", ".github/actions/private-names-packed-plugin/action.yml runs it, "
                                                   "called by " + at("private-names", "./.github/actions/private-names-packed-plugin",
                                                                     job_file("claude-envoy"))),
        (f"{FIX}/session-grant.json", "packages/claude-envoy/tests/agent-stream-reply-grant.test.ts runs sessionGrantConfig, and "
                                      "`packages/envoy-client/test/nats-server.ts#sessionGrantConfig` and `packages/envoy-client/test/nats-server.ts#sessionGrantFixture` builds that grant "
                                      "from this file, which it imports as sessionGrantFixture"),
)
# The claude_envoy filter's gate: what job claude-envoy reads.
PROGRAMS = [
    ("claude_envoy", "packages/claude-envoy",
     "ci-job-claude-envoy.yaml's claude-envoy job: Typecheck Claude Envoy plugin"),
]

BUN_INSTALL_STEP = "Run bun install --frozen-lockfile"

GATE = gate("claude_envoy", "claude-envoy", reads=CLAUDE_ENVOY_JOB + reads(
    (".github/actions/pull-test-images/**", at("claude-envoy", "Pre-pull the NATS image the reply-grant row runs")),
    # install-zsh sources .github/scripts/ci-tools.sh, which bun_job already lists.
    (".github/actions/install-zsh/**", at("claude-envoy", "Install zsh")),
    (".github/scripts/install-frozen-bun.sh", at("claude-envoy", BUN_INSTALL_STEP)),
    (TEST_FIXTURES_SRC, "packages/claude-envoy/tests import @legion/test-fixtures"),
) + dispatch_api_types(at("claude-envoy", "Typecheck Claude Envoy plugin"))
  + biome(at("claude-envoy", "Lint Claude Envoy plugin"))
  + bun_job("claude-envoy", install_step=BUN_INSTALL_STEP)
  + bun_test_run("claude-envoy", "Test Claude Envoy plugin"))
