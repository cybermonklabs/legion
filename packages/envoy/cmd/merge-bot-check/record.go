package main

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// Records preserve the API facts and downloaded files, not a precomputed verdict.
// A live collection and --from-file use these same types.
type workflowRun struct {
	ID             int64     `json:"id"`
	Event          string    `json:"event"`
	HeadBranch     string    `json:"head_branch"`
	HeadSHA        string    `json:"head_sha"`
	Attempt        int       `json:"run_attempt"`
	Status         string    `json:"status"`
	Conclusion     string    `json:"conclusion"`
	Path           string    `json:"path"`
	DisplayTitle   string    `json:"display_title"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	HeadRepository struct {
		FullName string `json:"full_name"`
	} `json:"head_repository"`
}

type job struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	CheckRunURL string `json:"check_run_url"`
}

type ruleset struct {
	ID           int64         `json:"id"`
	Enforcement  string        `json:"enforcement,omitempty"`
	BypassActors []bypassActor `json:"bypass_actors"`
	Rules        []struct {
		Type       string `json:"type"`
		Parameters struct {
			RequiredChecks      []requiredCheck `json:"required_status_checks"`
			MaxBuild            *int            `json:"max_entries_to_build"`
			MaxMerge            *int            `json:"max_entries_to_merge"`
			GroupingStrategy    *string         `json:"grouping_strategy"`
			MergeMethod         *string         `json:"merge_method"`
			MinMerge            *int            `json:"min_entries_to_merge"`
			MinWaitMinutes      *int            `json:"min_entries_to_merge_wait_minutes"`
			CheckTimeoutMinutes *int            `json:"check_response_timeout_minutes"`
		} `json:"parameters"`
	} `json:"rules"`
}

type bypassActor struct {
	ActorID    *int64 `json:"actor_id"`
	ActorType  string `json:"actor_type"`
	BypassMode string `json:"bypass_mode"`
}

type requiredCheck struct {
	Context       string `json:"context"`
	IntegrationID *int64 `json:"integration_id,omitempty"`
}

type branchRule struct {
	Type       string `json:"type"`
	RulesetID  int64  `json:"ruleset_id"`
	Parameters struct {
		RequiredChecks []requiredCheck `json:"required_status_checks,omitempty"`
	} `json:"parameters"`
}

type requiredSetRecord struct {
	Repo           string            `json:"repo"`
	Ruleset        ruleset           `json:"ruleset"`
	MainRules      *[]branchRule     `json:"main_rules"`
	MainProtection *branchProtection `json:"main_protection"`
	CIWorkflow     workflowFile      `json:"ci_workflow"`
}

// branchProtection is GitHub's answer to GET /repos/{repo}/branches/main/protection: its HTTP
// status, the message of an answer outside 2xx, and the status checks a protection requires.
type branchProtection struct {
	HTTPStatus           int    `json:"http_status"`
	Message              string `json:"message,omitempty"`
	Enabled              *bool  `json:"enabled,omitempty"`
	RequiredStatusChecks *struct {
		Contexts []string `json:"contexts"`
		Checks   []struct {
			Context string `json:"context"`
			AppID   *int64 `json:"app_id"`
		} `json:"checks"`
	} `json:"required_status_checks,omitempty"`
}

type workflowFile struct {
	Path string `json:"path"`
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Text string `json:"text"`
}

type stagingLeg struct {
	Labels []string `json:"labels"`
}

type stagingSelection struct {
	RunID      string                           `json:"run_id"`
	RunAttempt string                           `json:"run_attempt"`
	HeadSHA    string                           `json:"head_sha"`
	Route      string                           `json:"route"`
	Complete   bool                             `json:"complete"`
	Legs       map[string]map[string]stagingLeg `json:"legs"`
}

type legAttempt struct {
	RunID      string `json:"run_id"`
	RunAttempt string `json:"run_attempt"`
	Job        string `json:"job"`
	Leg        string `json:"leg"`
	CheckRunID string `json:"check_run_id"`
	HeadSHA    string `json:"head_sha"`
}

type stagingRecord struct {
	Repo           string                       `json:"repo"`
	ExpectedSHA    string                       `json:"expected_sha"`
	Run            workflowRun                  `json:"run"`
	Jobs           []job                        `json:"jobs"`
	Selection      stagingSelection             `json:"selection"`
	JobLogs        map[string]string            `json:"job_logs"`
	LegAttempts    map[string]legAttempt        `json:"leg_attempts"`
	JobInvocations map[string][]cacheInvocation `json:"job_invocations"`
}

type queueEvent struct {
	Number       int       `json:"number"`
	Head         string    `json:"head"`
	Action       string    `json:"action"`
	Reason       string    `json:"reason"`
	At           time.Time `json:"at"`
	BeforeCommit string    `json:"before_commit,omitempty"`
}

type journalEntry struct {
	Number      int       `json:"number"`
	Head        string    `json:"head"`
	Action      string    `json:"action"`
	Reason      string    `json:"reason"`
	At          time.Time `json:"at"`
	ConfirmedAt time.Time `json:"confirmed_at"`
}

type writerRecord struct {
	Repo       string         `json:"repo"`
	Day        string         `json:"day"`
	Events     []queueEvent   `json:"events"`
	Journal    []journalEntry `json:"journal"`
	QueueReads []queueRead    `json:"queue_reads"`
	Ruleset    ruleset        `json:"ruleset"`
}

type queueRead struct {
	ReadAt time.Time `json:"read_at"`
	Groups []struct {
		GroupSHA string `json:"group_sha"`
		Entries  []struct {
			Number int    `json:"number"`
			Head   string `json:"head"`
		} `json:"entries"`
	} `json:"groups"`
}

type pullRequest struct {
	Number int    `json:"number"`
	NodeID string `json:"node_id"`
	Head   string `json:"head"`
	// Base is the branch the pull request merges into (base.ref); goal counts a merge into main.
	Base string `json:"base,omitempty"`
	// MergedBy is the login of the identity that merged it (merged_by.login), empty where it did
	// not merge or GitHub answered none; the bot's merges name goalBotMerger.
	MergedBy       string     `json:"merged_by,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
	EnqueueCheck   *checkRun  `json:"enqueue_check,omitempty"`
}

