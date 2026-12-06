# The mention sender's claim model (internal/dispatch/api), keyed by path as TEXT_CHECK_TESTS is:
# the search over every interleaving of the sender's own code, and the test that holds the rules
# it restates to their SQL. Both carry `//go:build !race`, since the detector slows the search
# about sevenfold, so the walk below would put them in envoy-go's plain step; they are left out of
# it because the envoy-go-claim-model job runs them by name, alone on its runner, where the search
# has every core and a deadline measured for it. They are held to the files they are about as
# TEXT_CHECK_TESTS' are, by the same three refusals.
CLAIM_MODEL_TESTS = {
    f"{ENVOY}/internal/dispatch/api/comment_mention_claim_model_search_test.go": {
        "TestTheMentionSenderClaimModel"},
    f"{ENVOY}/internal/dispatch/api/comment_mention_claim_model_sql_test.go": {
        "TestTheClaimModelsRulesAreTheSQLsRules"},
}
# The claim model's job: the mention sender's claim model and the test of the rules it restates,
# by name (CLAIM_MODEL_TESTS), the same declaration that leaves exactly those two out of envoy-go's
# plain step. A -run is outside the simple form, so the step is pinned whole. A -run moves
# no closure: the step compiles every test file of internal/dispatch/api, the source guards that
# walk the module's source among them, so this gate reads what the API's plain tests read.
CLAIM_MODEL_JOB = "envoy-go-claim-model"
CLAIM_MODEL_PACKAGE = "./internal/dispatch/api"
CLAIM_MODEL_STEP = "Search every order of the mention sender's claims"
# Twice the 19 min 18 s the step took on an ubuntu-24.04 runner at three periods; the job's
# timeout-minutes is this and ten.
CLAIM_MODEL_TIMEOUT = "40m"
CLAIM_MODEL_SCRIPT = (f"{gotestsum_prefix('claim-model', verbose=True)} -count=1 -timeout {CLAIM_MODEL_TIMEOUT} -v -run "
                      f"'^({'|'.join(sorted(name for names in CLAIM_MODEL_TESTS.values() for name in names))})$' "
                      f"{CLAIM_MODEL_PACKAGE}")
# The claim model's job: its two tests by name (CLAIM_MODEL_TESTS), pinned whole since a -run
# is outside the simple form. Its Run is the plain go test of the package, which compiles every
# test file of internal/dispatch/api whichever two the -run selects, so this gate reads what
# the API's plain tests read, the module's source that its guards walk included. The rules'
# test opens the job's Postgres; the search opens none.
GATE = gate("envoy_go_claim_model", CLAIM_MODEL_JOB, exact=[
    pinned_step(CLAIM_MODEL_JOB, CLAIM_MODEL_STEP, ENVOY, CLAIM_MODEL_SCRIPT, [
        (ENVOY, [CLAIM_MODEL_PACKAGE], f"go test -run of the sender claim model's two tests in {CLAIM_MODEL_PACKAGE}", {}),
    ]),
], reads=service_settings_reads(CLAIM_MODEL_JOB) + setup_go(CLAIM_MODEL_JOB, f"{ENVOY}/go.mod")
  + install_gotestsum(CLAIM_MODEL_JOB) + go_test_events(CLAIM_MODEL_JOB))
GATE = with_reads(GATE, [
    Read('packages/envoy/**', "filter envoy_go_claim_model held packages/envoy/** by hand before the filters were computed: it selected 1564 file(s) no other read of this gate declares", but=('**/*_test.go',)),
])
