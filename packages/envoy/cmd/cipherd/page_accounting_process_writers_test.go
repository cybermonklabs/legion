//go:build hotreadsprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *pageAccountingSuite) reader(t *testing.T) {
	t.Helper()
	u, err := url.Parse(s.dsn)
	if err != nil {
		t.Fatal(err)
	}
	s.relay, err = pgrelay.StartCapture(t, s.dsn, strings.TrimPrefix(u.Path, "/"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := s.relay.URL(s.dsn)
	if err != nil {
		t.Fatal(err)
	}
	s.start(t, raw)
	s.nonce = membershipConnect(t, raw)
	s.awaitSweep(t)
}
func (s *pageAccountingSuite) writers(t *testing.T) {
	t.Helper()
	if s.guard != nil || s.epoch != nil {
		t.Fatal("writer and causal cases must run without epoch guards")
	}
	s.scale = "writer_equality"
	s.physical = "post_write_pre_vacuum"
	if s.e.label != "head" {
		s.reader(t)
		s.causalMembership(t, s.e.label)
		return
	}
	// Use the existing inventoried actual writer operations, rather than keeping
	// another implementation of decisions, maintenance or enrollment adoption.
	// M4 separately owns these operations during concurrent initialization and
	// under both serving/rollback logins. M3 measures the resulting HTTP pages.
	t.Setenv("AUDIT_BINARIES", filepath.Join(s.inputs, "bin"))
	t.Setenv("MEMBERSHIP_INPUTS", s.inputs)
	f := newApprovalFixture(t)
	front := newFront(t)
	we := &membershipEvidence{file: s.e.file, label: "head", seen: map[string]string{}, manifest: membershipInputs{Source: s.e.manifest.Source}}
	writers := &membershipSuite{e: we, inputs: s.inputs, fixture: f, origin: front}
	for _, name := range membershipWriterRows {
		writers.writerClass(t, s.dsn, s.db, membershipRestricted{}, "read_committed", "head", name)
		// The writer's own native postcondition must pass as well as the pages.
		if len(we.failed) > 0 {
			s.e.fail(t, "writer_operation", name+": native writer assertion failed")
		}
		priorStack, priorPublic, priorSecrets, priorProfiles := s.stack, s.public, s.secrets, s.profiles
		checked := *s.stack
		checked.brokerEnv = map[string]string{}
		for _, entry := range append(append(f.baseEnv(s.dsn, front.URL), f.signInEnv()...), "BROKER_SECRETS_PREFIX="+testSecretsPrefix, "BROKER_DRAIN_SECONDS=0") {
			key, value, _ := strings.Cut(entry, "=")
			checked.brokerEnv[key] = value
		}
		checked.exports = map[string]string{}
		for key, value := range s.stack.exports {
			checked.exports[key] = value
		}
		token := filepath.Join(t.TempDir(), "writer-account")
		if err := os.WriteFile(token, []byte(f.dispatchToken(t)), 0600); err != nil {
			t.Fatal(err)
		}
		checked.exports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = token
		s.stack, s.public, s.secrets, s.profiles = &checked, front.URL, f.secrets, membershipBodyConfig(t, f)
		s.reader(t)
		ok := true
		for _, phase := range []string{"post_write_pre_vacuum", "post_vacuum"} {
			s.physical = phase
			if phase == "post_vacuum" {
				s.vacuum(t)
			}
			for _, states := range [][]string{nil, {"pending"}, {"expired"}, {"pending", "expired"}} {
				ok = s.walk(t, "writer/"+name, ada, states, 100) && ok
			}
		}
		s.e.require(t, "writer/"+name, ok)
		s.stop(t)
		s.stack, s.public, s.secrets, s.profiles = priorStack, priorPublic, priorSecrets, priorProfiles
	}
	// Boundaries use the already-supported test database comparison clock,
	// resolved by PostgreSQL on the actual process connection, never a Go fake.
	s.reader(t)
	s.boundaries(t)
	for _, label := range []string{"delete_overdue_membership_on_dismiss", "delay_interval_until_sweep", "disable_old_writer_trigger", "stale_backfill_resurrect"} {
		s.causalMembership(t, label)
	}
}

func (s *pageAccountingSuite) causalMembership(t *testing.T, label string) {
	t.Helper()
	id, request := s.writerID, s.writerRequest
	// Restore this authentic body to a pending source for each independent row.
	membershipSQL(t, s.db, `delete from credential_request_dismissals where record_id=$1`, id)
	membershipSQL(t, s.db, `update requests set state='pending',judge_until=null,pending_expires_at=now()+interval '1 hour',decided_at=null where id=$1`, request)
	mutant := s.e.label == label
	reason := "final_equality"
	var mutationSQL string
	switch label {
	case "delete_overdue_membership_on_dismiss":
		reason = "no_state_equality"
		membershipSQL(t, s.db, `update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, request)
		status, _ := membershipHTTP(t, s.base, pendingToken(t, s.stack.exports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"]), "POST", "/v1/credential-requests/"+id+"/dismiss", map[string]string{"approver": "boundary-viewer@example.com"})
		if status != 200 {
			t.Fatal("actual overdue-unswept dismissal failed")
		}
		mutationSQL = `update pending_memberships set stored_pending=null where record_id=$1`
	case "delay_interval_until_sweep":
		reason = "exact_boundary"
		membershipSQL(t, s.db, `update requests set judge_until=now()-interval '1 microsecond'where id=$1`, request)
		mutationSQL = `update pending_memberships set stored_pending=tstzrange(now()+interval '1 hour',null,'[)'),pending=tstzrange(now()+interval '1 hour',now()+interval '2 hours','[)')where record_id=$1`
	case "disable_old_writer_trigger":
		if mutant {
			membershipSQL(t, s.db, `alter table requests disable trigger pending_membership_request`)
		}
		// The old writer's source UPDATE, with no application-side derived write.
		membershipSQL(t, s.db, `update requests set state='denied',decided_at=now()where id=$1`, request)
		if mutant {
			membershipSQL(t, s.db, `alter table requests enable trigger pending_membership_request`)
		}
		mutationSQL = "ALTER TABLE requests DISABLE TRIGGER pending_membership_request around old-writer source UPDATE"
	case "stale_backfill_resurrect":
		membershipSQL(t, s.db, `create temporary table page_stale as select * from pending_membership_derive(array[$1::text])`, id)
		membershipSQL(t, s.db, `delete from request_secrets where request_id=$1`, request)
		membershipSQL(t, s.db, `delete from requests where id=$1`, request)
		mutationSQL = `update pending_memberships a set stored_pending=d.stored_pending,pending=d.pending,expired=d.expired,dismissed=d.dismissed,computed=true from page_stale d where a.record_id=d.record_id`
	default:
		t.Fatal("unknown causal membership row")
	}
	if mutant && label != "disable_old_writer_trigger" {
		if label == "stale_backfill_resurrect" {
			membershipSQL(t, s.db, mutationSQL)
		} else {
			membershipSQL(t, s.db, mutationSQL, id)
		}
	}
	if mutant && reason == "final_equality" {
		matches := membershipLists(t, s.db)
		if !matches {
			s.e.fail(t, reason, "the final independent source/membership reconciliation differs")
		}
		s.e.write(t, map[string]any{"kind": "causal-control", "label": label, "mutant": true, "mutation_sql": mutationSQL, "expected_reason": reason, "final_equality": matches})
		if label == "stale_backfill_resurrect" {
			membershipSQL(t, s.db, `drop table page_stale`)
		}
		return
	}
	o := s.oracle(t, "boundary-viewer@example.com", nil)
	want, visible, _ := o.derive(membershipListKey{}, 100)
	answer, batch, _, ok := s.call(t, "causal/"+label, "boundary-viewer@example.com", nil, "", 100)
	matches := pageAccountingSameKeys(batch.Candidates, want) && slices.Equal(pendingIDs(answer.Pending), pendingIDs(visible))
	if !matches {
		s.e.fail(t, reason, "source-authoritative list differs from captured candidates or caller-visible result")
	}
	s.e.write(t, map[string]any{"kind": "causal-control", "label": label, "mutant": mutant, "mutation_sql": mutationSQL, "expected_reason": reason, "ordinary_accounting_passed": ok, "equality": matches})
	if !mutant {
		s.e.require(t, "ordinary-control-predicate/"+label, ok && matches)
	}
	if label == "stale_backfill_resurrect" {
		membershipSQL(t, s.db, `drop table page_stale`)
	}
}

const pageAccountingClockSQL = `create schema page_accounting_clock;
create table page_accounting_clock.at(at timestamptz not null);
insert into page_accounting_clock.at values(now());
create function page_accounting_clock.now() returns timestamptz language sql stable as 'select at from page_accounting_clock.at'`

func (s *pageAccountingSuite) boundaries(t *testing.T) {
	t.Helper()
	if s.guard != nil || s.epoch != nil {
		t.Fatal("boundary and native-sweep cases must run without epoch guards")
	}
	membershipSQL(t, s.db, pageAccountingClockSQL)
	var judge, deadline time.Time
	if s.db.QueryRow(t.Context(), `update requests set state='pending',decided_at=null,judge_until=now()+interval '1 hour',pending_expires_at=now()+interval '2 hours'where id=$1 returning judge_until,pending_expires_at`, s.writerRequest).Scan(&judge, &deadline) != nil {
		t.Fatal("stage exact clock boundaries")
	}
	s.stop(t)
	originalDSN := s.dsn
	u, err := url.Parse(s.dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", "page_accounting_clock,pg_catalog,public")
	u.RawQuery = q.Encode()
	s.dsn = u.String()
	s.reader(t)
	membershipSQL(t, s.db, `set search_path=page_accounting_clock,pg_catalog,public`)
	for _, boundary := range []struct {
		name string
		at   time.Time
	}{{"judge", judge}, {"deadline", deadline}} {
		for _, delta := range []time.Duration{-time.Microsecond, 0, time.Microsecond} {
			membershipSQL(t, s.db, `update page_accounting_clock.at set at=$1`, boundary.at.Add(delta))
			ok := true
			for _, states := range [][]string{nil, {"pending"}, {"expired"}, {"pending", "expired"}} {
				ok = s.walk(t, fmt.Sprintf("exact_%s_boundary/%s", boundary.name, delta), "boundary-viewer@example.com", states, 100) && ok
			}
			var stored string
			_ = s.db.QueryRow(t.Context(), `select state from requests where id=$1`, s.writerRequest).Scan(&stored)
			s.e.require(t, fmt.Sprintf("exact_%s_boundary/%s/no_sweep", boundary.name, delta), ok && stored == "pending")
		}
	}
	// Run the native request and machine sweep at that same comparison instant.
	cmd := exec.Command(filepath.Join(s.inputs, "bin/driver"), "-test.run=^TestPageAccountingSweep$", "-test.timeout=2m")
	cmd.Env = append(pendingEnv(t), "PAGE_ACCOUNTING_SWEEP_DATABASE="+originalDSN, "PAGE_ACCOUNTING_SWEEP_AT="+deadline.Add(time.Microsecond).Format(time.RFC3339Nano))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("native sweep failed: %s", output)
	}
	s.e.write(t, map[string]any{"kind": "native-sweep", "command": cmd.Args, "exit_code": 0, "output": string(output), "at": deadline.Add(time.Microsecond)})
	for _, states := range [][]string{nil, {"pending"}, {"expired"}, {"pending", "expired"}} {
		s.e.require(t, "after_sweep/"+strings.Join(states, "+"), s.walk(t, "after_sweep", "boundary-viewer@example.com", states, 100))
	}
	s.stop(t)
	membershipSQL(t, s.db, `set search_path=public`)
	s.dsn = originalDSN
	s.reader(t)
}

// TestPageAccountingSweep is an explicit native actor child, not a production
// route or a second scheduler. Its clock is the existing sweep method argument.
func TestPageAccountingSweep(t *testing.T) {
	// Not parallel: named child actor, selected only by its parent driver.
	dsn := os.Getenv("PAGE_ACCOUNTING_SWEEP_DATABASE")
	at, err := time.Parse(time.RFC3339Nano, os.Getenv("PAGE_ACCOUNTING_SWEEP_AT"))
	if dsn == "" || err != nil {
		t.Fatal("invoke only as an owned page-accounting sweep child")
	}
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal("open native sweep database")
	}
	defer st.Close()
	if _, err := (&requests.Machine{Store: st}).ExpirePending(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	if err := (&machine.Service{Store: st}).ExpirePending(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	fmt.Println("page-accounting-native-sweep complete=true")
}

// awaitSweep waits for the final native sweep statement, not merely the browser
// session tail, and then independently witnesses a committed serving-clock beat.
// Normal sweeps and beats retain their production interval and continue running.
func (s *pageAccountingSuite) awaitSweep(t *testing.T) {
	t.Helper()
	tail := testwait.Until(t, "owned broker's complete initial sweep", func() (pgrelay.Execution, bool) {
		select {
		case <-s.broker.Exited:
			t.Fatal("broker stopped before its initial sweep")
		default:
		}
		for _, x := range s.relay.Snapshot().Executions {
			if strings.Contains(x.SQL, "delete from airlock_placeholders p using grants g") && x.Ready > x.End && x.End > x.Start && x.ErrorCode == "" {
				return x, true
			}
		}
		return pgrelay.Execution{}, false
	})
	if s.configuration != "" {
		for _, x := range s.relay.Snapshot().Executions {
			if x.Start < tail.Ready && x.ErrorCode != "" && (strings.Contains(x.SQL, "update requests set state=") || strings.Contains(x.SQL, "insert into credential_request_events")) {
				t.Fatal("initial expiry sweep failed instead of draining successfully: ", x.ErrorCode)
			}
		}
	}
	var process string
	var beat time.Time
	testwait.Until(t, "visible committed initial ServingClock.Beat", func() (bool, bool) {
		err := s.db.QueryRow(t.Context(), `select process,last_serving_at from broker_serving where last_serving_at>$1 order by last_serving_at desc limit 1`, s.peerStarted).Scan(&process, &beat)
		return err == nil, err == nil
	})
	s.e.write(t, map[string]any{"kind": "initial-sweep-and-beat", "configuration": s.configuration, "peer_started": s.peerStarted, "sweep_tail": tail, "serving_process": process, "last_serving_at": beat, "beat_committed_visible": true})
}

// TestPageAccountingEpochControls uses a supplied actual broker, not an
// in-process server. Its two databases are exact file copies of one real-writer
// fixture. This is an isolation/physical control, never a full accounting pass.
func TestPageAccountingEpochControls(t *testing.T) {
	// Not parallel: actual-peer response bounds, process environment and a normal serving beat.
	bin, out := os.Getenv("AUDIT_BINARIES"), os.Getenv("PAGE_ACCOUNTING_GUARD_CAPTURE")
	if !filepath.IsAbs(bin) || !filepath.IsAbs(out) {
		t.Fatal("AUDIT_BINARIES and PAGE_ACCOUNTING_GUARD_CAPTURE must name retained absolute paths")
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(out, "epoch-controls.jsonl"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	e := &pageAccountingEvidence{file: file, label: "head", failed: map[string]bool{}, rows: map[string]bool{}}
	f := newApprovalFixture(t)
	dsn := storetest.URL(t)
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	token := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(token, []byte(f.dispatchToken(t)), 0600); err != nil {
		t.Fatal(err)
	}
	stack := &pendingStack{brokerEnv: map[string]string{}, exports: map[string]string{"AGENT_SECRETS_ACCOUNT_TOKEN_FILE": token}, front: pendingNewFront(t), store: st}
	public := newFront(t)
	for _, item := range append(append(f.baseEnv(dsn, public.URL), f.signInEnv()...), "BROKER_SECRETS_PREFIX="+testSecretsPrefix, drainEnv) {
		key, value, _ := strings.Cut(item, "=")
		stack.brokerEnv[key] = value
	}
	s := &pageAccountingSuite{e: e, stack: stack, db: membershipConnect(t, dsn), dsn: dsn, public: public.URL, inputs: filepath.Dir(bin), out: out, secrets: f.secrets}
	s.source(t)
	public.route(t, s.broker)
	s.pods = f.pods(t, public.URL)
	launcher := s.pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	s.pod = s.pods.Enroll(launcher, "page-epoch-control", approvalPodAccount)
	id, request, state := s.ask(t, approvalSecretName, "paired epoch source", nil)
	if state != "pending" {
		t.Fatal("real control source did not pend")
	}
	ids := storetest.ClonePendingRecords(t, st, id, 3)
	if status, _ := s.signed(t, "POST", "/v1/requests/"+request+"/cancel", nil); status != 200 {
		t.Fatal("real control source cancellation failed")
	}
	// Do not let the second real Create coalesce with a still-pending clone.
	membershipSQL(t, s.db, `update requests set state='cancelled',decided_at=clock_timestamp() where record_id=any($1::text[])`, ids)
	terminal, terminalRequest, _ := s.ask(t, approvalSecretName, "intentionally terminal", nil)
	if status, _ := s.signed(t, "POST", "/v1/requests/"+terminalRequest+"/cancel", nil); status != 200 {
		t.Fatal("real terminal control cancellation failed")
	}
	membershipSQL(t, s.db, `update requests set state='pending',decided_at=null,pending_expires_at=clock_timestamp()+interval '12 hours' where record_id=any($1::text[])`, ids)
	membershipSQL(t, s.db, `update requests set pending_expires_at=clock_timestamp()-interval '1 hour' where record_id=$1`, id)
	held := ids[0]
	if held == id {
		held = ids[1]
	}
	membershipSQL(t, s.db, `update requests set judge_until=clock_timestamp()+interval '1 hour' where record_id=$1`, held)
	membershipSQL(t, s.db, `update enrollments set lease_expires_at=clock_timestamp()+interval '7 days';
insert into enrollments(id,kind,runtime_id,operator,thumbprint,launcher_credential_id,lease_expires_at) select gen_random_uuid(),'session','page-epoch-history',operator,'page-epoch-history',launcher_credential_id,clock_timestamp()+interval '1 day' from enrollments limit 1;
create table page_accounting_lease_intent as select id,lease_expires_at,revoked_at,dormant_since from enrollments`)
	membershipSQL(t, s.db, `create table page_accounting_source_checkpoint as select id,record_id,state,judge_until,pending_expires_at,decided_at,clock_timestamp() checkpoint_at,false anyone,clock_timestamp()+interval '12 hours' anyone_deadline from requests where record_id=any($1::text[])`, append(ids, terminal))
	membershipSQL(t, s.db, `insert into credential_requests(id,body,kind,approver,expires_at)select encode(sha256(('epoch-launcher-'||i)::bytea),'hex'),case when i<=2 then 'unverifiable' else 'unverifiable interleaved' end,'launcher_credential',$1,clock_timestamp()+case when i=2 then interval '1 hour' else interval '-1 hour' end from generate_series(1,7)i`, ada)
	membershipSQL(t, s.db, `create table page_accounting_launcher_intent as select id,expires_at,clock_timestamp() checkpoint_at from credential_requests where kind='launcher_credential'`)
	for _, table := range pageAccountingRelations {
		membershipSQL(t, s.db, "alter table "+table+" set (autovacuum_enabled=false)")
	}
	original := s.broker
	s.sourcePID = original.Cmd.Process.Pid
	if err := original.Cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = original.Cmd.Process.Signal(syscall.SIGCONT)
		membershipStopBroker(t, original)
	})
	template := s.copySource(t)
	s.broker = nil
	e.write(t, map[string]any{"kind": "epoch-control-identity", "broker": pendingBinaryInfo(t, filepath.Join(bin, "broker"), "", nil), "driver_command": os.Args, "template": template, "record_ids": ids, "terminal_id": terminal})
	physical := map[string]map[string]json.RawMessage{}
	for _, guarded := range []bool{false, true} {
		name := map[bool]string{false: "guardless", true: "guarded"}[guarded]
		s.configuration, s.scale = name, "small_control"
		s.dsn = testdb.DatabaseOn(t, dsn, template, "page_epoch_control")
		s.db = membershipConnect(t, s.dsn)
		membershipSQL(t, s.db, `update requests r set state='cancelled',decided_at=coalesce(r.decided_at,clock_timestamp()) from page_accounting_source_checkpoint c where c.id=r.id and r.state='pending'`)
		s.reader(t)
		s.stageEpoch(t)
		var eventIntent bool
		if err := s.db.QueryRow(t.Context(), `select
 not exists(select 1 from credential_request_events where record_id=$1 and event='cancelled')
 and exists(select 1 from credential_request_events where record_id=$2 and event='cancelled')
 and (select count(*)=5 from credential_request_events e join credential_requests cr on cr.id=e.record_id where cr.body='unverifiable interleaved' and e.event='expired' and e.actor='broker')`, id, terminal).Scan(&eventIntent); err != nil || !eventIntent {
			t.Fatal("narrow event normalization lost a required terminal event or retained an obsolete one")
		}
		e.write(t, map[string]any{"kind": "event-normalization-control", "revived_id": id, "terminal_id": terminal, "interleaved_real_expiry_events": 5, "preserved": eventIntent})
		physical[name] = map[string]json.RawMessage{"staged": s.physicalState(t)}
		if guarded {
			s.acquireGuard(t)
			for _, path := range []struct{ name, query string }{
				{"request", `select id::text from requests where state='pending' and pending_expires_at<clock_timestamp()`},
				{"machine_login", `select id from credential_requests where kind='launcher_credential' and expires_at<clock_timestamp()`},
			} {
				targets, err := pageAccountingLockIDs(t.Context(), s.db, path.query)
				if err != nil || len(targets) == 0 {
					t.Fatal("guard control has no actual expiry targets")
				}
				refusal := pageAccountingSubset(targets, targets[:len(targets)-1])
				if refusal == nil {
					t.Fatal("incomplete expiry guard set was accepted")
				}
				e.write(t, map[string]any{"kind": "guard-coverage-control", "path": path.name, "actual_targets": targets, "missing_target_refusal": refusal.Error()})
			}
		}
		var actors []pageAccountingExpiryActor
		if guarded {
			for _, kind := range []string{"request", "machine_login"} {
				actor := pageAccountingStartExpiry(t, s.dsn, kind)
				actors = append(actors, actor)
				testwait.Until(t, "real "+kind+" expiry behind its guard", func() (bool, bool) {
					select {
					case result := <-actor.done:
						t.Fatalf("%s expiry answered before its lock wait: %v", kind, result)
					default:
					}
					var waiting bool
					err := s.db.QueryRow(t.Context(), `select $1::int=any(pg_blocking_pids($2))`, s.guard.pid, actor.pid).Scan(&waiting)
					return waiting, err == nil && waiting
				})
				e.write(t, map[string]any{"kind": "expiry-lock-wait", "path": kind, "backend_pid": actor.pid, "guard_pid": s.guard.pid, "queued": true})
			}
		}
		for _, phase := range []string{"post_write_pre_vacuum", "post_vacuum"} {
			s.physical = phase
			if phase == "post_vacuum" {
				s.vacuum(t)
			}
			for _, filter := range pageAccountingFilters() {
				if !s.walk(t, "real_peer_guard_control", ada, filter.states, 100) {
					t.Fatal("real peer page failed while expiry was guarded")
				}
			}
			physical[name][phase] = s.physicalState(t)
		}
		if guarded {
			// This is the peer's next ordinary production beat, not a test call
			// of Beat, a shorter sweep interval or a frozen comparison clock.
			var initial, next time.Time
			if err := s.db.QueryRow(t.Context(), `select max(last_serving_at) from broker_serving`).Scan(&initial); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "normal serving-clock beat while expiry waits", func() (time.Time, bool) {
				err := s.db.QueryRow(t.Context(), `select max(last_serving_at) from broker_serving`).Scan(&next)
				return next, err == nil && next.After(initial)
			})
			e.write(t, map[string]any{"kind": "normal-beat-with-guard", "previous": initial, "next": next, "progressed": true})
			pendingJSON(t, filepath.Join(out, "peer-expiry-before-release.json"), s.relay.Snapshot())
			var peerBlockers []uint32
			peerPID := testwait.Until(t, "actual peer's normal request-expiry lock wait", func() (uint32, bool) {
				for _, execution := range s.relay.Snapshot().Executions {
					if execution.Ready == 0 && execution.PID != 0 && strings.Contains(execution.SQL, "update requests set state=") {
						// The earlier native expiry owns the tuple-lock queue
						// ahead of this peer. Follow its real blocker chain to
						// the guard instead of requiring a direct blocker.
						err := s.db.QueryRow(t.Context(), `with recursive blockers(pid) as (
 values($1::int) union select unnest(pg_blocking_pids(pid)) from blockers)
 select coalesce(array_agg(pid order by pid),'{}'::int[]) from blockers`, execution.PID).Scan(&peerBlockers)
						if err == nil && slices.Contains(peerBlockers, s.guard.pid) {
							return execution.PID, true
						}
					}
				}
				return 0, false
			})
			e.write(t, map[string]any{"kind": "peer-autonomous-expiry-lock-wait", "backend_pid": peerPID, "guard_pid": s.guard.pid, "blocking_chain": peerBlockers})
			pageAccountingDriftControls(t, s, id)
			s.releaseGuard(t)
			for _, actor := range actors {
				select {
				case err := <-actor.done:
					if err != nil {
						t.Fatal("real expiry after guard release: ", err)
					}
					e.write(t, map[string]any{"kind": "expiry-released-commit", "path": actor.kind, "backend_pid": actor.pid, "error": nil})
				case <-t.Context().Done():
					t.Fatal("expiry did not finish after guard release")
				}
			}
			var expired bool
			if err := s.db.QueryRow(t.Context(), `select (select state='expired' from requests where record_id=$1) and exists(select 1 from credential_request_events where record_id=encode(sha256('epoch-launcher-1'::bytea),'hex') and event='expired')`, id).Scan(&expired); err != nil || !expired {
				t.Fatal("released real expiry paths did not commit their state/events")
			}
		}
		s.epoch = nil
		s.stop(t)
		if len(e.failed) != 0 {
			t.Fatalf("small control failed accounting or state checks: %v", e.failed)
		}
	}
	var cancelledGuard *pageAccountingGuard
	cleanupDSN := testdb.DatabaseOn(t, dsn, template, "page_epoch_cleanup")
	t.Run("cancellation_cleanup", func(t *testing.T) {
		child := &pageAccountingSuite{e: e, stack: stack, dsn: cleanupDSN, db: membershipConnect(t, cleanupDSN), public: s.public, inputs: s.inputs, out: out, secrets: s.secrets, configuration: "cleanup_control", scale: "small_control"}
		membershipSQL(t, child.db, `update requests r set state='cancelled',decided_at=coalesce(r.decided_at,clock_timestamp()) from page_accounting_source_checkpoint c where c.id=r.id and r.state='pending'`)
		child.reader(t)
		child.stageEpoch(t)
		child.acquireGuard(t)
		cancelledGuard = child.guard
		// testing cancels this subtest's context before running its cleanups.
		// Its registered guard rollback must still finish before peer teardown.
	})
	if cancelledGuard == nil || !cancelledGuard.released {
		t.Fatal("subtest cancellation left its owned guard open")
	}
	cleanupDB := membershipConnect(t, cleanupDSN)
	var released bool
	if err := cleanupDB.QueryRow(t.Context(), `select not exists(select 1 from pg_stat_activity where pid=$1)`, cancelledGuard.pid).Scan(&released); err != nil || !released {
		t.Fatal("cancelled subtest retained its guard backend")
	}
	e.write(t, map[string]any{"kind": "guard-cancellation-cleanup", "backend_pid": cancelledGuard.pid, "released": released})
	e.write(t, map[string]any{"kind": "guard-physical-comparison", "guardless": physical["guardless"], "guarded": physical["guarded"], "normalized": false, "all_visible_precondition": false})
	t.Logf("real-peer paired epoch controls passed; raw evidence=%s", file.Name())
}

type pageAccountingExpiryActor struct {
	kind string
	pid  uint32
	done <-chan error
}

func pageAccountingStartExpiry(t *testing.T, dsn, kind string) pageAccountingExpiryActor {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("pool_max_conns", "1")
	q.Set("application_name", "page-epoch-expiry-"+kind)
	u.RawQuery = q.Encode()
	st, err := store.Open(t.Context(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); st.Close() })
	var pid uint32
	if err := st.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		var err error
		if kind == "request" {
			_, err = (&requests.Machine{Store: st}).ExpirePending(ctx, time.Now())
		} else {
			err = (&machine.Service{Store: st}).ExpirePending(ctx, time.Now())
		}
		done <- err
	}()
	return pageAccountingExpiryActor{kind, pid, done}
}

func pageAccountingDriftControls(t *testing.T, s *pageAccountingSuite, id string) {
	t.Helper()
	before := s.oracle(t, ada, []string{"pending", "expired"})
	// Revision alone changes no page or live oracle result. The independent
	// checkpoint must nevertheless refuse it; no mutation is repaired.
	membershipSQL(t, s.db, `update pending_memberships set revision=revision+1 where record_id=$1`, id)
	after := s.oracle(t, ada, []string{"pending", "expired"})
	if !pageAccountingSameKeys(before.keys, after.keys) || !slices.Equal(pendingIDs(before.visible), pendingIDs(after.visible)) {
		t.Fatal("revision drift control unexpectedly changed page/live-oracle agreement")
	}
	status, raw, err := pendingFetch(t.Context(), brokerHTTP, "GET", s.base+"/v1/pending?"+pendingQuery(ada, []string{"pending", "expired"}, "100"), pendingToken(t, s.stack.exports["AGENT_SECRETS_ACCOUNT_TOKEN_FILE"]), nil)
	var page wire.PendingResponse
	if err != nil || status != 200 || json.Unmarshal(raw, &page) != nil || page.NextAfter == nil || *page.NextAfter != "" || !slices.Equal(pendingIDs(page.Pending), pendingIDs(after.visible)) {
		t.Fatal("explicit actual-peer page no longer agrees with the live oracle")
	}
	got, err := pageAccountingReadWitness(t.Context(), s.db)
	if err != nil {
		t.Fatal(err)
	}
	refusal := pageAccountingCheckWitness(s.epoch.Intended, got)
	if refusal == nil || !strings.HasPrefix(refusal.Error(), "intended_state_drift:") {
		t.Fatal("independent intended-state witness accepted revision drift")
	}
	s.e.write(t, map[string]any{"kind": "drift-control", "mutation": "anchor revision", "page_and_live_oracle_agree": true, "page_status": status, "explicit_page": page, "live_oracle_visible": after.visible, "intended": s.epoch.Intended, "observed": got, "refusal": refusal.Error()})
	// Real database state, not fabricated hash inputs, exercises the lease,
	// missing-row and clock-window refusals. Rollback keeps each control separate
	// and does not resume measurements or replace the intended population.
	for _, control := range []struct{ name, sql, reason string }{
		{"lease_drift", `update enrollments set lease_expires_at=lease_expires_at-interval '1 second'`, "intended_state_drift:"},
		{"revocation_drift", `update enrollments set revoked_at=clock_timestamp() where runtime_id='page-epoch-history'`, "intended_state_drift:"},
		{"dormancy_drift", `update enrollments set dormant_since=clock_timestamp() where runtime_id='page-epoch-history'`, "intended_state_drift:"},
		{"missing_enrollment", `delete from enrollments where runtime_id='page-epoch-history'`, "intended_state_drift:"},
		{"deadline_window", `update page_accounting_epoch_windows set at=clock_timestamp()+interval '1 second' where future`, "epoch_clock_window:"},
		{"lease_window", `update enrollments set lease_expires_at=clock_timestamp()+interval '1 second'`, "epoch_clock_window:"},
	} {
		tx, err := s.db.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		args := []any{}
		if strings.Contains(control.sql, "$1") {
			args = append(args, id)
		}
		if _, err := tx.Exec(t.Context(), control.sql, args...); err != nil {
			t.Fatal(err)
		}
		var refusal error
		if control.reason == "epoch_clock_window:" {
			_, refusal = pageAccountingCheckWindow(t.Context(), tx, s.epoch)
		} else {
			witness, err := pageAccountingReadWitness(t.Context(), tx)
			if err != nil {
				t.Fatal(err)
			}
			// The already demonstrated revision drift is the control baseline.
			refusal = pageAccountingCheckWitness(got, witness)
		}
		if err := tx.Rollback(context.WithoutCancel(t.Context())); err != nil {
			t.Fatal(err)
		}
		if refusal == nil || !strings.HasPrefix(refusal.Error(), control.reason) {
			t.Fatalf("%s accepted invalid actual state: %v", control.name, refusal)
		}
		s.e.write(t, map[string]any{"kind": "epoch-state-control", "control": control.name, "refusal": refusal.Error(), "rolled_back": true})
	}
}
