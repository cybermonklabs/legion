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
	Rules        []branchRule  `json:"rules"`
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

// branchRule is one rule as GitHub answers it, in a ruleset or among the rules it applies to a
// branch (with the ruleset it comes from): the one rules type every check reads.
type branchRule struct {
	Type       string `json:"type"`
	RulesetID  int64  `json:"ruleset_id,omitempty"`
	Parameters struct {
		RequiredChecks      []requiredCheck `json:"required_status_checks,omitempty"`
		AllowedMergeMethods []string        `json:"allowed_merge_methods,omitempty"`
		// StrictRequiredStatusChecksPolicy is a required_status_checks rule's "require branches to
		// be up to date before merging".
		StrictRequiredStatusChecksPolicy bool    `json:"strict_required_status_checks_policy"`
		MaxBuild                         *int    `json:"max_entries_to_build,omitempty"`
		MaxMerge                         *int    `json:"max_entries_to_merge,omitempty"`
		GroupingStrategy                 *string `json:"grouping_strategy,omitempty"`
		MergeMethod                      *string `json:"merge_method,omitempty"`
		MinMerge                         *int    `json:"min_entries_to_merge,omitempty"`
		MinWaitMinutes                   *int    `json:"min_entries_to_merge_wait_minutes,omitempty"`
		CheckTimeoutMinutes              *int    `json:"check_response_timeout_minutes,omitempty"`

		// A pull_request rule's approving-review count, whether it requires a code owner's review,
		// and the reviewers it requires by name.
		RequiredApprovingReviewCount int               `json:"required_approving_review_count,omitempty"`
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
	Number         int        `json:"number"`
	NodeID         string     `json:"node_id"`
	Head           string     `json:"head"`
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

// githubGroupsRecord is one run of the no-queue route in a scratch repository: what the bot did, in
// order, with GitHub's answers, and what GitHub holds after the last merge.
type githubGroupsRecord struct {
	Repo    string `json:"repo"`
	Members int    `json:"members"`
	// Fault names the planted fault, empty for the measurement itself.
	Fault   string  `json:"fault,omitempty"`
	Ruleset ruleset `json:"ruleset"`
	// RulesetBypass is current_user_can_bypass on Ruleset as the bot's token reads it, empty when
	// unread. MainRules are the rules GitHub applies to main, nil when unread: they show whether
	// Ruleset holds main at all.
	RulesetBypass string        `json:"current_user_can_bypass"`
	MainRules     *[]branchRule `json:"main_rules"`
	// Workflows are the checker's workflow files as main held them for the group, after any setup.
	Workflows []workflowFile `json:"workflows"`
	// Setup lands the pull request that wrote the workflows when main lacked one or held another
	// text.
	Setup *groupsLanding `json:"setup,omitempty"`
	Group groupsLanding  `json:"group"`
	// Outsider is the pull request post-before-read merges past the bot, moving main.
	Outsider *groupsStep `json:"outsider,omitempty"`
	// Start opens the run's window; WorkflowRuns are the repository's runs created from Start on,
	// read after the last merge, nil when unread.
	Start        time.Time     `json:"start"`
	WorkflowRuns []workflowRun `json:"workflow_runs"`
	// QueueEvents holds each member's merge-queue timeline events by number; a number missing is
	// unread.
	QueueEvents map[int][]queueEvent `json:"queue_events"`
}

// groupsLanding is one group landed by the route: its pull requests, its staging and its run, and
// each merge step.
type groupsLanding struct {
	Base  string       `json:"base"`  // main when the staging was built
	Pulls []groupsPull `json:"pulls"` // the members as opened, read back after the last step
	// Staging is the ref the bot tested; Runs are the workflow runs GitHub listed for its commit
	// (nil when unread), Jobs the attempt-1 jobs of the staging workflow's run, and Checks the
	// check runs at the staging commit once its run completed, before the bot's post (nil when
	// unread).
	Staging groupsStaging `json:"staging"`
	Runs    []workflowRun `json:"runs"`
	Jobs    []job         `json:"jobs"`
	Checks  []checkRun    `json:"checks"`
	// Post is the bot's merge-bot on the staging commit, posted at PostAt by the bot's clock.
	PostAt time.Time    `json:"post_at"`
	Post   *checkRun    `json:"post"`
	Steps  []groupsStep `json:"steps"` // one per member the bot took up, in its order
	Stop   string       `json:"stop,omitempty"`
	Stops  []checkRun   `json:"stops"` // merge-bot failures the bot posted where its success stood unmerged
	// Main and MainTree are main after the last step; History is main's first-parent commits from
	// Main down to Base, Base left out, nil when unread.
	Main     string         `json:"main"`
	MainTree string         `json:"main_tree"`
	History  []groupsCommit `json:"history"`
}

type groupsStaging struct {
	Ref     string   `json:"ref"`
	SHA     string   `json:"sha"`
	Tree    string   `json:"tree"`
	Parents []string `json:"parents"`
	// Members are the pull requests and heads the staging holds, in the order it applied them.
	Members []groupsTested `json:"members"`
}

type groupsTested struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

// groupsPull is a pull request as GitHub answers it after the run, with the check runs at its head
// (nil when unread).
type groupsPull struct {
	Number         int          `json:"number"`
	Head           string       `json:"head"`
	State          string       `json:"state"`
	Merged         bool         `json:"merged"`
	MergedAt       *time.Time   `json:"merged_at"`
	MergedBy       *githubActor `json:"merged_by"`
	MergeCommitSHA string       `json:"merge_commit_sha"`
	Checks         []checkRun   `json:"checks"`
}

type githubActor struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

// groupsStep is the bot's handling of one member: its read of main, its merge-bot post at the head
// (nil when it posted none) and its merge call. A step with no call is a stop at the read. ReadAt,
// PostAt and the call's At are the bot's own clock when each began or ended, which orders them:
// GitHub answers a check run's time only to the second.
type groupsStep struct {
	Number int         `json:"number"`
	Head   string      `json:"head"`
	Read   string      `json:"read"`
	ReadAt time.Time   `json:"read_at"`
	PostAt time.Time   `json:"post_at"`
	Post   *checkRun   `json:"post"`
	Merge  groupsMerge `json:"merge"`
}

// groupsMerge is a PUT /pulls/{n}/merge call: when it was sent, the method and head it pinned, and
// GitHub's answer. Status 0 is no call.
type groupsMerge struct {
	At      time.Time `json:"at"`
	Method  string    `json:"merge_method"`
	SHA     string    `json:"sha"`
	Status  int       `json:"status"`
	Merged  bool      `json:"merged"`
	Commit  string    `json:"commit"`
	Message string    `json:"message"`
}

type groupsCommit struct {
	SHA     string   `json:"sha"`
	Tree    string   `json:"tree"`
	Parents []string `json:"parents"`
}

type groupRecord struct {
	ID      string    `json:"id"`
	PassAt  time.Time `json:"pass_at"`
	Members []struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
	} `json:"members"`
	LeftOut []struct {
		Number int    `json:"number"`
		Reason string `json:"reason"`
	} `json:"left_out"`
}

type stagingDay struct {
	Stagings []stagingRead `json:"stagings"`
}
type stagingRead struct {
	ID     string `json:"id"`
	SHA    string `json:"sha"`
	Tree   string `json:"tree"`
	Pushes []struct {
		N   int   `json:"n"`
		Run int64 `json:"run"`
	} `json:"pushes"`
}

type treeCheck struct {
	Kind    string `json:"kind"`
	HeadSHA string `json:"head_sha"`
	Verdict string `json:"verdict"`
	Staging string `json:"staging"`
	CIRun   int64  `json:"ci_run"`
	Members []struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
	} `json:"members"`
}

