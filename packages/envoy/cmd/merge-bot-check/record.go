package main

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

type workflowRun struct {
	ID           int64     `json:"id"`
	Event        string    `json:"event"`
	HeadBranch   string    `json:"head_branch"`
	HeadSHA      string    `json:"head_sha"`
	Attempt      int       `json:"run_attempt"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	Path         string    `json:"path"`
	DisplayTitle string    `json:"display_title"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	PullRequests []struct {
		Number int `json:"number"`
	} `json:"pull_requests,omitempty"`
	HeadRepository struct {
		FullName string `json:"full_name"`
	} `json:"head_repository"`
	Actor           *runActor `json:"actor,omitempty"`
	TriggeringActor *runActor `json:"triggering_actor,omitempty"`
}

type runActor struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
}

type job struct {
	HeadSHA     string    `json:"head_sha,omitempty"`
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	CheckRunURL string    `json:"check_run_url"`
	Steps       []runStep `json:"steps,omitempty"`
}

type ruleset struct {
	ID           int64           `json:"id"`
	SourceType   string          `json:"source_type,omitempty"`
	Source       string          `json:"source,omitempty"`
	Name         string          `json:"name,omitempty"`
	Target       string          `json:"target,omitempty"`
	Enforcement  string          `json:"enforcement,omitempty"`
	Conditions   json.RawMessage `json:"conditions,omitempty"`
	UpdatedAt    *time.Time      `json:"updated_at,omitempty"`
	BypassActors []bypassActor   `json:"bypass_actors"`
	Rules        []rulesetEntry  `json:"rules"`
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
	Type       string           `json:"type"`
	RulesetID  int64            `json:"ruleset_id"`
	SourceType string           `json:"ruleset_source_type,omitempty"`
	Source     string           `json:"ruleset_source,omitempty"`
	Parameters branchParameters `json:"parameters" strict:"optional"`
}

type branchParameterFields struct {
	RequiredChecks      []requiredCheck `json:"required_status_checks,omitempty"`
	StrictPolicy        *bool           `json:"strict_required_status_checks_policy,omitempty"`
	AllowedMergeMethods []string        `json:"allowed_merge_methods,omitempty"`

	RequiredApprovingReviewCount *int              `json:"required_approving_review_count,omitempty"`
	RequireCodeOwnerReview       bool              `json:"require_code_owner_review,omitempty"`
	RequiredReviewers            []json.RawMessage `json:"required_reviewers,omitempty"`
}

type requiredSetIdentity struct {
	Repo                string             `json:"repo"`
	Profile             string             `json:"profile"`
	Target              *requiredSetTarget `json:"target,omitempty"`
	MainRulesScope      *branchObservation `json:"main_rules_scope,omitempty"`
	MainProtectionScope *branchObservation `json:"main_protection_scope,omitempty"`
}

type branchObservation struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
}

type branchProtection struct {
	HTTPStatus int `json:"http_status"`
	protectionResponse
}

type protectionResponse struct {
	Message              string `json:"message,omitempty"`
	Enabled              *bool  `json:"enabled,omitempty"`
	RequiredStatusChecks *struct {
		Contexts []string `json:"contexts" strict:"optional"`
		Checks   []struct {
			Context string `json:"context"`
			AppID   *int64 `json:"app_id"`
		} `json:"checks" strict:"optional"`
	} `json:"required_status_checks" strict:"optional"`
}

type stagingRecord struct {
	Actions       *stagingConfig `json:"actions,omitempty"`
	ForbidJob     string         `json:"forbid_job,omitempty"`
	Bot           *runActor      `json:"bot,omitempty"`
	Repo          string         `json:"repo"`
	ExpectedSHA   string         `json:"expected_sha"`
	Run           workflowRun    `json:"run"`
	LatestAttempt int            `json:"latest_attempt"`
	Jobs          []job          `json:"jobs"`
	// JobsTotal is GitHub's own total_count of the attempt's jobs. Without it a job missing from
	// the record and a job that never ran read the same, so a split leg could vanish unseen.
	JobsTotal   *int                    `json:"jobs_total_count,omitempty"`
	Caches      map[string]stagingCache `json:"caches"`
	SharedCache string                  `json:"shared_cache,omitempty"`
	// StagingChecks is the deployment's own list of the checks a staging commit must pass
	// (--staging-check); nil is the default list, from the rules. Checks is what spec R21's verdict
	// reads at the staging commit.
	StagingChecks []string       `json:"staging_checks,omitempty"`
	Checks        *stagingChecks `json:"checks,omitempty"`
	// CheckWait is the deployment's wait for a listed check (--check-wait, the bot's
	// DISPATCH_MERGE_BOT_CHECK_WAIT) as a Go duration: the bot waits twice that from the run's
	// completion for a listed check to end.
	CheckWait string               `json:"check_wait,omitempty"`
	Window    *stagingWindowRecord `json:"-"`
}

