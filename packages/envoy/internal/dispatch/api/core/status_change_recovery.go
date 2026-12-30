package core

import (
	"encoding/json"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	pointChanged   = "changed"
	pointEvents    = "events"
	pointWithdrawn = "withdrawn"
	pointMoved     = "moved"
	PointFinished  = "finished"
	pointIssue     = "issue"
)

type StatusChangeRecovery struct {
	Changed   []StatusChangeEntry `json:"changed"`
	Events    []int64             `json:"events"`
	Withdrawn []string            `json:"withdrawn"`
	Moved     []StatusChangeMove  `json:"moved"`
	Finished  bool                `json:"finished"`
	Issue     *model.Issue        `json:"issue,omitempty"`
}

// UnmarshalJSON reads a point whose issues an earlier build may have stored with blocked_by alone.
func (point *StatusChangeRecovery) UnmarshalJSON(data []byte) error {
	type stored StatusChangeRecovery
	if err := json.Unmarshal(data, (*stored)(point)); err != nil {
		return err
	}
	if point.Issue != nil {
		model.NormalizeIssueDependencies(&point.Issue.BlockedBy, &point.Issue.Needs)
	}
	for _, entry := range point.Changed {
		if entry.Issue != nil {
			model.NormalizeIssueDependencies(&entry.Issue.BlockedBy, &entry.Issue.Needs)
		}
	}
	return nil
}

func (point *StatusChangeRecovery) Holds(key string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry StatusChangeEntry) bool { return entry.Key == key })
}

func (point *StatusChangeRecovery) Closes(named string) bool {
	return point != nil && slices.ContainsFunc(point.Changed, func(entry StatusChangeEntry) bool {
		return entry.Key == named && entry.Status == "done"
	})
}

func (point *StatusChangeRecovery) Fence(sequence int64) *IssueWriteFence {
	own := map[int64]bool{}
	if point != nil {
		for _, id := range point.Events {
			own[id] = true
		}
	}
	return &IssueWriteFence{sequence: sequence, Own: own}
}
