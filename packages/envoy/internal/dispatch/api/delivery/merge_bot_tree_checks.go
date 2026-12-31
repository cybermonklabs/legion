package delivery

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type mergeBotTreeChecksV2 struct {
	TreeChecks []mergeBotTreeCheckV2 `json:"tree_checks" nullable:"false"`
}

type mergeBotTreeCheckV2 struct {
	Kind       string                 `json:"kind" enum:"head,merge_group"`
	HeadSHA    string                 `json:"head_sha"`
	HeadRef    string                 `json:"head_ref"`
	BaseSHA    string                 `json:"base_sha"`
	Members    []mergeBotQueueEntryV2 `json:"members"`
	Verdict    string                 `json:"verdict"`
	Staging    *string                `json:"staging"`
	State      string                 `json:"state"`
	CheckRun   int64                  `json:"check_run"`
	CIRun      int64                  `json:"ci_run"`
	CISends    int                    `json:"ci_sends"`
	Conclusion string                 `json:"conclusion"`
	IntendedAt time.Time              `json:"intended_at"`
	SendingAt  *time.Time             `json:"sending_at"`
}

func (s *Server) getMergeBotTreeChecks(w http.ResponseWriter, r *http.Request) {
	repo, day, _, ok := s.mergeBotDayViewer(w, r, core.V2Query[mergeBotDayQuery](r))
	if !ok {
		return
	}
	answer, err := mergeBotTreeCheckDay(r.Context(), s.Deps.MergeBot, repo, day)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func mergeBotTreeCheckDay(ctx context.Context, reads core.MergeBotTreeCheckReads, repo string, day time.Time) (mergeBotTreeChecksV2, error) {
	checks, err := reads.DayTreeChecks(ctx, repo, day)
	if err != nil {
		return mergeBotTreeChecksV2{}, err
	}
	answer := mergeBotTreeChecksV2{TreeChecks: make([]mergeBotTreeCheckV2, len(checks))}
	for i, c := range checks {
		row := mergeBotTreeCheckV2{Kind: string(c.Kind), HeadSHA: c.HeadSHA, HeadRef: c.HeadRef, BaseSHA: c.BaseSHA, Verdict: string(c.Verdict),
			Staging: mergeBotID(c.Staging), State: string(c.State), CheckRun: c.CheckRun, CIRun: c.CIRun, CISends: c.CISends, Conclusion: c.Conclusion,
			IntendedAt: c.IntendedAt.UTC(), SendingAt: mergeBotTime(c.SendingAt)}
		if c.Members != nil {
			row.Members = make([]mergeBotQueueEntryV2, len(c.Members))
			for j, m := range c.Members {
				row.Members[j] = mergeBotQueueEntryV2{Number: m.Number, Head: m.Head, Position: m.Position}
			}
		}
		answer.TreeChecks[i] = row
	}
	return answer, nil
}
