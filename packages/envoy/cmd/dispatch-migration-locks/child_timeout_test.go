package main

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestTheApplyChildUsesItsTestLockTimeoutOnlyWhenRequested(t *testing.T) {
	t.Parallel()
	ctx := judgingContext(t)
	shared := fixtureBase.of(t, func() fstest.MapFS { return setOf(baseFiles) })
	c := checkerOn(t, shared.server, io.Discard)
	c.runnerTimeout = 24 * time.Hour
	rows := controlRows("", "", "")
	row := rows[slices.IndexFunc(rows, func(row controlRow) bool { return row.name == "trigger_timeout_off" })]
	migration, set := addedSet(t, c, "timeout", shared.set, row.file, row.sql)
	template, ordinary := c.server.nextName("timeout"), c.server.nextName("timeout")
	t.Cleanup(func() {
		for _, database := range []string{template, ordinary} {
			if err := c.server.drop(context.WithoutCancel(ctx), database); err != nil {
				t.Errorf("drop the timeout witness database: %v", err)
			}
		}
	})
	if err := c.server.create(ctx, template, shared.template); err != nil {
		t.Fatal(err)
	}
	execOn(t, c, template, row.pre)
	target := &target{Migration: migration, Set: set, Template: template}
	if err := c.readTarget(ctx, target); err != nil {
		t.Fatal(err)
	}
	execOn(t, c, template, `
		create function record_child_timeout() returns event_trigger language plpgsql as $witness$
		begin
			insert into public.`+auditTable+` (at, pid, transaction, locktype, mode, object,
				server_start_microseconds, database_oid, backend_start_microseconds)
			select clock_timestamp(), pg_backend_pid(), current_setting('application_name'),
				'target lock timeout', current_setting('lock_timeout'),
				extract(epoch from current_setting('lock_timeout')::interval)::bigint::text, `+auditIdentityValuesSQL+`
			from pg_event_trigger_ddl_commands() command
			join pg_trigger target on command.classid = 'pg_trigger'::regclass and command.objid = target.oid
			where command.command_tag = 'CREATE TRIGGER'
				and target.tgrelid = 'public.control_off'::regclass and target.tgname = 'control_off_noop';
		end $witness$;
		create event trigger record_child_timeout on ddl_command_end when tag in ('CREATE TRIGGER')
			execute function record_child_timeout();
	`)
	run := c.timedRun(ctx, target, runOptions{Kind: "unheld", Relation: target.Catalog.byName["control_off"]})
	if len(run.Failures) != 0 || len(run.Children) != 1 {
		t.Fatalf("the timed control failed: children %+v, failures %v", run.Children, run.Failures)
	}
	witnessedChildTimeout(t, run.Children[0], run.Audit, migration.Version, "86400", "test-only settings (lock_timeout 24h0m0s,")
	if err := c.server.create(ctx, ordinary, template); err != nil {
		t.Fatal(err)
	}
	execOn(t, c, ordinary, auditSQL(false, 0))
	conn, err := c.server.connect(ctx, ordinary)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.WithoutCancel(ctx))
	var count int
	if err := conn.QueryRow(ctx, "select count(*) from "+auditTable+" where locktype = 'target lock timeout'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("the audit setup satisfied the target-only witness %d times", count)
	}
	child, err := c.applyOnce(ctx, ordinary, set, "ordinary fresh child")
	if err != nil {
		t.Fatal(err)
	}
	audit, err := readAudit(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	witnessedChildTimeout(t, child, audit, migration.Version, "5", "production's settings (lock_timeout 5s,")
}

func witnessedChildTimeout(t *testing.T, child childRun, audit []auditRow, version int, wantSeconds, settingsPrefix string) {
	t.Helper()
	if child.Exit != 0 || child.Interrupted != "" {
		t.Fatalf("the apply child failed: %+v\n%s", child, child.Output)
	}
	witnesses := slices.DeleteFunc(slices.Clone(audit), func(row auditRow) bool { return row.LockType != "target lock timeout" })
	if len(witnesses) != 1 {
		t.Fatalf("CREATE TRIGGER control_off_noop has %d setting witnesses, want 1: %+v", len(witnesses), witnesses)
	}
	witness := witnesses[0]
	if witness.PID <= 0 || witness.Transaction != child.Application || witness.Object != wantSeconds {
		t.Errorf("CREATE TRIGGER witness: pid %d, application %q, lock_timeout %q (%ss); want the child %q under %ss",
			witness.PID, witness.Transaction, witness.Mode, witness.Object, child.Application, wantSeconds)
	}
	if !slices.ContainsFunc(audit, func(row auditRow) bool {
		return row.LockType == "relation" && row.Version == int64(version) && row.PID == witness.PID
	}) {
		t.Errorf("the witnessed backend %d recorded no committed target migration %d: %+v", witness.PID, version, audit)
	}
	if settings := child.settings(); !strings.HasPrefix(settings, settingsPrefix) {
		t.Errorf("the child's settings report is %q, want prefix %q", settings, settingsPrefix)
	}
	t.Logf("CREATE TRIGGER control_off_noop ran in child pid %d (application %s) under lock_timeout %s (%ss)", witness.PID, child.Application, witness.Mode, witness.Object)
}
