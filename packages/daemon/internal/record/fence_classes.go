package record

// FenceClass is how the write fence finds the tree a row of a table belongs to: the store's
// trigger function legion_tree_fence, which a table's <table>_tree_fence trigger calls with Kind
// and Columns as its arguments, refuses (SQLSTATE LGT01) a row that a transaction holding tree
// keys writes outside the trees it holds. Kind is one of:
//
//   - "tree": Columns[0] holds the tree's root;
//   - "issue": Columns[0] holds an issue's key, whose record names its tree;
//   - "claim": Columns[0] holds a claim's token, whose claim names its tree;
//   - "pull_request": Columns holds a repository and a number, whose recorded pull request names
//     its issue, whose record names its tree;
//   - "exclusive": a row of no one tree, which only a transaction that holds the project barrier
//     exclusive writes;
//   - "open": a table with no trigger, whose rows each write keeps by a row-level rule of its own.
//
// An outbox row of a state kind (state_change, state_admission, state_boot) is a row of no tree,
// which every transaction may write: the trigger function passes it. So does the insert of the
// project's own controller notice of a kill of one of the controller's programs (kind
// controller_notice, its issue the project's key, its payload's kind memory-guard-kill), which no
// fact folds into another, though not an update or a delete of it; every fold of controller
// notices reads them under the exclusive barrier
// (ControllerNoticePending).
type FenceClass struct {
	Kind    string
	Columns []string
}

