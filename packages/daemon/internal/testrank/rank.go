// Package testrank supplies Dispatch's default ranking to in-process admission rigs.
package testrank

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// Issue is the rank input a fixture supplies for one candidate.
type Issue struct {
	Key, Rank string
	Priority  record.Priority
	Seq       int64
}

// Decision orders the exact request by priority, then by board rank for starts. These
// fixtures have no rank borrowed from blocked issues; tests of that rule use real Dispatch.
func Decision(project string, returned, starting []string, issue func(string) Issue) *record.RankDecision {
	d := &record.RankDecision{Project: project, Setting: record.PriorityFirst, ReadAt: time.Now(),
		ReadSet: record.RankReadSet{Issues: map[string]int64{}, Projects: map[string]int64{project: 1}}, Bands: []record.RankBand{}}
	var bands [5]record.RankBand
	for i, label := range [...]string{"P0", "P1", "P2", "P3", "none"} {
		bands[i] = record.RankBand{Band: label, Returned: []string{}, Starting: []string{}}
	}
	for part, keys := range [][]string{returned, starting} {
		issues := make([]Issue, 0, len(keys))
		for _, key := range keys {
			i := Issue{}
			if issue != nil {
				i = issue(key)
			}
			i.Key = key
			d.ReadSet.Issues[key] = i.Seq
			issues = append(issues, i)
		}
		if part == 1 {
			slices.SortFunc(issues, func(a, b Issue) int {
				return cmp.Or(cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.Key, b.Key))
			})
		}
		for _, i := range issues {
			band := 4
			if i.Priority >= record.P0 && i.Priority <= record.P3 {
				band = int(i.Priority - record.P0)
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
	return d
}

// Read models the board from the fixture's recorded issues, in a snapshot separate from
// the rank fact. It is only for rigs with no Dispatch board of their own.
func Read(ctx context.Context, pool store.TxPool, ask intake.RankAsk) (*record.RankDecision, error) {
	return store.ReadOnly(ctx, pool, "read fixture delivery rank", func(ctx context.Context, tx pgx.Tx) (*record.RankDecision, error) {
		records := record.NewStore()
		byKey := make(map[string]Issue, len(ask.Starting)+len(ask.Returned))
		for _, keys := range [][]string{ask.Returned, ask.Starting} {
			for _, key := range keys {
				i, err := records.Issue(ctx, tx, key)
				if err != nil {
					return nil, err
				}
				if i == nil {
					return nil, fmt.Errorf("fixture has no rank input for %s", key)
				}
				byKey[key] = Issue{Rank: i.Rank, Priority: i.AdmissionPriority(), Seq: i.LastDispatchSeq}
			}
		}
		return Decision(ask.Project, ask.Returned, ask.Starting, func(key string) Issue { return byKey[key] }), nil
	})
}

// Drain answers the committed asks of the admission handler before a synchronous rig
// inspects the result. The whole-daemon rigs instead run the real reader against their board.
func Drain(t testing.TB, pool store.TxPool, handlers ...intake.Handler) {
	t.Helper()
	for _, handler := range handlers {
		a, ok := handler.(*admit.Admission)
		if !ok {
			continue
		}
		if err := DrainAdmission(store.ForConcurrentWorker(t.Context()), pool, a, handlers...); err != nil {
			t.Fatal(err)
		}
	}
}

// DrainAdmission does the same fixture reads for a rig that reports errors from another goroutine.
func DrainAdmission(ctx context.Context, pool store.TxPool, a *admit.Admission, handlers ...intake.Handler) error {
	for {
		ask, ok := a.TakeRankAsk()
		if !ok {
			return nil
		}
		decision, err := Read(ctx, pool, ask)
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
