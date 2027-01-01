//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// unsentAskServer is a server whose reads of asks a test queues and never sends.
func UnsentAskServer() *api.ServerForTest {
	return api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Store: &store.Store{Pool: new(store.Pool)}}})
}

func QueuedCase(t testing.TB, ctx context.Context, reader asks.Reader, c asks.Case) []*pgx.QueuedQuery {
	t.Helper()
	return apitest.QueuedReads(func(b *pgx.Batch) {
		if _, err := api.ServerAskReadsForTest(UnsentAskServer()).Queue(ctx, b, reader, c); err != nil {
			t.Fatalf("queue the read of asks: %v", err)
		}
	})
}

type unsentReads struct{ *apitest.StatementProbe }

func (unsentReads) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return unsentResults{} }

type unsentResults struct{ pgx.BatchResults }

func (unsentResults) Close() error { return apitest.ErrStatementProbe }

func QueuedBeside(t testing.TB, ctx context.Context, who model.Actor, ids []string) []*pgx.QueuedQuery {
	t.Helper()
	return apitest.QueuedReads(func(b *pgx.Batch) {
		reads := api.ServerAskReadsForTest(UnsentAskServer())
		answer, err := reads.Queue(ctx, &pgx.Batch{}, asks.Reader{Who: who}, asks.Picked(ids))
		if err != nil {
			t.Fatalf("queue the read of asks: %v", err)
		}
		reads.QueueBeside(ctx, b, who, answer)
	})
}

func QueuedHistories(ctx context.Context, ids []string) []*pgx.QueuedQuery {
	return apitest.QueuedReads(func(b *pgx.Batch) {
		api.ServerAskReadsForTest(UnsentAskServer()).QueueHistoriesUnchecked(ctx, b, ids, true)
	})
}

func nameAskStatements(t *testing.T, ctx context.Context, add func(name, sql string)) {
	t.Helper()
	page, alice := &asks.Page{Limit: 1}, "alice"
	for name, c := range map[string]asks.Case{
		"asks.One": asks.One(apitest.MissingReadID), "asks.Picked": asks.Picked([]string{apitest.MissingReadID}),
		"asks.OfIssue": asks.OfIssue("RINB-1", asks.StateAll, nil), "asks.OfDocument": asks.OfDocument(apitest.MissingReadID, asks.StateAll, nil),
	} {
		add(name, QueuedCase(t, ctx, asks.Reader{}, c)[0].SQL)
		add(name, QueuedCase(t, ctx, asks.Reader{}, c.Resolved())[0].SQL)
	}
	paged := map[string][]asks.Case{
		"asks.OfIssue":    {asks.OfIssue("RINB-1", asks.StateAll, page)},
		"asks.OfDocument": {asks.OfDocument(apitest.MissingReadID, asks.StateAll, page)},
	}
	for _, projects := range [][]string{nil, {"RINB"}} {
		all := asks.Filter{State: asks.StateOpen, Projects: projects}
		mine := all
		mine.WaitsOn, mine.AwakeAt = &alice, new(time.Now())
		paged["asks.Across(me)"] = append(paged["asks.Across(me)"], asks.Across(nil, mine, page))
		for _, order := range []asks.Order{asks.Oldest, asks.Urgent, asks.Active} {
			all.Order = order
			paged["asks.Across(all)"] = append(paged["asks.Across(all)"], asks.Across(nil, all, page))
		}
	}
	for _, place := range []asks.Place{{Issue: "RINB-1"}, {Document: apitest.MissingReadID}, {Document: apitest.MissingReadID, Issue: "RINB-1", WithOpen: true}} {
		name, picked := "asks.Across(issue)", "asks.OfIssue"
		if place.Document != "" {
			name, picked = "asks.Across(document)", "asks.Across(document)"
		}
		for _, order := range []asks.Order{asks.Oldest, asks.Urgent, asks.Active} {
			c := asks.Across(nil, asks.Filter{State: asks.StateAll, Place: &place, Order: order, Descending: order == asks.Active}, page)
			queued := QueuedCase(t, ctx, asks.Reader{}, c)
			add(name+" count", queued[0].SQL)
			add(picked+" page", queued[1].SQL)
		}
	}
	for name, cases := range paged {
		for _, c := range cases {
			queued := QueuedCase(t, ctx, asks.Reader{}, c)
			add(name+" count", queued[0].SQL)
			add(name+" page", queued[1].SQL)
		}
	}
	for _, of := range []*string{nil, &alice} {
		add("asks.Waiting", QueuedCase(t, ctx, asks.Reader{Snoozes: alice}, asks.Waiting(nil, "", of, false))[0].SQL)
	}
	for index, queued := range QueuedBeside(t, ctx, model.Actor{}, []string{apitest.MissingReadID}) {
		add(apitest.AskBesideNames[index], queued.SQL)
	}
	for index, queued := range QueuedHistories(ctx, []string{apitest.MissingReadID}) {
		add(apitest.AskHistoryNames[index], queued.SQL)
	}
	add("asks.ReadDocument", apitest.QueuedReads(func(b *pgx.Batch) {
		_, _ = api.ServerAskReadsForTest(UnsentAskServer()).In(unsentReads{}).ReadDocument(ctx, b, asks.Place{Document: apitest.MissingReadID})
	})[0].SQL)
	probe := new(apitest.StatementProbe)
	_, _ = api.ServerAskReadsForTest(UnsentAskServer()).In(probe).ListOpen(ctx, nil, asks.OpenScope{}, nil)
	add("asks.ListOpen", probe.Sql)
}