type runEvidence struct {
	Run  workflowRun `json:"run"`
	Jobs []job       `json:"jobs"`
	// FailedTargets holds one file for each failed job, keyed by the job's id.
	// A null file records an unreadable or missing artifact.
	FailedTargets map[string]*mergebot.FailedTargetsFile `json:"failed_targets"`
}

type landedRecord struct {
	Commit       string              `json:"commit"`
	Tree         string              `json:"tree"`
	MergedAt     time.Time           `json:"merged_at"`
	Check        treeCheck           `json:"check"`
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

type goalRecord struct {
	Repo         string         `json:"repo"`
	From         time.Time      `json:"from"`
	Days         int            `json:"days"`
	FirstGroupAt time.Time      `json:"first_group_at"`
	PullRequests []pullRequest  `json:"pull_requests"`
	Groups       []groupRecord  `json:"groups"`
	Runs         []workflowRun  `json:"runs"`
	Stagings     []stagingRead  `json:"stagings"`
	Landed       []landedRecord `json:"landed"`
}

// windowApp is the App GitHub names for a token's check run.
type windowApp struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
}

// windowAgent is what GitHub answered the agent's token: the author it names for the first pull
// request the token opened, and its answer to the token's check-run post.
type windowAgent struct {
	Login        string `json:"login"`
	Type         string `json:"type"`
	CheckStatus  int    `json:"check_status"`
	CheckMessage string `json:"check_message,omitempty"`
}

// windowPull is a pull request as the run read it: its head, and its merge with the merge commit's
// parents once it merged.
type windowPull struct {
	Number         int        `json:"number"`
	Head           string     `json:"head"`
	Branch         string     `json:"branch,omitempty"`
	MergedAt       *time.Time `json:"merged_at"`
	MergedBy       string     `json:"merged_by,omitempty"`
	MergeCommitSHA string     `json:"merge_commit_sha,omitempty"`
	MergeParents   []string   `json:"merge_parents,omitempty"`
}

