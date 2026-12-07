GATE = gate("contracts_package", "contracts", step="Typecheck contracts",
            runs=contract_runs(at("contracts", CONTRACTS_WRITE))
            + [fixture_contract_run("packages/contracts/scripts/contracts-ajv.test.ts and "
                                    f"contracts-gotypes.test.ts in {at('contracts', 'Test contracts')}")],
            reads=contracts_package_reads())
