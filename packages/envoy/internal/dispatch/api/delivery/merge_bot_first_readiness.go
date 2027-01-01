package delivery

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// MergeBotFirstReadinessQuery is the query of GET /api/internal/merge-bot/first-readiness.
type MergeBotFirstReadinessQuery struct {
	Repo    string `query:"repo" required:"true"`
	Numbers string `query:"numbers" required:"true"`
}

// MergeBotStateQuery is the query of GET /api/internal/merge-bot/state.
type MergeBotStateQuery struct {
	Repo string `query:"repo" required:"true"`
	At   string `query:"at" required:"true"`
}

// MergeBotFirstReadiness is the handler of GET /api/internal/merge-bot/first-readiness.
func MergeBotFirstReadiness(s *core.Server) http.HandlerFunc {
	return (&Server{Server: s}).getMergeBotFirstReadiness
}

// MergeBotState is the handler of GET /api/internal/merge-bot/state.
func MergeBotState(s *core.Server) http.HandlerFunc {
	return (&Server{Server: s}).getMergeBotState
}

type mergeBotFirstReadinessV2 struct {
	Number             int             `json:"number"`
	FirstReadyAt       *time.Time      `json:"first_ready_at"`
	FirstReadyGroup    *string         `json:"first_ready_group"`
	Rank               *mergeBotRankV2 `json:"rank"`
	FirstUnknownAt     *time.Time      `json:"first_unknown_at"`
	FirstUnknownGroup  *string         `json:"first_unknown_group"`
	FirstUnknownReason string          `json:"first_unknown_reason"`
	FirstRankAt        *time.Time      `json:"first_rank_at"`
	FirstRank          *mergeBotRankV2 `json:"first_rank"`
	HistoryIncomplete  bool            `json:"history_incomplete"`
}

// MergeBotFirstReadinessPageV2 is the answer of GET /api/internal/merge-bot/first-readiness: one item
// for each requested pull request with a record, all of them in one page.
type MergeBotFirstReadinessPageV2 struct {
	Items []mergeBotFirstReadinessV2 `json:"items" nullable:"false"`
	Total int                        `json:"total"`
	Next  *string                    `json:"next" description:"Always null: the caller names at most 100 pull requests and gets every one in this page."`
}

// MergeBotStateV2 is the answer of GET /api/internal/merge-bot/state.
type MergeBotStateV2 struct {
	FirstGroupAt   *time.Time          `json:"first_group_at"`
	GroupAt        *mergeBotGroupV2    `json:"group_at"`
	ActiveStagings []mergeBotStagingV2 `json:"active_stagings" nullable:"false"`
}

func (s *Server) getMergeBotFirstReadiness(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if s.Deps.MergeBot == nil {
		core.WriteError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	q := core.V2Query[MergeBotFirstReadinessQuery](r)
	repo, ok := parseReportRepo(w, r, q.Repo)
	if !ok {
		return
	}
	var numbers []int
	for part := range strings.SplitSeq(q.Numbers, ",") {
		number, err := strconv.ParseInt(part, 10, 32)
		if err != nil || number <= 0 || len(numbers) == 100 {
			s.WriteHandlerError(w, r, core.InputErrorf("numbers", apicode.InvalidInput, "numbers must give 1 to 100 positive pull request numbers separated by commas"))
			return
		}
		numbers = append(numbers, int(number))
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	rows, err := s.Deps.MergeBot.FirstReadiness(ctx, repo, numbers)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var ranked []mergebot.Member
	rowNumbers := make([]int, 0, len(rows))
	for _, row := range rows {
		rowNumbers = append(rowNumbers, row.Number)
		for _, rank := range []*mergewindow.DeliveryRank{row.Rank, row.FirstRank} {
			if rank != nil {
				ranked = append(ranked, mergebot.Member{Number: row.Number, Rank: *rank})
			}
		}
	}
	// The sight is read after the rows, so it covers every rank they hold.
	sight, err := readMergeBotSight(ctx, pool, viewer, repo, ranked, rowNumbers)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	visibleRank := func(number int, rank *mergewindow.DeliveryRank) *mergeBotRankV2 {
		if rank == nil {
			return nil
		}
		return new(mergeBotRankV2Of(number, *rank, sight))
	}
	answer := MergeBotFirstReadinessPageV2{Items: make([]mergeBotFirstReadinessV2, 0, len(rows))}
	for _, row := range rows {
		entry := mergeBotFirstReadinessV2{Number: row.Number, FirstReadyAt: row.ReadyAt, Rank: visibleRank(row.Number, row.Rank),
			FirstUnknownAt: row.UnknownAt, FirstUnknownReason: row.UnknownReason, FirstRankAt: row.FirstRankAt,
			FirstRank: visibleRank(row.Number, row.FirstRank), HistoryIncomplete: row.HistoryIncomplete}
		if row.ReadyGroup != nil {
			entry.FirstReadyGroup = mergeBotID(*row.ReadyGroup)
		}
		if row.UnknownGroup != nil {
			entry.FirstUnknownGroup = mergeBotID(*row.UnknownGroup)
		}
		answer.Items = append(answer.Items, entry)
	}
	answer.Total = len(answer.Items)
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) getMergeBotState(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if s.Deps.MergeBot == nil {
		core.WriteError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	q := core.V2Query[MergeBotStateQuery](r)
	repo, ok := parseReportRepo(w, r, q.Repo)
	if !ok {
		return
	}
	at, err := time.Parse(time.RFC3339, q.At)
	if err != nil {
		s.WriteHandlerError(w, r, core.InputErrorf("at", apicode.InvalidInput, "at must give an RFC 3339 time"))
		return
	}
	if at.Before(s.Clock().Now().Add(-delivery.MergeBotRecordRetention)) {
		core.WriteError(w, r, apicode.MergeBotDayNotKept, "merge bot group history at that time is not kept")
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := MergeBotStateV2{}
	if answer.FirstGroupAt, err = s.Deps.MergeBot.FirstGroupAt(ctx, repo); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	group, found, err := s.Deps.MergeBot.GroupAtOrBefore(ctx, repo, at, nil, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if found {
		sight, err := readMergeBotSight(ctx, pool, viewer, repo, mergeBotGroupPulls([]mergebot.Group{group}), nil)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		answer.GroupAt = new(mergeBotGroupV2Of(group, sight))
	}
	stagings, err := s.Deps.MergeBot.ActiveStagingsAt(ctx, repo, at)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if answer.ActiveStagings, err = mergeBotStagingRows(ctx, pool, s.Deps.MergeBot, stagings, nil, viewer, repo); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}
