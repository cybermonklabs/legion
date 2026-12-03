# The daemon_contract_convert_test filter's gate: what job test reads. The harness sources no
# test-lib.sh: it makes branches from a commit before dispatch://INFRA-1569's cutover in worktrees
# of the checkout and converts them against HEAD. Its filter is the convert script, its test and
# the entry files the conversion writes against (row 9.7 of dispatch://INFRA-3411's test-value
# list).
GATE = harness("daemon_contract_convert_test",
               "Test the conversion of a daemon contract branch made before the cutover (scratch worktrees)",
               "scripts/daemon-contract-convert.test.sh", [
    ("scripts/daemon-contract-convert.sh", "the script under test"),
    (f"{DAEMON}/internal/api/contracts.go", "registerEntry, which the entry file the conversion writes calls"),
    (f"{DAEMON}/internal/api/entry_fixtures_test.go", "TestEntryFixtures, whose -update writes the converted entry's fixture"),
    (f"{DAEMON}/internal/api/contracts_test.go", "TestNoFrozenRowNamesAnEntry, which the harness runs over the converted branch"),
], lib=False)
