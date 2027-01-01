package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func writeLoadPlan(t *testing.T, steps []any) string {
	t.Helper()
	var plan bytes.Buffer
	encoder := json.NewEncoder(&plan)
	for _, step := range steps {
		if err := encoder.Encode(step); err != nil {
			t.Fatalf("encode a plan step: %v", err)
		}
	}
	path := filepath.Join(t.TempDir(), "load-plan.jsonl")
	if err := os.WriteFile(path, plan.Bytes(), 0o600); err != nil {
		t.Fatalf("write the plan: %v", err)
	}
	return path
}

func loadPlanDocument(project, id string) []any {
	return []any{
		map[string]string{"sql": `insert into projects (key, name, default_assignee) values ('` + project + `', 'Card', 'card-questions@example.test')`},
		map[string]string{"sql": `insert into issues (key, project_key, number, title, created_by, rank)
			values ('` + project + `-1', '` + project + `', 1, 'The pager', '{"kind":"user","id":"alice"}', 'U')`},
		map[string]string{"sql": `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('` + id + `', '` + project + `-1', '` + project + `', 'spec-md', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}')`},
	}
}

func TestLoadedPlanRunStartsFollowVersionNumbers(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const document = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
	const first = ":::plan_task{#review steps=\"tester\"}\nReview the first draft.\n:::\n"
	const second = ":::plan_task{#review steps=\"tester\"}\nReview the second draft.\n:::\n"
	at := time.Date(2026, time.December, 19, 10, 0, 0, 0, time.UTC)
	plan := append(loadPlanDocument("CARD", document),
		map[string]any{"version": map[string]any{"artifact_id": document, "number": 2, "markdown": second, "created_at": at.Add(time.Hour)}},
		map[string]any{"version": map[string]any{"artifact_id": document, "number": 1, "markdown": first, "created_at": at}},
	)
	steps, err := readLoadPlan(writeLoadPlan(t, plan))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, loaded, err := runLoadPlan(ctx, tx, steps); err != nil || loaded != 2 {
		t.Fatalf("load the two plan versions: loaded %d, error %v", loaded, err)
	}
	got := migrateRead[string](t, db, `
		select jsonb_object_agg(v.number, to_jsonb(f)->'task_run_starts')::text
		from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1`, document)
	const want = `{"1": {"review": 1}, "2": {"review": 1}}`
	if got != want {
		t.Fatalf("loaded task run starts %s, want %s", got, want)
	}
}

func TestIncrementalCorpusLoadContinuesTheReadableRunAfterAnUnreadableVersion(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := testwait.Context(t)
	const document = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	const malformed = ":::unknown\nThe plan_task history cannot be parsed.\n:::\n"
	created := time.Now().UTC().Format(time.RFC3339Nano)
	version := func(number int, markdown string) any {
		return map[string]loadPlanVersion{"version": {ArtifactID: document, Number: number, Markdown: markdown, CreatedAt: created}}
	}
	load := func(plan []any, want int) {
		t.Helper()
		steps, err := readLoadPlan(writeLoadPlan(t, plan))
		if err != nil {
			t.Fatal(err)
		}
		conn, err := db.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Release)
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, loaded, err := runLoadPlan(ctx, tx, steps); err != nil || loaded != want {
			t.Fatalf("loaded %d versions, want %d: %v", loaded, want, err)
		}
	}
	load(append(loadPlanDocument("CARD", document), version(1, task), version(2, malformed), version(3, task)), 3)
	load([]any{version(4, task)}, 1)
	got := migrateRead[string](t, db, `
		select jsonb_object_agg(v.number, f.task_run_starts)::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1`, document)
	const want = `{"1": {"review": 1}, "2": null, "3": {"review": 3}, "4": {"review": 3}}`
	if got != want {
		t.Fatalf("starts after the second load = %s, want %s", got, want)
	}
}

func loadVersionsOf(t *testing.T, db *store.Store, plan []any, document string, texts map[int]string) {
	t.Helper()
	ctx := testwait.Context(t)
	created := time.Now().UTC().Format(time.RFC3339Nano)
	for _, number := range slices.Sorted(maps.Keys(texts)) {
		plan = append(plan, map[string]loadPlanVersion{"version": {ArtifactID: document, Number: number, Markdown: texts[number], CreatedAt: created}})
	}
	steps, err := readLoadPlan(writeLoadPlan(t, plan))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, loaded, err := runLoadPlan(ctx, tx, steps); err != nil || loaded != len(texts) {
		t.Fatalf("loaded %d versions, want %d: %v", loaded, len(texts), err)
	}
}

