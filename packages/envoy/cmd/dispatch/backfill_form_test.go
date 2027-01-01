//go:build testhooks

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const backfillDecision = ":::ask{#region urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"

//nolint:paralleltest // each subtest runs backfill-block-ids, which installs pmdoc's process-wide block schema.
func TestABackfillCarriesAnApprovalThroughTheFormGate(t *testing.T) {
	for _, row := range []struct {
		name      string
		statement string
		carried   bool
	}{
		{name: "a text that keeps the form", statement: "Dispatch stores each comment.", carried: true},
		{name: "a text that breaks the form", statement: "Dispatch stores each comment. Dispatch indexes each comment. Dispatch shows each comment."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := leaveAnswerUnsettled(t, database, "# Spec\n\n:::requirement{#store-comment}\n"+row.statement+"\n:::\n\n"+backfillDecision)

			var stdout, stderr bytes.Buffer
			env := envGetter(map[string]string{
				"DATABASE_URL":        database.Pool.Config().ConnString(),
				"DISPATCH_SPEC_ROOTS": "ACME-1",
				"XDG_CONFIG_HOME":     t.TempDir(),
			})
			if code := runSubcommand(context.Background(), []string{"backfill-block-ids"}, env, &stdout, &stderr); code != 0 {
				t.Fatalf("backfill-block-ids: exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
			}
			if versions := backfillVersions(t, database, artifactID); versions != 2 {
				t.Fatalf("the spec has %d versions after the backfill, want 2: the backfill stores alice's answer", versions)
			}
			reviews, approvals := backfillReviews(t, database, artifactID)
			if row.carried && (reviews != 2 || approvals != 1) {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to version 2", reviews, approvals)
			}
			if !row.carried && (reviews != 1 || approvals != 0) {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of version 1 alone and no event", reviews, approvals)
			}
		})
	}
}

//nolint:paralleltest // it runs backfill-block-ids, which installs pmdoc's process-wide block schema.
func TestBackfillBlockIDsSaysWhenNoDocumentWasOwed(t *testing.T) {
	database := storetest.Open(t)
	var stdout, stderr bytes.Buffer
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString(), "XDG_CONFIG_HOME": t.TempDir()})
	code := runSubcommand(context.Background(), []string{"backfill-block-ids"}, env, &stdout, &stderr)
	if printed := stdout.String() + stderr.String(); code != 0 || !strings.Contains(printed, "backfill-block-ids: documents=0\n") {
		t.Errorf("backfill-block-ids over a database with no document exited %d and printed %q; want exit 0 and a documents=0 line", code, printed)
	}
}

func leaveAnswerUnsettled(t *testing.T, database *store.Store, written string) string {
	t.Helper()
	ctx := context.Background()
	tree, err := pmdoc.Parse(written)
	if err != nil {
		t.Fatalf("parse the spec: %v", err)
	}
	markdown, err := pmdoc.Render(pmdoc.StripAnchorMarks(tree))
	if err != nil {
		t.Fatalf("render the spec: %v", err)
	}
	var artifactID string
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('ACME-1', 'ACME', 1, 'The root of The Spec', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issues (key, project_key, number, title, created_by, rank, parent_key) values ('ACME-2', 'ACME', 2, 'The queue', '{"kind":"user","id":"alice"}', 'V', 'ACME-1')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the issues: %v", err)
		}
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('ACME-2', 'ACME', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create the spec: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, markdown); err != nil {
		t.Fatalf("create version 1: %v", err)
	}

	server := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	backfillJoinedWrite(t, database, server, func(ctx context.Context, _ pgx.Tx) error {
		_, err := server.SeedText(ctx, artifactID, markdown, model.Actor{Kind: "user", ID: "seed"})
		return err
	})
	server.SettleNow(artifactID)
	testwait.Eventually(t, "the settlement to index the decision block", func() bool {
		var rows int
		if err := database.Pool.QueryRow(ctx, `select count(*) from asks where block_artifact_id = $1 and block_id = 'region'`, artifactID).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows == 1
	})
	if versions := backfillVersions(t, database, artifactID); versions != 1 {
		t.Fatalf("the seed's settlement left %d versions, want version 1 alone", versions)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_reviews (artifact_id, version, state, actor) values ($1, 1, 'approved', '{"kind":"user","id":"alice"}')`, artifactID); err != nil {
		t.Fatalf("approve version 1 as alice: %v", err)
	}

	at := time.Now().UTC()
	alice := model.Actor{Kind: "user", ID: "alice"}
	backfillJoinedWrite(t, database, server, func(ctx context.Context, tx pgx.Tx) error {
		var askID string
		if err := tx.QueryRow(ctx, `select id::text from asks where block_artifact_id = $1 and block_id = 'region'`, artifactID).Scan(&askID); err != nil {
			return err
		}
		change := asks.Answered(model.AskAnswer{User: "alice", Selected: []string{"East"}, At: at})
		change.Who, change.At = alice, at
		ask, err := asks.SettleAtOnce(ctx, tx, askID, change)
		if err != nil {
			return err
		}
		blockID := "region"
		ask.BlockID, ask.BlockArtifactID = &blockID, &artifactID
		return server.KeepAskBlockInStep(ctx, ask, alice)
	})
	if err := server.Quiesce(ctx); err != nil {
		t.Fatalf("stop the server's document service: %v", err)
	}
	var owed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from doc_settlements_pending where artifact_id::text = $1`, artifactID).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if versions := backfillVersions(t, database, artifactID); owed != 1 || versions != 1 {
		t.Fatalf("the server left %d settlements owed and %d versions, want alice's answer owed one and no version 2", owed, versions)
	}
	return artifactID
}

func backfillJoinedWrite(t *testing.T, database *store.Store, service *docs.Service, write func(context.Context, pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined, tx); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func backfillVersions(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var versions int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&versions); err != nil {
		t.Fatalf("count versions: %v", err)
	}
	return versions
}

func backfillReviews(t *testing.T, database *store.Store, artifactID string) (reviews, approvals int) {
	t.Helper()
	ctx := context.Background()
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_reviews where artifact_id = $1`, artifactID).Scan(&reviews); err != nil {
		t.Fatalf("count reviews: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where type = 'artifact.approved' and payload->>'artifact_id' = $1`, artifactID).Scan(&approvals); err != nil {
		t.Fatalf("count artifact.approved events: %v", err)
	}
	return reviews, approvals
}
