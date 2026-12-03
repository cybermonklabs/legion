# The claude_envoy filter's gate: what job claude-envoy reads. The Codex CLI's install and the run
# of tests/codex-real.test.ts have a gate of their own (claude-envoy.codex_real.py), and this
# filter takes its reads too.
GATE = gate("claude_envoy", "claude-envoy", reads=CLAUDE_ENVOY_JOB + reads(
    (TEST_FIXTURES_SRC, "packages/claude-envoy/tests import @legion/test-fixtures"),
) + dispatch_api_types(at("claude-envoy", "Typecheck Claude Envoy plugin"))
  + biome(at("claude-envoy", "Lint Claude Envoy plugin")) + bun_job("claude-envoy")
  + bun_test_run("claude-envoy", "Test Claude Envoy plugin"))
