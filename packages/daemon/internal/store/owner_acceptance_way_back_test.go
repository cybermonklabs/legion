package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ownerToldVersion is 20261128211638_step_owner_told, whose header carries the way back of the
// release whose owner does a step, and ownerToldRelease names that release in a failure.
const (
	ownerToldVersion = 20261128211638
	ownerToldRelease = "the release whose owner does a step"
)

// ownerDoesAStepWayBack is block A of the way back the header of ownerToldVersion carries, with
// <PROJECT> for the project that rolls back: the statement that runs once for each project that
// rolls back, before block B. A way back of another shape stops the test by name, since a block
// this cannot read is a block the test would pass while running nothing.
func ownerDoesAStepWayBack(t *testing.T) string {
	t.Helper()
	block := wayBackOf(t, ownerToldVersion, ownerToldRelease)
	blockA, _, found := strings.Cut(block, "\n-- Block B:")
	if !found || !strings.HasPrefix(blockA, "-- Block A:") {
		t.Fatalf("the way back of %s is not block A then block B:\n%s", ownerToldRelease, block)
	}
	return blockA
}

// refusedBeforeOwnerDoesAStep is why the release before the one whose owner does a step refuses
// row, "" where it takes it. The current decoder still reads the supported shapes. The saved
// task-stopped notice is an earlier release's shape and is read by its historical kind alone.
func refusedBeforeOwnerDoesAStep(t *testing.T, row record.OutboxRow) string {
	t.Helper()
	if row.Kind == record.OutboxKindNotice {
		var fields struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(row.Payload, &fields); err != nil {
			t.Fatalf("read the historical notice on row %d: %v", row.ID, err)
		}
		if fields.Kind == "task-stopped" {
			return ""
		}
	}
	if notice, ok := decodedRow(t, row).(record.Notice); ok && notice.Kind == record.OwnerStepNotice {
		return fmt.Sprintf("unknown notice kind %q", notice.Kind)
	}
	return ""
}

// decodedRow is this release's decode of row, which fails the test where it refuses the row.
func decodedRow(t *testing.T, row record.OutboxRow) record.OutboxPayload {
	t.Helper()
	value, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("this release's decode of row %d: %v", row.ID, err)
	}
	return value
}

