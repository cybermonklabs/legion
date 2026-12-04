# Job contracts of ci-job-contracts.yaml - the package's own type check, tests and build - behind
# a gate of its own, so a change only the check job reads (the Dispatch server's Go, a workflow, a
# path the register names) runs the check job alone. The job's if: and its type check step's read
# the input contracts_package, which ci.yaml's contracts job passes from this filter; the
# contracts gate, which starts the file, reads all of these too.
GATE = gate("contracts_package", "contracts", step="Typecheck contracts", reads=contracts_package_reads())