// windowPost is one merge-bot check the bot posted: when it sent it, and GitHub's answer.
type windowPost struct {
	Number   int       `json:"number"`
	PostedAt time.Time `json:"posted_at"`
	Check    checkRun  `json:"check"`
}

// windowMerge is one PUT .../pulls/<n>/merge the agent made, squash with sha pinned: merge-bot's
// check runs at sha just before it, GitHub's answer, and the pull request after it.
type windowMerge struct {
	Number int    `json:"number"`
	SHA    string `json:"sha"`
	// Checks are every merge-bot check run at SHA, read just before the call; nil means unread.
	Checks     []checkRun `json:"checks"`
	CalledAt   time.Time  `json:"called_at"`
	AnsweredAt time.Time  `json:"answered_at"`
	HTTPStatus int        `json:"http_status"`
	Merged     bool       `json:"merged"`
	MergeSHA   string     `json:"merge_sha,omitempty"`
	Message    string     `json:"message,omitempty"`
	// After is the pull request read after the call; nil means unread.
	After *windowPull `json:"after"`
}

// windowAsync is the bot's PUT .../pulls/<n>/merge-async, squash with sha pinned: GitHub's answer,
// its read of the request just before the agent's merge of the lower layer, and each read of the
// request's result.
type windowAsync struct {
	Number      int       `json:"number"`
	SHA         string    `json:"sha"`
	MergeMethod string    `json:"merge_method"`
	CalledAt    time.Time `json:"called_at"`
	AnsweredAt  time.Time `json:"answered_at"`
	HTTPStatus  int       `json:"http_status"`
	Status      string    `json:"status"`
	UUID        string    `json:"uuid,omitempty"`
	Message     string    `json:"message,omitempty"`
	// BeforeLowerMerge is the bot's read of the request just before the agent's merge of the lower
	// layer; nil means unread.
	BeforeLowerMerge *windowAsyncRead  `json:"before_lower_merge"`
	Reads            []windowAsyncRead `json:"reads"`
}

type windowAsyncRead struct {
	At      time.Time `json:"at"`
	Status  string    `json:"status"`
	Message string    `json:"message,omitempty"`
	SHA     string    `json:"sha,omitempty"`
}

// windowCase is one plain pull request's case: main before it (read just before the bot's post where
// the case posts), the bot's posts and the agent's merge calls in order, and main after it.
type windowCase struct {
	Pull       windowPull   `json:"pull"`
	MainBefore string       `json:"main_before"`
	Posts      []windowPost `json:"posts"`
	// NewHead is the head the author pushed after the bot's success (new-head alone).
	NewHead   string        `json:"new_head,omitempty"`
	Merges    []windowMerge `json:"merges"`
	MainAfter string        `json:"main_after"`
}

// windowStack is the stack's case: its two layers as opened, main read before the bot's posts, the
// bot's posts in order, its merge-async call on the upper layer, the agent's merge of the lower
// layer, and what stands after the bot's rule for GitHub's outcome.
type windowStack struct {
	Number     int          `json:"number"`
	Lower      windowPull   `json:"lower"`
	Upper      windowPull   `json:"upper"`
	MainBefore string       `json:"main_before"`
	Posts      []windowPost `json:"posts"`
	MergeAsync *windowAsync `json:"merge_async"`
	LowerMerge *windowMerge `json:"lower_merge"`
	// UpperAfter is the upper layer read once the call ended; nil means unread.
	UpperAfter *windowPull `json:"upper_after"`
	// LowerChecks and UpperChecks are every merge-bot check run at each layer's head, read after the
	// bot's rule; nil means unread.
	LowerChecks []checkRun `json:"lower_checks"`
	UpperChecks []checkRun `json:"upper_checks"`
	MainAfter   string     `json:"main_after"`
}

type successWindowRecord struct {
	Repo string `json:"repo"`
	// Fault names the fault the live run planted, empty for the measurement itself.
	Fault   string  `json:"fault,omitempty"`
	Ruleset ruleset `json:"ruleset"`
	// RulesetBypass is current_user_can_bypass on Ruleset as the bot's token reads it, empty when
	// unread. MainRules are the rules GitHub applies to main, nil when unread: they show whether
	// Ruleset holds main at all.
	RulesetBypass string        `json:"current_user_can_bypass"`
	MainRules     *[]branchRule `json:"main_rules"`
	// BotApp is the App GitHub named for the bot's identity check run; nil means unread.
	BotApp     *windowApp   `json:"bot_app"`
	Agent      *windowAgent `json:"agent"`
	NoSuccess  *windowCase  `json:"no_success"`
	PlainLimit *windowCase  `json:"plain_limit"`
	Stack      *windowStack `json:"stack"`
	AfterStop  *windowCase  `json:"after_stop"`
	NewHead    *windowCase  `json:"new_head"`
	// Sweep is the failures the run posted on exit, where its success still stood on a head that did
	// not merge.
	Sweep []windowPost `json:"sweep"`
}
