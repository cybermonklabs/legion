package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The record route's production reader (source.Record) builds each issue's entry from the live
// claims, its issue's claims and its live tree's members' claims, and no read of every claim of
// the project: over the observed rig's issues in every phase, done children with retired claims
// and a role with two claims among them, beside the fixture's history of 10,000 retired claims of
// other issues and trees, each issue's record equals its entry in the whole state the same source
// answers (source.State), its slot state and stall arms included; each statement of claims the
// record sends is a line of the inventory, none reads every claim of the project or a page of
// them, and none names an issue of the history. One issue holds an observation of a pod that no
// path could read and a person's confirmation of it, which its record carries as its entry does.
func TestTheRecordRouteReadsOnlyItsTreesAndTheLiveClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newObservedRig(t)
	seedHistory(t, r.pool, false)
	// The records of a pod of LEGION-174 that no path could read, keyed on the claim token's
	// spelling of the project, as the idle rule writes them.
	const withRecords = "LEGION-174"
	if _, err := r.pool.Exec(ctx, `insert into workspace_no_reader_observations
		(project, issue, pod_uid, operation, evidence, observed_at, architect_outbox_id, controller_outbox_id)
		values ('legion', $1, 'pod-unread', 'idle_release', '{"architect: the shim refused workspace-work"}', $2, 900001, 900002)`,
		withRecords, observedAt.Add(-20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into workspace_release_confirmations
		(project, issue, pod_uid, caller_kind, confirmed_by, reason, confirmed_at, started_row)
		values ('legion', $1, 'pod-unread', 'operator', 'operator', 'the record route test', $2, 0)`,
		withRecords, observedAt.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	trace := &claimsTrace{}
	traced := tracedStore(t, r.pool.Config().ConnString(), trace)
	src := r.src
	src.store = traced
	snapshot := func(read func(ctx context.Context, tx pgx.Tx) (api.State, error)) api.State {
		t.Helper()
		var state api.State
		if err := store.TransactWith(ctx, traced.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
			func(ctx context.Context, tx pgx.Tx) error {
				var err error
				state, err = read(ctx, tx)
				return err
			}); err != nil {
			t.Fatal(err)
		}
		return state
	}
	whole := snapshot(func(ctx context.Context, tx pgx.Tx) (api.State, error) {
		state, _, err := src.State(ctx, tx)
		return state, err
	})
	if len(whole.Issues) == 0 {
		t.Fatal("the whole state holds no issue: this proves nothing")
	}
	if view := whole.Issues[withRecords].PodReleaseRecords; view == nil || len(view.Observations) != 1 || len(view.Confirmations) != 1 {
		t.Fatalf("the whole state's %s carries the release records %+v, want one observation and one confirmation: this proves nothing", withRecords, view)
	}
	for _, key := range r.keys {
		inState, recorded := whole.Issues[key]
		if !recorded {
			continue
		}
		mark := trace.mark()
		record := snapshot(func(ctx context.Context, tx pgx.Tx) (api.State, error) {
			state, _, err := src.Record(ctx, tx, key, nil)
			return state, err
		})
		got, err := json.Marshal(record.Issues[key])
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(inState)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("the record of %s = %s,\nwant its entry in the whole state %s", key, got, want)
		}
		reads := claimsReads(t, trace.since(mark))
		if every := projectReads(reads); len(every) != 0 {
			t.Errorf("the record of %s read every claim of the project: %v", key, every)
		}
		for _, read := range reads {
			if slices.ContainsFunc(read.stringArgs(), historyKey) {
				t.Errorf("the record of %s read %v, which names an issue of the history", key, read)
			}
		}
	}

	t.Run("acceptance-first root at its first step", func(t *testing.T) {
		const key = "LEGION-950"
		r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			root := observedIssue(key, key, "", "todo", phase.Admitted)
			if _, err := seedIssueAt(ctx, tx, records, root, phase.Admitted); err != nil {
				return err
			}
			approved := 1
			if err := records.PutGate(ctx, tx, record.DesignGate{
				Issue: key, Step: record.DesignStepSpec, ArtifactID: "artifact-" + key,
				LatestVersion: 1, ApprovedVersion: &approved,
				ApprovedMark: record.EventMark{Seq: 7, At: observedAt.Add(-time.Hour)}, EverOpened: true,
			}); err != nil {
				return err
			}
			return records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: "LEGION", Seq: 1,
				Status: record.Carry("todo"), Parent: record.Carry(""), Blockers: record.Carry([]string{})})
		})
		// An open, ever-opened design gate satisfies ReadFirstPhases and keeps the root out of
		// QueuedRoot; without an open tree lifecycle, firstPhaseStartsNow keeps it out of Waiting.
		// HeldList therefore judges KeepsSlot over the predicted first phase: at_work for the
		// acceptance-first default, versus unclassified when Record omits FirstSteps.
		src.firstSteps = workflow.FirstStepsOf([]stepplan.Step{{Role: "acceptance", Key: "owner"}, {Role: "implementer"}})
		src.admissionCap = 1
		state := snapshot(func(ctx context.Context, tx pgx.Tx) (api.State, error) {
			state, _, err := src.State(ctx, tx)
			return state, err
		})
		one := snapshot(func(ctx context.Context, tx pgx.Tx) (api.State, error) {
			state, _, err := src.Record(ctx, tx, key, nil)
			return state, err
		})
		inState, stateFound := state.Issues[key]
		inRecord, recordFound := one.Issues[key]
		if !stateFound || !recordFound || inState.Phase != phase.Admitted || inState.Why == nil ||
			inState.Why.State != api.WhyUnlisted || inState.Slot != nil ||
			slices.Contains(state.Admission.Waiting, key) ||
			!slices.ContainsFunc(state.Admission.Held, func(held api.HeldIssue) bool {
				return held.Issue == key && held.Reason == record.HeldAtWork
			}) {
			t.Fatalf("acceptance-first premise is not admitted, slotless and unlisted under at_work: issue %+v, admission %+v",
				inState, state.Admission)
		}
		got, err := json.Marshal(inRecord)
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(inState)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("the acceptance-first root's complete record is %s, want its complete state entry %s", got, want)
		}
	})
}

// historyKey is whether arg is an issue key of the history pgplan.HistoryFixture writes, LEGION-1000
// to LEGION-2999, or a token of one.
func historyKey(arg string) bool {
	for _, prefix := range []string{"LEGION-", "legion-legion-legion-"} {
		rest, ok := strings.CutPrefix(arg, prefix)
		if !ok || len(rest) < 4 {
			continue
		}
		digits := rest[:4]
		if len(rest) > 4 && rest[4] != '-' {
			continue
		}
		if digits >= "1000" && digits <= "2999" && strings.Trim(digits, "0123456789") == "" {
			return true
		}
	}
	return false
}
