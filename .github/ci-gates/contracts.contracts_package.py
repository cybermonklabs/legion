GATE = gate("contracts_package", "contracts", step="Typecheck contracts",
            runs=contract_runs(at("contracts", CONTRACTS_WRITE)), reads=contracts_package_reads())
