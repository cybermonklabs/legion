# The claude_envoy filter's gate: what job claude-envoy reads.
GATE = gate("claude_envoy", "claude-envoy", runs=contract_runs(at("claude-envoy", CONTRACTS_WRITE)), reads=CLAUDE_ENVOY_JOB + reads(
    (TEST_FIXTURES_SRC, "packages/claude-envoy/tests import @legion/test-fixtures"),
) + contract_outputs(at("claude-envoy", CONTRACTS_WRITE)) + setup_go("claude-envoy", f"{ENVOY}/go.mod")
  + biome(at("claude-envoy", "Lint Claude Envoy plugin")) + bun_job("claude-envoy")
  + bun_test_run("claude-envoy", "Test Claude Envoy plugin"))
