# Job contracts of ci-job-contracts.yaml - the package's own type check, tests and build - behind
# a gate of its own, so a change only the check job reads (a workflow, a path the register names)
# runs the check job alone. Each of the job's package scripts runs `bun run contracts` first, so
# the job reads the Dispatch server's Go too (contract_runs). The job's if: and its type check
# step's read the input contracts_package, which ci.yaml's contracts job passes from this filter;
# the contracts gate, which starts the file, reads all of these too.
GATE = gate("contracts_package", "contracts", step="Typecheck contracts",
            runs=contract_runs(at("contracts", CONTRACTS_WRITE)), reads=contracts_package_reads())
