//go:build testhooks

package main

import (
	"context"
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

// Each decisions step command's dry run, `restore-answered-asks --dry-run` and
// `convert-decisions --dry-run` through the subcommand table, leaves every row of the database's
// document storage as stored once it has returned and its document service has shut down: each
// doc_updates row with its version, its bytes, its content_changed and the transaction that wrote
// it, each doc_compaction_owed entry, each version and each pending settlement
// (storetest.DocumentStorage). DRY-1's spec and decisions document each hold more than one row,
// an hour old on the database's clock, and each dry run moves the decisions document's open ask
// block into the spec, so it loads and writes both documents and rolls its writes back. A dry run
// through a document service whose compaction queue runs is refused
// (docs.ErrDryRunSchedulesCompaction), so a command that built its service without
// docs.Deps.NoCompactionQueue fails this test. The command returns before a compaction check of a
// document it loaded is due, so TestDecisionDryRunsLeaveDocumentStorageUnchanged (docs), not this
// test, holds the compaction queue.
//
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

// seedDryRunIssue makes issue DRY-1 of project DRY and its two documents, each written twice
// through a document service as the decisions step's own tests write theirs (docs'
// newRestoreIssue): its spec, and its decisions document, whose second section holds an open ask
// block, the restore's work of the second shape (graphcensus.RestoreMoves) for both commands, and
// whose first section the conversion turns into a decision. The service is then quiesced: its
// rooms are written to the store and closed, its settlements called off, and its compaction queue
// emptied. The decisions step's first phase then states the rows the seed wrote below the store, as
// a server's boot does (docs.DecisionStep.Boot), since a dry run refuses a database that owes it any
// (docs.ErrDryRunOwesBackfill). It returns the spec's id, then the decisions document's.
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
		"# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database, nor a copy of it.\n\n"+region)
	if err := server.Quiesce(ctx); err != nil {
		t.Fatalf("quiesce the seeding document service: %v", err)
	}
	if err := docs.NewDecisionStep(database, "", nil).Boot(ctx); err != nil {
		t.Fatalf("run the decisions step's first phase: %v", err)
	}
	return []string{spec, decisions}
}

// seedDryRunDocument creates a document of DRY-1, role role where it is not empty, and writes each
// of versions over it as alice through service, each in a transaction of its own joined to the
// service: the first as an upload of a new document is written, with its version 1 and its block
// index, and each later one as a replacement with its version, whose block index the version
// writes. Each write's facts are queued on its write phase with no event, as a version of the
// decisions step's fixtures is recorded, and each write is settled before the next. It returns the
// document's id.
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
				if _, err := service.ReplaceText(joined, id, markdown, alice, nil); err != nil {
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
			if err := service.IdleForTest(testwait.Context(t)); err != nil {
				return err.Error(), false
			}
			return "", true
		})
	}
	return id
}
