# A `legion gh` test that spends a session's REST budget

`legion gh` charges each REST call to api.github.com to the session's budget of the UTC hour the call starts in, and each UTC hour starts a new budget (`ghBudget.reserve` in `packages/daemon/cmd/legion/gh_budget.go`).
So a test on the real clock whose claim needs two budgeted calls in one budget, such as a refusal once the budget is spent, fails for the hour alone when its calls fall on both sides of an hour's start.
`TestTheGuardReadsTheVisibilityOverGraphQLPastTheBudget` failed so twice in daemon-go leg 1 of cybermonklabs/legion#6964 at `f3c42f66`, in two runs that crossed 19:00:00Z: its second call found a new budget, and the guard read the visibility over REST rather than GraphQL.

- Such a test makes its calls and its checks through `ghBudgetWithinOneHour` (`packages/daemon/cmd/legion/gh_budget_test.go`).
  The attempt it is given makes the calls in a rig of its own and returns the checks, which run only for an attempt that began and ended in one UTC hour.
  An attempt across an hour's start runs once more, in a new rig; a test takes far less than an hour, so the second attempt stays within one.

- A test of the hour's change itself sets the budget's clock instead (`ghBudgetRig` in `gh_budget_state_test.go`).
