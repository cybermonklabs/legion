package api

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// unsentAskServer is a server whose reads of asks a test queues and never sends.
func unsentAskServer() *server {
	return &server{deps: Deps{Store: &store.Store{Pool: new(store.Pool)}}}
}

// queuedReads are the statements that queue adds to a batch, without those that bound their time.
func queuedReads(queue func(b *pgx.Batch)) []*pgx.QueuedQuery {
	var batch pgx.Batch
	queue(&batch)
	return slices.DeleteFunc(batch.QueuedQueries, func(q *pgx.QueuedQuery) bool { return statementBoundName(q.SQL) != "" })
}

func queuedCase(t testing.TB, ctx context.Context, reader asks.Reader, c asks.Case) []*pgx.QueuedQuery {
	t.Helper()
	return queuedReads(func(b *pgx.Batch) {
		if _, err := unsentAskServer().askReads().Queue(ctx, b, reader, c); err != nil {
			t.Fatalf("queue the read of asks: %v", err)
		}
	})
}

var (
	askBesideNames  = []string{"openedEventIDsStatement", "asks.Rewordings", "refs.QueueAskBacklinkCounts", "refs.AskPartRowsStatement"}
	askHistoryNames = []string{"asks.Edits", "asks.Followers", "asks.Answers", "asks.Reaches"}
)

func queuedBeside(t testing.TB, ctx context.Context, who model.Actor, ids []string) []*pgx.QueuedQuery {
	t.Helper()
	return queuedReads(func(b *pgx.Batch) {
		reads := unsentAskServer().askReads()
		answer, err := reads.Queue(ctx, &pgx.Batch{}, asks.Reader{Who: who}, asks.Picked(ids))
		if err != nil {
			t.Fatalf("queue the read of asks: %v", err)
		}
		reads.QueueBeside(ctx, b, who, answer)
	})
}

func queuedHistories(ctx context.Context, ids []string) []*pgx.QueuedQuery {
	return queuedReads(func(b *pgx.Batch) { unsentAskServer().askReads().QueueHistoriesUnchecked(ctx, b, ids, true) })
}

func nameAskStatements(t *testing.T, ctx context.Context, add func(name, sql string)) {
	t.Helper()
	page, alice := &asks.Page{Limit: 1}, "alice"
	for name, c := range map[string]asks.Case{
		"asks.One": asks.One(missingReadID), "asks.Picked": asks.Picked([]string{missingReadID}),
		"asks.OfIssue": asks.OfIssue("RINB-1", asks.StateAll, nil), "asks.OfDocument": asks.OfDocument(missingReadID, asks.StateAll, nil),
	} {
		add(name, queuedCase(t, ctx, asks.Reader{}, c)[0].SQL)
	}
	paged := map[string][]asks.Case{
		"asks.OfIssue":    {asks.OfIssue("RINB-1", asks.StateAll, page)},
		"asks.OfDocument": {asks.OfDocument(missingReadID, asks.StateAll, page)},
	}
	for _, projects := range [][]string{nil, {"RINB"}} {
		all := asks.Filter{State: asks.StateOpen, Projects: projects}
		mine := all
		mine.WaitsOn = &alice
		paged["asks.Across(all)"] = append(paged["asks.Across(all)"], asks.Across(nil, all, page))
		paged["asks.Across(me)"] = append(paged["asks.Across(me)"], asks.Across(nil, mine, page))
	}
	for name, cases := range paged {
		for _, c := range cases {
			queued := queuedCase(t, ctx, asks.Reader{}, c)
			add(name+" count", queued[0].SQL)
			add(name+" page", queued[1].SQL)
		}
	}
	for _, of := range []*string{nil, &alice} {
		add("asks.Waiting", queuedCase(t, ctx, asks.Reader{Snoozes: alice}, asks.Waiting(nil, "", of, false))[0].SQL)
	}
	for index, queued := range queuedBeside(t, ctx, model.Actor{}, []string{missingReadID}) {
		add(askBesideNames[index], queued.SQL)
	}
	for index, queued := range queuedHistories(ctx, []string{missingReadID}) {
		add(askHistoryNames[index], queued.SQL)
	}
	probe := new(statementProbe)
	_, _ = unsentAskServer().askReads().In(probe).ListOpen(ctx, nil, asks.OpenScope{}, nil)
	add("asks.ListOpen", probe.sql)
}
