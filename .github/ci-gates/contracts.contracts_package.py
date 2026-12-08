GATE = gate("contracts_package", "contracts", step="Typecheck contracts",
            runs=contract_runs(at("contracts", CONTRACTS_WRITE))
            + [fixture_contract_run("packages/contracts/scripts/contracts-ajv.test.ts and "
                                    f"contracts-gotypes.test.ts in {at('contracts', 'Test contracts')}")],
            reads=contracts_package_reads() + reads(
                ("scripts/contracts-replay.test.ts", f"{at('contracts', 'Typecheck contracts')}: packages/contracts/tsconfig.json includes the replay command rows"),
                ("packages/envoy/contracttest/testdata/register/**", f"{at('contracts', 'Test contracts')}: contracts-ajv.test.ts and contracts-gotypes.test.ts load the fixture register, including the replay entry and its named pin file"),
            ))