// The operator's statement of the release whose owner does a step (ownerDoesAStepWayBack) leaves
// the project whose daemon rolls back only queued rows the release before reads: it deletes its
// owner-step notices. Another project's owner-step rows stand as they are, and so does every row
// the release before reads, of either project: a phase-finished notice, a task-stopped notice and
// a suspend. Block A runs as the migration's header gives it, with <PROJECT> LEGION. Each kept
// row of LEGION takes the release before's decode. Kept rows of both projects retain their contents,
// including the historical stop notice the current decoder cannot read.
//
// Two controls. Before the block, the release before's decode refuses each owner-step row and
// takes each other row, so the test sees the rows the statement exists for. And the same block
// with its project predicate taken off deletes OTHER's owner-step rows too.
//
// What this cannot show is the earlier daemon running: its binary is not here, so its decode is
// the hand-written stand-in above (refusedBeforeOwnerDoesAStep).
func TestTheOwnersAcceptanceWayBackLeavesTheReleaseBeforeRowsItReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	queuedAt := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	type queued struct {
		name         string
		payload      record.OutboxPayload
		legacyNotice json.RawMessage
		deletes      bool
	}
	rowsOf := func(project string) []queued {
		key, tree := project+"-208", project+"-208"
		token, err := claim.NewToken(strings.ToLower(project), key, claim.RoleArchitect)
		if err != nil {
			t.Fatalf("the token of %s's architect: %v", key, err)
		}
		return []queued{
			{name: "an owner-step", deletes: true, payload: record.Notice{Kind: record.OwnerStepNotice, Role: "acceptance",
				Phase: phase.Accepting, Reason: "Continue root. Issue: " + key + ". Phase: accepting.",
				OwnerStep: &record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}}},
			{name: "a task-stopped notice", legacyNotice: json.RawMessage(fmt.Sprintf(
				`{"kind":"task-stopped","role":"tester","phase":"testing","stoppedBy":%q,"reason":%q}`,
				token, "task a of "+key+" was stopped by its owner"))},
			{name: "a phase-finished notice", payload: record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing}},
			{name: "a suspend", payload: record.SuperviseRequest{Op: "end_session", Tree: tree, Role: claim.RoleImplementer, Generation: 1}},
		}
	}
	scoped := ownerDoesAStepWayBack(t)
	unscoped := strings.ReplaceAll(scoped, ownerStepsProjectPredicate, "")
	for _, tc := range []struct {
		name  string
		block string
		// otherKept says whether OTHER's rows stand as they were queued after the block.
		otherKept bool
	}{
		{name: "control: the block without its project predicate deletes the other project's rows too", block: unscoped},
		{name: "the block leaves the project that rolls back only rows the release before reads", block: scoped, otherKept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.otherKept && unscoped == scoped {
				t.Fatalf("block A of the way back of %s holds no %q to take off: no statement of it names the project that rolls back", ownerToldRelease,
					ownerStepsProjectPredicate)
			}
			store := emptyStore(t)
			migrateThrough(t, store, legacyOwnerStopBacklogVersion-1)
			type queuedRow struct {
				project string
				queued
				original record.OutboxRow
				id       int64
			}
			var rows []queuedRow
			for _, project := range []string{"LEGION", "OTHER"} {
				for _, q := range rowsOf(project) {
					issue := project + "-208"
					row := record.OutboxRow{Issue: issue, NextAt: queuedAt, Kind: record.OutboxKindNotice, Payload: q.legacyNotice}
					if q.legacyNotice == nil {
						var err error
						row, err = record.NewOutboxRow(issue, q.payload, queuedAt)
						if err != nil {
							t.Fatalf("queue %s of %s: %v", q.name, project, err)
						}
					}
					var id int64
					if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
						values ($1, $2, $3, 0, $4, '') returning id`, string(row.Kind), row.Issue, row.Payload, row.NextAt).Scan(&id); err != nil {
						t.Fatalf("insert %s of %s: %v", q.name, project, err)
					}
					row.ID = id
					if refused := refusedBeforeOwnerDoesAStep(t, row); (refused != "") != q.deletes {
						t.Fatalf("the release before's decode of %s of %s refuses it with %q; the control wants it to refuse the owner-step rows alone, "+
							"or this test cannot see the rows the statement exists for", q.name, project, refused)
					}
					rows = append(rows, queuedRow{project: project, queued: q, original: row, id: id})
				}
			}

			if _, err := store.Pool().Exec(ctx, strings.ReplaceAll(tc.block, "<PROJECT>", "LEGION"), pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatalf("run block A of the way back of %s: %v", ownerToldRelease, err)
			}

			for _, q := range rows {
				rolledBack := q.project == "LEGION" || !tc.otherKept
				var kind string
				var payload []byte
				var samePayload bool
				err := store.Pool().QueryRow(ctx, `select kind, payload, payload = $2::jsonb from outbox where id = $1`,
					q.id, q.original.Payload).Scan(&kind, &payload, &samePayload)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("read row %d: %v", q.id, err)
				}
				stands, gone := err == nil, rolledBack && q.deletes
				if stands == gone {
					t.Errorf("after the block %s of %s (row %d) stands: %t, want %t", q.name, q.project, q.id, stands, !gone)
				}
				if !stands {
					continue
				}
				row := record.OutboxRow{ID: q.id, Kind: record.OutboxKind(kind), Issue: q.project + "-208", Payload: payload}
				if row.Kind != q.original.Kind || !samePayload {
					t.Errorf("after the block %s of %s (row %d) holds %s %s, want %s %s",
						q.name, q.project, q.id, row.Kind, payload, q.original.Kind, q.original.Payload)
				}
				if q.legacyNotice == nil && !reflect.DeepEqual(decodedRow(t, row), decodedRow(t, q.original)) {
					t.Errorf("after the block %s of %s (row %d) decodes differently from the original", q.name, q.project, q.id)
				}
				if refused := refusedBeforeOwnerDoesAStep(t, row); rolledBack && refused != "" {
					t.Errorf("after the block the release before refuses %s of %s (row %d) with %q, want it read", q.name, q.project, q.id, refused)
				}
			}
		})
	}
}