// FenceClasses is each table of the store by its fence class. Every table has one, and the store's
// fence triggers are exactly those of the tables not in the open class (record's fence tests).
var FenceClasses = map[string]FenceClass{
	"issues":                    {Kind: "tree", Columns: []string{"tree"}},
	"claims":                    {Kind: "tree", Columns: []string{"tree"}},
	"tree_lifecycles":           {Kind: "tree", Columns: []string{"tree"}},
	"handovers":                 {Kind: "tree", Columns: []string{"tree"}},
	"children_first_notices":    {Kind: "tree", Columns: []string{"tree"}},
	"architect_stalled_notices": {Kind: "tree", Columns: []string{"tree"}},
	"run_retros":                {Kind: "tree", Columns: []string{"tree"}},
	"step_starts_rollback":      {Kind: "tree", Columns: []string{"tree"}},

	"branch_refusals": {Kind: "issue", Columns: []string{"issue"}},
	// production_checks keeps a tree column that a move leaves stale, so the fence reads its issue.
	"production_checks":                {Kind: "issue", Columns: []string{"issue"}},
	"child_release_retries":            {Kind: "issue", Columns: []string{"issue"}},
	"cleared_pull_requests":            {Kind: "issue", Columns: []string{"issue"}},
	"close_reads":                      {Kind: "issue", Columns: []string{"issue"}},
	"defects":                          {Kind: "issue", Columns: []string{"issue"}},
	"design_gates":                     {Kind: "issue", Columns: []string{"issue"}},
	"design_news_inherited":            {Kind: "issue", Columns: []string{"issue"}},
	"design_news_told":                 {Kind: "issue", Columns: []string{"issue"}},
	"handed_over_roots":                {Kind: "issue", Columns: []string{"issue"}},
	"idle_release_declines":            {Kind: "issue", Columns: []string{"issue"}},
	"issue_holds":                      {Kind: "issue", Columns: []string{"issue"}},
	"issue_plans":                      {Kind: "issue", Columns: []string{"issue"}},
	"issue_pod_disks":                  {Kind: "issue", Columns: []string{"issue"}},
	"issue_releases":                   {Kind: "issue", Columns: []string{"issue"}},
	"outbox":                           {Kind: "issue", Columns: []string{"issue"}},
	"parked_decisions":                 {Kind: "issue", Columns: []string{"issue"}},
	"phases":                           {Kind: "issue", Columns: []string{"issue"}},
	"plan_branches":                    {Kind: "issue", Columns: []string{"issue"}},
	"plan_key_names":                   {Kind: "issue", Columns: []string{"issue"}},
	"plan_roles":                       {Kind: "issue", Columns: []string{"issue"}},
	"plan_steps":                       {Kind: "issue", Columns: []string{"issue"}},
	"plan_tasks":                       {Kind: "issue", Columns: []string{"issue"}},
	"pod_holds":                        {Kind: "issue", Columns: []string{"issue"}},
	"pod_release_give_ups":             {Kind: "issue", Columns: []string{"issue"}},
	"pod_releases":                     {Kind: "issue", Columns: []string{"issue"}},
	"pod_replacements":                 {Kind: "issue", Columns: []string{"issue"}},
	"pod_resumes":                      {Kind: "issue", Columns: []string{"issue"}},
	"pod_volume_notices":               {Kind: "issue", Columns: []string{"issue"}},
	"pod_wake_backstops":               {Kind: "issue", Columns: []string{"issue"}},
	"project_pause_pod_holds":          {Kind: "issue", Columns: []string{"issue"}},
	"project_pause_stops":              {Kind: "issue", Columns: []string{"issue"}},
	"published_controller_notices":     {Kind: "issue", Columns: []string{"issue"}},
	"pull_request_links":               {Kind: "issue", Columns: []string{"issue"}},
	"pull_requests":                    {Kind: "issue", Columns: []string{"issue"}},
	"readmitted_approvals":             {Kind: "issue", Columns: []string{"issue"}},
	"repo_notes":                       {Kind: "issue", Columns: []string{"issue"}},
	"root_asks":                        {Kind: "issue", Columns: []string{"issue"}},
	"slot_waits":                       {Kind: "issue", Columns: []string{"issue"}},
	"status_write_ids":                 {Kind: "issue", Columns: []string{"issue"}},
	"step_sign_offs":                   {Kind: "issue", Columns: []string{"issue"}},
	"step_starts":                      {Kind: "issue", Columns: []string{"issue"}},
	"task_attestations":                {Kind: "issue", Columns: []string{"issue"}},
	"workspace_no_reader_observations": {Kind: "issue", Columns: []string{"issue"}},
	"workspace_release_confirmations":  {Kind: "issue", Columns: []string{"issue"}},
	"experiment_assignments":           {Kind: "issue", Columns: []string{"issue_key"}},

	"claim_capabilities":      {Kind: "claim", Columns: []string{"claim_token"}},
	"claim_launches":          {Kind: "claim", Columns: []string{"claim"}},
	"claim_sessions":          {Kind: "claim", Columns: []string{"claim"}},
	"pending_task_deliveries": {Kind: "claim", Columns: []string{"claim_token"}},
	"fleet_alert_lines":       {Kind: "claim", Columns: []string{"claim_token"}},

	"pull_request_settled_heads": {Kind: "pull_request", Columns: []string{"repo", "number"}},

	"slots":                     {Kind: "exclusive"},
	"controllers":               {Kind: "exclusive"},
	"daemon_boot":               {Kind: "exclusive"},
	"dispatch_issue_refills":    {Kind: "exclusive"},
	"project_pauses":            {Kind: "exclusive"},
	"project_p0_bound_changes":  {Kind: "exclusive"},
	"state_admission_blocks":    {Kind: "exclusive"},
	"design_changes":            {Kind: "exclusive"},
	"design_history_unread":     {Kind: "exclusive"},
	"design_gate_verdict_boots": {Kind: "exclusive"},

	"processed_events":   {Kind: "open"},
	"dispatch_issues":    {Kind: "open"},
	"dispatch_claims":    {Kind: "open"},
	"intake_failures":    {Kind: "open"},
	"state_publication":  {Kind: "open"},
	"admission_rank":     {Kind: "open"},
	"schema_version":     {Kind: "open"},
	"consumer_positions": {Kind: "open"},
	// The project's last ready report of the Envoy listener: its one reader takes no barrier, and
	// each write keeps the row by its greatest() upsert whatever the order of two reports, so a
	// ready report writes it under no tree (store's 20261214060131_tree_locks).
	"listener_reports": {Kind: "open"},
}
