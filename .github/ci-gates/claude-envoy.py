# The claude_envoy filter's gate: what job claude-envoy reads.
BUN_INSTALL_STEP = "Run bun install --frozen-lockfile"

GATE = gate("claude_envoy", "claude-envoy", reads=CLAUDE_ENVOY_JOB + reads(
    (".github/actions/pull-test-images/**", at("claude-envoy", "Pre-pull the NATS image the reply-grant row runs")),
    # install-zsh sources .github/scripts/ci-tools.sh, which bun_job already lists.
    (".github/actions/install-zsh/**", at("claude-envoy", "Install zsh")),
    (".github/scripts/install-frozen-bun.sh", at("claude-envoy", BUN_INSTALL_STEP)),
    (TEST_FIXTURES_SRC, "packages/claude-envoy/tests import @legion/test-fixtures"),
    ("packages/contracts/testdata/approval-readers.json", "`packages/envoy-client/test/approval-readers.ts#deployedApprovalReaders` reads the approval reader inventory for "
                                                          "`packages/claude-envoy/tests/approval-readers.test.ts#every deployed claude-envoy file that parses the approval shapes is an inventory entry's`, "
                                                          "which scans claude-envoy/src"),
) + dispatch_api_types(at("claude-envoy", "Typecheck Claude Envoy plugin"))
  + biome(at("claude-envoy", "Lint Claude Envoy plugin"))
  + bun_job("claude-envoy", install_step=BUN_INSTALL_STEP)
  + bun_test_run("claude-envoy", "Test Claude Envoy plugin"))
