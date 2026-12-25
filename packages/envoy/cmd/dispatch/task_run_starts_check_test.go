package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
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
	migrateSQL(t, db, `delete from release_pass_receipts where pass = $1`, readiness.PassTaskRunStartsFill)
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
	example := "```markdown\n" + task + "```\n"
	migrateSQL(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1`, ordinary, legacy+"\n"+example)
	migrateSQL(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, $2)`, ordinary, example)
	migrateSQL(t, db, `
		insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{}'::jsonb from artifact_versions where artifact_id = $1 and number = 2`, ordinary)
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
	ready.Terminate(t)
	releaseProcessExit(t, ready.Process, 0)

	t.Run("prefilled unreadable versions in task histories", func(t *testing.T) {
		for _, test := range []struct {
			name, task, first, third      string
			outsideSample, onlyUnreadable bool
		}{
			{"saved task", ":::plan_task{#review steps=\"tester\"}\nReview the draft.\n:::\n", `{"review": 1}`, `{"review": 3}`, false, false},
			{"minted tasks outside the sample", ":::plan_task{steps=\"tester\"}\nReview the draft.\n:::\n", `{}`, `{}`, true, false},
			{"only task in unreadable text", ":::plan_task{#review steps=\"tester\"}\nReview the draft.\n:::\n", `{}`, `{}`, false, true},
		} {
			t.Run(test.name, func(t *testing.T) {
				db := storetest.Open(t)
				env := stepEnvironment(t, db)
				delete(env, "DISPATCH_MIGRATE_STEP")
				doc := "00000000-0000-0000-0000-000000000001"
				if test.outsideSample {
					seedReleaseFill(t, db, 12)
					migrateSQL(t, db, `
						insert into artifact_versions (artifact_id, number, markdown)
						select artifact_id, n, 'Ordinary history.'
						from artifact_versions cross join generate_series(2, 4) n where number = 1`)
					healthy := stepProcess(t, db, env)
					waitReadyz(t, healthy)
					healthy.Terminate(t)
					releaseProcessExit(t, healthy.Process, 0)
					sample := healthy.Output.String()
					sampled := 0
					doc = ""
					for i := 1; i <= 12; i++ {
						id := fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
						if strings.Contains(sample, "artifact="+id) {
							sampled++
						} else if doc == "" {
							doc = id
						}
					}
					if sampled == 0 || doc == "" {
						t.Fatalf("observed %d fixture documents in the sample and selected %q outside it", sampled, doc)
					}
				} else {
					seedReleaseFill(t, db, 1)
					migrateSQL(t, db, `insert into artifact_versions (artifact_id, number, markdown)
						values ($1, 2, 'Ordinary history.'), ($1, 3, 'Ordinary history.')`, doc)
				}
				malformed := ":::unknown\nHistorical content.\n:::\n"
				neighbor := test.task
				if test.onlyUnreadable {
					malformed = test.task + "\n" + malformed
					neighbor = "Ordinary history."
				}
				migrateSQL(t, db, `update artifact_versions set markdown = case when number = 2 then $2 else $3 end
					where artifact_id = $1 and number <= 3`, doc, malformed, neighbor)
				migrateSQL(t, db, `
					insert into artifact_version_forms (version_id, task_run_starts)
					select id, case number when 1 then $2::jsonb when 3 then $3::jsonb else '{}'::jsonb end
					from artifact_versions where artifact_id = $1
					on conflict (version_id) do update set task_run_starts = excluded.task_run_starts`, doc, test.first, test.third)
				if test.outsideSample {
					migrateSQL(t, db, `
						with packed as (
							update artifact_version_forms f
							set text_form = 2, delta_base = v.number + 1, delta = jsonb_build_array(v.markdown),
							    text_sha256 = sha256(convert_to(v.markdown, 'UTF8')), text_length = octet_length(v.markdown)
							from artifact_versions v where v.artifact_id = $1 and v.number in (1, 3) and f.version_id = v.id
							returning f.version_id
						)
						update artifact_versions v set markdown = null from packed where v.id = packed.version_id`, doc)
					migrateSQL(t, db, `delete from release_pass_receipts where pass = $1`, readiness.PassTaskRunStartsFill)
				}

				server := stepProcess(t, db, env)
				testwait.Until(t, "Dispatch to reject the prefilled unreadable plan version", func() (string, bool) {
					output := server.Output.String()
					if strings.Contains(output, server.listeningLine()) {
						t.Fatalf("Dispatch listened with an unreadable version 2 in plan %s", doc)
					}
					select {
					case <-server.Exited:
						return output, true
					default:
						return output, false
					}
				})
				releaseProcessExit(t, server.Process, 1)
				if output := server.Output.String(); !strings.Contains(output, doc) || !strings.Contains(output, "version 2") {
					t.Fatalf("startup did not identify the unreadable stored version:\n%s", output)
				}

				migrateSQL(t, db, `
					with repaired as (
						update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2
					)
					update artifact_version_forms f set task_run_starts = null
					from artifact_versions v where v.artifact_id = $1 and v.number >= 2 and v.id = f.version_id`, doc, test.task)
				repaired := stepProcess(t, db, env)
				waitReadyz(t, repaired)
				if got := migrateRead[string](t, db, `
					select f.task_run_starts::text from artifact_version_forms f join artifact_versions v on v.id = f.version_id
					where v.artifact_id = $1 and v.number = 3`, doc); got != test.first {
					t.Errorf("repaired version 3 starts = %s, want %s", got, test.first)
				}
			})
		}
	})
}