type checkRun struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status,omitempty"`
	Conclusion  string    `json:"conclusion"`
	CompletedAt time.Time `json:"completed_at"`
	HeadSHA     string    `json:"head_sha"`
	App         struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

type measuredGroup struct {
	HeadSHA         string     `json:"head_sha"`
	Tree            string     `json:"tree"`
	Members         []int      `json:"members"`
	CheckConclusion string     `json:"check_conclusion"`
	CheckAt         time.Time  `json:"check_at"`
	Checks          []checkRun `json:"checks"`
}

type githubGroupsRecord struct {
	Repo             string          `json:"repo"`
	Entries          int             `json:"entries"`
	LastGroupDiffers bool            `json:"last_group_differs"`
	TestedTree       string          `json:"tested_tree"`
	PullRequests     []pullRequest   `json:"pull_requests"`
	Groups           []measuredGroup `json:"groups"`
	// FinalQueue is the last successfully read queue's pull requests. Nil means unread.
	FinalQueue []int        `json:"final_queue"`
	Timeline   []queueEvent `json:"timeline"`
	Ruleset    ruleset      `json:"ruleset"`
}

// groupRecord is one group of Dispatch's groups read. Judgement orders it among the others, as
// Dispatch does (goalJudgementOrder); a record made before the read answered it has none (0).
type groupRecord struct {
	ID        string        `json:"id"`
	PassAt    time.Time     `json:"pass_at"`
	Judgement int64         `json:"judgement"`
	Members   []goalMember  `json:"members"`
	LeftOut   []goalLeftOut `json:"left_out"`
}

type stagingDay struct {
	Stagings []stagingRead `json:"stagings"`
}
type stagingRead struct {
	ID        string       `json:"id"`
	SHA       string       `json:"sha"`
	Tree      string       `json:"tree"`
	StartedAt time.Time    `json:"started_at"`
	EndedAt   *time.Time   `json:"ended_at"`
	Members   []goalMember `json:"members"`
	Pushes    []struct {
		N   int   `json:"n"`
		Run int64 `json:"run"`
	} `json:"pushes"`
}

