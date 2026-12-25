package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

type BlockerEvidence struct {
	Issue               Issue               `json:"-"`
	CreatedAt           time.Time           `json:"created_at"`
	ReopenedAt          []time.Time         `json:"reopened_at"`
	GenerationObserved  bool                `json:"generation_observed"`
	GenerationClearedAt time.Time           `json:"generation_cleared_at"`
	Generations         []BlockerGeneration `json:"generations"`
	Plans               []BlockerPlan       `json:"plans"`
	Merges              []BlockerMerge      `json:"merges"`
	PullRequests        []BlockerPull       `json:"pull_requests"`
	Dependents          []BlockerDependent  `json:"dependents"`
}

type BlockerGeneration struct {
	Generation uint64    `json:"generation"`
	StartedAt  time.Time `json:"started_at"`
}

type BlockerPlan struct {
	Generation   uint64            `json:"generation"`
	MadeAt       time.Time         `json:"made_at"`
	Tasks        []BlockerPlanTask `json:"tasks"`
	MergingTasks *[]string         `json:"merging_tasks,omitempty"`
}

type BlockerPlanTask struct {
	ID    string   `json:"id"`
	Needs []string `json:"needs"`
}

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

type BlockerMerge struct {
	Generation uint64    `json:"generation"`
	Task       string    `json:"task"`
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	StartedAt  time.Time `json:"started_at"`
}

type BlockerPull struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

type BlockerDependent struct {
	Key      string    `json:"key"`
	LinkedAt time.Time `json:"linked_at"`
}

type blockerEvidenceResponse struct {
	BlockerEvidence
	Observed *bool `json:"generation_observed"`
}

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
