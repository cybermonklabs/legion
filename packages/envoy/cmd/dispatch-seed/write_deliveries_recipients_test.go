package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheSeedsDeliveriesHaveTheRecipientsOfTheirEvents(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSeedLockFixture(t)
	for number := 1; number <= 2; number++ {
		f.run.plan.asks = append(f.run.plan.asks, askPlan{
			ID:    fmt.Sprintf("5eed0000-0000-4000-c000-%012d", number),
			Issue: 0, Document: -1, BlockDoc: -1, Options: 2, State: "open",
			CreatedAt: baseTime.Add(time.Duration(number) * time.Hour),
		})
	}
	f.run.plan.sessions = []string{"seed-recipient-session"}
	f.run.sizes = sizes{WindowDeliveries: 2, OldSessionWindowDeliveries: 2}
	if err := f.run.writeAsks(ctx); err != nil {
		t.Fatalf("write the asks the deliveries answer and decline: %v", err)
	}
	deliveries := f.run.planDeliveries()
	types := make([]string, 0, len(deliveries))
	for _, planned := range deliveries {
		types = append(types, planned.eventType)
	}
	slices.Sort(types)
	if !slices.Equal(types, []string{"ask.answered", "ask.resolved"}) {
		t.Fatalf("planDeliveries planned %v, want one ask.answered and one ask.resolved", types)
	}
	if err := f.run.writeDeliveries(ctx); err != nil {
		t.Fatalf("write the deliveries: %v", err)
	}

	type recipient struct {
		Kind, Addressee, Reason string
		Place                   int
		PersonWords, AtCommit   bool
		AtTheEvent              bool
	}
	for _, planned := range deliveries {
		id := f.run.plan.asks[planned.item].ID
		rows, err := f.database.Pool.Query(ctx, `
			select r.addressee_kind, r.addressee, r.reason, r.place, r.person_words, r.at_commit, r.event_at = e.created_at
			from events e join event_recipients r on r.event_id = e.id
			where e.issue_key = $1 and e.type = $2 and e.payload->>'id' = $3
			order by r.place
		`, seedLockIssue, planned.eventType, id)
		if err != nil {
			t.Fatalf("read the recipients of the %s event of ask %s: %v", planned.eventType, id, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[recipient])
		if err != nil {
			t.Fatalf("read the recipients of the %s event of ask %s: %v", planned.eventType, id, err)
		}
		var want []recipient
		for index, session := range planned.sessions {
			want = append(want, recipient{
				Kind: model.RecipientKindSession, Addressee: session, Reason: model.RecipientReasonPublished,
				Place: index + 1, PersonWords: true, AtTheEvent: true,
			})
		}
		if len(want) == 0 {
			t.Fatalf("the %s event of ask %s is planned for no session, so it can show no recipient", planned.eventType, id)
		}
		if !slices.Equal(got, want) {
			t.Errorf("the seed wrote the recipients %+v of the %s event of ask %s, want %+v", got, planned.eventType, id, want)
		}
	}
}
