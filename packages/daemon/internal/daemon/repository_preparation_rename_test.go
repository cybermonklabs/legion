package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestAnIssueOnARenamedRepositoryNoRecordNamesIsRecordedOnGitHubsNameForIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	github := newNamedGitHub(t, map[string]string{
		"acme/widgets": "acme/widgets@main", "zeta/tools": "zeta/tools@main",
		"stranger/old-tools": "301 stranger/tools", strangerRepo: strangerNamed + "@trunk",
	})
	w, client, _, _ := repositoryRigWith(t, &installations{}, func(w *workflowRuntime) {
		w.defaultBranches = newDefaultBranches(roleTokens{}, w.repositories, github.url, defaultBranchTTL, time.Now)
	})
	engine, admission := rigHandlers(w)
	issue, fact := handedOver("LEGION-921", "stranger/old-tools", 1)
	client.issue = issue

	prepared, err := prepareAsDelivered(t, w, fact)
	if err != nil {
		t.Fatalf("prepare LEGION-921 on stranger/old-tools = %v, want it prepared on what GitHub answers", err)
	}
	if prepared.RepositoryRefusal != "" {
		t.Fatalf("the prepared event refuses %q, want it recorded: both Apps are installed", prepared.RepositoryRefusal)
	}
	if _, err := intake.ApplyFact(ctx, w.pool, "test", "todo-921", prepared, engine, admission); err != nil {
		t.Fatal(err)
	}
	got := recordedIssue(t, w, "LEGION-921")
	if got == nil || got.Repo != strangerNamed || got.GitHubRepo != strangerNamed || got.DefaultBranch != "trunk" {
		t.Fatalf("LEGION-921 = %+v (unread: %q, notes: %q), want it recorded on %s@trunk, the name GitHub gives the repository now",
			got, w.unreadReasons(), repositoryNotes(t, w, "LEGION-921"), strangerNamed)
	}
	if got.Phase != phase.Admitted {
		t.Fatalf("LEGION-921 is in phase %s, want it admitted", got.Phase)
	}
}