func TestAStepOffServerReusesTaskRunStartValidationForTheSameBuild(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedReleaseFill(t, db, 1)
	const doc = "00000000-0000-0000-0000-000000000001"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the draft.\n:::\n"
	migrateSQL(t, db, `update artifact_versions set markdown = $2 where artifact_id = $1`, doc, task)
	migrateSQL(t, db, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, $2)`, doc, task)
	migrateSQL(t, db, `
		insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{"review": 1}'::jsonb from artifact_versions where artifact_id = $1
		on conflict (version_id) do update set task_run_starts = excluded.task_run_starts`, doc)
	if err := readiness.RecordPassReceipt(testwait.Context(t), db.Pool, readiness.PassTaskRunStartsFill, "other-release-build"); err != nil {
		t.Fatal(err)
	}
	env := stepEnvironment(t, db)
	delete(env, "DISPATCH_MIGRATE_STEP")
	const discovered = "dispatch: found plan task histories"
	const compared = "dispatch: finished task run start comparison"
	initial := stepProcess(t, db, env)
	waitReadyz(t, initial)
	initialOutput := initial.Output.String()
	if !strings.Contains(initialOutput, discovered) || !strings.Contains(initialOutput, compared) {
		t.Fatal("startup with only another build's receipt did not discover plan histories and compare stored task starts")
	}
	initial.Terminate(t)
	releaseProcessExit(t, initial.Process, 0)

	restart := stepProcess(t, db, env)
	waitReadyz(t, restart)
	restartOutput := restart.Output.String()
	if strings.Contains(restartOutput, discovered) || strings.Contains(restartOutput, compared) {
		t.Error("restart repeated task run start discovery or comparison for the same build")
	}
	restart.Terminate(t)
	releaseProcessExit(t, restart.Process, 0)

	migrateSQL(t, db, `update artifact_version_forms f set task_run_starts = null
		from artifact_versions v where v.artifact_id = $1 and v.number = 2 and v.id = f.version_id`, doc)
	refill := stepProcess(t, db, env)
	waitReadyz(t, refill)
	refillOutput := refill.Output.String()
	if !strings.Contains(refillOutput, discovered) || !strings.Contains(refillOutput, compared) {
		t.Error("startup skipped validation after a stored map was cleared")
	}
	got := migrateRead[string](t, db, `
		select f.task_run_starts::text from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = 2`, doc)
	if got != `{"review": 1}` {
		t.Errorf("repaired version 2 starts = %s, want review at 1", got)
	}
}
