package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	retroWaitAhead       = 10 * time.Minute
	retroWaitingOn       = "the deploy of the merge to finish before the retro reads its numbers"
	retroWaitOutboxSweep = time.Second
)

type retroWaitWalk struct {
	r     *ownerStepsRig
	clock *hourClock
	agent *stepClaimant
}

func (w *retroWaitWalk) declare() api.WaitView {
	t := w.r.t
	t.Helper()
	wakeAt := w.clock.Now().UTC().Add(retroWaitAhead).Truncate(time.Second)
	status, body := w.r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: w.agent.token, SessionID: w.agent.session,
		Secret: w.agent.secret, WaitingOn: retroWaitingOn, WakeAt: wakeAt.Format(time.RFC3339)}, false)
	if status != http.StatusOK {
		t.Fatalf("the declared wait of the retro's agent %s = %d %s, want 200 on the retro's own run; the daemon's wait lines:\n%s",
			w.agent.token, status, body, w.waitLines(""))
	}
	var answer api.WaitResponse
	if err := json.Unmarshal(body, &answer); err != nil || answer.Wait == nil {
		t.Fatalf("decode the declared wait of %s from %s: %v", w.agent.token, body, err)
	}
	got := *answer.Wait
	if got.Issue != w.r.key || got.Generation != 1 || got.Task != "a" || got.Kind != record.PlaceRetro || got.Claim != w.agent.token ||
		got.WaitingOn != retroWaitingOn || !got.WakeAt.Equal(wakeAt) {
		t.Fatalf("the declared wait of the retro's agent = %+v, want the wait until %s on run 1 of %s, task a, kind %s, claim %s",
			got, wakeAt, w.r.key, record.PlaceRetro, w.agent.token)
	}
	stored := w.storedWait(got.ID)
	if stored.kind != record.PlaceRetro || stored.task != "a" || stored.claim != string(w.agent.token) || stored.mark != string(record.RunOpen) || stored.ended {
		t.Fatalf("the stored run of wait %s = %+v, want the retro's open run of task a under %s with the wait standing", got.ID, stored, w.agent.token)
	}
	var onMerge int
	if err := w.r.st.Pool().QueryRow(context.Background(), `select count(*) from step_starts where issue = $1 and kind = $2 and declared_wait is not null`,
		w.r.key, record.PlaceMerge).Scan(&onMerge); err != nil {
		t.Fatalf("read the merger's runs of %s: %v", w.r.key, err)
	}
	if onMerge != 0 {
		t.Fatalf("%d merge runs of %s hold a declared wait, want none: the retro's wait is its own run's", onMerge, w.r.key)
	}
	return got
}

func (w *retroWaitWalk) timeComes(wait api.WaitView) {
	t := w.r.t
	t.Helper()
	if ahead := wait.WakeAt.Sub(w.clock.Now()); ahead >= 0 {
		w.clock.pass(ahead + time.Second)
	}
	pool := w.r.st.Pool()
	tag, err := pool.Exec(context.Background(), `update outbox set next_at = now() where issue = $1 and kind = $2 and payload->>'id' = $3 and next_at = $4`,
		w.r.key, string(record.OutboxKindWaitDue), wait.ID, wait.WakeAt)
	if err != nil || tag.RowsAffected() != 1 {
		var queued []time.Time
		if rows, err := pool.Query(context.Background(), `select next_at from outbox where issue = $1 and kind = $2 and payload->>'id' = $3`,
			w.r.key, string(record.OutboxKindWaitDue), wait.ID); err == nil {
			queued, _ = pgx.CollectRows(rows, pgx.RowTo[time.Time])
		}
		t.Fatalf("bring the wait_due row of wait %s, due at its time %s, due now: %d rows, %v; the queued rows of the wait are due at %v",
			wait.ID, wait.WakeAt.Format(time.RFC3339), tag.RowsAffected(), err, queued)
	}
}

func (w *retroWaitWalk) startComesDue(wait api.WaitView) {
	t := w.r.t
	t.Helper()
	var ended storedRetroWait
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		ended = w.storedWait(wait.ID)
		return ended.ended
	}) || ended.cause != "its time came" {
		t.Fatalf("the retro's wait %s at its time = %+v, want ended by its time; the daemon's wait lines:\n%s", wait.ID, ended, w.waitLines(wait.ID))
	}
	if starts := w.writtenStarts(wait.ID); len(starts) != 1 {
		t.Fatalf("the starts written for wait %s at its time = %v, want one", wait.ID, starts)
	}
	if _, err := w.r.st.Pool().Exec(context.Background(), `update outbox set next_at = least(next_at, now()) where issue = $1 and kind = $2 and payload->>'waitId' = $3`,
		w.r.key, string(record.OutboxKindSupervise), wait.ID); err != nil {
		t.Fatalf("bring the start of wait %s due now: %v", wait.ID, err)
	}
}

func (w *retroWaitWalk) writtenStarts(id string) []string {
	t := w.r.t
	t.Helper()
	rows, err := w.r.st.Pool().Query(context.Background(), `select payload::text from outbox_written where issue = $1 and kind = $2 and payload->>'waitId' = $3 order by id`,
		w.r.key, string(record.OutboxKindSupervise), id)
	if err != nil {
		t.Fatalf("read the starts written for wait %s: %v", id, err)
	}
	starts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the starts written for wait %s: %v", id, err)
	}
	return starts
}

type storedRetroWait struct {
	kind, task, claim, mark string
	place, starts           int64
	ended                   bool
	cause, by               string
}

func (w *retroWaitWalk) storedWait(id string) storedRetroWait {
	t := w.r.t
	t.Helper()
	var s storedRetroWait
	if err := w.r.st.Pool().QueryRow(context.Background(), `select kind, task, place, starts, claim, run, declared_wait ? 'endedAt',
		coalesce(declared_wait->>'endCause', ''), coalesce(declared_wait->>'endedBy', '')
		from retained_runs where issue = $1 and declared_wait->>'id' = $2`, w.r.key, id).
		Scan(&s.kind, &s.task, &s.place, &s.starts, &s.claim, &s.mark, &s.ended, &s.cause, &s.by); err != nil {
		t.Fatalf("read the run of wait %s of %s: %v", id, w.r.key, err)
	}
	return s
}

func (w *retroWaitWalk) waitLines(id string) string {
	var lines []string
	for line := range strings.Lines(w.r.logs.String()) {
		var entry struct {
			Msg   string `json:"msg"`
			Claim string `json:"claim"`
			Wait  string `json:"wait"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil || !strings.Contains(entry.Msg, "wait") {
			continue
		}
		if entry.Claim == string(w.agent.token) || id != "" && entry.Wait == id {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	if len(lines) == 0 {
		return "(none)"
	}
	return strings.Join(lines, "\n")
}
