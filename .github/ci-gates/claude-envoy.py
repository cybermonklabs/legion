# The claude_envoy filter's gate: what job claude-envoy reads.
BUN_INSTALL_STEP = "Run bun install --frozen-lockfile"

GATE = gate("claude_envoy", "claude-envoy", reads=CLAUDE_ENVOY_JOB + reads(
    (".github/actions/pull-test-images/**", at("claude-envoy", "Pre-pull the NATS image the reply-grant row runs")),
    # install-zsh sources .github/scripts/ci-tools.sh, which bun_job already lists.
    (".github/actions/install-zsh/**", at("claude-envoy", "Install zsh")),
    (".github/scripts/install-frozen-bun.sh", at("claude-envoy", BUN_INSTALL_STEP)),
    (TEST_FIXTURES_SRC, "packages/claude-envoy/tests import @legion/test-fixtures"),
    (f"{FIX}/command-reply-outcomes.json", "`packages/claude-envoy/tests/mod-link.test.ts#commandReplies` and `packages/claude-envoy/tests/user-turn-router.test.ts#commandReplies` read it"),
    ("packages/pi-shared/test/attempt-orders.ts", f"{at('claude-envoy', 'Test Claude Envoy plugin')} runs the cell covers of "
                                                  "`packages/claude-envoy/tests/attempt-orders-claude.test.ts#cellCover` and "
                                                  "`packages/claude-envoy/tests/attempt-orders-codex.test.ts#cellCover`, imported from "
                                                  "@legion/pi-shared/test/attempt-orders, which the typecheck compiles too"),
    ("packages/pi-shared/test/attempt-order-shards.ts", f"{at('claude-envoy', 'Typecheck Claude Envoy plugin')} compiles "
                                                        "`packages/claude-envoy/tests/attempt-orders-claude-transitions.ts#shardPlan`'s "
                                                        "import of it from @legion/pi-shared/test/attempt-order-shards"),
) + dispatch_api_types(at("claude-envoy", "Typecheck Claude Envoy plugin"))
  + biome(at("claude-envoy", "Lint Claude Envoy plugin"))
  + bun_job("claude-envoy", install_step=BUN_INSTALL_STEP)
  + bun_test_run("claude-envoy", "Test Claude Envoy plugin"))