// goalJournalRow is one row of the merge bot's merge journal (GET /api/v2/merge-bot/journal, plan
// v32's shape): one unit the bot landed, a plain pull request or a stack's unit, with its staging,
// its action, the commit of main the bot read before its post (MainBefore), the times of the
// intent, the post and the confirmation, GitHub's refusal and its ordered layers. A confirmed row
// whose action is a merge or a found-done merge is a receipt: the bot's own merge of those layers,
// whatever merged_by reads. Each JSON name is one tag, so a renamed field is a one-line edit.
type goalJournalRow struct {
	Staging       string             `json:"staging"`
	Action        string             `json:"action"`
	MainBefore    string             `json:"main_before"`
	IntendedAt    time.Time          `json:"intended_at"`
	PostedAt      *time.Time         `json:"posted_at"`
	ConfirmedAt   *time.Time         `json:"confirmed_at"`
	RefusedReason string             `json:"refused_reason"`
	Layers        []goalJournalLayer `json:"layers"`
}

// goalJournalLayer is one layer of a unit: the pull request, the head the group tested and the
// squash commit the merge made. A plain pull request's unit holds one.
type goalJournalLayer struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
	Commit string `json:"commit"`
}

// goalJournalActionMerge and goalJournalActionFoundDone are the actions of a receipt: a merge the
// bot made, and one it found already done at the tested head on the commit it read.
const (
	goalJournalActionMerge     = "merge"
	goalJournalActionFoundDone = "found_done"
)

// receipt reports whether the row is a confirmed merge of the bot's.
func (row goalJournalRow) receipt() bool {
	return row.ConfirmedAt != nil && (row.Action == goalJournalActionMerge || row.Action == goalJournalActionFoundDone)
}

// goalJournalDay is the journal route's answer for one UTC day: every unit the bot wrote, intended,
// posted, confirmed or refused on it.
type goalJournalDay struct {
	Rows []goalJournalRow `json:"entries"`
}

type runEvidence struct {
	Run  workflowRun `json:"run"`
	Jobs []job       `json:"jobs"`
	// FailedTargets holds one file for each failed job, keyed by the job's id.
	// A null file records an unreadable or missing artifact.
	FailedTargets map[string]*mergebot.FailedTargetsFile `json:"failed_targets"`
}

type landedRecord struct {
	Commit   string    `json:"commit"`
	Tree     string    `json:"tree"`
	MergedAt time.Time `json:"merged_at"`
	// Staging is the staging whose merges this landing is: Commit is the last of them on main.
	Staging      string              `json:"staging"`
	Evidence     runEvidence         `json:"evidence"`
	EvidenceTree string              `json:"evidence_tree"`
	Publications []recordPublication `json:"publications"`
	// Later runs are retained for diagnosis. They never replace exact-tree evidence.
	Descendants []runEvidence `json:"descendants,omitempty"`
}

type recordPublication struct {
	Publication mergebotgithub.RecordPublication `json:"publication"`
	Data        json.RawMessage                  `json:"data"`
}

// goalRecord is goal's input. PullRequests holds GitHub's facts of every pull request merged in the
// window or ready at any time in it, Merged the numbers of GitHub's pull requests merged in the
// window and MergedBefore those merged in the 7 days before From, as GitHub's merged search lists
// them (each nil where unread), and MainHistory main's own first-parent history, which holds the two
// searches to the merges main shows. JobMinutes is the job-minutes.sh file --job-minutes-file named,
// as read, for the runner job-minutes the report prints, and JobMinutesError says why it was not
// read.
type goalRecord struct {
	Repo            string          `json:"repo"`
	From            time.Time       `json:"from"`
	Days            int             `json:"days"`
	FirstGroupAt    time.Time       `json:"first_group_at"`
	PullRequests    []pullRequest   `json:"pull_requests"`
	Merged          []int           `json:"merged"`
	MergedBefore    []int           `json:"merged_before"`
	MainHistory     *goalHistory    `json:"main_history"`
	Groups          []groupRecord   `json:"groups"`
	Runs            []workflowRun   `json:"runs"`
	JobMinutes      json.RawMessage `json:"job_minutes,omitempty"`
	JobMinutesError string          `json:"job_minutes_error,omitempty"`
	Stagings        []stagingRead   `json:"stagings"`
	// Journal is every row of the merge journal read over the days of the groups and stagings.
	Journal []goalJournalRow `json:"journal"`
	Landed  []landedRecord   `json:"landed"`
}
