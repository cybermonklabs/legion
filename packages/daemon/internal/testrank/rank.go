package testrank

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type Issue struct {
	Key, Rank string
	Priority  record.Priority
	Seq       int64
}

func PriorityDecision(ask intake.RankAsk, issue func(string) Issue) *record.RankDecision {
	d := Decision(ask, record.PriorityFirst, time.Now(), issue)
	if d.Bands == nil {
		d.Bands = []record.RankBand{}
	}
	for i := range d.Bands {
		if d.Bands[i].Returned == nil {
			d.Bands[i].Returned = []string{}
		}
		if d.Bands[i].Starting == nil {
			d.Bands[i].Starting = []string{}
		}
	}
	return d
}

func Decision(ask intake.RankAsk, setting record.RankSetting, readAt time.Time, issue func(string) Issue) *record.RankDecision {
	d := &record.RankDecision{Project: ask.Project, Setting: setting, ReadAt: readAt,
		Waiting: slices.Clone(ask.Waiting),
		ReadSet: record.RankReadSet{Issues: map[string]int64{}, Projects: map[string]int64{ask.Project: 1}}}
	d.Holders = make([]record.RankHolder, 0, len(ask.Holding))
	byKey := make(map[string]Issue, len(ask.Returned)+len(ask.Starting)+len(ask.Holding))
	input := func(key string) Issue {
		if i, ok := byKey[key]; ok {
			return i
		}
		i := Issue{}
		if issue != nil {
			i = issue(key)
		}
		i.Key = key
		d.ReadSet.Issues[key] = i.Seq
		byKey[key] = i
		return i
	}
	bands := [...]record.RankBand{
		{Band: record.P0.String()}, {Band: record.P1.String()}, {Band: record.P2.String()},
		{Band: record.P3.String()}, {Band: record.BandNone},
	}
	if setting == record.BoardRankAlone {
		bands[0].Band = record.BandAll
	}
	for part, keys := range [][]string{ask.Returned, ask.Starting} {
		issues := make([]Issue, 0, len(keys))
		for _, key := range keys {
			issues = append(issues, input(key))
		}
		if part == 1 {
			slices.SortFunc(issues, func(a, b Issue) int {
				return cmp.Or(cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.Key, b.Key))
			})
		}
		for _, i := range issues {
			band := 0
			if setting == record.PriorityFirst {
				band = len(bands) - 1
				if level := i.Priority.Level(); level != nil {
					band = *level
				}
			}
			if part == 0 {
				bands[band].Returned = append(bands[band].Returned, i.Key)
			} else {
				bands[band].Starting = append(bands[band].Starting, i.Key)
			}
		}
	}
	for _, band := range bands {
		if len(band.Returned)+len(band.Starting) != 0 {
			d.Bands = append(d.Bands, band)
		}
	}
	for _, band := range d.Bands {
		for _, key := range slices.Concat(band.Returned, band.Starting) {
			if d.First == "" && slices.Contains(ask.Waiting, key) {
				d.First = key
			}
		}
	}
	for _, key := range ask.Holding {
		below := d.First != "" && fixtureRanksAbove(input(d.First), input(key), setting)
		d.Holders = append(d.Holders, record.RankHolder{Issue: key, BelowFirst: below})
	}
	return d
}

func fixtureRanksAbove(a, b Issue, setting record.RankSetting) bool {
	if setting == record.PriorityFirst && a.Priority != b.Priority {
		return b.Priority == record.NoPriority || a.Priority != record.NoPriority && a.Priority < b.Priority
	}
	return a.Rank < b.Rank
}

func Read(ctx context.Context, pool store.TxPool, ask intake.RankAsk) (*record.RankDecision, error) {
	return store.ReadOnly(ctx, pool, "read fixture delivery rank", func(ctx context.Context, tx pgx.Tx) (*record.RankDecision, error) {
		keys := slices.Concat(ask.Returned, ask.Starting, ask.Holding)
		issues, err := record.NewStore().IssuesByKey(ctx, tx, keys)
		if err != nil {
			return nil, err
		}
		byKey := make(map[string]Issue, len(issues))
		for _, i := range issues {
			byKey[i.Key] = Issue{Rank: i.Rank, Priority: i.AdmissionPriority(), Seq: i.LastDispatchSeq}
		}
		for _, key := range keys {
			if _, ok := byKey[key]; !ok {
				return nil, fmt.Errorf("fixture has no rank input for %s", key)
			}
		}
		return PriorityDecision(ask, func(key string) Issue { return byKey[key] }), nil
	})
}

type RankAdmission interface {
	TakeRankAsk() (intake.RankAsk, bool)
	RankDecision() (uint64, *record.RankDecision)
}

func Drain(t testing.TB, pool store.TxPool, handlers ...intake.Handler) {
	t.Helper()
	for _, handler := range handlers {
		a, ok := handler.(RankAdmission)
		if !ok {
			continue
		}
		if err := DrainAdmission(pg.Worker(t.Context(), pg.ClassSupervise), pool, a, handlers...); err != nil {
			t.Fatal(err)
		}
	}
}

func DrainAdmission(ctx context.Context, pool store.TxPool, a RankAdmission, handlers ...intake.Handler) error {
	return Answer(ctx, pool, a, func(ctx context.Context, ask intake.RankAsk) (*record.RankDecision, error) {
		return Read(ctx, pool, ask)
	}, handlers...)
}

func Answer(ctx context.Context, pool store.TxPool, a RankAdmission, read func(context.Context, intake.RankAsk) (*record.RankDecision, error), handlers ...intake.Handler) error {
	for {
		ask, ok := a.TakeRankAsk()
		if !ok {
			return nil
		}
		decision, err := read(ctx, ask)
		if err != nil {
			return fmt.Errorf("read fixture delivery rank: %w", err)
		}
		id := fmt.Sprintf("rank-fixture:%s:%p:%d", ask.Project, a, ask.ID)
		result, err := intake.ApplyFact(ctx, pool, "fixture", id, intake.RankDecisionRead{Ask: ask, Answer: decision}, handlers...)
		if err != nil || result.Refusal != nil {
			return fmt.Errorf("apply fixture delivery rank: %+v, %v", result, err)
		}
		if got, _ := a.RankDecision(); got != ask.ID {
			return fmt.Errorf("fixture delivery rank for %+v was discarded", ask)
		}
	}
}
