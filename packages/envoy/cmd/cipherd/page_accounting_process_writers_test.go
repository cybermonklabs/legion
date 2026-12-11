//go:build hotreadsprocess && multiprocess

package main

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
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

// awaitSweep observes the last request-changing boot sweep before source facts
// are staged. The existing long interval keeps later sweeps explicit in this run.
func (s *pageAccountingSuite) awaitSweep(t *testing.T) {
	t.Helper()
	testwait.Until(t, "owned broker's initial request-changing sweep", func() (bool, bool) {
		select {
		case <-s.broker.Exited:
			t.Fatal("broker stopped before its initial sweep")
		default:
		}
		for _, x := range s.relay.Snapshot().Executions {
			if strings.Contains(x.SQL, "delete from browser_sessions where expires_at") && x.Ready > x.End && x.End > x.Start && x.ErrorCode == "" {
				return true, true
			}
		}
		return false, false
	})
}
