// Package mergebot holds the JSON shapes of what Dispatch answers of the merge bot. Its database holds
// rows in the shapes BuildObjectRef, BuildContainerEnd, BaseRun and BuildTargetReportBatch, so a member
// that changes its JSON name there is lost in the rows already stored.
package mergebot

import "time"

type MergeBotShadowV2 struct {
	Groups      []MergeBotGroupV2            `json:"groups" nullable:"false"`
	QueueReads  []MergeBotQueueReadV2        `json:"queue_reads" nullable:"false"`
	Outcomes    []MergeBotOutcomeV2          `json:"outcomes" nullable:"false"`
	Runs        []MergeBotShadowRunV2        `json:"runs" nullable:"false"`
	BotRuns     []MergeBotRunV2              `json:"bot_runs" nullable:"false"`
	Failures    []MergeBotShadowFailureV2    `json:"failures" nullable:"false"`
	Diagnostics []MergeBotShadowDiagnosticV2 `json:"diagnostics" nullable:"false"`
}

type MergeBotGroupV2 struct {
	ID        string              `json:"id"`
	PassAt    time.Time           `json:"pass_at"`
	Judgement int64               `json:"judgement"`
	BaseSHA   string              `json:"base_sha"`
	Members   []MergeBotMemberV2  `json:"members" nullable:"false"`
	Size      int                 `json:"size"`
	LeftOut   []MergeBotLeftOutV2 `json:"left_out" nullable:"false"`
	Mode      string              `json:"mode"`
	Waits     *string             `json:"waits" enum:"ruleset_not_cut_over"`
}

type MergeBotMemberV2 struct {
	Number int            `json:"number"`
	Head   string         `json:"head"`
	Rank   MergeBotRankV2 `json:"rank"`
}

type MergeBotRankV2 struct {
	Known            bool              `json:"known"`
	Unread           string            `json:"unread"`
	HasIssue         bool              `json:"has_issue"`
	IssueKey         string            `json:"issue_key"`
	Project          string            `json:"project"`
	ResolvedPriority *int              `json:"resolved_priority"`
	BoardRank        string            `json:"board_rank"`
	Ranked           *MergeBotRankedV2 `json:"ranked"`
}

type MergeBotRankedV2 struct {
	Own       MergeBotRankBaseV2 `json:"own"`
	Effective MergeBotRankBaseV2 `json:"effective"`
}

type MergeBotRankBaseV2 struct {
	Issue     string    `json:"issue"`
	Project   string    `json:"project"`
	Board     string    `json:"board"`
	CreatedAt time.Time `json:"created_at"`
}

type MergeBotLeftOutV2 struct {
	Number       int            `json:"number"`
	Head         string         `json:"head"`
	Rank         MergeBotRankV2 `json:"rank"`
	Reason       string         `json:"reason" enum:"not_approved,ci_ok_not_passed,check_not_passed,not_mergeable,held,draft,from_fork,dispatch_claim_unknown_issue,issue_results_not_passed,issue_acceptance_not_passed,design_gate_not_open,beyond_size,waits_for_layer,stack_not_proven,waits_for_cap,not_judged,fact_not_read,left_staging,cooling_down"`
	Check        string         `json:"check"`
	Behind       int            `json:"behind"`
	Fact         string         `json:"fact"`
	OwnReadiness string         `json:"own_readiness,omitempty"`
}

type MergeBotQueueReadV2 struct {
	ReadAt time.Time              `json:"read_at"`
	Groups []MergeBotQueueGroupV2 `json:"groups" nullable:"false"`
}

type MergeBotQueueGroupV2 struct {
	GroupSHA string                 `json:"group_sha"`
	Entries  []MergeBotQueueEntryV2 `json:"entries" nullable:"false"`
}

type MergeBotQueueEntryV2 struct {
	Number   int    `json:"number"`
	Head     string `json:"head"`
	Position int    `json:"position"`
}

type MergeBotOutcomeV2 struct {
	Number   int       `json:"number"`
	Head     string    `json:"head"`
	Kind     string    `json:"kind" enum:"landed,left_own_failure,left_other"`
	EndedAt  time.Time `json:"ended_at"`
	GroupSHA *string   `json:"group_sha"`
	GroupID  *string   `json:"group_id"`
	Run      *int64    `json:"run"`
	Test     *string   `json:"test"`
}

type MergeBotRunV2 struct {
	ID         int64     `json:"id"`
	Attempt    *int      `json:"attempt"`
	HeadSHA    string    `json:"head_sha"`
	HeadBranch string    `json:"head_branch"`
	CreatedAt  time.Time `json:"created_at"`
	StartedAt  time.Time `json:"started_at"`
	Status     string    `json:"status"`
	Conclusion *string   `json:"conclusion"`
	URL        string    `json:"url"`
}

type MergeBotShadowRunV2 struct {
	MergeBotRunV2 `dispatch:"private"`

	Members       []MergeBotShadowMemberV2     `json:"members"`
	MembersReadAt *time.Time                   `json:"members_read_at"`
	BotGroup      *string                      `json:"bot_group"`
	Cause         *MergeBotShadowCauseV2       `json:"cause"`
	BotGroupAt    *time.Time                   `json:"bot_group_at"`
	BotMembers    []int                        `json:"bot_members"`
	BotVerdict    string                       `json:"bot_verdict" enum:"lands,leaves,splits,runs_again,unknown,not_tested"`
	Differences   []MergeBotShadowDifferenceV2 `json:"differences" nullable:"false"`
}

type MergeBotShadowMemberV2 struct {
	Number   int                `json:"number"`
	Head     string             `json:"head"`
	Position int                `json:"position"`
	Outcome  *MergeBotOutcomeV2 `json:"outcome"`
}

type MergeBotShadowCauseV2 struct {
	Known     bool     `json:"known"`
	Verdict   string   `json:"verdict" enum:"lands,leaves,splits,runs_again,unknown"`
	Named     []int    `json:"named" nullable:"false"`
	Tests     []string `json:"tests" nullable:"false"`
	Cancelled bool     `json:"cancelled"`
}

type MergeBotShadowDifferenceV2 struct {
	Kind   string `json:"kind" enum:"github_only,bot_only,head,order,outcome,unknown"`
	Number int    `json:"number"`
	GitHub string `json:"github"`
	Bot    string `json:"bot"`
	Reason string `json:"reason"`
}

type MergeBotShadowFailureV2 struct {
	Kind   string `json:"kind" enum:"no_group,no_run,memberships_unknown,bot_ran_ci,day_not_over,stage_day"`
	Detail string `json:"detail"`
}

type MergeBotShadowDiagnosticV2 struct {
	Kind   string `json:"kind" enum:"groups_not_tested,no_known_cause"`
	Detail string `json:"detail"`
}
