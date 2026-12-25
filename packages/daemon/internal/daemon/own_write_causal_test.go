package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type causalWriteOutcome string

const (
	causalLanded        causalWriteOutcome = "landed"
	causalRefused       causalWriteOutcome = "refused"
	causalLostCommitted causalWriteOutcome = "lost-answer-committed"
	causalLostUnsent    causalWriteOutcome = "lost-answer-uncommitted"
	causalRetriedUnsent causalWriteOutcome = "uncommitted-then-same-reading-retry"
)

var causalWriteOutcomes = []causalWriteOutcome{causalLanded, causalRefused, causalLostCommitted, causalLostUnsent, causalRetriedUnsent}

type causalWriteDispatch struct {
	dispatch.Client
	outcome causalWriteOutcome
	keys    []string
	written dispatch.Issue
	err     error
}

func (d *causalWriteDispatch) SetStatusAtKeyed(ctx context.Context, reading dispatch.Issue, status, key string) (dispatch.Issue, error) {
	d.keys = append(d.keys, key)
	if d.outcome == causalLostUnsent || d.outcome == causalRetriedUnsent && len(d.keys) == 1 {
		return dispatch.Issue{}, errors.New("the connection ended before the status request was sent")
	}
	if d.outcome == causalRefused {
		if err := d.Client.PostComment(ctx, reading.Key, "A message committed after the status writer's reading.", ""); err != nil {
			return dispatch.Issue{}, err
		}
	}
	d.written, d.err = d.Client.SetStatusAtKeyed(ctx, reading, status, key)
	if d.err == nil && d.outcome == causalLostCommitted {
		return dispatch.Issue{}, errors.New("the status response was lost after Dispatch committed")
	}
	return d.written, d.err
}

type causalRouteStop struct {
	fact   *intake.DispatchIssue
	answer *httptest.ResponseRecorder
}

type causalRig struct {
	*mnwRig
	d         *mnwDispatch
	client    *dispatch.HTTPClient
	sup       *supervisor
	grants    *credential.Grants
	owner     claim.Token
	architect supervise.Claim
	store     *causalStore
	rootSeq   int64
}

func newCausalFixture(t *testing.T) *causalRig {
	t.Helper()
	d, client, rootSeq := causalDispatch(t)
	shared := newCausalStore(t)
	r := newCausalRigOn(t, d, client, rootSeq, shared.pool)
	r.store = shared
	return r
}

func newCausalRig(t *testing.T, d *mnwDispatch, client *dispatch.HTTPClient, rootSeq int64, pool *store.Pool) *causalRig {
	t.Helper()
	r := newCausalRigOn(t, d, client, rootSeq, pool)
	r.seed(t)
	return r
}

func newCausalRigOn(t *testing.T, d *mnwDispatch, client *dispatch.HTTPClient, rootSeq int64, pool *store.Pool) *causalRig {
	t.Helper()
	local := *d
	local.t = t
	r := newMNWRigOn(t, pool, client, "")
	owner, err := claim.NewToken(mnwToken, mnwRoot, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, mnwToken, t.TempDir())
	machine, _, err := createPinnedForTest(t, sup, r.ctx, supervise.Claim{Token: owner, Project: mnwToken, Tree: mnwRoot, Issue: mnwRoot,
		Role: claim.RoleArchitect, State: supervise.StateReady, Session: "ses-causal-owner",
		CapabilityHash: []byte("causal-owner-capability"), PluginContract: api.DaemonAPIVersion()}, "")
	if err != nil {
		t.Fatal(err)
	}
	return &causalRig{mnwRig: r, d: &local, client: client, sup: sup, owner: owner, architect: machine.Claim(), rootSeq: rootSeq}
}

func (r *causalRig) reset(t *testing.T) {
	t.Helper()
	r.store.reset(t)
	r.facts = 0
	r.seen.mu.Lock()
	clear(r.seen.recorded)
	r.seen.recorded = r.seen.recorded[:0]
	r.seen.mu.Unlock()
	r.seed(t)
}

func (r *causalRig) seed(t *testing.T) {
	t.Helper()
	r.mnwRig.t = t
	r.d.t = t
	r.grants = credential.New(nil)
	shown, err := r.client.IssueRow(t.Context(), mnwChild)
	if err != nil {
		t.Fatalf("read the child before the schedule: %v", err)
	}
	closedSeq := shown.LastSeq
	if shown.Status != record.DoneStatus {
		closedSeq = r.d.patch(mnwChild, map[string]any{"status": record.DoneStatus})
	}
	r.liveTree(r.rootSeq, closedSeq)
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.PutMergeSnapshot(ctx, tx, mnwChild, record.Merge{Number: 43, Head: strings.Repeat("1", 40),
			SHA: strings.Repeat("2", 40), Base: "main", Repo: liveRepo, MergedAt: r.clock().Add(-time.Hour)})
		return err
	})
	seedSessionClaim(t, r.pool, string(r.owner), mnwToken, mnwRoot, mnwRoot, "ses-causal-owner")
}

