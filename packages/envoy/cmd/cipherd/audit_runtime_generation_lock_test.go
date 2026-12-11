//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//ci:reads packages/envoy/internal/cipher/store/migrations/20261206180444_audit_expansion.up.sql TestAuditRuntimeGenerationLock exercises the supplied target's actual generation default

func TestAuditRuntimeGenerationLock(t *testing.T) {
	// Not parallel: the real five-second rotation timeout and requestDeadline are wall-clock bounds.
	if !auditChild() {
		runAuditScenario(t, "generation-lock")
		return
	}
	in := childInputs(t)
	selected := runtimeProperties(t, "rc-rotation-race", "rr-stale-snapshot", "generation-lock-order", "generation-rotation-retry", "generation-timeout", "generation-release-no-value")
	e := openAuditEvidence(t, in)
	ctx := testwait.Context(t)
	fixture := storetest.Empty(t)
	dsn := fixture.ServingURL
	if run := partitionCLIRun(t, migrationCommand(t, in.broker, fixture.MigrationURL, migrateCommand)); run.exit != 0 {
		t.Fatalf("the supplied target could not apply the real expansion: exit %d", run.exit)
	}
	db := connectToBroker(t, fixture.AdminURL)
	initial := auditActiveGeneration(t, db)
	if selected["rc-rotation-race"] {
		f := newPartitionProcessFixture(t, in, dsn)
		late := f.enroll(t, "generation-late")
		earlyDB := connectToBroker(t, dsn)
		early, err := earlyDB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			t.Fatal(err)
		}
		defer early.Rollback(context.Background())
		auditFixtureExec(t, early, `insert into audit(kind,actor,detail) values('launcher_credential.token_login','fixture:generation-early','{}')`)
		fresh := uuid.NewString()
		rotation := startAuditCommand(t, auditRotationCommand(t, in, fixture.MigrationURL, fresh))
		rotator := auditWaitBehind(t, db, earlyDB.PgConn().PID(), "%lock table audit%")
		// While the rotator waits for audit, it must not hold the registry relation/tuple lock.
		registryLocks := auditCount(t, db, `select count(*) from pg_locks where pid=$1 and relation='audit_generation_registry'::regclass`, int32(rotator))
		cmd := f.command(t, late, "request", partitionAuditSecret, "--reason", "audit runtime fixture")
		operation := startAuditCommand(t, cmd)
		auditWaitBehind(t, db, rotator, "%insert into audit%")
		if err := early.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		run := rotation.wait(t, "the queued real rotation")
		if run.exit != 0 {
			t.Fatalf("the queued real rotation failed: exit %d", run.exit)
		}
		lateRun := operation.wait(t, "the real queued CLI request")
		if lateRun.exit != 0 {
			t.Fatalf("the queued real CLI request did not append: exit %d", lateRun.exit)
		}
		var earlyGeneration, lateGeneration string
		if err := db.QueryRow(ctx, `select source_generation::text from audit where actor='fixture:generation-early'`).Scan(&earlyGeneration); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, `select source_generation::text from audit where enrollment_id=$1 and kind='request.created'`, late.enrollmentID).Scan(&lateGeneration); err != nil {
			t.Fatal(err)
		}
		e.judge("rc-rotation-race", "real-cli-behind-rotation", earlyGeneration == initial && lateGeneration == fresh && auditActiveGeneration(t, db) == fresh && registryLocks == 0,
			"early writer finishes in predecessor; queued CLI writer uses fresh generation; audit precedes registry lock",
			map[string]any{"early": earlyGeneration, "late": lateGeneration, "fresh": fresh, "registry_locks_before_fence": registryLocks})
	}
	if selected["rr-stale-snapshot"] {
		before := auditActiveGeneration(t, db)
		old := connectToBroker(t, dsn)
		tx, err := old.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		auditFixtureExec(t, tx, `select count(*) from audit_generations`)
		fresh := uuid.NewString()
		if run := partitionCLIRun(t, auditRotationCommand(t, in, fixture.MigrationURL, fresh)); run.exit != 0 {
			t.Fatalf("rotate after old snapshot: exit %d", run.exit)
		}
		_, appendErr := tx.Exec(ctx, `insert into audit(kind,actor,detail) values('launcher_credential.token_login','fixture:old-repeatable','{}')`)
		code := ""
		if appendErr == nil {
			// Commit the bad write so the plain-snapshot control proves the forbidden durable row.
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		} else {
			var pgErr *pgconn.PgError
			if !errors.As(appendErr, &pgErr) {
				t.Fatal("the old snapshot failed without a PostgreSQL observation")
			}
			code = pgErr.Code
			if code != "40001" {
				t.Fatalf("the old snapshot failed for an unrelated SQLSTATE %s", code)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
		sealed := auditCount(t, db, `select count(*) from audit where actor='fixture:old-repeatable' and source_generation=$1`, before)
		all := auditCount(t, db, `select count(*) from audit where actor='fixture:old-repeatable'`)
		e.judge("rr-stale-snapshot", "old-repeatable-production-default", code == "40001" && sealed == 0 && all == 0, "40001 and no appended row", map[string]any{"sqlstate": code, "sealed_rows": sealed, "rows": all})
	}
	if selected["generation-lock-order"] {
		var expression, body, volatility string
		var definer, pinned bool
		if err := db.QueryRow(ctx, `select pg_get_expr(d.adbin,d.adrelid),p.prosrc,p.provolatile::text,p.prosecdef,
			exists(select from unnest(p.proconfig) s where s like 'search_path=%')
			from pg_attrdef d join pg_attribute a on a.attrelid=d.adrelid and a.attnum=d.adnum
			join pg_proc p on p.oid='audit_source_generation()'::regprocedure
			where d.adrelid='audit'::regclass and a.attname='source_generation'`).Scan(&expression, &body, &volatility, &definer, &pinned); err != nil {
			t.Fatal(err)
		}
		holderDB := connectToBroker(t, fixture.AdminURL)
		holder, err := holderDB.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		auditFixtureExec(t, holder, `select active from audit_generation_registry where singleton for update`)
		rotation := startAuditCommand(t, auditRotationCommand(t, in, fixture.MigrationURL, uuid.NewString()))
		pid := auditWaitBehind(t, db, holderDB.PgConn().PID(), "%audit_generation_registry%for update%")
		fence := auditCount(t, db, `select count(*) from pg_locks where pid=$1 and relation='audit'::regclass and mode='ShareRowExclusiveLock' and granted`, int32(pid))
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		run := rotation.wait(t, "the real rotation after the registry lock")
		if run.exit != 0 {
			t.Fatalf("rotation after registry barrier failed: exit %d", run.exit)
		}
		e.judge("generation-lock-order", "catalog-and-real-locks", expression == "audit_source_generation()" && strings.Contains(strings.ToLower(body), "for share") && volatility == "v" && definer && pinned && fence == 1,
			"VOLATILE pinned definer locking default; audit fence held before singleton wait",
			map[string]any{"default": expression, "for_share": strings.Contains(strings.ToLower(body), "for share"), "volatility": volatility, "definer": definer, "pinned": pinned, "audit_fence": fence})
	}
	if selected["generation-rotation-retry"] {
		predecessor := auditActiveGeneration(t, db)
		fresh := uuid.NewString()
		first := partitionCLIRun(t, auditRotationCommand(t, in, fixture.MigrationURL, fresh))
		var line map[string]string
		if first.exit != 0 || json.Unmarshal([]byte(first.stdout), &line) != nil {
			t.Fatal("the real rotation produced no successful JSON receipt")
		}
		before := auditGenerationState(t, db)
		retry := partitionCLIRun(t, auditRotationCommand(t, in, fixture.MigrationURL, fresh))
		var retried map[string]string
		validRetry := json.Unmarshal([]byte(retry.stdout), &retried) == nil
		reused := partitionCLIRun(t, auditRotationCommand(t, in, fixture.MigrationURL, predecessor))
		e.judge("generation-rotation-retry", "same-uuid-and-sealed-predecessor", line["result"] == "rotated" && line["generation"] == fresh && line["predecessor"] == predecessor && retry.exit == 0 && validRetry && retried["result"] == "already-active" && retried["generation"] == fresh && retried["predecessor"] == predecessor && reused.exit == 4 && reused.stdout == "" && strings.Count(reused.stderr, "\n") == 1 && auditGenerationState(t, db) == before,
			"same UUID is idempotent; sealed UUID refused with exit 4; all registry/generation/cursor bytes unchanged",
			map[string]any{"first_exit": first.exit, "retry_exit": retry.exit, "retry_result": retried["result"], "reuse_exit": reused.exit, "unchanged": auditGenerationState(t, db) == before})
	}
	if selected["generation-timeout"] {
		holderDB := connectToBroker(t, fixture.AdminURL)
		holder, err := holderDB.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		auditFixtureExec(t, holder, `lock table audit in share row exclusive mode`)
		before := auditGenerationState(t, db)
		start := time.Now()
		run := partitionCLIRun(t, auditRotationCommand(t, in, fixture.MigrationURL, uuid.NewString()))
		elapsed := time.Since(start)
		unchanged := before == auditGenerationState(t, db)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		e.judge("generation-timeout", "five-second-real-command", run.exit == 3 && run.stdout == "" && strings.Count(run.stderr, "\n") == 1 && elapsed >= 5*time.Second && unchanged,
			"exit 3 at five-second lock timeout; no generation or progress change", map[string]any{"exit": run.exit, "elapsed_ms": elapsed.Milliseconds(), "unchanged": unchanged})
	}
	if selected["generation-release-no-value"] {
		f := newPartitionProcessFixture(t, in, dsn)
		session := f.enroll(t, "generation-release")
		f.request(t, session, generationAuditApp)
		holderDB := connectToBroker(t, fixture.AdminURL)
		holder, err := holderDB.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(context.Background())
		auditFixtureExec(t, holder, `lock table audit in share row exclusive mode`)
		before := auditCount(t, db, `select count(*) from audit where kind='grant.used' and enrollment_id=$1`, session.enrollmentID)
		cmd := f.releaseCommand(t, session, generationAuditApp)
		start := time.Now()
		operation := startAuditCommand(t, cmd)
		pid := auditWaitBehind(t, db, holderDB.PgConn().PID(), "%insert into audit%")
		run := operation.wait(t, "the release's real request deadline")
		elapsed := time.Since(start)
		gaveBack := auditWait(10*time.Second, func() bool { return f.revoked.Load() == 2 })
		after := auditCount(t, db, `select count(*) from audit where kind='grant.used' and enrollment_id=$1`, session.enrollmentID)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		recovered := partitionCLIRun(t, f.releaseCommand(t, session, generationAuditApp))
		recoveryRows := auditCount(t, db, `select count(*) from audit where kind='grant.used' and enrollment_id=$1`, session.enrollmentID)
		e.judge("generation-release-no-value", "precommit-fence-and-recovery", pid != 0 && run.exit != 0 && run.stdout == "" && gaveBack && after == before && elapsed < requestDeadline+writeTimeout && recovered.exit == 0 && recovered.stdout == "audit-command-ran" && recoveryRows == before+1,
			"append fails before COMMIT; no CLI value/command; both minted tokens revoked; no used row; next release succeeds",
			map[string]any{"waiting_backend": pid, "failed_release": partitionCLIObservation(run), "givebacks": f.revoked.Load(), "used_before": before, "used_after_failure": after, "used_after_recovery": recoveryRows, "recovery_exit": recovered.exit, "command_ran": recovered.stdout == "audit-command-ran", "elapsed_ms": elapsed.Milliseconds()})
	}
	// A causal assertion can fail while every requested observation still completes.
	// Fatal setup failures return before this receipt, so the control runner cannot accept them.
	e.record("", "scenario-complete", auditPass, "all selected generation observations completed", selected)
}

func auditActiveGeneration(t *testing.T, db *pgx.Conn) string {
	t.Helper()
	var active string
	if err := db.QueryRow(testwait.Context(t), `select active::text from audit_generation_registry where singleton`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	return active
}

type runningAuditCommand struct {
	cmd            *exec.Cmd
	stdout, stderr bytes.Buffer
	exited         chan struct{}
	answer         auditCLIRun
}

func startAuditCommand(t *testing.T, cmd *exec.Cmd) *runningAuditCommand {
	t.Helper()
	r := &runningAuditCommand{cmd: cmd, exited: make(chan struct{})}
	r.cmd.Stdout, r.cmd.Stderr = &r.stdout, &r.stderr
	if err := r.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = r.cmd.Wait()
		r.answer = auditCLIRun{r.cmd.ProcessState.ExitCode(), r.stdout.String(), r.stderr.String()}
		close(r.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-r.exited:
		default:
			_ = r.cmd.Process.Kill()
			<-r.exited
		}
	})
	return r
}

// wait answers the command's run once it exited, giving up at the test's give-up and naming what
// it waited for then.
func (r *runningAuditCommand) wait(t *testing.T, what string) auditCLIRun {
	t.Helper()
	testwait.Receive(t, what, r.exited)
	return r.answer
}
