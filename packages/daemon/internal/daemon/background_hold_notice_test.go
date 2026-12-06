package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The holder's notice is queued once for each episode of a hold: a second ask after a restart,
// with the first row still queued or already delivered and deleted, writes no row, and a new
// episode writes one. A write that fails leaves neither the row nor the episode's processed event,
// so the next ask writes it. An issue of another project is refused, with no row and no event.
func TestABackgroundHoldNoticeIsQueuedOnceAcrossARestart(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	boot := func(records record.Store) plan {
		w := &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION"}
		return plan{enqueueOnce: w.enqueueOutboxOnce, project: "legion"}
	}
	held := supervise.Claim{Token: "legion-legion-legion-209-tester", Issue: "LEGION-209", Role: claim.RoleTester}
	notice := supervise.BackgroundHoldNotice{
		DeliveryID: "outbox:1", Phase: phase.Testing, Holder: "legion-legion-legion-209-implementer", HolderGeneration: 1,
		Kinds: []string{"subagent"}, Since: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Episode: "episode-1",
	}
	ask := func(what string, records record.Store, held supervise.Claim, notice supervise.BackgroundHoldNotice, wantQueued, wantWritten bool) {
		t.Helper()
		queued, written, err := boot(records).backgroundHoldNotice(ctx, held, notice)
		if err != nil || queued != wantQueued || written != wantWritten {
			t.Fatalf("%s: queued=%v, written=%v, err=%v; want queued=%v, written=%v and no error",
				what, queued, written, err, wantQueued, wantWritten)
		}
	}

	// A write that fails takes the episode's processed event with it, as they share a transaction.
	queued, written, err := boot(refusedRoleMessages{Store: record.NewStore()}).backgroundHoldNotice(ctx, held, notice)
	if err == nil || queued || written {
		t.Fatalf("a refused row: queued=%v, written=%v, err=%v; want an error and nothing queued", queued, written, err)
	}
	if holdNoticeProcessed(t, pool, notice.Episode) || outboxRows(t, pool) != 0 {
		t.Fatalf("a refused row left the episode processed (%v) or %d outbox rows; want neither",
			holdNoticeProcessed(t, pool, notice.Episode), outboxRows(t, pool))
	}

	ask("the first notice", record.NewStore(), held, notice, true, true)
	assertHoldNoticeRows(t, pool, notice.Holder, 1)
	if !holdNoticeProcessed(t, pool, notice.Episode) {
		t.Fatalf("the first notice did not mark background-hold-notice:%s processed", notice.Episode)
	}
	ask("the same episode after a restart, its row still queued", record.NewStore(), held, notice, true, false)
	assertHoldNoticeRows(t, pool, notice.Holder, 1)

	// The prior daemon already delivered the notice and removed the outbox row.
	if _, err := pool.Exec(ctx, "delete from outbox where issue = $1", held.Issue); err != nil {
		t.Fatalf("remove the delivered notice: %v", err)
	}
	ask("the same episode after a restart, its row delivered", record.NewStore(), held, notice, true, false)
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("outbox holds %d rows after the restart, want none", rows)
	}

	next := notice
	next.Episode = "episode-2"
	ask("a new episode", record.NewStore(), held, next, true, true)
	assertHoldNoticeRows(t, pool, next.Holder, 1)
	if !holdNoticeProcessed(t, pool, next.Episode) {
		t.Fatalf("the new episode's notice did not mark background-hold-notice:%s processed", next.Episode)
	}

	other := supervise.Claim{Token: "legion-other-7-tester", Issue: "OTHER-7", Role: claim.RoleTester}
	foreign := notice
	foreign.Holder, foreign.Episode = "legion-other-7-implementer", "episode-3"
	queued, written, err = boot(record.NewStore()).backgroundHoldNotice(ctx, other, foreign)
	if !errors.Is(err, supervise.ErrHoldNoticeRefused) || queued || written {
		t.Fatalf("another project's issue: queued=%v, written=%v, err=%v; want %v and nothing queued",
			queued, written, err, supervise.ErrHoldNoticeRefused)
	}
	if holdNoticeProcessed(t, pool, foreign.Episode) {
		t.Fatalf("another project's notice marked background-hold-notice:%s processed", foreign.Episode)
	}
	assertHoldNoticeRows(t, pool, next.Holder, 1)
}