func (r *causalRig) consumerApply(t *testing.T, fact intake.DispatchIssue) {
	t.Helper()
	prepared, err := r.w.prepareRepository(r.ctx, fact)
	if err != nil {
		t.Fatalf("prepare the event %d of %s as the consumer does: %v", fact.Seq, fact.Key, err)
	}
	r.facts++
	if _, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", fmt.Sprintf("causal-consumer-%d", r.facts), prepared, r.handlers...); err != nil {
		t.Fatalf("apply the event %d of %s as the consumer does: %v", fact.Seq, fact.Key, err)
	}
}

var errCausalScheduleEnded = errors.New("the schedule that started this route has ended, and its rig prepares nothing more")

const operatorPersonOfRoute = "operator"

type causalRouteAction struct {
	write int
	kind  string
}

func (a causalRouteAction) String() string { return fmt.Sprintf("%s%d", a.kind, a.write+1) }

func causalEnabled(calls [2]*causalRouteCall) []causalRouteAction {
	var actions []causalRouteAction
	for i, call := range calls {
		if call == nil {
			if i == 0 || calls[i-1] != nil {
				actions = append(actions, causalRouteAction{write: i, kind: "write"})
			}
			continue
		}
		if call.own != nil && !call.ownApplied {
			actions = append(actions, causalRouteAction{write: i, kind: "own"})
		}
		if call.echo != nil && !call.echoApplied {
			actions = append(actions, causalRouteAction{write: i, kind: "echo"})
		}
	}
	return actions
}

type causalEchoRetry struct{}

func (causalEchoRetry) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, &intake.RetryLater{After: time.Second, Waiting: true, Err: errors.New("the first echo waits before its retry")}
}

func (r *causalRig) runCausalSchedule(t *testing.T, askers [2]claim.Role, outcomes [2]causalWriteOutcome, prefix []causalRouteAction,
	pending *[][]causalRouteAction) ([2]*causalRouteCall, []causalRouteAction) {
	t.Helper()
	var calls [2]*causalRouteCall
	var trace []causalRouteAction
	for {
		enabled := causalEnabled(calls)
		if len(enabled) == 0 {
			return calls, trace
		}
		action := enabled[0]
		if len(trace) < len(prefix) {
			action = prefix[len(trace)]
			if !slices.Contains(enabled, action) {
				t.Fatalf("prefix %v names an action %v that is not legal after %v; legal %v", prefix, action, trace, enabled)
			}
		} else {
			for _, alternate := range enabled[1:] {
				next := slices.Clone(trace)
				*pending = append(*pending, append(next, alternate))
			}
		}
		trace = append(trace, action)
		call := calls[action.write]
		switch action.kind {
		case "write":
			calls[action.write] = r.beginCausalRoute(t, askers[action.write], outcomes[action.write])
		case "own":
			call.releaseOnce.Do(func() { close(call.release) })
			answer := testwait.Receive(t, "the status route's own fact and HTTP answer", call.done)
			call.finished, call.ownApplied = true, true
			if answer.Code != http.StatusOK {
				t.Fatalf("the own fact of %v in %v = %d %s, want 200", action, trace, answer.Code, answer.Body)
			}
		case "echo":
			if earlier := calls[0]; action.write == 1 && earlier.echo != nil && !earlier.echoApplied {
				before := ownWriteRowsIn(t, r.pool, mnwChild)
				_, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", fmt.Sprintf("causal-failed-%d", earlier.echo.Seq), *earlier.echo, causalEchoRetry{})
				if !waitsForAnEarlierWrite(err) {
					t.Fatalf("the first event's failed handling = %v, want Waiting RetryLater", err)
				}
				if after := ownWriteRowsIn(t, r.pool, mnwChild); !slices.Equal(after, before) {
					t.Fatalf("the failed handling changed the pending writes from %q to %q, want them rolled back", before, after)
				}
			}
			r.consumerApply(t, *call.echo)
			call.echoApplied = true
		}
	}
}

