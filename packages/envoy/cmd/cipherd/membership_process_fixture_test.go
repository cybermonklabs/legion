//go:build hotreadsprocess && multiprocess

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func membershipConnect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	db, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal("cannot authenticate to owned disposable database")
	}
	t.Cleanup(func() { ctx, cancel := testdb.DropContext(t); defer cancel(); _ = db.Close(ctx) })
	return db
}
func membershipSQL(t testing.TB, db *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("owned membership fixture SQL failed (SQLSTATE=%s)", membershipSQLState(err))
	}
}
func membershipSQLState(err error) string {
	if err == nil {
		return ""
	}
	var state interface{ SQLState() string }
	if errors.As(err, &state) {
		return state.SQLState()
	}
	return "client-error"
}

type membershipProgress struct {
	Generation       int64  `json:"generation"`
	SeedInstalled    bool   `json:"seed_installed"`
	Cursor           string `json:"seed_cursor"`
	Seeded           int64  `json:"seeded_rows"`
	SeedComplete     bool   `json:"seed_complete"`
	Tracking         bool   `json:"tracking_active"`
	Backfilled       int64  `json:"backfilled_rows"`
	Uncomputed       int64  `json:"uncomputed_rows"`
	Reconciled       bool   `json:"reconciled"`
	Anchors, Records int64
	Ready            bool   `json:"ready"`
	Stage            string `json:"failing_stage"`
}

func membershipRead(t *testing.T, db *pgx.Conn) membershipProgress {
	t.Helper()
	var p membershipProgress
	err := db.QueryRow(t.Context(), `select generation,seed_trigger_installed,seed_cursor,seeded_rows,seed_complete,tracking_active,backfilled_rows,(select count(*) from pending_memberships where not computed),reconciled,reconciled_anchors,reconciled_records,ready,failing_stage from pending_membership_generations where generation=pending_membership_version()`).Scan(&p.Generation, &p.SeedInstalled, &p.Cursor, &p.Seeded, &p.SeedComplete, &p.Tracking, &p.Backfilled, &p.Uncomputed, &p.Reconciled, &p.Anchors, &p.Records, &p.Ready, &p.Stage)
	if err != nil {
		t.Fatal("cannot read committed membership progress")
	}
	return p
}
func (p membershipProgress) complete() bool {
	return p.Generation > 0 && p.SeedInstalled && p.SeedComplete && p.Tracking && p.Reconciled && p.Ready && p.Uncomputed == 0 && p.Anchors >= p.Records && p.Stage == ""
}

type membershipAttempt struct {
	PID             int                `json:"process_pid"`
	Exit            int                `json:"exit_code"`
	DurationSeconds float64            `json:"duration_seconds"`
	Command         []string           `json:"command"`
	Progress        membershipProgress `json:"committed_progress"`
	Readback        []string           `json:"readback"`
}
type membershipRunning struct {
	p        *cmdtest.Process
	start    time.Time
	app      string
	proxy    *membershipProxy
	deadline *time.Timer
}

