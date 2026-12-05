# The claude-envoy job's run of tests/codex-real.test.ts and the install of the Codex CLI it runs,
# gated on a filter of their own: the test builds the Codex plugin from this tree and runs the
# pinned Codex binary on it, which can fail for a real reason only when the test, what it imports,
# the build it runs or the pinned release changes, and the two steps cost each run of the job
# about 1 s and 5.6 s (every-job run 46932617460, job 143647060595). The job's own filter takes
# this gate's reads too, as it takes every step gate's reads (ci_filter_coverage.gate_read_sets):
# a job's `if:` may test one changes output only, so without them a change to .codex-pin alone
# selected no job and this step - the one check that change is about - ran nowhere.
CODEX_REAL_STEP = "Test the Codex plugin on the pinned Codex CLI"
BUN_INSTALL_STEP = "Run bun install --frozen-lockfile"
CODEX_REAL_AT = at("claude-envoy", CODEX_REAL_STEP)
CODEX_BUILD = (f"{CODEX_REAL_AT}: `packages/claude-envoy/tests/codex-real.test.ts#build` runs scripts/build.ts "
               "--codex-out, which builds the Codex plugin the test installs")
GATE = gate("codex_real", "claude-envoy", step=CODEX_REAL_STEP, reads=reads(
    ("packages/claude-envoy/tests/codex-real.test.ts", f"{CODEX_REAL_AT} runs it"),
    ("packages/claude-envoy/tests/no-transpiler-cache-preload.ts",
     f"{CODEX_REAL_AT}: `packages/claude-envoy/bunfig.toml#preload` preloads it into every bun test of the package"),
    ("packages/claude-envoy/tests/transpiler-cache.ts",
     "`packages/claude-envoy/tests/no-transpiler-cache-preload.ts#NO_TRANSPILER_CACHE` is imported from it"),
    (TEST_FIXTURES_SRC, "`packages/claude-envoy/tests/codex-real.test.ts#requireOrSkip` and "
                        "`packages/claude-envoy/tests/codex-real.test.ts#temporaryDirectory` are imported from "
                        "@legion/test-fixtures"),
    (CONTRACTS_SRC, "`packages/claude-envoy/bunfig.toml#preload` preloads ../contracts/src/held-secrets-test-preload.ts, "
                    "`packages/claude-envoy/scripts/build.ts#daemonContract` is imported from "
                    f"@legion/contracts/daemon-contract, and {CODEX_BUILD}, whose bundles import @legion/contracts"),
    ("packages/envoy-client/bin/dispatch.ts",
     f"{CODEX_BUILD}: `packages/claude-envoy/scripts/build.ts#BUNDLE_ENTRYPOINTS` bundles dispatch from it"),
    ("packages/pi-shared/src/**", f"{CODEX_BUILD}, whose bundles import @legion/pi-shared/* "
                                  "(`packages/claude-envoy/src/envoy-channel-server.ts#@legion/pi-shared/handoff-record`)"),
    ("scripts/third-party-notices.ts", "`packages/claude-envoy/scripts/build.ts#thirdPartyNotices` imports it"),
    ("skills/**", f"{CODEX_BUILD}: `packages/claude-envoy/scripts/build.ts#buildCodexPlugin` copies each link of "
                  "packages/claude-envoy/skills, which points into ../../../skills, as the files it points at"),
    (".bun-version", "`packages/claude-envoy/scripts/build.ts#pinnedBunVersion` reads the Bun pin"),
    (f"{FIX}/daemon-api/**", "`packages/claude-envoy/scripts/build.ts#pluginManifest` writes this tree's contract into "
                             "the manifest the bundles inline, which `packages/contracts/src/daemon-contract.ts#lastReleased` "
                             "and `packages/contracts/src/daemon-contract.ts#entryFixtures` read from this directory"),
) + [
    Read("packages/claude-envoy/**",
         f"{CODEX_BUILD}: it bundles `packages/claude-envoy/scripts/build.ts#BUNDLE_ENTRYPOINTS` with the package's "
         "sources and copies `packages/claude-envoy/scripts/build.ts#CODEX_SOURCES` out of codex/, the test imports "
         "src/codex/, and bun test reads bunfig.toml and tsconfig.json. The tests, the changelog fragments and the "
         "guides are left out, as scripts/build-inputs.txt leaves them out of the build's inputs; the test's own "
         "files are named above",
         but=("packages/claude-envoy/tests/**", "packages/claude-envoy/.changes/**", "packages/claude-envoy/CHANGELOG.md",
              "packages/claude-envoy/AGENTS.md", "packages/claude-envoy/README.md")),
] + envoy_client_dep(f"{CODEX_BUILD}, whose bundles import @legion/envoy-client/* "
                     "(`packages/claude-envoy/src/envoy-channel-server.ts#@legion/envoy-client/transport`)")
  + install_codex("claude-envoy", "whose native binary `packages/claude-envoy/tests/codex-real.test.ts#codex` names")
  + bun_job("claude-envoy", install_step=BUN_INSTALL_STEP)
  + reads((".github/scripts/install-frozen-bun.sh", at("claude-envoy", BUN_INSTALL_STEP)))
  + bun_test_run("claude-envoy", CODEX_REAL_STEP))