func causalDispatch(t *testing.T) (*mnwDispatch, *dispatch.HTTPClient, int64) {
	t.Helper()
	d := newMNWDispatch(t)
	dispatchCall(t, d.server.base, http.MethodPut, "/api/v1/projects/"+mnwProject+"/default-repository", map[string]string{"repo": liveRepo}, nil)
	rootSeq := d.patch(mnwRoot, map[string]any{"status": "in_progress", "labels": []string{"legion"}})
	return d, dispatch.New(d.server.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.server.token, nil)), rootSeq
}

func TestAscendingStatusWritesKeepTheEarlierPersonsRequest(t *testing.T) {
	t.Parallel()
	r := newCausalFixture(t)
	askers := [2]claim.Role{record.RequesterPerson, claim.RoleController}
	pending := [][]causalRouteAction{{{write: 0, kind: "write"}, {write: 1, kind: "write"}}}
	cases := 0
	for len(pending) != 0 {
		prefix := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		cases++
		t.Run(fmt.Sprintf("schedule-%d-%v", cases, prefix), func(t *testing.T) {
			r.reset(t)
			calls, trace := r.runCausalSchedule(t, askers, [2]causalWriteOutcome{causalLanded, causalLanded}, prefix, &pending)
			for i, call := range calls {
				if call == nil || call.request == nil || call.own == nil || call.echo == nil || !call.closedAtCall {
					t.Fatalf("trace %v: write %d did not commit from the closed record with its own fact held: %+v", trace, i+1, call)
				}
			}
			if calls[1].readingSeq != calls[0].remote.written.LastSeq {
				t.Fatalf("trace %v: the second write read %d, want the first write's committed sequence %d", trace, calls[1].readingSeq, calls[0].remote.written.LastSeq)
			}
			r.assertCausalRequests(t, calls, trace)
		})
	}
	if cases != 24 {
		t.Fatalf("generated %d representation orders, want all 24 orders of the two own facts and the two events", cases)
	}
}

type causalStore struct {
	pool      *store.Pool
	empty     []string
	seeded    map[string]int64
	held      string
	sequences []string
	owners    []int32
}

func newCausalStore(t *testing.T) *causalStore {
	t.Helper()
	s := &causalStore{pool: isolatedOutboxPool(t), seeded: map[string]int64{}}
	rows, err := s.pool.Query(t.Context(), `select tablename from pg_tables where schemaname = current_schema() order by tablename`)
	if err != nil {
		t.Fatalf("list the store's tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the store's tables: %v", err)
	}
	counts := make([]string, len(tables))
	for i, table := range tables {
		counts[i] = `(select count(*) from ` + pgx.Identifier{table}.Sanitize() + `)`
	}
	var sizes []int64
	if err := s.pool.QueryRow(t.Context(), `select array[`+strings.Join(counts, ",")+`]`).Scan(&sizes); err != nil {
		t.Fatalf("count the rows the migration left: %v", err)
	}
	empty := map[string]bool{}
	for i, table := range tables {
		if count := sizes[i]; count != 0 {
			s.seeded[table] = count
		} else {
			empty[table] = true
		}
	}
	if len(empty) == 0 {
		t.Fatal("the migration left no table empty, so no schedule's rows can be told from its rows")
	}
	emptyAt := map[string]int32{}
	var held []string
	for _, table := range tables {
		if !empty[table] {
			continue
		}
		emptyAt[table] = int32(len(s.empty))
		held = append(held, fmt.Sprintf("(%d, exists (select from %s))", len(s.empty), pgx.Identifier{table}.Sanitize()))
		s.empty = append(s.empty, pgx.Identifier{table}.Sanitize())
	}
	rows, err = s.pool.Query(t.Context(), `select seq.relname, tbl.relname from pg_class seq
		join pg_depend d on d.classid = 'pg_class'::regclass and d.objid = seq.oid and d.refclassid = 'pg_class'::regclass and d.deptype in ('a', 'i')
		join pg_class tbl on tbl.oid = d.refobjid
		where seq.relkind = 'S' and seq.relnamespace = current_schema()::text::regnamespace`)
	if err != nil {
		t.Fatalf("list the store's sequences: %v", err)
	}
	owned, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Sequence, Owner string }])
	if err != nil {
		t.Fatalf("list the store's sequences: %v", err)
	}
	for _, sequence := range owned {
		if at, ok := emptyAt[sequence.Owner]; ok {
			s.sequences, s.owners = append(s.sequences, sequence.Sequence), append(s.owners, at)
		}
	}
	s.held = `select n from (values ` + strings.Join(held, ", ") + `) as held(n, wrote) where wrote
		union select own.n from unnest($1::text[], $2::int[]) as own(seq, n)
		join pg_sequences s on s.schemaname = current_schema() and s.sequencename = own.seq where s.last_value is not null`
	return s
}

