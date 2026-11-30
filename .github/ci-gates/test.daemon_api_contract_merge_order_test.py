# The daemon_api_contract_merge_order_test filter's gate: what job test reads. The harness sources
# no test-lib.sh: it copies HEAD's tree into a scratch repository, writes an entry on each of two
# branches, merges them in both orders and runs internal/api's tests, the contract check and
# `legion version --contracts` over each merge. Its filter is the entry scheme alone (row 9.6 of
# dispatch://INFRA-3411's test-value list): only an edit of how an entry is written, ranked,
# registered or checked can make two entries' merge conflict or renumber, and daemon-go runs
# internal/api's tests on every other change of their closure. The step's Postgres is the
# ci-postgres action's, which a step of its own starts behind this filter.
GATE = harness("daemon_api_contract_merge_order_test",
               "Test two daemon API contract entries merging in either order (a scratch repository)",
               f"{SCRIPTS}/daemon-api-contract-merge-order.test.sh", [
    ("scripts/daemon-contract-entry.sh", "the entry script, which writes each branch's entry file"),
    ("scripts/daemon-contract-order.sh", "the merge order of the entry scheme, which ranks the entries whose numbers "
                                         "the merges must leave as they were"),
    ("scripts/daemon-contract.sh", "the base's contract number, which the harness reads with it"),
    (f"{SCRIPTS}/check-daemon-api-contract.sh", "the contract check, which the harness runs against the base over each merge"),
    (f"{DAEMON}/internal/api/contracts.go", "registerEntry, which each entry file's registration calls"),
    (f"{DAEMON}/internal/api/entry_fixtures_test.go", "TestEntryFixtures, whose -update writes each entry's fixture"),
    (f"{DAEMON}/internal/api/contracts_test.go", "the entry rules internal/api's tests hold each merge to"),
    (".github/actions/ci-postgres/**", f"{at('test', './.github/actions/ci-postgres')} starts the Postgres the harness's "
                                       "internal/api tests clone their databases from"),
    (SERVICE_SETTINGS, f"{at('test', SERVICE_SETTINGS_STEP, CI_POSTGRES)} runs it"),
], lib=False)
