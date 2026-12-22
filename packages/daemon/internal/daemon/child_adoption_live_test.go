//go:build e2e

package daemon

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestAQueuedRootUnderALiveTreeJoinsItLive(t *testing.T) {
	// Not parallel: fixtureenv.Live changes the process environment.
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/child-adoption.sh")
	proof.cfg.AdmissionCap = 2
	r := &busRig{liveProof: proof, rt: fake.NewRuntime(), built: &built{}, logs: &syncBuffer{}, nextID: 7000}
	r.rt.InPod = true
	target, running, parked := r.key(1), r.key(2), r.key(3)
	queued, activeMember, member, beneath, sibling := r.key(4), r.key(5), r.key(6), r.key(7), r.key(8)
	const design = "5b7c9e1a-3d2f-4a6b-8c0e-1f3a5b7d9e2c"
	approved := 1
	r.board.approve(design, approved, 1)
	r.seedRoot(r.rootAt(target, phase.Planning), record.DesignGate{Step: record.DesignStepSpec, ArtifactID: design, LatestVersion: 1, ApprovedVersion: &approved})
	r.seedRoot(r.rootAt(running, phase.Planning))
	r.seed("the two running roots' slots", func(ctx context.Context, tx pgx.Tx) error {
		return r.admit(ctx, tx, target, running)
	})
	for _, row := range []struct{ key, tree, parent string }{
		{parked, parked, ""}, {activeMember, running, running}, {member, parked, parked}, {beneath, parked, member}, {sibling, parked, parked},
	} {
		issue := r.rootAt(row.key, phase.Done)
		issue.Tree, issue.Parent = row.tree, record.ParentOf(row.parent)
		issue.Status, issue.DispatchStatus, issue.HandedOver = "backlog", "backlog", row.key == parked
		if row.key == activeMember {
			issue.Status, issue.DispatchStatus = "done", "done"
		}
		r.board.place(row.key, issue.Status, row.parent, issue.HandedOver)
		putOutboxIssue(t, r.st.Pool(), r.records, issue)
	}
	r.boot()
	deliver := func(e busEvent) {
		t.Helper()
		r.store(e)
		r.handled(r.publish(e))
		r.waitProcessed(e.ID)
	}
	r.step("link-does-not-take-a-live-trees-member", func() {
		deliver(parentLinkEvent(r, activeMember, target, "done", "user", "operator"))
		if got := r.recorded(activeMember); got.Tree != running || got.Generation != 1 || got.Status != "done" {
			t.Fatalf("the link took live tree %s's execution of %s: %+v", running, activeMember, got)
		}
		r.note("%s kept its placement in the live tree %s", activeMember, running)
	})
	r.step("queued-root-joins-on-parent-link", func() {
		r.board.place(queued, "todo", "", true)
		deliver(r.event(queued, "issue.updated", 1, map[string]any{"kind": "user", "id": "operator"}, map[string]any{
			"key": queued, "title": queued, "status": "todo", "rank": "B", "last_seq": 1,
			"labels": []string{"legion"}, "resolved_repo": liveRepo, "changed": []string{"status"},
		}))
		if got := r.recorded(queued); got.Tree != queued || got.Phase != phase.Admitted {
			t.Fatalf("with both slots held, %s = %+v; want it queued as a root", queued, got)
		}
		move := parentLinkEvent(r, queued, target, "todo", "user", "operator")
		r.board.place(queued, "todo", target, true)
		deliver(move.with(map[string]any{"labels": []string{"legion"}}))
		if got := r.recorded(queued); got.Tree != target {
			t.Fatalf("the committed link did not take the queued root into %s: %+v", target, got)
		}
		r.board.place(running, "backlog", "", true)
		deliver(r.event(running, "issue.updated", 2, map[string]any{"kind": "user", "id": "operator"}, map[string]any{
			"key": running, "title": running, "status": "backlog", "rank": "A1", "last_seq": 2,
			"labels": []string{"legion"}, "resolved_repo": liveRepo, "changed": []string{"status"},
		}))
		settled(t, r.d, queued+" starts under "+target, func(state api.State) bool {
			got := state.Issues[queued]
			return got.Tree == target && planning(got) && got.Architect != nil && got.Slot != nil && !slices.Contains(state.Admission.Waiting, queued)
		})
		r.note("%s joined %s on the Dispatch link and started on a slot with its own architect", queued, target)
	})
	r.step("parked-subtree-joins-without-starting", func() {
		deliver(parentLinkEvent(r, member, target, "backlog", "user", "operator"))
		for _, want := range []struct{ key, tree, parent string }{
			{member, target, target}, {beneath, target, member}, {sibling, parked, parked},
		} {
			got := r.recorded(want.key)
			if got.Tree != want.tree || got.Parent == nil || *got.Parent != want.parent || got.Generation != 1 || got.Status != "backlog" {
				t.Fatalf("%s after the link = %+v; want tree %s, parent %s, generation 1, still backlogged", want.key, got, want.tree, want.parent)
			}
		}
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && (call.Spec.Issue == member || call.Spec.Issue == beneath) {
				t.Fatalf("the link alone started %s: %+v", call.Spec.Issue, call)
			}
		}
		r.note("%s and its child %s moved into %s without starting; %s stayed in %s", member, beneath, target, sibling, parked)
	})
}

func planning(issue api.Issue) bool {
	_, planner := issue.Workers[claim.RolePlanner]
	return issue.Phase == phase.Planning && planner
}

func childAdoptionGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		case r.Method == http.MethodGet && isRepository && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && isRepository && strings.HasSuffix(rest, "/git/ref/heads/main"):
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"base-main"}}`)
		case r.Method == http.MethodPost && isRepository && strings.HasSuffix(rest, "/git/refs"):
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}
