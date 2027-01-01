package core

import (
	"encoding/json"

	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	pointChanged  = "changed"
	pointEvents   = "events"
	pointMoved    = "moved"
	PointFinished = "finished"
	pointIssue    = "issue"
)

// StatusChangeRecovery is what a keyed status change has done so far, for a repeat of the call to
// finish or to answer from.
type StatusChangeRecovery struct {
	Changed  []StatusChangeEntry `json:"changed"`
	Events   []int64             `json:"events"`
	Moved    []StatusChangeMove  `json:"moved"`
	Finished bool                `json:"finished"`
	Issue    *model.Issue        `json:"issue,omitempty"`
}

// UnmarshalJSON fills the dependency lists that a stored issue lacks: a repeat answers them as arrays,
// as the first run does, and never as null.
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

func (point *StatusChangeRecovery) Fence(sequence int64) *IssueWriteFence {
	own := map[int64]bool{}
	if point != nil {
		for _, id := range point.Events {
			own[id] = true
		}
	}
	return &IssueWriteFence{sequence: sequence, Own: own}
}
