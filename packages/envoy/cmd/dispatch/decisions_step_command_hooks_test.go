//go:build testhooks

package main

import (
	"context"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedDryRunIssue(t *testing.T, database *store.Store) []string {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('DRY', 'Dry runs', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('DRY-1', 'DRY', 1, 'Dry run', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the issue: %v", err)
		}
	}
	server := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	const ask = ":::ask{#q-open urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"
	const region = "## Which region goes first\n\n" + ask + "\nWe lean east until someone rules.\n"
	spec := seedDryRunDocument(t, database, server, "spec", "spec.md", true, "",
		"# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n",
		"# Spec\n\n:::requirement{#r1}\nThe store holds the corpus once.\n:::\n")
	decisions := seedDryRunDocument(t, database, server, "decisions-md", "decisions.md", false, "decisions",
		"# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database.\n\n"+region,
		"# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database, nor a copy of it.\n\n"+region,
		"# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database, nor a copy of it, nor a log.\n\n"+region)
	if err := server.Quiesce(ctx); err != nil {
		t.Fatalf("quiesce the seeding document service: %v", err)
	}
	if err := docs.NewDecisionStep(database, "", nil).Boot(ctx); err != nil {
		t.Fatalf("run the decisions step's first phase: %v", err)
	}
	return []string{spec, decisions}
}

func seedDryRunDocument(t *testing.T, database *store.Store, service *docs.Service, slug, name string, primary bool, role string, versions ...string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, role, created_by)
		values ('DRY-1', 'DRY', $1, $2, 'doc', $3, nullif($4, ''), '{"kind":"user","id":"alice"}')
		returning id::text
	`, slug, name, primary, role).Scan(&id); err != nil {
		t.Fatalf("create document %s: %v", slug, err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	for index, markdown := range versions {
		write := func() error {
			var replaced *model.EditPrecondition
			if index > 0 {
				_, token, err := service.TextWithToken(ctx, id)
				if err != nil {
					return err
				}
				replaced = &model.EditPrecondition{Document: token}
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			var indexed graphstore.Uncaused
			if index == 0 {
				written, err := service.SeedText(joined, id, markdown, alice)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `
					insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
				`, id, written.Markdown); err != nil {
					return err
				}
				if _, indexed, err = service.IndexDocumentReferences(joined, id, 1, written.Markdown); err != nil {
					return err
				}
			} else {
				if _, err := service.ReplaceText(joined, id, markdown, alice, replaced); err != nil {
					return err
				}
				version, err := service.SnapshotVersion(joined, id, alice)
				if err != nil {
					return err
				}
				indexed = version.Blocks
			}
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				graphstore.QueueCaused(b, indexed, graphstore.NoEvent)
				return nil
			}); err != nil {
				return err
			}
			return ledger.Commit(ctx)
		}
		if err := write(); err != nil {
			t.Fatalf("write version %d of %s: %v", index+1, slug, err)
		}
		service.SettleNow(id)
		testwait.Until(t, "the settlement of version "+strconv.Itoa(index+1)+" of "+slug, func() (string, bool) {
			if err := service.IdleForTest(testwait.GiveUpContext(t)); err != nil {
				return err.Error(), false
			}
			return "", true
		})
	}
	return id
}

//nolint:paralleltest // each command installs pmdoc's process-wide block schema (openUnmigrated).
func TestDecisionDryRunCommandsLeaveDocumentStorageUnchanged(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	documents := seedDryRunIssue(t, database)
	if _, err := database.Pool.Exec(ctx, `update doc_updates set created_at = now() - interval '1 hour'`); err != nil {
		t.Fatalf("age the documents' rows: %v", err)
	}
	for _, document := range documents {
		var rows int
		if err := database.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, document).Scan(&rows); err != nil || rows < 2 {
			t.Fatalf("document %s holds %d rows (%v), want more than one", document, rows, err)
		}
	}
	before := storetest.DocumentStorage(t, database)
	run := decisionsStepCommand(t, database)
	for _, command := range []string{"restore-answered-asks", "convert-decisions"} {
		code, stdout, stderr := run(command, "--project", "DRY", "--dry-run")
		touched := command + ": issue=DRY-1 restored=1 moved=1 "
		if code != 0 || !strings.HasPrefix(stdout, touched) || !strings.HasSuffix(stdout, " dry_run=true\n") || strings.Count(stdout, "\n") != 1 {
			t.Fatalf("%s --project DRY --dry-run exited %d and printed %q (stderr %q); want exit 0 and one line, starting %q and ending dry_run=true",
				command, code, stdout, stderr, touched)
		}
		t.Logf("%s --project DRY --dry-run exited 0 and printed %s", command, stdout)
		storetest.RequireDocumentStorageAsStored(t, database, before, command+" --project DRY --dry-run")
	}
}

//nolint:paralleltest // the commands install pmdoc's process-wide block schema.
func TestDecisionDryRunLeavesEventIDsLowAndTheRealRunRaisesThem(t *testing.T) {
	database := storetest.Open(t)
	documents := seedDryRunIssue(t, database)
	spec, decisions := documents[0], documents[1]
	migrateSQL(t, database, `select setval('public.events_id_seq', 1000, true)`)
	run := decisionsStepCommand(t, database)
	if code, out, errOut := run("restore-answered-asks", "--project", "DRY", "--dry-run"); code != 0 {
		t.Fatalf("dry run: exit %d:\n%s%s", code, out, errOut)
	}
	if value := migrateRead[int64](t, database, `select last_value from public.events_id_seq`); value >= 1_000_000 {
		t.Fatalf("dry run raised event ids to %d, want them far below the clock", value)
	}
	const storedVersions = `
		select jsonb_object_agg(artifact_id::text, numbers) from (
			select artifact_id, jsonb_agg(number::text order by number) as numbers from artifact_versions group by artifact_id
		) stored`
	wantVersions := migrateRead[map[string][]string](t, database, storedVersions)
	if len(wantVersions[spec]) == len(wantVersions[decisions]) {
		t.Fatalf("the seeded spec and decisions document both hold %d versions, so a printed number cannot tell one from the other", len(wantVersions[spec]))
	}
	lastEvent := migrateRead[int64](t, database, `select coalesce(max(id), 0) from events`)
	floor := migrateRead[int64](t, database, `select (extract(epoch from clock_timestamp()) * 1000)::bigint`)
	code, out, errOut := run("restore-answered-asks", "--project", "DRY")
	if code != 0 {
		t.Fatalf("real run: exit %d:\n%s%s", code, out, errOut)
	}
	if value := migrateRead[int64](t, database, `select last_value from public.events_id_seq`); value < floor {
		t.Fatalf("real run left event ids at %d, below the database clock %d", value, floor)
	}
	printed := regexp.MustCompile(`(?m)^restore-answered-asks: issue=DRY-1 .* spec_version=(\d+) decisions_version=(\d+) other_versions=(\d+) .* dry_run=false$`).
		FindAllStringSubmatch(out, -1)
	if len(printed) != 1 {
		t.Fatalf("the real run printed %q, want one line that names the versions it wrote of DRY-1", out)
	}
	specVersion, decisionsVersion, otherVersions := printed[0][1], printed[0][2], printed[0][3]
	wantVersions[spec] = append(wantVersions[spec], specVersion)
	wantVersions[decisions] = append(wantVersions[decisions], decisionsVersion)
	if stored := migrateRead[map[string][]string](t, database, storedVersions); otherVersions != "0" || !reflect.DeepEqual(stored, wantVersions) {
		t.Errorf("the real run printed %q and left versions %v, want other_versions=0 and the seeded versions with the two printed ones, %v", printed[0][0], stored, wantVersions)
	}
	type versionEvent struct {
		Issue  string      `json:"issue"`
		Number string      `json:"number"`
		Actor  model.Actor `json:"actor"`
	}
	announced := migrateRead[map[string][]versionEvent](t, database, `
		select coalesce(jsonb_object_agg(document, written), '{}') from (
			select payload->>'artifact_id' as document,
			       jsonb_agg(jsonb_build_object('issue', issue_key, 'number', payload->'version'->>'number', 'actor', actor) order by id) as written
			from events where id > $1 and type = 'artifact.version' group by 1
		) announced`, lastEvent)
	step := model.Actor{Kind: "system", ID: "dispatch-decisions-step"}
	wantEvents := map[string][]versionEvent{
		spec:      {{Issue: "DRY-1", Number: specVersion, Actor: step}},
		decisions: {{Issue: "DRY-1", Number: decisionsVersion, Actor: step}},
	}
	if !reflect.DeepEqual(announced, wantEvents) {
		t.Errorf("the real run printed %q and appended version events %+v, want one for each printed version, %+v", printed[0][0], announced, wantEvents)
	}
}
