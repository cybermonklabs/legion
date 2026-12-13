package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestExplicitMigrateResumesPendingMembershipWithoutBootBackfill(t *testing.T) {
	for _, name := range []string{
		"size_one_pool", "seed_checkpoint", "cutover_contention", "backfill_checkpoint",
		"reconciliation_restart", "cancel", "unready_boot", "completed_activation", "unready_generation_answers_legacy_complete",
		"seed_trigger_after_pending_grant", "seed_trigger_contention",
		"readback_reports_generation_progress_completion_failure_stage", "new_generation_requires_reconciliation",
		"active_missing", "active_extra_empty", "active_orphan", "active_stale_identity", "active_stale_order", "active_stale_interval",
		"active_index_wrong_table", "active_index_wrong_definition",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			s := emptySchemaStore(t, "pool_max_conns=1")
			if err := s.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			var exists bool
			if err := s.Pool.QueryRow(ctx, `select to_regclass('pending_memberships') is not null and to_regclass('pending_membership_entries') is not null
				and exists(select 1 from pending_membership_generations where generation=pending_membership_version() and not ready)`).Scan(&exists); err != nil || !exists {
				t.Fatalf("serving boot must create both membership relations and an incomplete current generation without initializing it: exists=%v error=%v", exists, err)
			}
			// Every case's corpus crosses the 1,000-row write batches. completed_activation's also
			// crosses one reconciliation read page, so each of reconciliation's three read loops
			// reads a second, nonempty page before its empty one.
			rows := 2001
			if name == "completed_activation" {
				rows = pendingMembershipReconcileBatchRows + 1
			}
			membershipExec(t, s, fmt.Sprintf(`insert into credential_requests(id,kind,approver,body,expires_at)
    select lpad(n::text,8,'0'),'launcher_credential','approver@example.com','{}',now()+interval '1 day' from generate_series(1,%d) n`, rows))
			var report PendingMembershipReport
			run := func() error { var err error; report, err = s.migrateAll(ctx, migrationFiles); return err }
			switch name {
			case "size_one_pool":
				membershipAuthorityCases(t, s)
				if err := run(); err != nil {
					t.Fatal(err)
				}
				membershipComplete(t, s)
			case "seed_checkpoint", "backfill_checkpoint", "unready_boot", "unready_generation_answers_legacy_complete":
				field, stage := "seeded_rows", "seed"
				if name == "backfill_checkpoint" || name == "unready_generation_answers_legacy_complete" {
					field, stage = "backfilled_rows", "backfill"
				}
				membershipExec(t, s, fmt.Sprintf(`alter table pending_membership_generations add constraint checkpoint check (%s<=1000)`, field))
				if err := run(); err == nil || !strings.Contains(err.Error(), stage) {
					t.Fatalf("checkpoint error = %v, want %s", err, stage)
				}
				if report.Ready || report.Generation != 2 || report.FailingStage != stage {
					t.Fatalf("checkpoint readback = %+v", report)
				}
				var count int
				if err := s.Pool.QueryRow(ctx, `select `+field+` from pending_membership_generations where generation=pending_membership_version()`).Scan(&count); err != nil || count != 1000 {
					t.Fatalf("checkpoint=%d, %v; want 1000", count, err)
				}
				if name == "unready_generation_answers_legacy_complete" {
					var ready bool
					var uncomputed int
					if err := s.Pool.QueryRow(ctx, `select ready,(select count(*) from pending_memberships where not computed)
						from pending_membership_generations where generation=pending_membership_version()`).Scan(&ready, &uncomputed); err != nil || ready || uncomputed == 0 {
						t.Fatalf("partially initialized generation ready=%v uncomputed=%d error=%v", ready, uncomputed, err)
					}
				}
				before := membershipSnapshot(t, s)
				if err := s.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
				if after := membershipSnapshot(t, s); after != before {
					t.Fatalf("boot changed incomplete generation: before=%s after=%s", before, after)
				}
				membershipExec(t, s, `alter table pending_membership_generations drop constraint checkpoint`)
				if err := run(); err != nil {
					t.Fatal(err)
				}
				membershipComplete(t, s)
			case "seed_trigger_contention", "cutover_contention", "cancel":
				table, stage := "credential_requests", "seed"
				if name != "seed_trigger_contention" {
					table, stage = "requests", "cutover"
				}
				fake := clocktest.New(time.Now())
				s.locking = pgmigrate.Locking{Clock: fake, RetryBudget: time.Minute}
				holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Close(context.Background())
				held, err := holder.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer held.Rollback(context.Background())
				if _, err := held.Exec(ctx, `lock table `+table+` in row exclusive mode`); err != nil {
					t.Fatal(err)
				}
				var before string
				var observer *Store
				if name == "seed_trigger_contention" {
					// The runner owns the size-one pool until the command ends.
					observer, err = Open(ctx, s.Pool.Config().ConnString())
					if err != nil {
						t.Fatal(err)
					}
					defer observer.Close()
					before = membershipSnapshot(t, observer)
				}
				running, cancel := context.WithCancel(ctx)
				defer cancel()
				done := make(chan error, 1)
				go func() { var err error; report, err = s.migrateAll(running, migrationFiles); done <- err }()
				fake.AwaitArmedAt(t, "the membership NOWAIT retry pause", fake.Now().Add(pgmigrate.LockTimeoutRetryPause))
				if name == "seed_trigger_contention" {
					if after := membershipSnapshot(t, observer); after != before {
						t.Fatalf("seed install NOWAIT attempt committed membership writes: before=%s after=%s", before, after)
					}
				}
				var active, ready bool
				if err := holder.QueryRow(ctx, `select tracking_active,ready from pending_membership_generations where generation=pending_membership_version()`).Scan(&active, &ready); err != nil || active || ready {
					t.Fatalf("held %s: active=%v ready=%v error=%v", stage, active, ready, err)
				}
				// A refused NOWAIT cutover must have released even the first
				// table's lock before pausing. This write would otherwise wait.
				if stage == "cutover" {
					if _, err := holder.Exec(ctx, `insert into credential_requests(id,kind,approver,body,expires_at) values ('during-cutover','launcher_credential','approver@example.com','{}',now()+interval '1 day')`); err != nil {
						t.Fatal(err)
					}
				}
				if name == "cancel" {
					cancel()
					err = testwait.Receive(t, "the cancelled membership runner", done)
					if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), stage) || report.Ready || report.FailingStage != stage {
						t.Fatalf("cancel readback=%+v error=%v", report, err)
					}
					if err := held.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					if err := run(); err != nil {
						t.Fatal(err)
					}
					membershipComplete(t, s)
				} else {
					if err := held.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					fake.Advance(pgmigrate.LockTimeoutRetryPause)
					if err := testwait.Receive(t, "the resumed membership runner", done); err != nil {
						t.Fatal(err)
					}
					membershipComplete(t, s)
				}
			case "completed_activation":
				if err := run(); err != nil {
					t.Fatal(err)
				}
				membershipComplete(t, s)
				// A reconciliation that stopped after its first page would report fewer anchors or
				// source records than the database holds once the run has committed.
				var anchors, records int64
				if err := s.Pool.QueryRow(ctx, `select (select count(*) from pending_memberships),(select count(*) from credential_requests)`).Scan(&anchors, &records); err != nil {
					t.Fatal(err)
				}
				if anchors <= pendingMembershipReconcileBatchRows || records <= pendingMembershipReconcileBatchRows ||
					!report.Reconciled || report.ReconciledAnchors != anchors || report.ReconciledRecords != records {
					t.Fatalf("reconciliation readback=%+v, want every one of %d anchors and %d source records, past one %d-row page",
						report, anchors, records, pendingMembershipReconcileBatchRows)
				}
				before := membershipSnapshot(t, s)
				if err := run(); err != nil {
					t.Fatal(err)
				}
				if after := membershipSnapshot(t, s); after != before {
					t.Fatalf("completed migrate wrote again: before=%s after=%s", before, after)
				}
				membershipExec(t, s, `insert into credential_requests(id,kind,approver,body,expires_at) values ('new-login','launcher_credential','approver@example.com','{}',now()+interval '1 day')`)
				membershipComplete(t, s)
				// Only the active-entry loop can find an orphan. Use the database's ordering to
				// prove it follows more than one page of the valid entries checked above.
				membershipExec(t, s, `update pending_membership_generations set ready=false where generation=pending_membership_version()`)
				membershipExec(t, s, `insert into pending_membership_entries(record_id,approver,created_at) values('orphan','approver@example.com',now())`)
				var entriesBeforeOrphan int64
				if err := s.Pool.QueryRow(ctx, `select count(*) from pending_membership_entries where record_id<'orphan'`).Scan(&entriesBeforeOrphan); err != nil || entriesBeforeOrphan <= pendingMembershipReconcileBatchRows {
					t.Fatalf("entries before orphan=%d error=%v, want more than one %d-row reconciliation page", entriesBeforeOrphan, err, pendingMembershipReconcileBatchRows)
				}
				if err := run(); err == nil || report.Ready || report.FailingStage != "reconciliation" {
					t.Fatalf("orphan past the first active-entry page returned report=%+v error=%v, want refusal at reconciliation", report, err)
				}
				membershipExec(t, s, `delete from pending_membership_entries where record_id='orphan'`)
				if err := run(); err != nil {
					t.Fatal(err)
				}
				membershipComplete(t, s)
			case "seed_trigger_after_pending_grant":
				// A later migration requires triggers still absent, then grants a restricted
				// old writer only the rights needed by SECURITY INVOKER maintenance.
				set := membershipSet(t)
				role := "membership_writer_" + randomSuffix(t)
				membershipExec(t, s, `create role `+role+`; grant `+role+` to current_user`)
				defer membershipExec(t, s, `drop owned by `+role+`; drop role `+role)
				set["migrations/20991231000000_grant.up.sql"] = &fstest.MapFile{Data: []byte(`do $$ begin
     if exists(select 1 from pg_trigger where tgrelid='credential_requests'::regclass and tgname like 'pending_membership_%') then raise exception 'seed installed before grant';end if;
     if exists(select 1 from pg_trigger where tgrelid='pending_memberships'::regclass and tgname='pending_membership_entry') then raise exception 'active trigger installed before grant';end if;
     end $$;
     grant usage on schema broker_migrate_test to ` + role + `;
     grant insert on credential_requests to ` + role + `;
     grant select on credential_requests,requests,credential_request_events,credential_request_dismissals,pending_membership_generations to ` + role + `;
     grant select,insert,update on pending_memberships to ` + role + `;
     grant select,insert,update,delete on pending_membership_entries to ` + role + `;
     set local role ` + role + `;
     do $$ begin
       begin
         perform pending_membership_install_seed();
         raise exception 'restricted writer executed the seed installer';
       exception when insufficient_privilege then null;
       end;
      begin
        perform pending_membership_install_entries();
        raise exception 'restricted writer executed the active installer';
      exception when insufficient_privilege then null;
      end;
       begin
         perform pending_membership_refresh(null);
         raise exception 'restricted writer executed an ungranted helper';
       exception when insufficient_privilege then null;
       end;
     end $$;
     reset role;
     grant execute on function pending_membership_require_tracking(),pending_membership_refresh(text),pending_membership_derive(text[]) to ` + role + `;
     set local role ` + role + `;
     insert into credential_requests(id,kind,approver,body,expires_at) values ('restricted-before','launcher_credential','approver@example.com','{}',now()+interval '1 day')`)}
				if _, err := s.migrateAll(ctx, set); err != nil {
					t.Fatal(err)
				}
				var functions, publicPrivileges, writerPrivilegeMismatches int
				if err := s.Pool.QueryRow(ctx, `select count(*),
    count(*) filter(where exists(select 1 from aclexplode(coalesce(p.proacl,acldefault('f',p.proowner))) a where a.grantee=0)),
    count(*) filter(where has_function_privilege($1,p.oid,'execute') is distinct from
      (p.proname in ('pending_membership_require_tracking','pending_membership_refresh','pending_membership_derive')))
    from pg_proc p join pg_namespace n on n.oid=p.pronamespace
    where n.nspname=current_schema() and p.proname like 'pending_membership_%'`, role).Scan(&functions, &publicPrivileges, &writerPrivilegeMismatches); err != nil || functions != 11 || publicPrivileges != 0 || writerPrivilegeMismatches != 0 {
					t.Fatalf("membership function privileges: functions=%d public=%d writer_mismatches=%d error=%v", functions, publicPrivileges, writerPrivilegeMismatches, err)
				}
				membershipExec(t, s, `set role `+role+`; insert into credential_requests(id,kind,approver,body,expires_at) values ('restricted-after','launcher_credential','approver@example.com','{}',now()+interval '1 day'); reset role`)
				membershipComplete(t, s)
			case "reconciliation_restart", "new_generation_requires_reconciliation", "readback_reports_generation_progress_completion_failure_stage":
				// A duplicate source request is not representable by one anchor. A failed
				// reconciliation must not checkpoint its snapshot or report completion.
				membershipSecrets(t, s)
				membershipExec(t, s, `insert into requests(id,enrollment_id,reason,state,rules_version,record_id) select gen_random_uuid(),enrollment_id,'duplicate','pending','v1',record_id from requests where record_id='secret'`)
				if err := run(); err == nil || !strings.Contains(err.Error(), "reconciliation") {
					t.Fatalf("multiplicity error=%v", err)
				}
				var ready bool
				if name == "readback_reports_generation_progress_completion_failure_stage" {
					var out bytes.Buffer
					report.Write(&out)
					for _, want := range []string{"generation=2", "seed installed=true rows=2002 complete=true", "backfill rows=2002 uncomputed=0", "reconciliation passed=false", "completion ready=false", "failing_stage=reconciliation"} {
						if !strings.Contains(out.String(), want) {
							t.Fatalf("readback missing %q: %s", want, out.String())
						}
					}
					t.Log(out.String())
				}
				if err := s.Pool.QueryRow(ctx, `select ready from pending_membership_generations where generation=pending_membership_version()`).Scan(&ready); err != nil || ready {
					t.Fatalf("incomplete ready=%v error=%v", ready, err)
				}
				membershipExec(t, s, `delete from requests where reason='duplicate'`)
				if name == "readback_reports_generation_progress_completion_failure_stage" {
					membershipExec(t, s, `drop index pending_memberships_expired_due`)
					if err := run(); err == nil || report.FailingStage != "index_validity" || report.Ready {
						t.Fatalf("missing-index readback = %+v, error=%v", report, err)
					}
					membershipExec(t, s, `create index pending_memberships_expired_due on pending_memberships (approver,lower(expired)) include(created_at,record_id) where expired is not null and not lower_inf(expired)`)
				}
				if name == "reconciliation_restart" {
					membershipExec(t, s, `update pending_memberships set stored_pending=null where record_id='00000001'`)
					if err := run(); err == nil || !strings.Contains(err.Error(), "reconciliation") {
						t.Fatalf("restarted reconciliation missed early mismatch: %v", err)
					}
					membershipExec(t, s, `select pending_membership_refresh('00000001')`)
				}
				if err := run(); err != nil {
					t.Fatal(err)
				}
				membershipComplete(t, s)
				if name == "readback_reports_generation_progress_completion_failure_stage" {
					var out bytes.Buffer
					report.Write(&out)
					want := "migrate: pending membership generation=2\n" +
						"migrate: pending membership seed installed=true rows=2002 complete=true\n" +
						"migrate: pending membership tracking active=true\n" +
						"migrate: pending membership backfill rows=2002 uncomputed=0\n" +
						"migrate: pending membership reconciliation passed=true anchors=2002 records=2002\n" +
						"migrate: pending membership completion ready=true\n" +
						"migrate: pending membership failing_stage=none\n"
					if out.String() != want {
						t.Fatalf("completed readback = %q, want %q", out.String(), want)
					}
					t.Log(out.String())
				}
				if name == "new_generation_requires_reconciliation" {
					// A later transactional migration bumps the derivation version.
					// Serving boot applies such a file, so the installed triggers
					// must keep accepting source writes before the phase runs.
					membershipExec(t, s, `create or replace function pending_membership_version() returns bigint language sql immutable as 'select 3::bigint'`)
					membershipExec(t, s, `insert into requests(id,enrollment_id,reason,state,rules_version,record_id) select gen_random_uuid(),enrollment_id,'duplicate','pending','v1',record_id from requests where record_id='secret'`)
					membershipExec(t, s, `insert into credential_requests(id,kind,approver,body,expires_at) values ('after-version-bump','launcher_credential','approver@example.com','{}',now()+interval '1 day')`)
					var computed bool
					if err := s.Pool.QueryRow(ctx, `select computed from pending_memberships where record_id='after-version-bump'`).Scan(&computed); err != nil || !computed {
						t.Fatalf("write after the version bump left anchor computed=%v, error=%v", computed, err)
					}
					if err := run(); err == nil || !strings.Contains(err.Error(), "reconciliation") {
						t.Fatalf("new generation reconciliation error=%v", err)
					}
					var generation int
					if err := s.Pool.QueryRow(ctx, `select generation from pending_membership_generations where generation=pending_membership_version() and not ready`).Scan(&generation); err != nil || generation != 3 {
						t.Fatalf("new generation=%d error=%v", generation, err)
					}
					membershipExec(t, s, `delete from requests where reason='duplicate'`)
					if err := run(); err != nil {
						t.Fatal(err)
					}
					membershipComplete(t, s)
				}
			case "active_missing", "active_extra_empty", "active_orphan", "active_stale_identity", "active_stale_order", "active_stale_interval",
				"active_index_wrong_table", "active_index_wrong_definition":
				if err := run(); err != nil {
					t.Fatal(err)
				}
				membershipExec(t, s, `update pending_membership_generations set ready=false where generation=pending_membership_version()`)
				switch name {
				case "active_missing":
					membershipExec(t, s, `delete from pending_membership_entries where record_id='00000001'`)
				case "active_extra_empty":
					membershipExec(t, s, `insert into credential_request_events(record_id,event,actor) values('00000001','denied','broker');
						insert into pending_membership_entries(record_id,approver,created_at)
						select record_id,approver,created_at from pending_memberships where record_id='00000001'`)
				case "active_orphan":
					membershipExec(t, s, `insert into pending_membership_entries(record_id,approver,created_at) values('orphan','approver@example.com',now())`)
				case "active_stale_identity":
					membershipExec(t, s, `update pending_membership_entries set approver='other@example.com' where record_id='00000001'`)
				case "active_stale_order":
					membershipExec(t, s, `update pending_membership_entries set created_at=created_at+interval '1 second' where record_id='00000001'`)
				case "active_stale_interval":
					membershipExec(t, s, `update pending_membership_entries set pending=null where record_id='00000001'`)
				case "active_index_wrong_table":
					membershipExec(t, s, `drop index pending_membership_entries_expired_due;
						create index pending_membership_entries_expired_due on pending_memberships(approver,lower(expired))
						include(created_at,record_id) where expired is not null and not lower_inf(expired)`)
				case "active_index_wrong_definition":
					membershipExec(t, s, `drop index pending_membership_entries_expired_due;
						create index pending_membership_entries_expired_due on pending_membership_entries(approver,created_at)`)
				}
				stage := "reconciliation"
				if strings.HasPrefix(name, "active_index_") {
					stage = "index_validity"
				}
				if err := run(); err == nil || report.Ready || report.FailingStage != stage {
					t.Fatalf("corruption %s returned report=%+v error=%v, want refusal at %s", name, report, err, stage)
				}
				if strings.HasPrefix(name, "active_index_") {
					membershipExec(t, s, `drop index pending_membership_entries_expired_due;
						create index pending_membership_entries_expired_due on pending_membership_entries(approver,lower(expired))
						include(created_at,record_id) where expired is not null and not lower_inf(expired)`)
				} else if name == "active_orphan" {
					membershipExec(t, s, `delete from pending_membership_entries where record_id='orphan'`)
				} else {
					membershipExec(t, s, `select pending_membership_refresh('00000001')`)
				}
				if err := run(); err != nil {
					t.Fatal(err)
				}
				membershipComplete(t, s)
			}
		})
	}
}

