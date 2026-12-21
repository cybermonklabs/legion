package workflow

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func statusEvent(seq int64, status string, changed bool) intake.DispatchIssue {
	return intake.DispatchIssue{Key: basisAncestor, Type: "issue.updated", Seq: seq, Status: status, Title: "ancestor", Rank: "T",
		HandedOver: true, ResolvedRepo: "sjawhar/legion", StatusChanged: changed}
}

func setBacksOn(t *testing.T, pool *pgxpool.Pool) []record.StatusWrite {
	t.Helper()
	var writes []record.StatusWrite
	for _, row := range issueOutboxOf(t, pool, basisAncestor, string(record.OutboxKindDispatchStatus)) {
		var write record.StatusWrite
		if err := json.Unmarshal(row.payload, &write); err != nil {
			t.Fatalf("decode a status row: %v", err)
		}
		if write.Kind == record.ReassertStatusRow {
			writes = append(writes, write)
		}
	}
	return writes
}

func TestOnlyANewerNonDaemonStatusChangeRetiresASetBack(t *testing.T) {
	t.Parallel()
	personChange := statusEvent(13, "in_progress", true)
	personChange.PersonActor = "alice"
	sessionChange := statusEvent(13, "needs_review", true)
	sessionChange.ActorSession = "later-session"
	edit := statusEvent(13, "retro", false)
	edit.PersonActor = "alice"
	daemonChange := statusEvent(13, "retro", true)
	daemonChange.DaemonActor = true
	replayed := statusEvent(12, "retro", true)
	replayed.ActorSession = "outside-session"
	prior := record.ReassertStatusWrite("in_progress", "retro", 12)
	for _, tc := range []struct {
		name string
		fact intake.DispatchIssue
		want []record.StatusWrite
	}{
		{"newer person move", personChange, nil},
		{"newer session move", sessionChange, []record.StatusWrite{record.ReassertStatusWrite("in_progress", "needs_review", 13)}},
		{"title edit", edit, []record.StatusWrite{prior}},
		{"daemon move", daemonChange, []record.StatusWrite{prior}},
		{"equal sequence", replayed, []record.StatusWrite{prior}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, _ := registeredPending(t)
			ancestor := issueRecord(t, pool, basisAncestor)
			ancestor.LastDispatchSeq, ancestor.DispatchStatus = prior.ObservedSeq, prior.ObservedStatus
			seedAt(t, pool, *ancestor, ancestor.Phase)
			seedOutboxRow(t, pool, basisAncestor, prior)
			applyMirrored(t, pool, engine, "status", tc.fact)
			if got := setBacksOn(t, pool); !slices.Equal(got, tc.want) {
				t.Fatalf("set-backs of %s = %+v, want %+v", basisAncestor, got, tc.want)
			}
		})
	}
}
