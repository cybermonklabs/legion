package delivery

import (
	"context"
	"strconv"
	"strings"
	"time"

	mergebotops "github.com/sjawhar/envoy/dispatchops/mergebot"
	wire "github.com/sjawhar/envoy/dispatchwire/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func (h mergeBotHandlers) firstReadiness(ctx context.Context, in *mergebotops.FirstReadinessInput) (*mergebotops.FirstReadinessAnswer, error) {
	s := &Server{Server: h.server()}
	caller, err := core.AdmittedActor(in.Callers())
	if err != nil {
		return nil, err
	}
	repo, err := s.mergeBotRecordRepo(in.Repo)
	if err != nil {
		return nil, err
	}
	var numbers []int
	for part := range strings.SplitSeq(in.Numbers, ",") {
		number, err := strconv.ParseInt(part, 10, 32)
		if err != nil || number <= 0 || len(numbers) == 100 {
			return nil, apicode.Refuse(apicode.InvalidQuery, "numbers must give 1 to 100 positive pull request numbers separated by commas")
		}
		numbers = append(numbers, int(number))
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		return nil, err
	}
	rows, err := s.Deps.MergeBot.FirstReadiness(ctx, repo, numbers)
	if err != nil {
		return nil, err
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
		return nil, err
	}
	visibleRank := func(number int, rank *mergewindow.DeliveryRank) *mergeBotRankV2 {
		if rank == nil {
			return nil
		}
		return new(mergeBotRankV2Of(number, *rank, sight))
	}
	page := wire.MergeBotFirstReadinessPageV2{Items: make([]mergeBotFirstReadinessV2, 0, len(rows))}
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
		page.Items = append(page.Items, entry)
	}
	page.Total = len(page.Items)
	return &mergebotops.FirstReadinessAnswer{Body: page}, nil
}

func (h mergeBotHandlers) state(ctx context.Context, in *mergebotops.StateInput) (*mergebotops.StateAnswer, error) {
	s := &Server{Server: h.server()}
	caller, err := core.AdmittedActor(in.Callers())
	if err != nil {
		return nil, err
	}
	repo, err := s.mergeBotRecordRepo(in.Repo)
	if err != nil {
		return nil, err
	}
	at, err := time.Parse(time.RFC3339, in.At)
	if err != nil {
		return nil, apicode.Refuse(apicode.InvalidQuery, "at must give an RFC 3339 time")
	}
	if at.Before(s.Clock().Now().Add(-delivery.MergeBotRecordRetention)) {
		return nil, apicode.Refuse(apicode.MergeBotDayNotKept, "merge bot group history at that time is not kept")
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		return nil, err
	}
	state := wire.MergeBotStateV2{}
	if state.FirstGroupAt, err = s.Deps.MergeBot.FirstGroupAt(ctx, repo); err != nil {
		return nil, err
	}
	group, found, err := s.Deps.MergeBot.GroupAtOrBefore(ctx, repo, at, nil, nil)
	if err != nil {
		return nil, err
	}
	if found {
		sight, err := readMergeBotSight(ctx, pool, viewer, repo, mergeBotGroupPulls([]mergebot.Group{group}), nil)
		if err != nil {
			return nil, err
		}
		state.GroupAt = new(mergeBotGroupV2Of(group, sight))
	}
	stagings, err := s.Deps.MergeBot.ActiveStagingsAt(ctx, repo, at)
	if err != nil {
		return nil, err
	}
	if state.ActiveStagings, err = mergeBotStagingRows(ctx, pool, s.Deps.MergeBot, stagings, nil, mergeBotStagingMembers(stagings), viewer, repo); err != nil {
		return nil, err
	}
	return &mergebotops.StateAnswer{Body: state}, nil
}