func loadedRunStarts(t *testing.T, db *store.Store, document string) string {
	t.Helper()
	return migrateRead[string](t, db, `
		select jsonb_object_agg(v.number, f.task_run_starts)::text
		from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1`, document)
}

func loadedUnreadable(t *testing.T, db *store.Store, document string) string {
	t.Helper()
	return migrateRead[string](t, db, `
		select coalesce(string_agg(number::text, ',' order by number), '') from task_run_starts_fill_unreadable where artifact_id = $1`, document)
}

func TestALoadOfAnEarlierVersionComputesTheRunsOfTheLaterLoadedVersionsAgain(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const document = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	loadVersionsOf(t, db, loadPlanDocument("CARD", document), document, map[int]string{1: task, 3: task})
	if got, want := loadedRunStarts(t, db, document), `{"1": {"review": 1}, "3": {"review": 3}}`; got != want {
		t.Fatalf("starts after the load of versions 1 and 3 = %s, want %s: version 2 is absent, so version 3 starts a run", got, want)
	}
	loadVersionsOf(t, db, nil, document, map[int]string{2: task, 4: task})
	if got, want := loadedRunStarts(t, db, document), `{"1": {"review": 1}, "2": {"review": 1}, "3": {"review": 1}, "4": {"review": 1}}`; got != want {
		t.Fatalf("starts after the load of versions 2 and 4 = %s, want %s: version 2 joins the run of version 1, and versions 3 and 4 continue it", got, want)
	}
}

func TestALoadedPlanRecordsAMarkerlessVersionThatDoesNotParseAsUnreadable(t *testing.T) {
	t.Parallel()
	const document = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	const malformed = ":::unknown\nHistorical content.\n:::\n"
	for _, fixture := range []struct {
		name       string
		initial    map[int]string
		additional map[int]string
		want       string
	}{
		{
			name:    "one import with a malformed middle version",
			initial: map[int]string{1: task, 2: malformed, 3: task},
			want:    `{"1": {"review": 1}, "2": null, "3": {"review": 3}}`,
		},
		{
			name:       "a later import turns a taskless history into a plan",
			initial:    map[int]string{1: "A draft.\n", 2: malformed},
			additional: map[int]string{3: task},
			want:       `{"1": {}, "2": null, "3": {"review": 3}}`,
		},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			db := storetest.Open(t)
			loadVersionsOf(t, db, loadPlanDocument("CARD", document), document, fixture.initial)
			if len(fixture.additional) != 0 {
				if got := loadedUnreadable(t, db, document); got != "2" {
					t.Fatalf("the taskless history's unreadable versions are %q, want version 2", got)
				}
				loadVersionsOf(t, db, nil, document, fixture.additional)
			}
			if got := loadedRunStarts(t, db, document); got != fixture.want {
				t.Errorf("loaded task run starts %s, want %s", got, fixture.want)
			}
			if got := loadedUnreadable(t, db, document); got != "2" {
				t.Errorf("the unreadable versions are %q, want version 2", got)
			}
		})
	}
}

func TestALoadClearsAnEarlierLoadersValueOfAVersionThisBuildRecordsUnreadable(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	const document = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	const malformed = ":::unknown\nThe plan_task history cannot be parsed.\n:::\n"
	loadVersionsOf(t, db, loadPlanDocument("CARD", document), document, map[int]string{1: task, 2: malformed})
	seed, err := db.Pool.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seed.Release)
	if _, err := seed.Exec(testwait.Context(t), `
		with unrecorded as (delete from task_run_starts_fill_unreadable where artifact_id = $1)
		update artifact_version_forms f set task_run_starts = '{}'
		from artifact_versions v where f.version_id = v.id and v.artifact_id = $1 and v.number = 2`, document); err != nil {
		t.Fatalf("store the earlier loader's empty value of version 2: %v", err)
	}
	loadVersionsOf(t, db, nil, document, map[int]string{3: task})
	if got, want := loadedRunStarts(t, db, document), `{"1": {"review": 1}, "2": null, "3": {"review": 3}}`; got != want {
		t.Errorf("starts after the load of version 3 = %s, want %s: the load clears the earlier loader's empty value of version 2, which does not parse", got, want)
	}
	if got := loadedUnreadable(t, db, document); got != "2" {
		t.Errorf("the unreadable versions are %q, want version 2", got)
	}
	blocks := []model.ArtifactBlock{{Type: "plan_task", ID: "review"}}
	if err := docs.AddVersionTaskIdentities(testwait.Context(t), db.Pool, document, "CARD-1/spec-md", 3, blocks); err != nil || !strings.HasSuffix(blocks[0].BlockID, "#review@3") {
		t.Errorf("version 3's task identity is %q, %v; want the run that starts at version 3", blocks[0].BlockID, err)
	}
}