func (s *causalStore) count(t *testing.T, table string) int64 {
	t.Helper()
	var count int64
	if err := s.pool.QueryRow(t.Context(), `select count(*) from `+pgx.Identifier{table}.Sanitize()).Scan(&count); err != nil {
		t.Fatalf("count the rows of %s: %v", table, err)
	}
	return count
}

func (s *causalStore) reset(t *testing.T) {
	t.Helper()
	rows, err := s.pool.Query(t.Context(), s.held, s.sequences, s.owners)
	if err != nil {
		t.Fatalf("find the tables the schedule before wrote: %v", err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("find the tables the schedule before wrote: %v", err)
	}
	if len(written) != 0 {
		slices.Sort(written)
		var deletes strings.Builder
		for _, at := range written {
			deletes.WriteString("delete from " + s.empty[at] + ";\n")
		}
		if _, err := s.pool.Exec(t.Context(), deletes.String()); err != nil {
			t.Fatalf("empty the store's tables between schedules: %v", err)
		}
		if _, err := s.pool.Exec(t.Context(), `select setval(format('%I.%I', schemaname, sequencename)::regclass, start_value, false)
			from pg_sequences where schemaname = current_schema() and sequencename = any($1) and last_value is not null`, s.sequences); err != nil {
			t.Fatalf("restart the store's sequences between schedules: %v", err)
		}
	}
	for table, want := range s.seeded {
		if got := s.count(t, table); got != want {
			t.Fatalf("the table %s, which the migration filled with %d rows, holds %d: a schedule changed it", table, want, got)
		}
	}
}

func TestEveryOrderOfTwoStatusRequestsKeepsItsInitiatingRequest(t *testing.T) {
	t.Parallel()
	started := time.Now()
	roles := []claim.Role{record.RequesterPerson, claim.RoleController, claim.RoleArchitect}
	var schedules atomic.Int64
	var resets, routes, checks atomic.Int64
	rows := 0
	var pairs sync.WaitGroup
	for _, first := range roles {
		for _, second := range roles {
			askers := [2]claim.Role{first, second}
			var pairRows [][2]causalWriteOutcome
			for _, firstOutcome := range causalWriteOutcomes {
				for _, secondOutcome := range causalWriteOutcomes {
					rows++
					pairRows = append(pairRows, [2]causalWriteOutcome{firstOutcome, secondOutcome})
				}
			}
			pairs.Go(func() {
				t.Run(fmt.Sprintf("%s-%s", first, second), func(t *testing.T) {
					size := 2
					if second == claim.RoleArchitect {
						size = 1
					}
					fixtures := make(chan *causalRig, size)
					for range size {
						fixtures <- newCausalFixture(t)
					}
					var cases sync.WaitGroup
					for _, outcomes := range pairRows {
						cases.Go(func() {
							t.Run(fmt.Sprintf("%s-%s", outcomes[0], outcomes[1]), func(t *testing.T) {
								pending := [][]causalRouteAction{nil}
								explored := 0
								for len(pending) != 0 {
									prefix := pending[len(pending)-1]
									pending = pending[:len(pending)-1]
									explored++
									schedules.Add(1)
									t.Run(fmt.Sprintf("schedule-%d", explored), func(t *testing.T) {
										r := <-fixtures
										t.Cleanup(func() { fixtures <- r })
										start := time.Now()
										r.reset(t)
										afterReset := time.Now()
										resets.Add(int64(afterReset.Sub(start)))
										calls, trace := r.runCausalSchedule(t, askers, outcomes, prefix, &pending)
										afterRoutes := time.Now()
										routes.Add(int64(afterRoutes.Sub(afterReset)))
										t.Logf("trace %v", trace)
										r.assertCausalRequests(t, calls, trace)
										checks.Add(int64(time.Since(afterRoutes)))
									})
								}
							})
						})
					}
					cases.Wait()
				})
			})
		}
	}
	if rows != 225 {
		t.Fatalf("the matrix holds %d rows, want every pair of the 3 askers and the 5 outcomes: 225", rows)
	}
	pairs.Wait()
	t.Logf("explored %d schedules over %d asker and outcome rows in %s", schedules.Load(), rows, time.Since(started))
	t.Logf("time across fixtures: reset and seed %s; status routes and event application %s; assertions and withdrawals %s",
		time.Duration(resets.Load()), time.Duration(routes.Load()), time.Duration(checks.Load()))
}
