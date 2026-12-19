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
			RequiredChecks               []requiredCheck `json:"required_status_checks"`
			StrictPolicy                 *bool           `json:"strict_required_status_checks_policy"`
			AllowedMergeMethods          []string        `json:"allowed_merge_methods"`
			RequiredApprovingReviewCount *int            `json:"required_approving_review_count"`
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
	Number         int        `json:"number"`
	NodeID         string     `json:"node_id"`
	Head           string     `json:"head"`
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