type pullRequest struct {
	Number         int        `json:"number"`
	NodeID         string     `json:"node_id"`
	Head           string     `json:"head"`
	Base           string     `json:"base,omitempty"`
	Stack          *goalStack `json:"stack,omitempty"`
	StackRead      bool       `json:"stack_read,omitempty"`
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

type goalStack struct {
	Number int    `json:"number"`
	Trunk  string `json:"trunk"`
}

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
	ID        string            `json:"id"`
	BaseSHA   string            `json:"base_sha,omitempty"`
	SHA       string            `json:"sha"`
	Tree      string            `json:"tree"`
	StartedAt time.Time         `json:"started_at"`
	EndedAt   *time.Time        `json:"ended_at"`
	Verdict   string            `json:"verdict,omitempty"`
	Tester    string            `json:"tester,omitempty"`
	Members   []goalMember      `json:"members"`
	Pushes    []stagingPushRead `json:"pushes"`
	// MainRuns are the build service's runs of main that Dispatch records for a staging the build
	// service tested. A record that holds none, not even an empty list, did not read them, so an
	// empty list is kept when the record is written.
	MainRuns []buildMainRead `json:"main_runs,omitzero" strict:"optional"`
	// TestedAt is Dispatch's time at which the bot stored a passed or lands verdict
	// (merge_bot_stagings.tested_at), or nil where it stored none.
	TestedAt *time.Time `json:"tested_at,omitempty"`
}

type stagingPushRead struct {
	N          int                `json:"n"`
	Ref        string             `json:"ref,omitempty"`
	Reason     string             `json:"reason,omitempty"`
	IntendedAt time.Time          `json:"intended_at,omitzero"`
	SentAt     *time.Time         `json:"sent_at,omitempty"`
	Run        int64              `json:"run"`
	BaseRuns   []mergebot.BaseRun `json:"base_runs,omitempty"`
	// Build is the build service's run of a push of a staging the build service tested.
	Build *buildService `json:"build,omitempty"`
	// CompletedAt is Dispatch's time at which the bot first saw the push's run end
	// (RecordStagingCompletion or RecordStagingTimeout), or nil.
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	// TimedOut is the jobs of the push's run that a stored timeout names.
	TimedOut []string `json:"timed_out,omitempty"`
	// Cancel is the lost work Dispatch stored for the push when the bot gave it up, or nil where
	// it stored none.
	Cancel *stagingPushCancel `json:"cancel,omitempty"`
}

// stagingPushCancel is the lost work of a push (Dispatch's MergeBotStagingPushCancelV2): the
// reason of the push after it, the pull requests its departures name, and each lost work. Reason
// is as Dispatch stored it: nil where an earlier build stored the lost work with no reason, which
// names no runs_again, and the record keeps that null.
type stagingPushCancel struct {
	Reason *string                 `json:"reason"`
	Named  []int                   `json:"named,omitempty"`
	Works  []stagingPushCancelWork `json:"works"`
}

// stagingPushCancelWork is one lost work of a push: its name, the run the bot gave up, and the
// store's time of the bot's cancel.
type stagingPushCancelWork struct {
	Work       string    `json:"work"`
	Run        int64     `json:"run"`
	ObservedAt time.Time `json:"observed_at"`
}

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

type goalJournalLayer struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
	Commit string `json:"commit"`
}

func (row goalJournalRow) receipt() bool {
	return row.ConfirmedAt != nil && (row.Action == mergebot.MergeSuccessPosted || row.Action == mergebot.MergeFoundDone)
}

type goalJournalDay struct {
	Rows []goalJournalRow `json:"entries"`
}

type runEvidence struct {
	Run            workflowRun                            `json:"run"`
	Jobs           []job                                  `json:"jobs"`
	FailedTargets  map[string]*mergebot.FailedTargetsFile `json:"failed_targets"`
	MainCI         *mainBazelContext                      `json:"main_ci,omitempty"`
	MainCIError    string                                 `json:"main_ci_error,omitempty"`
	BazelReadError string                                 `json:"bazel_read_error,omitempty"`
}

type mainBazelContext struct {
	Workflow string                  `json:"workflow,omitempty"`
	Job      string                  `json:"job,omitempty"`
	Run      int64                   `json:"run"`
	Targets  []mergebot.FailedTarget `json:"targets"`
}

type landedRecord struct {
	Commit       string              `json:"commit"`
	Tree         string              `json:"tree"`
	MergedAt     time.Time           `json:"merged_at"`
	Staging      string              `json:"staging"`
	Evidence     runEvidence         `json:"evidence"`
	BaseEvidence []archivedBaseFile  `json:"base_evidence,omitempty"`
	EvidenceTree string              `json:"evidence_tree"`
	Publications []recordPublication `json:"publications"`
	ReadError    string              `json:"read_error,omitempty"`
	Descendants  []runEvidence       `json:"descendants,omitempty"`
}

type recordPublication struct {
	Publication mergebotgithub.RecordPublication `json:"publication"`
	Data        json.RawMessage                  `json:"data"`
}

type goalRecord struct {
	Actions            *stagingConfig   `json:"actions,omitempty"`
	MainCacheWorkflow  string           `json:"main_cache_workflow,omitempty"`
	MainCacheJob       string           `json:"main_cache_job,omitempty"`
	BuildStep          string           `json:"build_step,omitempty"`
	MainRecordWorkflow string           `json:"main_record_workflow,omitempty"`
	Repo               string           `json:"repo"`
	Branch             string           `json:"branch,omitempty"`
	BotLogin           string           `json:"bot_login,omitempty"`
	From               time.Time        `json:"from"`
	Days               int              `json:"days"`
	FirstGroupAt       time.Time        `json:"first_group_at"`
	PullRequests       []pullRequest    `json:"pull_requests"`
	Merged             []int            `json:"merged"`
	MainHistory        *goalHistory     `json:"main_history"`
	Groups             []groupRecord    `json:"groups"`
	Runs               []workflowRun    `json:"runs"`
	Stagings           []stagingRead    `json:"stagings"`
	Journal            []goalJournalRow `json:"journal"`
	Landed             []landedRecord   `json:"landed"`
}