func membershipStartMigrate(t *testing.T, inputs, dsn, app string, proxy *membershipProxy) *membershipRunning {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid fixture URL")
	}
	q := u.Query()
	q.Set("pool_max_conns", "1")
	q.Set("application_name", app)
	u.RawQuery = q.Encode()
	target := u.String()
	if proxy != nil {
		target = proxy.url(t, target)
	}
	cmd := exec.Command(filepath.Join(inputs, "bin/broker"), "migrate")
	cmd.Env = append(pendingEnv(t), "BROKER_DATABASE_URL="+target)
	r := &membershipRunning{start: time.Now(), app: app, proxy: proxy}
	r.p = cmdtest.Start(t, app, cmd)
	// This is the existing command's external whole-command timeout. Its signal
	// reaches the actual released entry point. A later phase never resets it.
	r.deadline = time.AfterFunc(1800*time.Second, func() { _ = cmd.Process.Signal(syscall.SIGTERM) })
	t.Cleanup(func() { r.deadline.Stop() })
	return r
}
func (r *membershipRunning) finish(t *testing.T, db *pgx.Conn) membershipAttempt {
	t.Helper()
	r.p.WaitExit(t, "actual migrate command result")
	r.deadline.Stop()
	a := membershipAttempt{PID: r.p.Cmd.Process.Pid, Exit: r.p.Cmd.ProcessState.ExitCode(), DurationSeconds: time.Since(r.start).Seconds(), Command: []string{r.p.Cmd.Path, "migrate"}, Progress: membershipRead(t, db)}
	for _, line := range strings.Split(r.p.Output.String(), "\n") {
		if strings.HasPrefix(line, "migrate: pending membership ") || line == "migrate: all migrations applied" {
			a.Readback = append(a.Readback, line)
		}
	}
	return a
}
func membershipAwaitGate(t *testing.T, g *membershipGate, r *membershipRunning) membershipStatement {
	t.Helper()
	select {
	case got := <-g.entered:
		return got
	case <-r.p.Exited:
		t.Fatal("UNKNOWN: migrate exited before the required in-phase statement")
	case <-t.Context().Done():
		t.Fatal("UNKNOWN: phase observation cancelled")
	}
	return membershipStatement{}
}
func membershipStartBroker(t *testing.T, f approvalFixture, binary, dsn, public string, extra ...string) *brokerProcess {
	t.Helper()
	env := append(f.baseEnv(dsn, public), f.signInEnv()...)
	env = append(env, metricsListenEnv, drainEnv, "BROKER_SECRETS_PREFIX="+testSecretsPrefix, "BROKER_MACHINE_LOGIN_URL="+public+"/approve")
	env = append(env, extra...)
	cmd := exec.Command(binary)
	cmd.Env = append(pendingEnv(t), env...)
	p := &brokerProcess{Process: cmdtest.Start(t, "membership serving broker", cmd)}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-p.Exited:
		case <-time.After(stopWait(t)):
		}
	})
	p.AwaitListening(t)
	return p
}
func membershipStopBroker(t *testing.T, p *brokerProcess) {
	t.Helper()
	p.Terminate(t)
	p.WaitExit(t, "owned serving shutdown")
	if p.Cmd.ProcessState.ExitCode() != 0 {
		t.Fatal("UNKNOWN: serving process did not stop cleanly")
	}
}

// The one-times SQL is the hotReadFixtureOn population: a million grants and
// 10,000 enrollments, sparse live rows, pre-0013 requests and revoked history.
// Only irrelevant history and other-approver records grow in the tenfold clone.
func membershipTemplate(t *testing.T, e *membershipEvidence, inputs, admin string, scale int, f approvalFixture, public *front) string {
	t.Helper()
	start := time.Now()
	dsn := testdb.DatabaseOn(t, admin, "", "membership_template")
	db := membershipConnect(t, dsn)
	cmd := exec.Command(filepath.Join(inputs, "bin/baseline-broker"), "migrate")
	cmd.Env = append(pendingEnv(t), "BROKER_DATABASE_URL="+dsn)
	if err := cmd.Run(); err != nil {
		t.Fatal("compatible release could not initialize its own schema")
	}
	var present bool
	if db.QueryRow(t.Context(), `select to_regclass('pending_memberships') is not null`).Scan(&present) != nil || present {
		t.Fatal("baseline must be an actual pre-membership release")
	}
	membershipSQL(t, db, `create table membership_process_roles(role_name name primary key)`)
	profiles := membershipBodyConfig(t, f)
	p := membershipStartBroker(t, f, filepath.Join(inputs, "bin/baseline-broker"), dsn, public.URL, "BROKER_PROFILES_FILE="+profiles)
	public.route(t, p)
	pods := f.pods(t, public.URL)
	launch := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	pod := pods.Enroll(launch, "membership-template", approvalPodAccount)
	reply := pods.Ask(pod, approvalSecretName)
	if reply.RecordID == nil || reply.State != "pending" {
		t.Fatal("compatible process did not create the canonical pending record")
	}
	// Clone only via the existing canonical-body fixture helper.
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal("cannot open template fixture store")
	}
	storetest.ClonePendingRecords(t, st, *reply.RecordID, 251)
	st.Close()
	membershipSQL(t, db, `create table hot_enrollments as select 1 i,id from enrollments union all select i,gen_random_uuid() id from generate_series(2,10000) i;
 insert into enrollments(id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at) select h.id,'session','hot-history-'||h.i,e.operator,h.id::text,e.launcher_credential_id,now()+interval '1 day' from hot_enrollments h cross join(select * from enrollments limit 1)e where h.i>1`)
	membershipSQL(t, db, `create table hot_history as select g.i,gen_random_uuid() request_id,gen_random_uuid() grant_id,h.id enrollment_id from generate_series(1,$1::int)g(i) join hot_enrollments h on h.i=1+((g.i-1)%10000)`, 1000000*scale)
	membershipSQL(t, db, `insert into credential_requests(id,body,kind,approver,enrollment_id,expires_at,created_at) select replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'historical','agent_secret',case when i%10=0 then 'ada@example.com' else 'history@example.com' end,enrollment_id,now()-interval '1 day',now()-interval '2 days' from hot_history;
 insert into requests(id,enrollment_id,record_id,reason,state,rules_version,lifetime_seconds,created_at) select request_id,enrollment_id,replace(request_id::text,'-','')||replace(grant_id::text,'-',''),'hot-history','granted','v1',case when i%4=0 then 43200 else 900 end,case when i%4=0 then(select applied_at from broker_schema_migrations where version=13)-interval '1 hour' else now()-interval '1 day' end from hot_history;
 insert into request_secrets(request_id,name,decision,source) select request_id,'HISTORY_KEY','automatic','memory' from hot_history;
 insert into grants(id,request_id,enrollment_id,created_at,expires_at,revoked_at,revoked_by) select grant_id,request_id,enrollment_id,now()-i*interval '1 millisecond',now()-interval '1 hour',case when i%2=0 then now() end,case when i%2=0 then 'broker' end from hot_history`)
	membershipBodyPopulation(t, e, f, public.URL, pods, pod)
	membershipStopBroker(t, p)
	counts := map[string]int64{}
	for _, table := range []string{"grants", "enrollments", "credential_requests", "requests"} {
		var n int64
		if db.QueryRow(t.Context(), "select count(*) from "+table).Scan(&n) != nil {
			t.Fatal("read template counts")
		}
		counts[table] = n
	}
	if counts["grants"] < int64(1000000*scale) || counts["enrollments"] != 10000 {
		t.Fatal("pre-change history population is incomplete")
	}
	e.write(t, map[string]any{"kind": "fixture", "scale": scale, "build_seconds": time.Since(start).Seconds(), "counts": counts, "baseline": e.manifest.Baseline})
	u, _ := url.Parse(dsn)
	name := strings.TrimPrefix(u.Path, "/")
	ctx, cancel := testdb.DropContext(t)
	defer cancel()
	if err := db.Close(ctx); err != nil {
		t.Fatal("close template before file-copy cloning")
	}
	return name
}

