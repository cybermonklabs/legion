package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStepOffServerDoesNotServeWithWrongTaskRunStarts(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedReleaseFill(t, db, 1)
	const doc = "00000000-0000-0000-0000-000000000001"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the draft.\n:::\n"
	migrateSQL(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, doc, task)
	migrateSQL(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, $2), ($1, 3, $2)`, doc, task)
	env := stepEnvironment(t, db)
	delete(env, "DISPATCH_MIGRATE_STEP")
	healthy := stepProcess(t, db, env)
	waitReadyz(t, healthy)
	healthy.Terminate(t)
	releaseProcessExit(t, healthy.Process, 0)

	migrateSQL(t, db, `update artifact_version_forms f set task_run_starts = '{"review": 2}'
		from artifact_versions v where v.artifact_id = $1 and v.number = 2 and v.id = f.version_id`, doc)
	wrong := stepProcess(t, db, env)
	testwait.Until(t, "Dispatch to stop before listening", func() (string, bool) {
		output := wrong.Output.String()
		if strings.Contains(output, wrong.listeningLine()) {
			t.Fatalf("Dispatch served despite a wrong start for review in version 2 of %s", doc)
		}
		select {
		case <-wrong.Exited:
			return output, true
		default:
			return output, false
		}
	})
	releaseProcessExit(t, wrong.Process, 1)
	if output := wrong.Output.String(); !strings.Contains(output, doc) || !strings.Contains(output, "review") {
		t.Fatalf("startup refused without naming the affected artifact and task:\n%s", output)
	}
}

func TestAStepOffServerSkipsParsingTasklessHistoryAtCutover(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedReleaseFill(t, db, 2)
	const ordinary = "00000000-0000-0000-0000-000000000001"
	const plan = "00000000-0000-0000-0000-000000000002"
	const legacy = ":::unknown\nHistorical content.\n:::\n"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the draft.\n:::\n"
	migrateSQL(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1`, ordinary, legacy)
	migrateSQL(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, 'Ordinary current text.')`, ordinary)
	migrateSQL(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1`, plan, task)

	env := stepEnvironment(t, db)
	delete(env, "DISPATCH_MIGRATE_STEP")
	p := stepProcess(t, db, env)
	waitReadyz(t, p)
	if !migrateRead[bool](t, db, `
		select f.task_run_starts ->> 'review' = '1'
		from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = 1`, plan) {
		t.Error("Dispatch did not fill the sampled plan")
	}
}

func TestAStepOffServerRequiresRepairOfUnreadableTaskHistory(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	doc, _ := seedUnreadableTaskVersions(t, db)
	migrateSQL(t, db, `
		insert into artifact_version_forms (version_id, task_run_starts)
		select id, jsonb_build_object('review', case when number < 3 then 1 else number end)
		from artifact_versions where artifact_id = $1 and number not in (3, 5)`, doc)

	env := stepEnvironment(t, db)
	delete(env, "DISPATCH_MIGRATE_STEP")
	blocked := stepProcess(t, db, env)
	testwait.Until(t, "Dispatch to stop before listening on unreadable history", func() (string, bool) {
		output := blocked.Output.String()
		if strings.Contains(output, blocked.listeningLine()) {
			t.Fatalf("Dispatch served despite the unreadable history of %s", doc)
		}
		select {
		case <-blocked.Exited:
			return output, true
		default:
			return output, false
		}
	})
	releaseProcessExit(t, blocked.Process, 1)
	if output := blocked.Output.String(); !strings.Contains(output, doc) || !strings.Contains(output, "version 3") {
		t.Fatalf("startup refused without naming the unreadable document version:\n%s", output)
	}

	migrateSQL(t, db, `
		with repaired as (
			update artifact_versions v set markdown = initial.markdown
			from artifact_versions initial where initial.artifact_id = $1 and initial.number = 1
			  and v.artifact_id = $1 and v.number in (3, 5)
		)
		update artifact_version_forms f set task_run_starts = null
		from artifact_versions v where v.artifact_id = $1 and v.number >= 3 and v.id = f.version_id`, doc)
	ready := stepProcess(t, db, env)
	waitReadyz(t, ready)
	if got := migrateRead[int](t, db, `
		select (f.task_run_starts ->> 'review')::integer
		from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = 6`, doc); got != 1 {
		t.Errorf("recomputed run at version 6 starts at %d, want version 1", got)
	}
}
