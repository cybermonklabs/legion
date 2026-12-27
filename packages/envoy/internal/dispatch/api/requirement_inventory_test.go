package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func TestRequirementInventoryKeepsOpenOwnersAndTheirActualExchanges(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	ctx := t.Context()
	read := func() docs.RequirementInventory {
		t.Helper()
		tx, err := r.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		report, err := docs.ReadRequirementInventory(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	parent := r.issue.Key
	child := requireCreatedIssue(t, r.asAlice(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "title": "Save the order", "parent": parent, "force": true,
	}))
	ask := "dispatch://" + parent + "/ask/" + strings.TrimPrefix(conversationSource(t, r, true), "dispatch://ask/")
	unanswered := "dispatch://" + parent + "/ask/" + strings.TrimPrefix(conversationSource(t, r, false), "dispatch://ask/")
	content := ":::requirement{#kept}\nKeep the order. From: " + ask + "\n:::\n\n" +
		":::requirement{#redraw}\nPick the size. From: " + unanswered + "\n:::\n"
	artifact := uploadDocument(t, r.handler, "/api/v1/issues/"+parent, "limits.md", content).Artifact
	review := r.asAlice(http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/reviews", map[string]any{"state": "approved"})
	if review.Code != http.StatusCreated {
		t.Fatalf("approve the stored version: %d %s", review.Code, review.Body)
	}
	uploadDocument(t, r.handler, "/api/v1/issues/"+parent, "limits.md", strings.Replace(content, "Pick the size", "Choose a default size", 1))
	uploadDocument(t, r.handler, "/api/v1/issues/"+child.Key, "verification.md", checkServing("count", "dispatch://"+parent+"/artifact/limits-md#b-kept"))
	report := read()
	if report.OpenIssues < 2 || report.Documents < 2 || len(report.Blocks) != 3 {
		t.Fatalf("inventory of open parent and child: %+v", report)
	}
	seen := make(map[string]bool)
	for _, row := range report.Blocks {
		seen[row.BlockID] = true
		switch row.BlockID {
		case "kept":
			if row.Issue != parent || row.Parent != "" || !row.Approved || row.Source != ask || !row.LinksExchange {
				t.Fatalf("the approved requirement lost its actual source: %+v", row)
			}
		case "redraw":
			if row.Approved || row.Source != "" || !row.LinksExchange {
				t.Fatalf("an edit or an unanswered question was treated as authority: %+v", row)
			}
		case "count":
			if row.Issue != child.Key || row.Parent != parent || row.Source != "" || row.Type != "check" {
				t.Fatalf("child ownership or check type changed: %+v", row)
			}
		}
	}
	if !seen["kept"] || !seen["redraw"] || !seen["count"] {
		t.Fatalf("incomplete block inventory: %+v", report)
	}
	if _, err := r.database.Pool.Exec(ctx, `update issues set status='done' where key=$1`, child.Key); err != nil {
		t.Fatal(err)
	}
	remaining := read()
	if len(remaining.Blocks) != 2 || remaining.OpenIssues != report.OpenIssues-1 {
		t.Fatalf("a completed issue reached the conversion inventory: %+v", remaining)
	}
}
