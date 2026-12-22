package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// TestTheRecordRouteAnswersAtTheObservedProjectSize uses the observed issue count, one synthetic
// pull request per added issue, and the three-second readOwnerAccepting deadline.
//
//nolint:paralleltest // the record read has a three-second deadline that load from other tests could use up.
func TestTheRecordRouteAnswersAtTheObservedProjectSize(t *testing.T) {
	r := newObservedRig(t)
	ctx := t.Context()
	const issueCount = 5978
	var existing int
	if err := r.pool.QueryRow(ctx, `select count(*) from issues where project = 'LEGION'`).Scan(&existing); err != nil {
		t.Fatal(err)
	}
	if existing <= 0 || existing >= issueCount {
		t.Fatalf("fixture has %d issues before the history, want between 1 and %d", existing, issueCount)
	}
	n := issueCount - existing
	if _, err := r.pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		select 'LEGION-' || (10000 + n), 'LEGION-' || (10000 + n), 'LEGION', 'history', 'done', 1, 'done', '', 0
		from generate_series(1, $1::int) n`, n); err != nil {
		t.Fatal(err)
	}
	tag, err := r.pool.Exec(ctx, `insert into pull_requests
		select (jsonb_populate_record(p, jsonb_build_object('issue', 'LEGION-' || (10000 + n),
			'number', 10000 + n, 'branch', 'legion/LEGION-' || (10000 + n)))).*
		from pull_requests p cross join generate_series(1, $1::int) n
		where p.repo = 'acme/widgets' and p.number = 303`, n)
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != int64(n) {
		t.Fatalf("inserted %d historical pull requests, want %d", tag.RowsAffected(), n)
	}
	var total int
	if err := r.pool.QueryRow(ctx, `select count(*) from issues where project = 'LEGION'`).Scan(&total); err != nil || total != issueCount {
		t.Fatalf("fixture has %d issues, want %d: %v", total, issueCount, err)
	}
	var log testlog.Buffer
	server := api.NewServer("127.0.0.1", 0, api.Options{
		State: r.src, StateTransactions: r.claims.Pool(), OperatorToken: testOperatorToken, Log: slog.New(slog.NewJSONHandler(&log, nil)),
	})
	requestCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req := operatorStateRequest("/legion/v1/issues/LEGION-174/record").WithContext(requestCtx)
	answer := httptest.NewRecorder()
	started := time.Now()
	server.Handler.ServeHTTP(answer, req)
	elapsed := time.Since(started)
	if answer.Code != http.StatusOK {
		t.Fatalf("record route with %d issues: HTTP %d, body %s, log %s", issueCount, answer.Code, answer.Body, log.String())
	}
	t.Logf("record route: HTTP %d in %s with %d issues and %d added pull requests; no record-source failure", answer.Code, elapsed, issueCount, n)
	missingRequest := operatorStateRequest("/legion/v1/issues/LEGION-999999/record").WithContext(ctx)
	missing := httptest.NewRecorder()
	server.Handler.ServeHTTP(missing, missingRequest)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("missing record = HTTP %d, want 404: %s", missing.Code, missing.Body)
	}
	wholeRequest := operatorStateRequest("/legion/v1/state").WithContext(ctx)
	whole := httptest.NewRecorder()
	server.Handler.ServeHTTP(whole, wholeRequest)
	if whole.Code != http.StatusOK {
		t.Fatalf("whole state with %d issues: HTTP %d, body %s", issueCount, whole.Code, whole.Body)
	}
	var state struct {
		Issues map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(whole.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if len(state.Issues) < issueCount {
		t.Fatalf("whole state lists %d issues, want at least %d", len(state.Issues), issueCount)
	}
	want, found := state.Issues["LEGION-174"]
	if !found || !bytes.Equal(bytes.TrimSpace(answer.Body.Bytes()), bytes.TrimSpace(want)) {
		t.Fatalf("record route body differs from its full-state entry: record %s, full %s", answer.Body, want)
	}
}

// The record route's production reader (source.Record) builds each issue's entry from the live
// claims, its issue's claims and its live tree's members' claims, and no read of every claim of
// the project: over the observed rig's issues in every phase, done children with retired claims
// and a role with two claims among them, beside the fixture's history of 10,000 retired claims of
// other issues and trees, each issue's record equals its entry in the whole state the same source
// answers (source.State), its slot state and stall arms included; every claims read the trace sees
// is of a kind in recordRouteKinds, and no claims statement names an issue of the history.
// One issue holds an observation of a pod that no
// path could read and a person's confirmation of it, which its record carries as its entry does.
// It also checks scoped pull-request and hold reads, unrecorded and missing issues, and a control
// that removes a related root.
func TestTheRecordRouteReadsOnlyItsTreesAndTheLiveClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newObservedRig(t)
	seedHistory(t, r.pool, false)
	// The records of a pod of LEGION-174 that no path could read, keyed on the claim token's
	// spelling of the project, as the idle rule writes them.
	const withRecords = "LEGION-174"
	if err := r.claims.RecordPodHold(ctx, store.PodHold{
		Project: "legion", Issue: withRecords, Reason: "background_work", Detail: "record fixture", At: observedAt,
	}); err != nil {
		t.Fatal(err)
	}
	// Older migrations could leave multiple standing reasons at the same timestamp.
	if _, err := r.pool.Exec(ctx, `insert into pod_holds (project, issue, reason, detail, first_at, at, passes)
		values ('legion', $1, 'unpushed_work', 'newest id', $2, $2, 1)`, withRecords, observedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `insert into pod_holds (project, issue, reason, detail, first_at, at, passes, ended)
		values ('legion', $1, 'ended', 'later ended hold', $2, $2, 1, true)`, withRecords, observedAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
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
	if hold := whole.Issues[withRecords].PodHold; hold == nil || hold.Reason != "unpushed_work" {
		t.Fatalf("the whole state's standing hold = %+v, want the newest id at the tied time", hold)
	}
	unrecorded := []string{"LEGION-7", "LEGION-8"} // The rig's claims on issues with no record.
	for _, key := range append(slices.Clone(r.keys), unrecorded...) {
		inState, recorded := whole.Issues[key]
		if !recorded {
			t.Fatalf("the whole state does not list fixture issue %s", key)
		}
		mark := trace.mark()
		record := snapshot(func(ctx context.Context, tx pgx.Tx) (api.State, error) {
			state, _, err := src.Record(ctx, tx, key, nil)
			return state, err
		})
		if len(record.Issues) != 1 {
			t.Errorf("the record of %s projects %d issues, want one", key, len(record.Issues))
		}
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
		sent := trace.since(mark)
		var pullReads int
		for _, statement := range sent {
			if !strings.Contains(statement.SQL, "from pull_requests") {
				continue
			}
			if !strings.Contains(statement.SQL, "from pull_requests where issue = any($1)") {
				t.Errorf("record of %s sent an unexpected pull request read: %s", key, statement.SQL)
				continue
			}
			pullReads++
			if len(statement.Args) != 1 {
				t.Fatalf("record of %s: pull request read has %d arguments, want one", key, len(statement.Args))
			}
			issues, ok := statement.Args[0].([]string)
			if !ok || !slices.Equal(issues, []string{key}) {
				t.Errorf("record of %s reads pull requests for %v, want only %s", key, statement.Args[0], key)
			}
		}
		wantPullReads := 1
		if inState.Status == string(api.Unrecorded) {
			wantPullReads = 0
		}
		if pullReads != wantPullReads {
			t.Errorf("record of %s sent %d batched pull request reads, want %d", key, pullReads, wantPullReads)
		}
		var holdReads int
		for _, statement := range sent {
			if !strings.Contains(statement.SQL, "from pod_holds") {
				continue
			}
			if !strings.Contains(statement.SQL, "from pod_holds where project = $1") || !strings.Contains(statement.SQL, "first_at, at, passes") {
				t.Errorf("record of %s sent an unexpected pod hold read: %s", key, statement.SQL)
				continue
			}
			holdReads++
			if !strings.Contains(statement.SQL, "issue = $2") || len(statement.Args) != 2 ||
				statement.Args[0] != "legion" || statement.Args[1] != key {
				t.Errorf("record of %s read pod holds without the issue key: %s %v", key, statement.SQL, statement.Args)
			}
		}
		if holdReads != 1 {
			t.Errorf("record of %s sent %d standing hold reads, want one", key, holdReads)
		}
		reads := claimsReads(t, sent)
		for _, read := range reads {
			for _, method := range read.methods {
				if !slices.Contains(recordRouteKinds, method.kind) {
					t.Errorf("the record of %s sent a claims read of kind %s (%s), which reads beyond its issue, its live tree and the live claims: %v",
						key, method.kind, method.key, read)
				}
			}
		}
		for _, read := range reads {
			if slices.ContainsFunc(read.stringArgs(), historyKey) {
				t.Errorf("the record of %s read %v, which names an issue of the history", key, read)
			}
		}
	}
	mark := trace.mark()
	missing := snapshot(func(ctx context.Context, tx pgx.Tx) (api.State, error) {
		state, _, err := src.Record(ctx, tx, "LEGION-999999", nil)
		return state, err
	})
	if len(missing.Issues) != 0 {
		t.Errorf("the missing issue projected %d entries, want none", len(missing.Issues))
	}
	for _, statement := range trace.since(mark) {
		if strings.Contains(statement.SQL, "from pull_requests") || strings.Contains(statement.SQL, "from pod_holds") {
			t.Errorf("missing issue sent an unnecessary read: %s", statement.SQL)
		}
	}
	const root = "LEGION-170"
	if got := whole.Issues[withRecords].RootRank; got != root {
		t.Fatalf("control needs root rank %s on %s, got %q", root, withRecords, got)
	}
	withoutRoot := *src
	withoutRoot.records = omitRecordIssue{Store: src.records, key: root}
	control := snapshot(func(ctx context.Context, tx pgx.Tx) (api.State, error) {
		state, _, err := withoutRoot.Record(ctx, tx, withRecords, nil)
		return state, err
	})
	if got := control.Issues[withRecords].RootRank; got == whole.Issues[withRecords].RootRank {
		t.Fatalf("control omitted root %s but the record still has its rank %q", root, got)
	}
	t.Logf("control: omitting root %s changes %s's root rank from %q to %q",
		root, withRecords, whole.Issues[withRecords].RootRank, control.Issues[withRecords].RootRank)
}

// recordRouteKinds are the kinds of the claims statement inventory
// (store/testdata/claims-statements.txt) whose reads the record route may send: a claim by its
// token, one issue's or the named issues' claims, a session's, a tree's and the live claims. Every
// other kind, shown among them (Store.ShownClaimsTx), reads claims across the project.
var recordRouteKinds = []string{"token", "issue", "issue-probe", "issues", "issue-architects", "session", "tree", "tree-live", "live"}

// omitRecordIssue removes a related issue from the projection's input as a negative control.
type omitRecordIssue struct {
	record.Store
	key string
}

func (s omitRecordIssue) Issues(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
	issues, err := s.Store.Issues(ctx, tx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(issues, func(issue record.Issue) bool { return issue.Key == s.key }), nil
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

func TestIssueRecordReadsQuietActivityFromTheReceivingTreesClaims(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newObservedRig(t)
	const old, receiver, member, sibling = "LEGION-99020", "LEGION-99021", "LEGION-99022", "LEGION-99023"
	now := time.Now().UTC().Truncate(time.Microsecond)
	want := now.Add(-10 * time.Minute)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issues
			(key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq, moved_at, linger_until)
			values ($1,$1,null,'LEGION','old root','done',1,'backlog','A',0,$5,$6),
			       ($2,$2,null,'LEGION','receiving root','implementing',1,'in_progress','B',0,$5,null),
			       ($3,$1,$2,'LEGION','moved member','testing',1,'testing','C',0,$5,null),
			       ($4,$1,$2,'LEGION','moved sibling','testing',1,'testing','D',0,$5,null)`,
			old, receiver, member, sibling, now.Add(-2*time.Hour), now.Add(time.Hour)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ('legion', $1, 1, 'workflow')`, receiver); err != nil {
			return err
		}
		for _, key := range []string{member, sibling} {
			if err := r.records.PutIssueManager(ctx, tx, key, record.Manager{
				Tree: receiver, ManagedAway: true, Operation: "53d3c7f4-fce4-45e6-8e68-9700f4aeb03d",
			}); err != nil {
				return err
			}
		}
		// A retired claim is not in the project's live claim scan. The record can see this
		// movement only if it reads the sibling as a member of the receiving tree.
		_, err := tx.Exec(ctx, `insert into claims
			(token, project, tree, issue, role, generation, state, step_at, session, session_file,
			 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-legion-legion-99023-tester','legion',$1,$2,'tester',1,'retired',$3,'','',0,0,0,0)`,
			old, sibling, want)
		return err
	}); err != nil {
		t.Fatalf("seed the two carried issues and the retired worker's movement: %v", err)
	}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		for _, fixture := range []struct{ key, environment string }{{receiver, receiver}, {member, old}} {
			state, _, err := r.src.Record(ctx, tx, fixture.key, nil)
			if err != nil {
				return err
			}
			view, shown := state.Issues[fixture.key]
			if !shown || view.Tree != fixture.environment {
				t.Errorf("record of %s has environment %q (shown %t), want %s", fixture.key, view.Tree, shown, fixture.environment)
			}
			if view.TreeMovedAt == nil || !view.TreeMovedAt.Equal(want) {
				t.Errorf("record of %s has tree movement %v, want the sibling's step at %s", fixture.key, view.TreeMovedAt, want)
			}
		}
		return nil
	}); err != nil {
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
