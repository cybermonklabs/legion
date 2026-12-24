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
