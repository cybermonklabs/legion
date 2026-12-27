//go:build twobuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/publishertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const providerRollbackRelease = "5e8059887bc096d81b6c372e959e47a5f677b0d1"

func TestProviderCopiesKeepTheirIdentityAndOrderAcrossBothBuilds(t *testing.T) {
	t.Parallel()
	build := openPinnedBuild(t, "DISPATCH_PROVIDER_ROLLBACK_BUILD", providerRollbackRelease, "provider rollback", "providerRollbackRelease")
	for _, previousFirst := range []bool{true, false} {
		for _, role := range []string{"", "legion-qq-x-reviewer", "lead-reviewer"} {
			t.Run(fmt.Sprintf("previous-first=%t/role=%s", previousFirst, role), func(t *testing.T) {
				t.Parallel()
				dispatchSlots.reserve(t, 2)
				builds := newTwoBuildsOf(t, build)
				publisher := publishertest.Connect(t, []string{builds.nats}, nil, envoybus.PublisherClocks{})
				stream := publishertest.StreamOf(t, publisher)
				stream.SeedRoleHolders(t, map[string]string{}, time.Now())
				ctx := testwait.Context(t)
				route, recipient := "session:provider-copy-recipient", contracts.LegacyAgentSubject("provider-copy-recipient")
				if role != "" {
					route, recipient = "role:"+role, envoybus.KeptRoleSubject(role)
				}
				if _, err := builds.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('PP', 'Provider copies', 'alice')`); err != nil {
					t.Fatal(err)
				}
				if _, err := builds.database.Pool.Exec(ctx, `
					insert into issues (key, project_key, number, title, route, created_by, rank)
					values ('PP-1', 'PP', 1, 'Across builds', $1, '{"kind":"user","id":"alice"}', 'U')
				`, route); err != nil {
					t.Fatalf("create the routed owner: %v", err)
				}
				first := builds.startCurrent
				next := builds.startPrevious
				if previousFirst {
					first, next = builds.startPrevious, builds.startCurrent
				}
				holder := first(t, nil)
				testwait.Until(t, "the first build holding the publisher", func() (bool, bool) {
					publishing, err := storedTwoBuildPublishing(holder)
					return publishing, err == nil && publishing
				})
				settled := appendMessage(t, builds.database, "PP-1")
				awaitProviderMarked(t, builds, []model.Event{settled})
				settledCopies := stream.StoredMessages(t, ctx, recipient)
				if len(settledCopies) != 1 {
					t.Fatalf("settled control has %d recipient copies, want one", len(settledCopies))
				}
				canonical := contracts.DispatchIssueSubject("PP", "PP-1", "message.created")
				legacy := contracts.LegacyDispatchIssueSubject("PP-1", "message.created")
				if role != "" {
					wantDestination := contracts.RoleSubject(contracts.RoleProject(role), role)
					if previousFirst {
						wantDestination = contracts.RoleTopicPrefix + role
					}
					var destinations []string
					if err := builds.database.Pool.QueryRow(ctx, `select published_destinations from events where id = $1`, settled.ID).Scan(&destinations); err != nil || !slices.Contains(destinations, wantDestination) {
						t.Fatalf("first build recorded %v (%v), want its own role destination %s", destinations, err, wantDestination)
					}
				}
				gate, err := builds.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = gate.Rollback(context.Background()) }()
				var gatePID int32
				if err := gate.QueryRow(ctx, `select pg_backend_pid() from pg_advisory_xact_lock(7347, 5)`).Scan(&gatePID); err != nil {
					t.Fatal(err)
				}
				if _, err := builds.database.Pool.Exec(ctx, `
					create function hold_provider_mark() returns trigger language plpgsql as $$
					begin
						if new.issue_key = 'PP-1' and new.published_at is not null then
							perform pg_advisory_xact_lock(7347, 5);
						end if;
						return new;
					end $$;
					create trigger hold_provider_mark before update on events for each row execute function hold_provider_mark();
				`); err != nil {
					t.Fatal(err)
				}
				written := appendProviderPair(t, builds)
				before := testwait.Until(t, "both copies stored before their settlement", func() ([]envoybus.StoredMessage, bool) {
					copies := stream.StoredMessages(t, ctx, recipient)
					return copies, len(copies) == 3 && stream.StoredCount(t, canonical) == 3
				})
				testwait.Until(t, "the stored batch waiting before its database mark", func() (int, bool) {
					var waiting int
					if err := builds.database.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
						where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, gatePID).Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					return waiting, waiting != 0
				})
				var marked int
				if err := builds.database.Pool.QueryRow(ctx, `select count(*) from events where id = any($1) and published_at is not null`, []int64{written[0].ID, written[1].ID}).Scan(&marked); err != nil || marked != 0 {
					t.Fatalf("events marked before the crash = %d (%v), want zero", marked, err)
				}
				if err := holder.Cmd.Process.Kill(); err != nil {
					t.Fatalf("SIGKILL the first build after it stored both copies: %v", err)
				}
				holder.WaitExit(t, "SIGKILL after it stored both copies")
				testwait.Until(t, "no backend of the killed build left waiting to mark an event", func() (int, bool) {
					var waiting int
					if err := builds.database.Pool.QueryRow(ctx, `select count(pg_terminate_backend(pid)) from pg_stat_activity
						where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, gatePID).Scan(&waiting); err != nil {
						t.Fatalf("terminate the killed build's backends: %v", err)
					}
					return waiting, waiting == 0
				})
				if err := gate.Rollback(ctx); err != nil && err != pgx.ErrTxClosed {
					t.Fatal(err)
				}
				if _, err := builds.database.Pool.Exec(ctx, `drop function hold_provider_mark() cascade;
					update duty_holds set expires_at = now() where name = 'dispatch-outbox';`); err != nil {
					t.Fatal(err)
				}
				retrier := next(t, nil)
				awaitProviderMarked(t, builds, written)
				after := stream.StoredMessages(t, ctx, recipient)
				if len(after) != 3 || after[0].Sequence != before[0].Sequence || after[1].Sequence != before[1].Sequence || after[2].Sequence != before[2].Sequence {
					t.Fatalf("retry copies = %+v, before = %+v; want the same three sequences", after, before)
				}
				if got := stream.StoredCount(t, canonical); got != 3 {
					t.Fatalf("project subject has %d copies, want three across the retry", got)
				}
				wantLegacy := uint64(2)
				if previousFirst {
					wantLegacy = 3
				}
				if got := stream.StoredCount(t, legacy); got != wantLegacy {
					t.Fatalf("old-form issue subject has %d copies, want the rollback build's distinct %d", got, wantLegacy)
				}
				later := appendMessage(t, builds.database, "PP-1")
				awaitProviderMarked(t, builds, []model.Event{later})
				copies := stream.StoredMessages(t, ctx, recipient)
				want := []int64{settled.ID, written[0].ID, written[1].ID, later.ID}
				var got []int64
				for _, copy := range copies {
					var item contracts.Envelope
					if err := json.Unmarshal(copy.Data, &item); err != nil {
						t.Fatal(err)
					}
					var id int64
					if _, err := fmt.Sscan(item.SourceEventID, &id); err != nil {
						t.Fatal(err)
					}
					got = append(got, id)
					key := fmt.Sprintf("dispatch-%d", id)
					wantID := envoybus.ForwardMsgID(key, recipient)
					if role != "" {
						wantID = envoybus.KeptMsgID(key, role)
					}
					if copy.MsgID != wantID {
						t.Fatalf("copy %d stored under %q, want stable id %q", id, copy.MsgID, wantID)
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("recipient history = %v, want %v", got, want)
				}
				if role != "" {
					assertProviderKeepAgain(t, builds, stream, role, settledCopies[0], settled.ID)
				}
				stop(t, retrier)
			})
		}
	}
}