func membershipExec(t *testing.T, s *Store, sql string) {
	t.Helper()
	if _, err := s.Pool.Exec(testwait.Context(t), sql); err != nil {
		t.Fatal(err)
	}
}

func membershipSnapshot(t *testing.T, s *Store) string {
	t.Helper()
	var snapshot string
	if err := s.Pool.QueryRow(testwait.Context(t), `select jsonb_build_array((select jsonb_agg(to_jsonb(g) order by generation) from pending_membership_generations g),
		(select jsonb_agg(to_jsonb(a) order by record_id) from pending_memberships a),
		(select jsonb_agg(to_jsonb(e) order by record_id) from pending_membership_entries e))::text`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func membershipSet(t *testing.T) fstest.MapFS {
	t.Helper()
	set := fstest.MapFS{}
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		set["migrations/"+m.Name] = &fstest.MapFile{Data: []byte(m.SQL)}
	}
	return set
}

func membershipSecrets(t *testing.T, s *Store) {
	t.Helper()
	membershipExec(t, s, `insert into launcher_credentials(id,operator,host,key_thumbprint,public_jwk,expires_at) values ('00000000-0000-0000-0000-0000000000c1','approver@example.com','host','key','{}',now()+interval '1 day');
 insert into enrollments(id,kind,runtime_id,thumbprint,launcher_credential_id,lease_expires_at) values ('00000000-0000-0000-0000-0000000000e1','session','session','thumbprint','00000000-0000-0000-0000-0000000000c1',now()+interval '1 day');
 insert into credential_requests(id,kind,approver,body,expires_at) values ('secret','agent_secret','approver@example.com','{}',now()+interval '1 day');
 insert into requests(id,enrollment_id,reason,state,rules_version,record_id,pending_expires_at) values (gen_random_uuid(),'00000000-0000-0000-0000-0000000000e1','secret','pending','v1','secret',now()+interval '1 day')`)
}

func membershipComplete(t *testing.T, s *Store) {
	t.Helper()
	var complete bool
	if err := s.Pool.QueryRow(testwait.Context(t), `select ready and completed_at is not null and reconciled and tracking_active and not exists(select 1 from pending_memberships where not computed) from pending_membership_generations order by generation desc limit 1`).Scan(&complete); err != nil || !complete {
		t.Fatalf("membership completion=%v error=%v", complete, err)
	}
	// These are the complete statements' membership predicates, not the projection
	// function: the oracle must still detect a wrong derivation.
	var mismatches int
	if err := s.Pool.QueryRow(testwait.Context(t), `with expected as (
 select cr.id,
 (cr.kind='agent_secret' and cr.id in(select r.record_id from requests r where r.state='pending' and(r.judge_until is null or r.judge_until<=now())) or cr.kind='launcher_credential' and not exists(select 1 from credential_request_events ev where ev.record_id=cr.id and ev.event in('approved','denied','expired','cancelled'))) as stored,
 case cr.kind when 'agent_secret' then case when req.state='pending' and(req.pending_expires_at is null or req.pending_expires_at>now()) and req.judge_until>now() then 'held' when req.state='pending' and(req.pending_expires_at is null or req.pending_expires_at>now()) then 'pending' when req.state in('pending','expired') then 'expired' when req.state='cancelled' and req.pending_expires_at<=req.decided_at then 'expired' end
 when 'launcher_credential' then case coalesce((select ev.event from credential_request_events ev where ev.record_id=cr.id and ev.event in('approved','denied','expired','cancelled')),'') when 'expired' then 'expired' when '' then case when cr.expires_at<=now() then 'expired' else 'pending' end end end as state,
 exists(select 1 from credential_request_dismissals d where d.record_id=cr.id) as dismissed
 from credential_requests cr left join requests req on req.record_id=cr.id)
 select count(*) from expected e full join pending_memberships a on a.record_id=e.id
 where e.id is null or a.record_id is null or not a.computed or
 coalesce(a.stored_pending @> now(),false) is distinct from e.stored or
 coalesce(a.pending @> now(),false) is distinct from coalesce(e.state='pending',false) or
 coalesce(a.expired @> now(),false) is distinct from coalesce(e.state='expired' and not e.dismissed,false)`).Scan(&mismatches); err != nil || mismatches != 0 {
		t.Fatalf("authoritative membership mismatches=%d error=%v", mismatches, err)
	}
	if err := s.Pool.QueryRow(testwait.Context(t), `select count(*) from pending_memberships a full join pending_membership_entries e using(record_id)
		where (coalesce(not isempty(a.stored_pending),false) or coalesce(not isempty(a.pending),false) or coalesce(not isempty(a.expired),false))
			is distinct from (e.record_id is not null)
		or e.record_id is not null and (e.approver,e.created_at,e.stored_pending,e.pending,e.expired)
			is distinct from (a.approver,a.created_at,a.stored_pending,a.pending,a.expired)`).Scan(&mismatches); err != nil || mismatches != 0 {
		t.Fatalf("bidirectional active membership mismatches=%d error=%v", mismatches, err)
	}
}

// The phase's frozen source corpus includes each authority branch. It is made
// before tracking, so only the actual backfill can produce these families.
func membershipAuthorityCases(t *testing.T, s *Store) {
	t.Helper()
	membershipSecrets(t, s)
	membershipExec(t, s, `insert into credential_requests(id,kind,approver,body,expires_at)
	 select 'agent-'||n,'agent_secret','approver@example.com','{}',now()+interval '1 day' from generate_series(1,12) n;
	 insert into requests(id,enrollment_id,reason,state,rules_version,record_id,pending_expires_at,judge_until,decided_at)
	 select gen_random_uuid(),'00000000-0000-0000-0000-0000000000e1','authority',state,'v1','agent-'||n,
	 now()+deadline*interval '1 day',now()+hold*interval '1 day',now()+decision*interval '1 day'
	 from (values (1,'pending',1,null::int,null::int),(2,'pending',-1,null,null),
	  (3,'pending',1,2,null),(4,'pending',null,1,null),(5,'pending',null,null,null),
	  (6,'expired',-1,null,null),(7,'granted',-1,null,0),(8,'denied',-1,null,0),
	  (9,'cancelled',1,null,0),(10,'cancelled',-1,null,0),(11,'cancelled',null,null,0),
	  (12,'pending',-1,1,null)) v(n,state,deadline,hold,decision);
	 insert into credential_request_dismissals(record_id,dismissed_by) values('agent-2','approver@example.com');
	 insert into credential_requests(id,kind,approver,body,expires_at)
	 select 'machine-'||event,'launcher_credential','approver@example.com','{}',now()+interval '1 day'
	 from unnest(array['approved','denied','expired','cancelled','revoked']) event;
	 insert into credential_request_events(record_id,event,actor)
	 select 'machine-'||event,event,'broker' from unnest(array['approved','denied','expired','cancelled','revoked']) event`)
}

// TestPendingMembershipInstallsActiveMaintenanceOnlyAfterLaterGrants starts from a split-schema
// database whose source tracking is already active, with a later per-object grant migration still
// pending, and a restricted old writer that holds every inventoried right except the active entries'
// rights that grant carries. The explicit phase installs active maintenance only after that grant has
// committed, so the writer's source writes succeed before, inside and after it. A first migration
// that installs the active trigger itself is the causal control: the same writer's source write
// reaches that trigger through its anchor write and fails with 42501.
func TestPendingMembershipInstallsActiveMaintenanceOnlyAfterLaterGrants(t *testing.T) {
	t.Run("phase_after_grant", func(t *testing.T) {
		ctx := testwait.Context(t)
		s := emptySchemaStore(t, "pool_max_conns=1")
		set := membershipSet(t)
		role := membershipTrackingSplit(t, s, set)
		if err := membershipWriteAs(ctx, s, role, "old-writer-before-boot"); err != nil {
			t.Fatalf("restricted source write on the tracking split schema before boot: %v", err)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		var priorReady, currentReady, tracking, installed bool
		if err := s.Pool.QueryRow(ctx, `select
			(select ready from pending_membership_generations where generation=1),
			(select ready from pending_membership_generations where generation=pending_membership_version()),
			(select tracking_active from pending_membership_generations where generation=pending_membership_version()),
			exists(select 1 from pg_trigger where tgrelid='pending_memberships'::regclass and tgname='pending_membership_entry')`).
			Scan(&priorReady, &currentReady, &tracking, &installed); err != nil || !priorReady || currentReady || !tracking || installed {
			t.Fatalf("tracking split boot: prior ready=%v current ready=%v tracking=%v active trigger=%v error=%v", priorReady, currentReady, tracking, installed, err)
		}
		set["migrations/20991231000000_later_grant.up.sql"] = &fstest.MapFile{Data: []byte(`do $$ begin
			if exists(select 1 from pg_trigger where tgrelid='pending_memberships'::regclass and tgname='pending_membership_entry') then
				raise exception 'active trigger installed before the later grant';
			end if;
			end $$;
			set local role ` + role + `;
			insert into credential_requests(id,kind,approver,body,expires_at)
				values('old-writer-before-grant','launcher_credential','approver@example.com','{}',now()+interval '1 day');
			update credential_request_events set detail='old writer before grant' where record_id='old-ready';
			reset role;
			grant select,insert,update,delete on pending_membership_entries to ` + role + `;
			set local role ` + role + `;
			insert into credential_requests(id,kind,approver,body,expires_at)
				values('old-writer-after-grant','launcher_credential','approver@example.com','{}',now()+interval '1 day');
			update credential_request_events set detail='old writer after grant' where record_id='old-ready'`)}
		report, err := s.migrateAll(ctx, set)
		if err != nil || !report.Ready || report.Generation != 2 || report.BackfilledRows != 4 {
			t.Fatalf("tracking split report=%+v error=%v", report, err)
		}
		membershipComplete(t, s)
		if err := membershipWriteAs(ctx, s, role, "old-writer-after-phase"); err != nil {
			t.Fatalf("restricted source write after the phase: %v", err)
		}
		membershipComplete(t, s)
		// The install is also before a ready fast path, not only the first tracking
		// cutover. Reinstalling it must not rewrite the completed anchors or entries.
		for _, state := range []string{"missing", "disabled"} {
			t.Run(state, func(t *testing.T) {
				ctx := testwait.Context(t)
				if state == "missing" {
					membershipExec(t, s, `drop trigger pending_membership_entry on pending_memberships`)
				} else {
					membershipExec(t, s, `alter table pending_memberships disable trigger pending_membership_entry`)
				}
				before := membershipSnapshot(t, s)
				if state == "disabled" {
					// A ready generation must report a refused installation as active
					// maintenance, not as seed work, and preserve its committed state.
					locking := s.locking
					t.Cleanup(func() { s.locking = locking })
					fake := clocktest.New(time.Now())
					s.locking.Clock = fake
					s.locking.RetryBudget = time.Minute
					holder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
					if err != nil {
						t.Fatal(err)
					}
					defer holder.Close(context.Background())
					held, err := holder.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer held.Rollback(context.Background())
					if _, err := held.Exec(ctx, `lock table pending_memberships in row exclusive mode`); err != nil {
						t.Fatal(err)
					}
					running, cancel := context.WithCancel(ctx)
					defer cancel()
					var failed PendingMembershipReport
					done := make(chan error, 1)
					go func() {
						var err error
						failed, err = s.migrateAll(running, set)
						done <- err
					}()
					fake.AwaitArmedAt(t, "the active maintenance NOWAIT retry pause", fake.Now().Add(pgmigrate.LockTimeoutRetryPause))
					cancel()
					err = testwait.Receive(t, "the cancelled active maintenance install", done)
					if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "active_maintenance") || !failed.Ready || failed.FailingStage != "active_maintenance" {
						t.Fatalf("ready generation active install readback=%+v error=%v", failed, err)
					}
					var out bytes.Buffer
					failed.Write(&out)
					if !strings.Contains(out.String(), "failing_stage=active_maintenance\n") {
						t.Fatalf("active install readback omitted its failing stage: %s", out.String())
					}
					if after := membershipSnapshot(t, s); after != before {
						t.Fatal("refused active installation rewrote generation progress, anchors or entries")
					}
					if err := held.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					s.locking = locking
				}
				if report, err := s.migrateAll(ctx, set); err != nil || !report.Ready {
					t.Fatalf("completed generation %s trigger reinstall report=%+v error=%v", state, report, err)
				}
				if after := membershipSnapshot(t, s); after != before {
					t.Fatal("completed trigger installation rewrote generation progress, anchors or entries")
				}
				if err := s.Pool.QueryRow(ctx, `select exists(select 1 from pg_trigger where tgrelid='pending_memberships'::regclass
					and tgname='pending_membership_entry' and tgenabled='O')`).Scan(&installed); err != nil || !installed {
					t.Fatalf("completed rerun did not restore %s active maintenance: installed=%v error=%v", state, installed, err)
				}
				if err := membershipWriteAs(ctx, s, role, "old-writer-after-reinstall-"+state); err != nil {
					t.Fatalf("restricted source write after restoring %s active maintenance: %v", state, err)
				}
				membershipComplete(t, s)
			})
		}
	})
	t.Run("early_active_trigger", func(t *testing.T) {
		ctx := testwait.Context(t)
		s := emptySchemaStore(t, "pool_max_conns=1")
		set := membershipSet(t)
		const first = "migrations/20261210223843_pending_membership.up.sql"
		file, ok := set[first]
		if !ok {
			t.Fatalf("migration set has no %s", first)
		}
		set[first] = &fstest.MapFile{Data: append(bytes.Clone(file.Data), "\nselect pending_membership_install_entries();\n"...)}
		role := membershipTrackingSplit(t, s, set)
		var refused *pgconn.PgError
		if err := membershipWriteAs(ctx, s, role, "old-writer-before-grant"); !errors.As(err, &refused) || refused.Code != "42501" || !strings.Contains(refused.Message, "pending_membership_entries") {
			t.Fatalf("restricted source write under an early active trigger returned %v, want SQLSTATE 42501 on pending_membership_entries", err)
		}
		var committed bool
		if err := s.Pool.QueryRow(ctx, `select exists(select 1 from credential_requests where id='old-writer-before-grant')
			or exists(select 1 from pending_memberships where record_id='old-writer-before-grant')`).Scan(&committed); err != nil || committed {
			t.Fatalf("refused source write committed source or anchor rows: %v (%v)", committed, err)
		}
	})
}

// membershipTrackingSplit applies set's files with no explicit phase, then builds by hand a split-schema
// database whose source tracking is already active: a prior derivation generation 1 is ready and tracking,
// and the current generation inherits its seed and tracking flags, as the runner's new-generation step
// does, with its own seed, backfill and reconciliation still to run. It returns a restricted old writer's
// role, which holds every inventoried right except those on the active entries.
func membershipTrackingSplit(t *testing.T, s *Store, set fstest.MapFS) string {
	t.Helper()
	membershipApplyFiles(t, s, set)
	membershipExec(t, s, `insert into credential_requests(id,kind,approver,body,expires_at)
		values('old-ready','launcher_credential','approver@example.com','{}',now()+interval '1 day');
		insert into pending_memberships(record_id,approver,created_at,stored_pending,pending,expired,dismissed,computed,revision)
		select cr.id,cr.approver,cr.created_at,d.stored_pending,d.pending,d.expired,d.dismissed,true,1
		from credential_requests cr cross join lateral pending_membership_derive(array[cr.id]) d;
		insert into pending_membership_generations(generation,seed_trigger_installed,seed_complete,tracking_active,reconciled,ready,completed_at)
			values(1,true,true,true,true,true,now());
		update pending_membership_generations set seed_trigger_installed=true,tracking_active=true where generation=pending_membership_version();
		select pending_membership_install_tracking();
		insert into credential_request_events(record_id,event,actor) values('old-ready','expired','broker')`)
	role := "membership_upgrade_" + randomSuffix(t)
	membershipExec(t, s, `create role `+role+`; grant `+role+` to current_user`)
	t.Cleanup(func() {
		if _, err := s.Pool.Exec(context.Background(), `drop owned by `+role+`; drop role `+role); err != nil {
			t.Errorf("drop restricted test role %s: %v", role, err)
		}
	})
	membershipExec(t, s, `grant usage on schema broker_migrate_test to `+role+`;
		grant insert on credential_requests to `+role+`;
		grant update on credential_request_events to `+role+`;
		grant select on credential_requests,requests,credential_request_events,credential_request_dismissals,pending_membership_generations to `+role+`;
		grant select,insert,update on pending_memberships to `+role+`;
		grant execute on function pending_membership_require_tracking(),pending_membership_refresh(text),pending_membership_derive(text[]) to `+role)
	return role
}

// membershipWriteAs inserts a machine-login record and updates an existing record's event as role, in
// one transaction, so a refusal rolls back the source rows and every maintenance write they fired.
func membershipWriteAs(ctx context.Context, s *Store, role, id string) error {
	return pgx.BeginTxFunc(ctx, s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role `+pgx.Identifier{role}.Sanitize()); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into credential_requests(id,kind,approver,body,expires_at)
			values($1,'launcher_credential','approver@example.com','{}',now()+interval '1 day')`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update credential_request_events set detail=$1 where record_id='old-ready'`, id)
		return err
	})
}

// membershipApplyFiles uses the real file runner without initializing data, so
// phase tests can distinguish schema changes from a failed phase transaction.
func membershipApplyFiles(t *testing.T, s *Store, set fstest.MapFS) {
	t.Helper()
	ctx := testwait.Context(t)
	migrations, err := pgmigrate.Load(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	discard := false
	defer func() {
		if discard {
			closeMigrationRunner(ctx, conn)
			return
		}
		conn.Release()
	}()
	run := s.locking.ForRun()
	check := validatePending(set, func(pgmigrate.Migration) bool { return true })
	for {
		pending, err := s.migrateTransactionalOn(ctx, run, conn.Conn(), migrations, check)
		if err != nil {
			t.Fatal(err)
		}
		if pending == nil {
			return
		}
		uncertain, err := s.applyPending(ctx, run, conn.Conn(), migrations, *pending)
		discard = uncertain
		if err != nil {
			t.Fatal(err)
		}
	}
}
