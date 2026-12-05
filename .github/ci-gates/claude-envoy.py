# The claude_envoy filter's gate: what job claude-envoy reads.
GATE = gate("claude_envoy", "claude-envoy", reads=CLAUDE_ENVOY_JOB + reads(
    (TEST_FIXTURES_SRC, "packages/claude-envoy/tests import @legion/test-fixtures"),
) + dispatch_api_types(at("claude-envoy", "Typecheck Claude Envoy plugin"))
  + biome(at("claude-envoy", "Lint Claude Envoy plugin"))
  + bun_job("claude-envoy")
  + pull_test_images(at("claude-envoy", "Pre-pull the NATS image the reply-grant row runs"))
  + install_noble_packages("zsh", at("claude-envoy", "Install zsh"))
  + bun_test_run("claude-envoy", "Test Claude Envoy plugin"))
