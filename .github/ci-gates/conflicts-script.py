# The conflicts_script filter's gate: what job conflicts-script reads. Its tests run with `bun test`
# at the root, whose bunfig.toml names the stamp preload, so the job runs `bun run contracts` first.
GATE = gate("conflicts_script", "conflicts-script", runs=contract_runs(at("conflicts-script", CONTRACTS_WRITE)), reads=reads(
    ("scripts/conflicts/**", f"{at('conflicts-script', 'Lint the conflict measurement script')}, typecheck (tsc -p scripts/conflicts) "
                             "and test (__tests__/ and __fixtures__/); its modules import only one another, node: and bun:"),
) + contract_outputs(at("conflicts-script", CONTRACTS_WRITE)) + setup_go("conflicts-script", f"{ENVOY}/go.mod")
  + biome(at("conflicts-script", "Lint the conflict measurement script")) + bun_job("conflicts-script")
  + bun_test_run("conflicts-script", "Test the conflict measurement script"))
