package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestLoadedPlanLeavesUnreadableMarkerlessVersionForStartup(t *testing.T) {
	t.Parallel()
	const document = "5b0c1a3e-8d4f-4c41-9a51-2f6d3c7e9a10"
	const task = ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n"
	const malformed = ":::unknown\nHistorical content.\n:::\n"
	for _, fixture := range []struct {
		name       string
		initial    []string
		additional []string
		want       string
	}{
		{
			name:    "one import with a malformed middle version",
			initial: []string{task, malformed, task},
			want:    `{"1": {"review": 1}, "2": null, "3": {"review": 3}}`,
		},
		{
			name:       "a later import turns a taskless history into a plan",
			initial:    []string{"A draft.\n", malformed},
			additional: []string{task},
			want:       `{"1": {}, "2": null, "3": {"review": 3}}`,
		},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			db := storetest.Open(t)
			ctx := testwait.Context(t)
			created := time.Now().UTC().Format(time.RFC3339Nano)
			load := func(plan []any, start int, texts []string) {
				t.Helper()
				for index, text := range texts {
					plan = append(plan, map[string]loadPlanVersion{
						"version": {ArtifactID: document, Number: start + index, Markdown: text, CreatedAt: created},
					})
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
			load(loadPlanDocument("CARD", document), 1, fixture.initial)
			if len(fixture.additional) != 0 {
				if got := migrateRead[string](t, db, `
					select f.task_run_starts::text
					from artifact_versions v join artifact_version_forms f on f.version_id = v.id
					where v.artifact_id = $1 and v.number = 2`, document); got != `{}` {
					t.Fatalf("version 2 in the taskless history has map %s, want {}", got)
				}
				load(nil, len(fixture.initial)+1, fixture.additional)
			}

			got := migrateRead[string](t, db, `
				select jsonb_object_agg(v.number, f.task_run_starts)::text
				from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
				where v.artifact_id = $1`, document)
			if got != fixture.want {
				t.Errorf("loaded task run starts %s, want %s", got, fixture.want)
			}

			env := stepEnvironment(t, db)
			delete(env, "DISPATCH_MIGRATE_STEP")
			p := stepProcess(t, db, env)
			waitReadyz(t, p)
			var reported []string
			for _, line := range strings.Split(p.Output.String(), "\n") {
				if strings.Contains(line, "ERROR") && strings.Contains(line, "artifact="+document) {
					reported = append(reported, line)
				}
			}
			if len(reported) != 1 || !strings.Contains(reported[0], "version=2") {
				t.Errorf("startup should report unreadable version 2 once, got %q", reported)
			}
		})
	}
}
