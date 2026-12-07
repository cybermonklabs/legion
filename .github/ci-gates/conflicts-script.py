# The conflicts_script filter's gate: what job conflicts-script reads.
GATE = gate("conflicts_script", "conflicts-script", reads=reads(
    ("scripts/conflicts/**", f"{at('conflicts-script', 'Lint the conflict measurement script')}, typecheck (tsc -p scripts/conflicts) "
                             "and test (__tests__/ and __fixtures__/); its modules import one another, node: and bun:, "
                             "and its analyse test @legion/test-fixtures"),
    (TEST_FIXTURES_SRC, "scripts/conflicts/__tests__/analyse.test.ts imports @legion/test-fixtures/version-control-tools"),
) + biome(at("conflicts-script", "Lint the conflict measurement script")) + bun_job("conflicts-script")
  + bun_test_run("conflicts-script", "Test the conflict measurement script"))
