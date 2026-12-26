package main

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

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

type stagingRecord struct {
	Repo          string                  `json:"repo"`
	ExpectedSHA   string                  `json:"expected_sha"`
	Run           workflowRun             `json:"run"`
	LatestAttempt int                     `json:"latest_attempt"`
	Jobs          []job                   `json:"jobs"`
	Caches        map[string]stagingCache `json:"caches"`
	Window        *stagingWindowRecord    `json:"-"`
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
}

type stagingPushRead struct {
	N          int                `json:"n"`
	Ref        string             `json:"ref,omitempty"`
	Reason     string             `json:"reason,omitempty"`
	IntendedAt time.Time          `json:"intended_at,omitzero"`
	SentAt     *time.Time         `json:"sent_at,omitempty"`
	Run        int64              `json:"run"`
	BaseRuns   []mergebot.BaseRun `json:"base_runs,omitempty"`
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
	Run     int64                   `json:"run"`
	Targets []mergebot.FailedTarget `json:"targets"`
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
	Repo            string           `json:"repo"`
	From            time.Time        `json:"from"`
	Days            int              `json:"days"`
	FirstGroupAt    time.Time        `json:"first_group_at"`
	PullRequests    []pullRequest    `json:"pull_requests"`
	Merged          []int            `json:"merged"`
	MergedBefore    []int            `json:"merged_before"`
	MainHistory     *goalHistory     `json:"main_history"`
	Groups          []groupRecord    `json:"groups"`
	Runs            []workflowRun    `json:"runs"`
	JobMinutes      json.RawMessage  `json:"job_minutes,omitempty"`
	JobMinutesError string           `json:"job_minutes_error,omitempty"`
	Stagings        []stagingRead    `json:"stagings"`
	Journal         []goalJournalRow `json:"journal"`
	Landed          []landedRecord   `json:"landed"`
}