func appendProviderPair(t *testing.T, builds *twoBuilds) []model.Event {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	broker := events.NewBroker()
	var written []model.Event
	for _, body := range []string{"first", "second"} {
		event, err := broker.Append(ctx, tx, model.Event{IssueKey: new("PP-1"), Type: "message.created",
			Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.Message{ID: uuid.NewString(), IssueKey: new("PP-1"), Body: body}})
		if err != nil {
			t.Fatal(err)
		}
		written = append(written, event)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return written
}

func awaitProviderMarked(t *testing.T, builds *twoBuilds, written []model.Event) {
	t.Helper()
	ids := make([]int64, len(written))
	for i, event := range written {
		ids[i] = event.ID
	}
	testwait.Until(t, "the retry build settling every stored event", func() (int, bool) {
		var count int
		if err := builds.database.Pool.QueryRow(testwait.Context(t), `select count(*) from events where id = any($1) and published_at is not null`, ids).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count, count == len(ids)
	})
}

func assertProviderKeepAgain(t *testing.T, builds *twoBuilds, stream *publishertest.Stream, role string, first envoybus.StoredMessage, eventID int64) {
	t.Helper()
	ctx := testwait.Context(t)
	var item contracts.Envelope
	if err := json.Unmarshal(first.Data, &item); err != nil {
		t.Fatal(err)
	}
	stream.PublishKeptExpiry(t, ctx, envoybus.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, DedupeKey: item.DedupeKey, Role: role,
		Attempt: 1, Sequence: first.Sequence, KeptAt: first.Time.UnixMilli(), DroppedAt: first.Time.Add(time.Hour).UnixMilli(),
	})
	wantID := envoybus.KeptAttemptMsgID(item.DedupeKey, role, 2)
	testwait.Until(t, "the other build keeping the first build's expired role copy again", func() (string, bool) {
		last, err := stream.LastStored(t, ctx, envoybus.KeptRoleSubject(role))
		if err != nil {
			return err.Error(), false
		}
		return last.MsgID, last.MsgID == wantID
	})
	var outcome string
	if err := builds.database.Pool.QueryRow(ctx, `select outcome from outbox_role_copy_expiries where event_id = $1 and role = $2 and keep_attempt = 1`, eventID, role).Scan(&outcome); err != nil || outcome != "kept" {
		t.Fatalf("expired copy outcome = %q (%v), want kept", outcome, err)
	}
}
