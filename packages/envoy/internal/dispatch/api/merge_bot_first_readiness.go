package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type mergeBotFirstReadinessReads interface {
	FirstReadiness(context.Context, string, []int) (*time.Time, []mergebotstore.FirstReadiness, error)
	ActiveStagingsAt(context.Context, string, time.Time) ([]mergebot.Staging, error)
}

type mergeBotFirstReadinessQuery struct {
	Repo    string `query:"repo" required:"true"`
	Numbers string `query:"numbers"`
	At      string `query:"at"`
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

type mergeBotFirstReadinessReportV2 struct {
	FirstGroupAt   *time.Time                 `json:"first_group_at"`
	FirstReadiness []mergeBotFirstReadinessV2 `json:"first_readiness" nullable:"false"`
	GroupAt        *mergeBotGroupV2           `json:"group_at"`
	ActiveStagings []mergeBotStagingV2        `json:"active_stagings" nullable:"false"`
}

func (s *server) getMergeBotFirstReadiness(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.admittedCaller(w, r)
	if !ok {
		return
	}
	if s.deps.MergeBot == nil {
		writeError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	q := v2Query[mergeBotFirstReadinessQuery](r)
	owner, name, err := parseSourceRepo(q.Repo)
	if err != nil {
		writeError(w, r, apicode.InvalidRepository, fmt.Sprintf(`repo must name a repository "owner/name" (got %q)`, q.Repo))
		return
	}
	var numbers []int
	if q.Numbers != "" {
		for part := range strings.SplitSeq(q.Numbers, ",") {
			number, err := strconv.ParseInt(part, 10, 32)
			if err != nil || number <= 0 || len(numbers) == 100 {
				writeError(w, r, apicode.InvalidQuery, "numbers must give up to 100 positive pull request numbers separated by commas")
				return
			}
			numbers = append(numbers, int(number))
		}
	}
	var at time.Time
	if q.At != "" {
		at, err = time.Parse(time.RFC3339, q.At)
		if err != nil {
			writeError(w, r, apicode.InvalidQuery, "at must give an RFC 3339 time")
			return
		}
		if at.Before(s.clock().Now().Add(-delivery.MergeBotRecordRetention)) {
			writeError(w, r, apicode.MergeBotDayNotKept, "merge bot group history at the window start is not kept")
			return
		}
	}
	if _, err := s.readyPool(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx, repo := r.Context(), owner+"/"+name
	viewer, err := s.viewerAt(ctx, caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	firstAt, rows, err := s.deps.MergeBot.FirstReadiness(ctx, repo, numbers)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := mergeBotFirstReadinessReportV2{FirstGroupAt: firstAt, FirstReadiness: make([]mergeBotFirstReadinessV2, 0, len(rows)), ActiveStagings: []mergeBotStagingV2{}}
	visibleRank := func(rank *mergewindow.DeliveryRank) *mergeBotRankV2 {
		if rank == nil {
			return nil
		}
		return new(mergeBotRankV2Of(*rank, viewer))
	}
	for _, row := range rows {
		entry := mergeBotFirstReadinessV2{Number: row.Number, FirstReadyAt: row.ReadyAt, Rank: visibleRank(row.Rank),
			FirstUnknownAt: row.UnknownAt, FirstUnknownReason: row.UnknownReason, FirstRankAt: row.FirstRankAt,
			FirstRank: visibleRank(row.FirstRank), HistoryIncomplete: row.HistoryIncomplete}
		if row.ReadyGroup != nil {
			entry.FirstReadyGroup = mergeBotID(*row.ReadyGroup)
		}
		if row.UnknownGroup != nil {
			entry.FirstUnknownGroup = mergeBotID(*row.UnknownGroup)
		}
		answer.FirstReadiness = append(answer.FirstReadiness, entry)
	}
	if !at.IsZero() {
		group, found, err := s.deps.MergeBot.GroupAtOrBefore(ctx, repo, at, nil, nil)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if found {
			answer.GroupAt = new(mergeBotGroupV2Of(group, viewer))
		}
		stagings, err := s.deps.MergeBot.ActiveStagingsAt(ctx, repo, at)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		answer.ActiveStagings = mergeBotStagingRows(stagings, nil, viewer, repo)
	}
	WriteJSON(w, http.StatusOK, answer)
}
