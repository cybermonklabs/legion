package api

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issueStateRecovery struct {
	Finished bool               `json:"finished"`
	Answer   statusChangeAnswer `json:"answer"`
	Sweeps   []issueStateSweep  `json:"sweeps"`
}

type issueStateSweep struct {
	Issue     string      `json:"issue"`
	Withdrawn []string    `json:"withdrawn"`
	Actor     model.Actor `json:"actor"`
}

func (point *issueStateRecovery) UnmarshalJSON(data []byte) error {
	type stored issueStateRecovery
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

func (s *server) replayIssueState(w http.ResponseWriter, r *http.Request, point issueStateRecovery, _ []byte) {
	for _, sweep := range point.Sweeps {
		withdrawn := make([]model.Ask, 0, len(sweep.Withdrawn))
		for _, id := range sweep.Withdrawn {
			withdrawn = append(withdrawn, model.Ask{ID: id})
		}
		s.sweepClosedIssueAsks(outlivingTheClient(r), sweep.Issue, withdrawn, sweep.Actor)
	}
	s.writeStatusChangeAnswer(w, r, point.Answer)
}