type membershipThroughputResult struct {
	SeedSeconds, BackfillSeconds, ReconciliationSeconds, WholeSeconds float64
	SeedRows, BackfillRows, ReconciledRows                            int64
}

func membershipThroughput(t *testing.T, e *membershipEvidence, inputs, admin, template string) membershipThroughputResult {
	t.Helper()
	dsn := testdb.DatabaseOn(t, admin, template, "membership_throughput")
	db := membershipConnect(t, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	r := membershipStartMigrate(t, inputs, dsn, "membership-throughput", proxy)
	a := r.finish(t, db)
	e.write(t, map[string]any{"kind": "throughput-attempt", "attempt": a})
	if a.Exit != 0 || !a.Progress.complete() {
		t.Fatal("one-times initialization measurement failed; retain evidence before the race matrix")
	}
	var seed, backfill, reconcile, end time.Time
	for _, s := range proxy.snapshot() {
		switch s.Class {
		case "seed_select":
			if seed.IsZero() {
				seed = s.At
			}
		case "backfill_select":
			if backfill.IsZero() {
				backfill = s.At
			}
		case "reconcile_anchors":
			if reconcile.IsZero() {
				reconcile = s.At
			}
		case "ready_commit":
			end = s.At
		}
	}
	if seed.IsZero() || backfill.IsZero() || reconcile.IsZero() || end.IsZero() {
		t.Fatal("throughput phase statement history is incomplete")
	}
	return membershipThroughputResult{backfill.Sub(seed).Seconds(), reconcile.Sub(backfill).Seconds(), end.Sub(reconcile).Seconds(), a.DurationSeconds, a.Progress.Seeded, a.Progress.Backfilled, a.Progress.Anchors}
}

func membershipHTTP(t *testing.T, base, token, method, path string, body any) (int, map[string]json.RawMessage) {
	t.Helper()
	reader := membershipJSONReader(t, body)
	status, raw, err := pendingFetch(t.Context(), brokerHTTP, method, base+path, token, reader)
	if err != nil {
		t.Fatal("UNKNOWN: synthetic broker request did not complete")
	}
	var answer map[string]json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &answer) != nil {
		t.Fatal("UNKNOWN: broker returned an undecodable answer")
	}
	return status, answer
}
func membershipLists(t *testing.T, db *pgx.Conn) bool {
	t.Helper()
	var mismatch int64
	// Independent legacy predicates, including retained empty anchors for deletions.
	err := db.QueryRow(t.Context(), `with expected as(select cr.id,cr.approver,cr.created_at,
 (cr.kind='agent_secret' and req.state='pending' and(req.judge_until is null or req.judge_until<=now()) or cr.kind='launcher_credential' and not exists(select 1 from credential_request_events e where e.record_id=cr.id and e.event in('approved','denied','expired','cancelled'))) stored,
 case cr.kind when 'agent_secret' then case when req.state='pending' and(req.pending_expires_at is null or req.pending_expires_at>now()) and req.judge_until>now() then 'held' when req.state='pending' and(req.pending_expires_at is null or req.pending_expires_at>now())then 'pending' when req.state in('pending','expired')then 'expired' when req.state='cancelled' and req.pending_expires_at<=req.decided_at then 'expired' end when 'launcher_credential' then case coalesce((select e.event from credential_request_events e where e.record_id=cr.id and e.event in('approved','denied','expired','cancelled')),'')when 'expired' then 'expired' when '' then case when cr.expires_at<=now()then 'expired' else 'pending' end end end state,
 exists(select 1 from credential_request_dismissals d where d.record_id=cr.id)dismissed from credential_requests cr left join requests req on req.record_id=cr.id)
 select count(*) from expected e full join pending_memberships a on a.record_id=e.id where
 (e.id is null and(a.stored_pending is not null or a.pending is not null or a.expired is not null))or e.id is not null and(a.record_id is null or not a.computed or(a.approver,a.created_at)is distinct from(e.approver,e.created_at)or coalesce(a.stored_pending @>now(),false)is distinct from coalesce(e.stored,false)or coalesce(a.pending @>now(),false)is distinct from coalesce(e.state='pending',false)or coalesce(a.expired @>now(),false)is distinct from coalesce(e.state='expired' and not e.dismissed,false))`).Scan(&mismatch)
	return err == nil && mismatch == 0
}
func membershipJSONReader(t testing.TB, body any) io.Reader {
	t.Helper()
	if body == nil {
		return nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal("encode synthetic membership input")
	}
	return bytes.NewReader(raw)
}
func membershipIndexValidity(t *testing.T, db *pgx.Conn) bool {
	t.Helper()
	var valid bool
	err := db.QueryRow(t.Context(), `select count(*)=6 and bool_and(i.indisvalid and i.indisready)from unnest(array['pending_memberships_pkey','pending_memberships_stored_pending','pending_memberships_pending','pending_memberships_expired_stored','pending_memberships_expired_due','pending_memberships_uncomputed'])n(name)join pg_index i on i.indexrelid=to_regclass(n.name)`).Scan(&valid)
	return err == nil && valid
}

