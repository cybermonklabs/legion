//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pause"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/jackc/pgx/v5"
)

func (r *lateCompletionLive) initialTwoTreeServer() twoTreeBuild {
	input := r.twoTreeInputs
	if os.Getenv("LEGION_E2E_TWO_TREE_MODE") == "rollback" {
		return input.Client
	}
	if input.Old != nil {
		return *input.Old
	}
	return input.Server
}

func (r *lateCompletionLive) seedLateCompletionFixture() {
	t := r.t
	var unrelated struct {
		Key string `json:"key"`
	}
	r.dispatch.user(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "An unrelated task stays where it is"}, http.StatusCreated, &unrelated)
	r.dispatch.user(http.MethodPatch, "/api/v1/issues/"+unrelated.Key, map[string]any{"status": "in_progress"}, http.StatusOK, nil)
	r.unrelatedKey = unrelated.Key
	if r.twoTreeInputs != nil {
		build := r.initialTwoTreeServer()
		if build.Commit != r.twoTreeInputs.Client.Commit {
			r.seedWithRelease(build)
			return
		}
		if _, err := r.st.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.seed()
	} else {
		r.seedTheReleaseBeforeLeft()
	}
	listed := r.dispatch.issue(r.unrelatedKey)
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: r.unrelatedKey, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
			Tree: r.unrelatedKey, Project: r.cfg.Project, Title: listed.Title, Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: listed.Rank, LastDispatchSeq: listed.LastSeq}, phase.Implementing)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r.twoTreeInputs != nil {
		if _, _, err := r.st.Pause(context.Background(), store.PauseRequest{Project: r.cfg.Project,
			By: store.PauseActor{Kind: store.PauseByOperator}, At: time.Now(), StopRow: pause.StopRow,
			Reason: "Select the explicitly paired client plugins before fresh launches."}); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *lateCompletionLive) seedWithRelease(build twoTreeBuild) {
	t := r.t
	if build.Seed == "" {
		t.Fatalf("release-owned-seed-prerequisite: %s has no native seed binary", build.Ref)
	}
	if got := twoTreeDigest(t, build.Seed); got != build.Digests["seed-binary"] {
		t.Fatalf("release-owned-seed-prerequisite: %s seed digest %s, declared %s", build.Ref, got, build.Digests["seed-binary"])
	}
	listed, unrelated := r.dispatch.issue(r.key), r.dispatch.issue(r.unrelatedKey)
	body, err := json.Marshal(map[string]any{"DSN": r.cfg.PostgresDSN, "Project": r.cfg.Project, "Issue": r.key, "Title": listed.Title,
		"Head": r.head, "Rank": listed.Rank, "Repository": liveRepo, "Number": r.number, "LastSeq": listed.LastSeq,
		"Unrelated": r.unrelatedKey, "UnrelatedSeq": unrelated.LastSeq})
	if err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(t.TempDir(), "native-seed-input.json")
	if err := os.WriteFile(input, body, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), build.Seed, input)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("release-owned-seed-prerequisite: %s (%s): %v\n%s", build.Ref, build.Commit, err, out)
	}
	if err := os.Remove(input); err != nil {
		t.Fatal(err)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger, claim.RoleArchitect} {
		writePrompt(t, r.cfg, r.token(role))
	}
	r.note("release-owned seed ref=%s commit=%s archive-tree=%s source-sha256=%s binary-sha256=%s; architect and implementer queued and initial project pause committed through native store APIs, no H migrations or seeded boot credentials",
		build.Ref, build.Commit, build.Tree, build.Digests["seed-source"], build.Digests["seed-binary"])
}
