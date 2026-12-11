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
	} {
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			s := emptySchemaStore(t, "pool_max_conns=1")
			if err := s.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			var exists bool
			if err := s.Pool.QueryRow(ctx, `select to_regclass('pending_membership_generations') is not null`).Scan(&exists); err != nil || !exists {
				t.Fatalf("serving boot must create an incomplete membership generation without initializing it: exists=%v error=%v", exists, err)
			}
			membershipExec(t, s, `insert into credential_requests(id,kind,approver,body,expires_at)
    select lpad(n::text,8,'0'),'launcher_credential','approver@example.com','{}',now()+interval '1 day' from generate_series(1,2001) n`)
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
				if report.Ready || report.Generation != 1 || report.FailingStage != stage {
					t.Fatalf("checkpoint readback = %+v", report)
				}
				var count int
				if err := s.Pool.QueryRow(ctx, `select `+field+` from pending_membership_generations where generation=1`).Scan(&count); err != nil || count != 1000 {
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
				if err := holder.QueryRow(ctx, `select tracking_active,ready from pending_membership_generations where generation=1`).Scan(&active, &ready); err != nil || active || ready {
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
				before := membershipSnapshot(t, s)
				if err := run(); err != nil {
					t.Fatal(err)
				}
				if after := membershipSnapshot(t, s); after != before {
					t.Fatalf("completed migrate wrote again: before=%s after=%s", before, after)
				}
				membershipExec(t, s, `insert into credential_requests(id,kind,approver,body,expires_at) values ('new-login','launcher_credential','approver@example.com','{}',now()+interval '1 day')`)
				membershipComplete(t, s)
			case "seed_trigger_after_pending_grant":
				// A later migration requires triggers still absent, then grants a restricted
				// old writer only the rights needed by SECURITY INVOKER maintenance.
				set := membershipSet(t)
				role := "membership_writer_" + randomSuffix(t)
				membershipExec(t, s, `create role `+role)
				defer membershipExec(t, s, `drop owned by `+role+`; drop role `+role)
				set["migrations/20991231000000_grant.up.sql"] = &fstest.MapFile{Data: []byte(`do $$ begin
     if exists(select 1 from pg_trigger where tgrelid='credential_requests'::regclass and tgname like 'pending_membership_%') then raise exception 'seed installed before grant';end if;
     end $$;
     grant usage on schema broker_migrate_test to ` + role + `;
     grant insert on credential_requests to ` + role + `;
     grant select on credential_requests,requests,credential_request_events,credential_request_dismissals,pending_membership_generations to ` + role + `;
     grant select,insert,update on pending_memberships to ` + role + `;
     set local role ` + role + `;
     do $$ begin
       begin
         perform pending_membership_install_seed();
         raise exception 'restricted writer executed the seed installer';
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
    where n.nspname=current_schema() and p.proname like 'pending_membership_%'`, role).Scan(&functions, &publicPrivileges, &writerPrivilegeMismatches); err != nil || functions != 9 || publicPrivileges != 0 || writerPrivilegeMismatches != 0 {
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
					for _, want := range []string{"generation=1", "seed installed=true rows=2002 complete=true", "backfill rows=2002 uncomputed=0", "reconciliation passed=false", "completion ready=false", "failing_stage=reconciliation"} {
						if !strings.Contains(out.String(), want) {
							t.Fatalf("readback missing %q: %s", want, out.String())
						}
					}
					t.Log(out.String())
				}
				if err := s.Pool.QueryRow(ctx, `select ready from pending_membership_generations where generation=1`).Scan(&ready); err != nil || ready {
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
					want := "migrate: pending membership generation=1\n" +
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
					membershipExec(t, s, `create or replace function pending_membership_version() returns bigint language sql immutable as 'select 2::bigint'`)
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
					if err := s.Pool.QueryRow(ctx, `select generation from pending_membership_generations where not ready`).Scan(&generation); err != nil || generation != 2 {
						t.Fatalf("new generation=%d error=%v", generation, err)
					}
					membershipExec(t, s, `delete from requests where reason='duplicate'`)
					if err := run(); err != nil {
						t.Fatal(err)
					}
					membershipComplete(t, s)
				}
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
	if err := s.Pool.QueryRow(testwait.Context(t), `select jsonb_build_array((select jsonb_agg(to_jsonb(g) order by generation) from pending_membership_generations g),(select jsonb_agg(to_jsonb(a) order by record_id) from pending_memberships a))::text`).Scan(&snapshot); err != nil {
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
