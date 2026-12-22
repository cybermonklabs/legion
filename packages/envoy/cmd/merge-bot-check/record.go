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
	// Actor started the run and TriggeringActor started this attempt, as GitHub names them.
	// A record from before they were collected holds neither.
	Actor           *runActor `json:"actor,omitempty"`
	TriggeringActor *runActor `json:"triggering_actor,omitempty"`
}

type runActor struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
}

type job struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	CheckRunURL string    `json:"check_run_url"`
	Steps       []runStep `json:"steps,omitempty"`
}

type ruleset struct {
	ID           int64         `json:"id"`
	Enforcement  string        `json:"enforcement,omitempty"`
	BypassActors []bypassActor `json:"bypass_actors"`
	Rules        []struct {
		Type       string `json:"type"`
		Parameters struct {
			RequiredChecks               []requiredCheck `json:"required_status_checks"`
			StrictPolicy                 *bool           `json:"strict_required_status_checks_policy"`
			AllowedMergeMethods          []string        `json:"allowed_merge_methods"`
			RequiredApprovingReviewCount *int            `json:"required_approving_review_count"`
			RequireCodeOwnerReview       *bool           `json:"require_code_owner_review,omitempty"`
			MaxBuild                     *int            `json:"max_entries_to_build"`
			MaxMerge                     *int            `json:"max_entries_to_merge"`
			GroupingStrategy             *string         `json:"grouping_strategy"`
			MergeMethod                  *string         `json:"merge_method"`
			MinMerge                     *int            `json:"min_entries_to_merge"`
			MinWaitMinutes               *int            `json:"min_entries_to_merge_wait_minutes"`
			CheckTimeoutMinutes          *int            `json:"check_response_timeout_minutes"`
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
		RequiredChecks      []requiredCheck `json:"required_status_checks,omitempty"`
		StrictPolicy        *bool           `json:"strict_required_status_checks_policy,omitempty"`
		AllowedMergeMethods []string        `json:"allowed_merge_methods,omitempty"`

		// A pull_request rule's approving-review count (nil when the rule records none), whether it
		// requires a code owner's review, and the reviewers it requires by name.
		RequiredApprovingReviewCount *int              `json:"required_approving_review_count,omitempty"`
		RequireCodeOwnerReview       bool              `json:"require_code_owner_review,omitempty"`
		RequiredReviewers            []json.RawMessage `json:"required_reviewers,omitempty"`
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

// stagingRecord is the merge bot's staging push run of ci.yaml: its attempt-1 run and jobs, and the
// native-cache evidence of each bazel-bep artifact it uploaded, by artifact name, and the run's
// latest attempt, since a re-run's leg artifacts replace attempt 1's.
type stagingRecord struct {
	Repo          string                  `json:"repo"`
	ExpectedSHA   string                  `json:"expected_sha"`
	Run           workflowRun             `json:"run"`
	LatestAttempt int                     `json:"latest_attempt"`
	Jobs          []job                   `json:"jobs"`
	Caches        map[string]stagingCache `json:"caches"`
}

type pullRequest struct {
	Number int    `json:"number"`
	NodeID string `json:"node_id"`
	Head   string `json:"head"`
	// Base is the branch the pull request merges into (base.ref). goal's merge target is main where
	// main's history holds its merge commit as its merge, where the base is main, or where the pull
	// request is a layer of a stack whose trunk is main (goalTarget).
	Base string `json:"base,omitempty"`
	// Stack is GitHub's stack object on the pull request (GraphQL's stack{number baseRefName}), its
	// trunk being baseRefName; nil for a pull request in no stack. StackRead says goal read it, which
	// it does for each pull request based off main whose merge commit main's history does not hold.
	Stack     *goalStack `json:"stack,omitempty"`
	StackRead bool       `json:"stack_read,omitempty"`
	// MergedBy is the login of the identity that merged it (merged_by.login), empty where it did
	// not merge or GitHub answered none; the bot's merges name goalBotMerger. MergedByType is that
	// account's type (merged_by.type): User for a person, Bot for an App.
	MergedBy       string     `json:"merged_by,omitempty"`
	MergedByType   string     `json:"merged_by_type,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
}

type checkRun struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status,omitempty"`
	Conclusion  string    `json:"conclusion"`
	CompletedAt time.Time `json:"completed_at"`
	HeadSHA     string    `json:"head_sha"`
	App         struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug,omitempty"`
	} `json:"app"`
}

// goalStack is the stack a pull request is a layer of: its number and its trunk, the branch the
// stack lands on.
type goalStack struct {
	Number int    `json:"number"`
	Trunk  string `json:"trunk"`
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

// goalJournalRow is one row of the merge bot's merge journal (GET /api/v2/merge-bot/journal): one
// unit the bot landed, a plain pull request or a stack's unit, with its staging, its action, the
// commit of main the bot read before its post (MainBefore), the times of the intent, the post and
// the confirmation, GitHub's refusal and its ordered layers. A confirmed row whose action is a
// merge or a found-done merge is a receipt (receipt): the bot's own merge of those layers, whatever
// merged_by reads.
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

// receipt reports whether the row is a confirmed merge of the bot's: an action ConfirmMerge writes,
// success_posted when the bot's own merge call answered merged, found_done when it found the merge
// already done at the tested head on the commit it read.
func (row goalJournalRow) receipt() bool {
	return row.ConfirmedAt != nil && (row.Action == mergebot.MergeSuccessPosted || row.Action == mergebot.MergeFoundDone)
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
	FailedTargets  map[string]*mergebot.FailedTargetsFile `json:"failed_targets"`
	MainCI         *mainBazelContext                      `json:"main_ci,omitempty"`
	MainCIError    string                                 `json:"main_ci_error,omitempty"`
	BazelReadError string                                 `json:"bazel_read_error,omitempty"`
}

type mainBazelContext struct {
	Run     int64                   `json:"run"`
	Targets []mergebot.FailedTarget `json:"targets"`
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
	// ReadError says why the collection could not read this landing's evidence or main record;
	// checkGoal reads the week's failed-test rule UNKNOWN naming it.
	ReadError string `json:"read_error,omitempty"`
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
// them (each nil where unread), and MainHistory main's own first-parent history, with GitHub's
// commits/pulls answer for each commit, which counts the merges into main. JobMinutes is the
// job-minutes.sh file --job-minutes-file named, as read, for the runner job-minutes the report
// prints, and JobMinutesError says why it was not read.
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