// Keep complete caller-visible ids/cursors in safe evidence, never signed bodies.
func membershipComparePages(t *testing.T, e *membershipEvidence, f approvalFixture, base string) bool {
	t.Helper()
	ok := true
	for _, states := range [][]string{nil, {"pending"}, {"expired"}, {"pending", "expired"}} {
		q := url.Values{"approver": {ada}}
		for _, state := range states {
			q.Add("state", state)
		}
		status, legacy := membershipHTTP(t, base, f.dispatchToken(t), http.MethodGet, "/v1/pending?"+q.Encode(), nil)
		var complete []struct {
			ID string `json:"record_id"`
		}
		_ = json.Unmarshal(legacy["pending"], &complete)
		want := []string{}
		for _, r := range complete {
			want = append(want, r.ID)
		}
		var got, cursors []string
		q.Set("limit", "100")
		for pages := 0; pages <= len(want)+1; pages++ {
			status, answer := membershipHTTP(t, base, f.dispatchToken(t), http.MethodGet, "/v1/pending?"+q.Encode(), nil)
			var page []struct {
				ID string `json:"record_id"`
			}
			var next string
			_ = json.Unmarshal(answer["pending"], &page)
			cursorErr := json.Unmarshal(answer["next_after"], &next)
			if status != 200 || cursorErr != nil || len(page) > 100 {
				ok = false
				break
			}
			for _, r := range page {
				got = append(got, r.ID)
			}
			cursors = append(cursors, next)
			if next == "" {
				break
			}
			q.Set("after", next)
		}
		a, b := slices.Clone(want), slices.Clone(got)
		slices.Sort(a)
		slices.Sort(b)
		equal := status == 200 && slices.Equal(a, b) && len(slices.Compact(b)) == len(got)
		ok = ok && equal
		e.write(t, map[string]any{"kind": "lists", "states": states, "legacy_ids": want, "page_ids": got, "cursors": cursors, "equal": equal})
	}
	return ok
}
