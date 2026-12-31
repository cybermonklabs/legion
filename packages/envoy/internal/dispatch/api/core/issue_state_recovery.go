package core

import (
	"encoding/json"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type IssueStateRecovery struct {
	Finished bool               `json:"finished"`
	Answer   StatusChangeAnswer `json:"answer"`
	Sweeps   []IssueStateSweep  `json:"sweeps"`
}

type IssueStateSweep struct {
	Issue     string      `json:"issue"`
	Withdrawn []string    `json:"withdrawn"`
	Actor     model.Actor `json:"actor"`
}

func (point *IssueStateRecovery) UnmarshalJSON(data []byte) error {
	type stored IssueStateRecovery
	if err := json.Unmarshal(data, (*stored)(point)); err != nil {
		return err
	}
	model.NormalizeIssueDependencies(&point.Answer.Issue.BlockedBy, &point.Answer.Issue.Needs)
	for _, entry := range point.Answer.Changed {
		if entry.Issue != nil {
			model.NormalizeIssueDependencies(&entry.Issue.BlockedBy, &entry.Issue.Needs)
		}
	}
	return nil
}
