package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// BlockerEvidence is Dispatch's issue snapshot and the records that can end a wait on it.
type BlockerEvidence struct {
	Issue      Issue       `json:"-"`
	CreatedAt  time.Time   `json:"created_at"`
	ReopenedAt []time.Time `json:"reopened_at"`
	// Without a current state observation, a step start cannot rule out a newer generation.
	GenerationObserved  bool                `json:"generation_observed"`
	GenerationClearedAt time.Time           `json:"generation_cleared_at"`
	Generations         []BlockerGeneration `json:"generations"`
	Plans               []BlockerPlan       `json:"plans"`
	Merges              []BlockerMerge      `json:"merges"`
	PullRequests        []BlockerPull       `json:"pull_requests"`
	Dependents          []BlockerDependent  `json:"dependents"`
}

// BlockerGeneration records the earlier of Dispatch's first observation and the first step's start.
type BlockerGeneration struct {
	Generation uint64    `json:"generation"`
	StartedAt  time.Time `json:"started_at"`
}

// BlockerPlan is one version of the blocker's plan, in force from MadeAt.
type BlockerPlan struct {
	Generation uint64            `json:"generation"`
	MadeAt     time.Time         `json:"made_at"`
	Tasks      []BlockerPlanTask `json:"tasks"`
}

// BlockerPlanTask is a task and its dependencies, nil where Dispatch has no record of them.
type BlockerPlanTask struct {
	ID    string   `json:"id"`
	Needs []string `json:"needs"`
}

// UnmarshalJSON distinguishes unrecorded dependencies (null) from missing evidence.
func (t *BlockerPlanTask) UnmarshalJSON(data []byte) error {
	var task struct {
		ID    string       `json:"id"`
		Needs blockerNeeds `json:"needs"`
	}
	if err := json.Unmarshal(data, &task); err != nil {
		return err
	}
	if task.ID == "" || !task.Needs.present {
		return fmt.Errorf("incomplete blocker plan task %q", task.ID)
	}
	t.ID, t.Needs = task.ID, task.Needs.values
	return nil
}

type blockerNeeds struct {
	present bool
	values  []string
}

func (n *blockerNeeds) UnmarshalJSON(data []byte) error {
	n.present = true
	return json.Unmarshal(data, &n.values)
}

// BlockerMerge is a merge step and the pull request bound to it when it started.
type BlockerMerge struct {
	Generation uint64    `json:"generation"`
	Task       string    `json:"task"`
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	StartedAt  time.Time `json:"started_at"`
}

// BlockerPull identifies a GitHub pull request attributed or linked to the blocker.
type BlockerPull struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

// BlockerDependent names an issue waiting on the blocker and when its current link was made.
type BlockerDependent struct {
	Key      string    `json:"key"`
	LinkedAt time.Time `json:"linked_at"`
}

type blockerEvidenceResponse struct {
	BlockerEvidence
	Observed *bool `json:"generation_observed"`
}

// BlockerEvidence reads the evidence at the Dispatch issue's last sequence, or refuses an incomplete answer.
func (c *HTTPClient) BlockerEvidence(ctx context.Context, key string) (BlockerEvidence, error) {
	var response struct {
		issueResponse
		Evidence *blockerEvidenceResponse `json:"blocker_evidence"`
	}
	path := "/api/v2/issues/" + url.PathEscape(key) + "?exclude=artifacts&include=blocker_evidence"
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
		return BlockerEvidence{}, err
	}
	issue, evidence := response.issue(), response.Evidence
	if issue.Key != key || issue.LastSeq <= 0 || issue.Status == "" || !issue.LinksKnown || evidence == nil || !evidence.complete() {
		return BlockerEvidence{}, fmt.Errorf("incomplete blocker evidence for %s", key)
	}
	evidence.Issue = issue
	evidence.GenerationObserved = *evidence.Observed
	return evidence.BlockerEvidence, nil
}

func (e *blockerEvidenceResponse) complete() bool {
	if e.Observed == nil || e.CreatedAt.IsZero() || e.ReopenedAt == nil || e.Generations == nil || e.Plans == nil ||
		e.Merges == nil || e.PullRequests == nil || e.Dependents == nil {
		return false
	}
	for _, at := range e.ReopenedAt {
		if at.IsZero() {
			return false
		}
	}
	for _, generation := range e.Generations {
		if generation.Generation == 0 || generation.StartedAt.IsZero() {
			return false
		}
	}
	for _, plan := range e.Plans {
		if plan.Generation == 0 || plan.MadeAt.IsZero() || plan.Tasks == nil {
			return false
		}
	}
	for _, merge := range e.Merges {
		if merge.Generation == 0 || merge.Task == "" || merge.Repo == "" || merge.Number <= 0 || merge.StartedAt.IsZero() {
			return false
		}
	}
	for _, pull := range e.PullRequests {
		if pull.Repo == "" || pull.Number <= 0 {
			return false
		}
	}
	for _, dependent := range e.Dependents {
		if dependent.Key == "" || dependent.LinkedAt.IsZero() {
			return false
		}
	}
	return true
}