// The body names the held task by its role, phase and issue, the work by its kinds and the hold
// by its start, and says what ends the wait; a self-hold says its own work holds its own task,
// and empty kinds say no known kind was reported. It names no claim token and tells no one to
// stop anything.
func TestTheBackgroundHoldNoticeNamesTheTaskTheKindsAndTheStart(t *testing.T) {
	t.Parallel()
	tester := supervise.Claim{Token: "legion-legion-legion-209-tester", Issue: "LEGION-209", Role: claim.RoleTester}
	implementer := claim.Token("legion-legion-legion-209-implementer")
	// The report's own zone is not UTC, so the body's start shows the daemon writes it in UTC; its
	// fraction of a second shows the body names that report's own time, not the second it fell in.
	since := time.Date(2026, 3, 4, 7, 6, 7, 123456789, time.FixedZone("UTC+2", 2*60*60))
	const ends = "The daemon sends that task once this work is finished or stopped and a turn of yours has ended."
	for _, row := range []struct {
		name   string
		notice supervise.BackgroundHoldNotice
		want   []string
		absent []string
	}{
		{
			name: "another role's work",
			notice: supervise.BackgroundHoldNotice{Phase: phase.Testing, Holder: implementer, HolderGeneration: 2,
				Kinds: []string{"async-job", "subagent"}, Since: since, Episode: "episode-other"},
			want:   []string{"Your background work (async-job, subagent)", "the tester's testing task of LEGION-209", "since 2026-03-04T05:06:07.123456789Z.", ends},
			absent: []string{"Your own", "your own"},
		},
		{
			name: "its own work",
			notice: supervise.BackgroundHoldNotice{Phase: phase.Testing, Holder: tester.Token, HolderGeneration: 3,
				Kinds: []string{"subagent"}, Since: since, Episode: "episode-self", Self: true},
			want:   []string{"Your own background work (subagent)", "your own testing task of LEGION-209", "since 2026-03-04T05:06:07.123456789Z.", ends},
			absent: []string{"the tester's"},
		},
		{
			name: "no known kind",
			notice: supervise.BackgroundHoldNotice{Phase: phase.Testing, Holder: implementer, HolderGeneration: 2,
				Since: since, Episode: "episode-none"},
			want: []string{"Your background work (no known kind reported)", "the tester's testing task of LEGION-209", "since 2026-03-04T05:06:07.123456789Z.", ends},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var issue, event string
			var queued []record.OutboxPayload
			p := plan{project: "legion", enqueueOnce: func(_ context.Context, i, e string, payload record.OutboxPayload) (bool, error) {
				issue, event = i, e
				queued = append(queued, payload)
				return true, nil
			}}
			if ok, written, err := p.backgroundHoldNotice(context.Background(), tester, row.notice); err != nil || !ok || !written {
				t.Fatalf("queued=%v, written=%v, err=%v; want one notice written", ok, written, err)
			}
			if issue != tester.Issue || event != "background-hold-notice:"+row.notice.Episode || len(queued) != 1 {
				t.Fatalf("queued %d rows of %s under %q; want one of %s under background-hold-notice:%s",
					len(queued), issue, event, tester.Issue, row.notice.Episode)
			}
			message, ok := queued[0].(record.RoleMessage)
			if !ok || message.Role != string(row.notice.Holder) || message.Conflict != nil {
				t.Fatalf("queued %#v; want a plain role message to %s", queued[0], row.notice.Holder)
			}
			for _, fact := range row.want {
				if !strings.Contains(message.Body, fact) {
					t.Errorf("the body %q does not say %q", message.Body, fact)
				}
			}
			for _, word := range append(row.absent, string(tester.Token), string(implementer), "End the job", "ask the controller") {
				if strings.Contains(message.Body, word) {
					t.Errorf("the body %q says %q", message.Body, word)
				}
			}
		})
	}
}

// refusedRoleMessages is a record store whose Enqueue refuses every role message, as a database
// refusing the row would, after the processed event was marked in the same transaction.
type refusedRoleMessages struct {
	record.Store
}

func (s refusedRoleMessages) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if row.Kind == record.OutboxKindRoleMessage {
		return errors.New("the role message's write fails")
	}
	return s.Store.Enqueue(ctx, tx, row)
}

// holdNoticeProcessed is whether the holder's notice of episode is marked in processed_events.
func holdNoticeProcessed(t *testing.T, pool *store.Pool, episode string) bool {
	t.Helper()
	var processed bool
	if err := pool.QueryRow(context.Background(),
		"select exists(select 1 from processed_events where source = $1 and event_id = $2)",
		terminalSource, "background-hold-notice:"+episode).Scan(&processed); err != nil {
		t.Fatalf("read whether background-hold-notice:%s is processed: %v", episode, err)
	}
	return processed
}

// assertHoldNoticeRows fails unless the outbox holds want rows, each a role message to holder.
func assertHoldNoticeRows(t *testing.T, pool *store.Pool, holder claim.Token, want int) {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select kind, payload from outbox where "+notStateRows)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var kind string
		var payload []byte
		if err := rows.Scan(&kind, &payload); err != nil {
			t.Fatalf("read an outbox row: %v", err)
		}
		var message record.RoleMessage
		if err := json.Unmarshal(payload, &message); err != nil {
			t.Fatalf("decode the %s row's payload: %v", kind, err)
		}
		if kind != string(record.OutboxKindRoleMessage) || message.Role != string(holder) {
			t.Fatalf("the outbox holds a %s row to %q; want a role message to %s", kind, message.Role, holder)
		}
		n++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	if n != want {
		t.Fatalf("the outbox holds %d role messages to %s, want %d", n, holder, want)
	}
}
