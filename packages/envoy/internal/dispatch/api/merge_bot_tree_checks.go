package api

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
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
	Staging    *string                `json:"staging" description:"The staging id, or null when absent, hidden or missing for a reader who does not see every project."`
	State      string                 `json:"state"`
	CheckRun   int64                  `json:"check_run"`
	CIRun      int64                  `json:"ci_run"`
	CISends    int                    `json:"ci_sends"`
	Conclusion string                 `json:"conclusion"`
	IntendedAt time.Time              `json:"intended_at"`
	SendingAt  *time.Time             `json:"sending_at"`
}

type mergeBotTreeCheckReads interface {
	DayTreeChecks(context.Context, string, time.Time) ([]mergebot.TreeCheck, error)
}

func (s *server) getMergeBotTreeChecks(w http.ResponseWriter, r *http.Request) {
	repo, day, _, ok := s.mergeBotDayViewer(w, r, v2Query[mergeBotDayQuery](r))
	if !ok {
		return
	}
	ctx, tx, viewer, err := s.beginItemRead(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	open, err := s.readMergeBotRepositoryVisible(ctx, tx, viewer, repo)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !open {
		WriteJSON(w, http.StatusOK, mergeBotTreeChecksV2{TreeChecks: []mergeBotTreeCheckV2{}})
		return
	}
	answer, err := mergeBotTreeCheckDay(ctx, mergebotstore.NewReader(tx), repo, day)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var numbers []int
	for _, check := range answer.TreeChecks {
		numbers = append(numbers, mergeBotBranchNumber(check.HeadRef))
		for _, member := range check.Members {
			numbers = append(numbers, member.Number)
		}
	}
	visible, err := s.readMergeBotVisibility(ctx, tx, viewer, repo, numbers)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer.TreeChecks = slices.DeleteFunc(answer.TreeChecks, func(check mergeBotTreeCheckV2) bool {
		return visible.hidden(mergeBotBranchNumber(check.HeadRef)) ||
			slices.ContainsFunc(check.Members, func(member mergeBotQueueEntryV2) bool { return !visible.sees(member.Number) })
	})
	if !visible.all {
		var ids []string
		for _, check := range answer.TreeChecks {
			if check.Staging != nil {
				ids = append(ids, *check.Staging)
			}
		}
		stagings, err := readableMergeBotStagings(ctx, tx, repo, ids)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		for i := range answer.TreeChecks {
			answer.TreeChecks[i].HeadRef = visible.branch(answer.TreeChecks[i].HeadRef)
			if staging := answer.TreeChecks[i].Staging; staging != nil && !stagings[*staging] {
				answer.TreeChecks[i].Staging = nil
			}
		}
	}
	WriteJSON(w, http.StatusOK, answer)
}

func mergeBotTreeCheckDay(ctx context.Context, reads mergeBotTreeCheckReads, repo string, day time.Time) (mergeBotTreeChecksV2, error) {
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
