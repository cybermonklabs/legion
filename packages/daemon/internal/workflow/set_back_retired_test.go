package workflow

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const setBackIssue = "LEGION-100"

const (
	byPerson  = "alice"
	bySession = "session-outside"
	byDaemon  = "daemon"
)

func setBackEvent(seq int64, status string, changed bool, by string) intake.DispatchIssue {
	fact := intake.DispatchIssue{Key: setBackIssue, Type: "issue.updated", Seq: seq, Status: status, Title: "handed over", Rank: "T",
		HandedOver: true, ResolvedRepo: "sjawhar/legion", StatusChanged: changed}
	if changed && status == record.DoneStatus {
		fact.Type = "issue.closed"
	}
	switch by {
	case byDaemon:
		fact.DaemonActor = true
	case bySession:
		fact.ActorSession = bySession
	default:
		fact.PersonActor = by
	}
	return fact
}

func setBackRig(t *testing.T) (*pgxpool.Pool, *Engine) {
	t.Helper()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: setBackIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: setBackIssue, Project: "LEGION", Title: "handed over", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "T",
		HandedOver: true, LastDispatchSeq: 1}, phase.Planning)
	seedTreeLifecycle(t, pool, setBackIssue)
	return pool, testEngine(nil)
}

func setBackRecorded(t *testing.T, pool *pgxpool.Pool, status string, seq int64) {
	t.Helper()
	issue := issueRecord(t, pool, setBackIssue)
	issue.DispatchStatus, issue.LastDispatchSeq = status, seq
	seedIssue(t, pool, *issue)
}

func copyReading(t *testing.T, pool *pgxpool.Pool, key, status string, seq int64) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: seq,
			Status: record.Carry(status), Applied: true})
	})
}

func setBacksOn(t *testing.T, pool *pgxpool.Pool) []record.StatusWrite {
	t.Helper()
	var writes []record.StatusWrite
	for _, row := range issueOutboxOf(t, pool, setBackIssue, string(record.OutboxKindDispatchStatus)) {
		var write record.StatusWrite
		if err := json.Unmarshal(row.payload, &write); err != nil {
			t.Fatalf("decode a status row of %s: %v", setBackIssue, err)
		}
		if write.Kind == record.ReassertStatusRow {
			writes = append(writes, write)
		}
	}
	return writes
}

func sessionRetroSetBack(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	setBackRecorded(t, pool, "in_progress", 11)
	applyMirrored(t, pool, engine, "session-retro", setBackEvent(12, "retro", true, bySession))
	if got, want := setBacksOn(t, pool), []record.StatusWrite{record.ReassertStatusWrite("in_progress", "retro", 12)}; !slices.Equal(got, want) {
		t.Fatalf("set-backs of %s after the session's retro = %+v, want %+v", setBackIssue, got, want)
	}
}

func TestAStatusChangeAfterASetBackRetiresIt(t *testing.T) {
	t.Parallel()
	pool, engine := setBackRig(t)
	sessionRetroSetBack(t, pool, engine)

	applyMirrored(t, pool, engine, "person-in-progress", setBackEvent(13, "in_progress", true, byPerson))
	if left := setBacksOn(t, pool); len(left) != 0 {
		t.Fatalf("set-backs of %s after the person's in_progress at seq 13 = %+v, want none: the change supersedes the set-back of seq 12", setBackIssue, left)
	}
}

func TestALaterSessionsStatusChangeRetiresTheEarlierSetBackAndKeepsItsOwn(t *testing.T) {
	t.Parallel()
	pool, engine := setBackRig(t)
	sessionRetroSetBack(t, pool, engine)

	later := setBackEvent(13, "needs_review", true, bySession)
	later.ActorSession = "session-outside-later"
	applyMirrored(t, pool, engine, "session-needs-review", later)

	if got, want := setBacksOn(t, pool), []record.StatusWrite{record.ReassertStatusWrite("in_progress", "needs_review", 13)}; !slices.Equal(got, want) {
		t.Fatalf("set-backs of %s after the session's needs_review at seq 13 = %+v, want %+v: the change retires the set-back of seq 12 and is set back itself", setBackIssue, got, want)
	}
}

func TestAnEditTheDaemonsChangeOrTheSetBacksOwnEventRetireNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		event intake.DispatchIssue
	}{
		{name: "title-edit", event: func() intake.DispatchIssue {
			edit := setBackEvent(13, "retro", false, byPerson)
			edit.Title = "handed over, renamed"
			return edit
		}()},
		{name: "daemon-status-change", event: setBackEvent(13, "in_progress", true, byDaemon)},
		{name: "equal-sequence-replay", event: setBackEvent(12, "retro", true, bySession)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := setBackRig(t)
			sessionRetroSetBack(t, pool, engine)
			before := setBacksOn(t, pool)

			applyMirrored(t, pool, engine, tc.name, tc.event)

			if got := setBacksOn(t, pool); !slices.Equal(got, before) {
				t.Fatalf("set-backs of %s after the event = %+v, want %+v: it supersedes nothing", setBackIssue, got, before)
			}
		})
	}

	t.Run("sequence-zero-legacy-row", func(t *testing.T) {
		t.Parallel()
		pool, engine := setBackRig(t)
		setBackRecorded(t, pool, "retro", 12)
		copyReading(t, pool, setBackIssue, "retro", 12)
		legacy := record.ReassertStatusWrite("in_progress", "retro", 0)
		seedOutboxRow(t, pool, setBackIssue, legacy)

		applyMirrored(t, pool, engine, "person-in-progress", setBackEvent(13, "in_progress", true, byPerson))
		if got := setBacksOn(t, pool); !slices.Equal(got, []record.StatusWrite{legacy}) {
			t.Fatalf("set-backs of %s after the person's in_progress = %+v, want the legacy row %+v: a row with no sequence is retired by nothing", setBackIssue, got, legacy)
		}
	})

	t.Run("daemon-retro", func(t *testing.T) {
		t.Parallel()
		pool, engine := setBackRig(t)
		setBackRecorded(t, pool, "in_progress", 12)
		routes := record.ReassertStatusWrite("in_progress", "retro", 12)
		seedOutboxRow(t, pool, setBackIssue, routes)

		applyMirrored(t, pool, engine, "daemon-retro", setBackEvent(13, "retro", true, byDaemon))

		if got := setBacksOn(t, pool); !slices.Equal(got, []record.StatusWrite{routes}) {
			t.Fatalf("set-backs of %s after the daemon's own retro = %+v, want the route's %+v", setBackIssue, got, routes)
		}
	})
}
