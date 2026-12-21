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
