package outbox

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
)

func TestAnEventPublishedInItsStateRowAloneIsNotOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("session:s1"))
	written := messagesOn(t, database, "T-1", 3)
	deps := withHeldRoles(Deps{Store: database})
	publishThrough := func(id int64) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set published_at = now() where id <= $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	publishThrough(written[1].ID)
	requireUnsent(t, deps, "with two of three events published", map[string]int64{sendOwnerTopic: 1, sendSession: 1})
	requireOldestOwed(t, deps, "with two of three events published", &Owed{
		EventID: written[2].ID, Owner: "T-1", Since: written[2].CreatedAt,
		Destinations: []OwedDestination{{Kind: sendOwnerTopic, Key: model.OwedTopicFamily}, {Kind: sendSession, Key: contracts.LegacyAgentSubject("s1")}},
	})
	publishThrough(written[2].ID)
	requireUnsent(t, deps, "with every event published", map[string]int64{})
	requireOldestOwed(t, deps, "with every event published", nil)
}

func TestTheOwedReadsLookUpTheirOwnEventsAsHistoryGrows(t *testing.T) {
	t.Parallel()
	const queued = 40
	historyWalk := eventRowsSQL(`(
		select id, created_at, true as due, next_attempt_at, array[id] as candidates, 1 as window_size
		from event_delivery where published_at is null and (payload ->> 'pending') is distinct from 'true'
		order by created_at, id
	)`, "$1", protectionUnread) + " order by r.created_at, r.id"
	for _, history := range []int{1000, 10000} {
		t.Run(fmt.Sprintf("after %d published events", history), func(t *testing.T) {
			t.Parallel()
			database := seedOwedAmongHistory(t, history, queued)
			for _, planMode := range explaintest.PlanCacheModes {
				explain := func(query string) json.RawMessage {
					return explaintest.ExplainBuffered(t, t.Context(), database.Pool,
						explaintest.Statement{SQL: query, Args: []any{model.RecordEventTypes}}, planMode, "json")
				}
				requireOwedLookups(t, explain(owedEventsSQL), "the read of the oldest under "+planMode, queued)
				requireOwedLookups(t, explain(owedCountSQL), "the count under "+planMode, queued)
				read := 0.0
				plan := explain(historyWalk)
				for _, scan := range explaintest.ScanReads(t, plan) {
					if scan.Relation == "events" || scan.Relation == "event_delivery_state" {
						read += scan.RowsRead
					}
				}
				if read < float64(history) {
					t.Errorf("control: under %s a read that leaves the queue out read %.0f rows of events and their state, want the %d events of the history:\n%s", planMode, read, history, plan)
				}
			}
		})
	}
}

func seedOwedAmongHistory(t *testing.T, history, queued int) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`insert into events (issue_key, seq, type, actor, payload, notify)
			select 'T-1', n, 'workflow.task.changed', '{"kind":"system","id":"history"}', '{}', false
			from generate_series(1, $1::int) n`, []any{history}},
		{`update event_delivery_state set published_at = now() where published_at is null`, nil},
		{`insert into events (issue_key, seq, type, actor, payload, notify)
			select 'T-1', $1::int + n, 'issue.updated', '{"kind":"system","id":"queued"}', '{}', false
			from generate_series(1, $2::int) n`, []any{history, queued}},
		{`insert into events (issue_key, seq, type, actor, payload, notify)
			values ('T-1', $1::int + 1, 'message.created', '{"kind":"user","id":"alice"}', '{"pending":true}', false)`, []any{history + queued}},
		{`analyze events, event_delivery_state, event_delivery_queue`, nil},
	} {
		if _, err := database.Pool.Exec(t.Context(), step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.sql, err)
		}
	}
	return database
}

func requireOwedLookups(t *testing.T, plan json.RawMessage, subject string, queued int) {
	t.Helper()
	keys := map[string]string{"events": "events_pkey", "event_delivery_state": "event_delivery_state_pkey"}
	read := map[string]float64{}
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Node.Loops == 0 {
			continue
		}
		read[scan.Relation] += scan.RowsRead
		key, keyed := keys[scan.Relation]
		if keyed && (scan.Node.Index != key || !explaintest.CondNamesFirstKey(scan.Node.IndexCond, "id")) {
			t.Errorf("%s: %s under `%s`, want each row looked up by its id through %s:\n%s", subject, scan, scan.Node.IndexCond, key, plan)
		}
	}
	for _, relation := range []string{"events", "event_delivery_state", "event_delivery_queue"} {
		if read[relation] != float64(queued) {
			t.Errorf("%s reads %.0f rows of %s, want the %d it owes:\n%s", subject, read[relation], relation, queued, plan)
		}
	}
}
