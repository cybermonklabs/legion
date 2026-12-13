package ghconfig

// SessionRESTBudgetVariable is the runtime-owned environment variable that gives each role
// github_session_rest_budget. An operator-run controller receives no daemon setting and uses
// DefaultSessionRESTBudget when this variable is unset.
const SessionRESTBudgetVariable = "LEGION_GH_SESSION_REST_BUDGET"

// DefaultSessionRESTBudget is the hourly REST allowance for one agent session. The busiest
// measured session-hour made 455 gh commands, about 1,140 REST requests at the measured factor
// of 2.5 requests per command; 1,500 leaves a third more for loops, pages and guard reads.
const DefaultSessionRESTBudget = 1500
