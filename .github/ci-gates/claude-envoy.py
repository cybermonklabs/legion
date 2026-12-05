# The claude_envoy filter's gate: what job claude-envoy reads.
GATE = gate("claude_envoy", "claude-envoy", reads=CLAUDE_ENVOY_JOB + reads(
    (TEST_FIXTURES_SRC, "packages/claude-envoy/tests import @legion/test-fixtures"),
    (f"{FIX}/daemon-api/task-dirs.json", "packages/claude-envoy/tests/legion-tool.test.ts reads the daemon's task directory fixture"),
) + dispatch_api_types(at("claude-envoy", "Typecheck Claude Envoy plugin"))
  + biome(at("claude-envoy", "Lint Claude Envoy plugin")) + bun_job("claude-envoy")
  + bun_test_run("claude-envoy", "Test Claude Envoy plugin"))
