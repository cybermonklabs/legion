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
	"github.com/sjawhar/legion/daemon/internal/store"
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
}

func TestRecordMatchesStateForCarriedAndEndedClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newObservedRig(t)
	if _, err := r.pool.Exec(ctx, `insert into issues
		(key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until)
		values
		('LEGION-99010','LEGION-99010',null,'LEGION','open','implementing',1,'in_progress','1',0,null),
		('LEGION-99011','LEGION-99010','LEGION-99010','LEGION','carried','done',1,'done','2',0,null),
		('LEGION-99012','LEGION-99012',null,'LEGION','old','done',1,'done','3',0,$1),
		('LEGION-99013','LEGION-99013',null,'LEGION','ended','done',1,'done','4',0,$1),
		('LEGION-99014','LEGION-99014',null,'LEGION','operator issue','done',1,'done','5',0,$1)`, observedAt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority)
		values ('legion', 'LEGION-99015', 1, 'operator')`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state, failure, failure_cause,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values
		('carried-retired','legion','LEGION-99012','LEGION-99011','tester',1,'','','retired','carried failure','died',0,0,0,0),
		('ended-retired','legion','LEGION-99013','LEGION-99013','tester',1,'','','retired','ended failure','died',0,0,0,0),
		('operator-retired','legion','LEGION-99015','LEGION-99014','tester',1,'','','retired','operator failure','died',0,0,0,0)`); err != nil {
		t.Fatal(err)
	}
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		whole, _, err := r.src.State(ctx, tx)
		if err != nil {
			return err
		}
		for _, key := range []string{"LEGION-99011", "LEGION-99013", "LEGION-99014"} {
			entry, ok := whole.Issues[key]
			if !ok {
				t.Fatalf("state has no %s", key)
			}
			got, _, err := r.src.Record(ctx, tx, key, nil)
			if err != nil {
				return err
			}
			stateJSON, _ := json.Marshal(entry)
			recordJSON, _ := json.Marshal(got.Issues[key])
			if string(stateJSON) != string(recordJSON) {
				t.Errorf("%s record = %s; state = %s", key, recordJSON, stateJSON)
			}
		}
		carried := whole.Issues["LEGION-99011"].Workers["tester"].Claim.Failure
		if carried == nil || carried.Detail != "carried failure" {
			t.Errorf("carried child's failure = %+v", carried)
		}
		operator := whole.Issues["LEGION-99014"].Workers["tester"].Claim.Failure
		if operator == nil || operator.Detail != "operator failure" {
			t.Errorf("open operator tree's failure = %+v", operator)
		}
		if _, ok := whole.Issues["LEGION-99013"].Workers["tester"]; ok {
			t.Error("ended tree still shows its retired tester")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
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
