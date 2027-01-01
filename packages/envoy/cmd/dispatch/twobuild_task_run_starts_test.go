//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestThePreviousBuildReadsTheTaskIdentityAfterAVersionWithoutTasksThatDoesNotParseBeforeAndAfterTheFill(t *testing.T) {
	t.Parallel()
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	const withoutTasks = ":::unknown\nHistorical content.\n:::\n"
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, referenceEnv())
	project := uniqueProjectKey(t, "RUNS")
	previous.createProject(t, project, "Task run starts")
	_, plan := previous.createIssueIn(t, project, "A plan after a version without tasks that does not parse", task)
	execPastDeadlocks(t, builds.database, `
		with added as (
			insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, $2), ($1, 3, $3) returning id, number
		)
		insert into artifact_version_forms (version_id, task_run_starts)
		select id, '{"review": 3}'::jsonb from added where number = 3`, plan, withoutTasks, task)
	path := fmt.Sprintf("/api/v1/artifacts/%s/versions/3?blocks=true&task-identities=true", plan)
	read := func(when string) httpAnswer {
		t.Helper()
		answer, err := previous.trySend(http.MethodGet, path, "", asUser(dispatchTestLogin))
		if err != nil {
			t.Fatalf("%s, GET %s on the %s: %v", when, path, builds.previousName(), err)
		}
		return answer
	}
	identity := func(when string, answer httpAnswer) string {
		t.Helper()
		if answer.status != http.StatusOK {
			t.Fatalf("%s, the %s answered GET %s with %d: %s; want 200", when, builds.previousName(), path, answer.status, answer.body)
		}
		var read struct {
			Blocks []model.ArtifactBlock `json:"blocks"`
		}
		if err := json.Unmarshal(answer.body, &read); err != nil || len(read.Blocks) != 1 {
			t.Fatalf("%s, the %s answered GET %s with %s (%v), want the one plan task", when, builds.previousName(), path, answer.body, err)
		}
		return read.Blocks[0].BlockID
	}
	first := read("before the fill")
	if first.status == http.StatusConflict && strings.Contains(string(first.body), "DOC_SCHEMA") {
		t.Skipf("the %s answers GET %s with 409 DOC_SCHEMA before the fill, while version 2 holds no value: its task-identity read walks the stored texts and reads no stored task run starts", builds.previousName(), path)
	}
	before := identity("before the fill", first)
	if !strings.HasSuffix(before, "#review@3") {
		t.Fatalf("before the fill, the %s read version 3's task identity %q, want the run that starts at version 3", builds.previousName(), before)
	}

	current := builds.startCurrent(t, referenceEnv())
	current.awaitLoggedLine(t, taskRunStartsEndedLine)
	if got := migrateRead[string](t, builds.database, `
		select coalesce(f.task_run_starts::text, 'none') || ' ' || exists (select from task_run_starts_fill_unreadable u where u.version_id = v.id)::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = 2`, plan); got != "none true" {
		t.Errorf("after the %s's fill, version 2 holds %q, want no value and its unreadable record (\"none true\")", builds.currentName(), got)
	}
	if after := identity("after the fill", read("after the fill")); after != before {
		t.Errorf("the %s read version 3's task identity %q before the %s's fill and %q after it, want the same", builds.previousName(), before, builds.currentName(), after)
	}
}
