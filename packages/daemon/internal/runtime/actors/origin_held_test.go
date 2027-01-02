package actors

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A commit origin holds is no work a cleanup would lose, though no merged head holds it yet: the
// actor's workspace read leaves it out, as a pod's read does (sandbox leaveOutOriginHeld), by
// reading again with it as a merged head, and names it OriginHeld. A commit origin does not hold
// still holds the cleanup; once only the pushed commit is left, the cleanup deletes the actor. The
// control is an actor runtime whose workspace read weighs nothing against origin: the pushed
// commit then holds the cleanup, and the test fails there.
func TestACommitOriginHoldsHoldsNoCleanupOfItsActor(t *testing.T) {
	t.Parallel()
	pushed, unpushed := strings.Repeat("c", 40), strings.Repeat("d", 40)
	var mu sync.Mutex
	var asked []string
	commits := []string{pushed, unpushed}
	g := newRig(t, func(o *Options) {
		o.OriginTips = func(_ context.Context, repo ghrepo.Repository) (map[string]bool, error) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, repo.String())
			return map[string]bool{pushed: true}, nil
		}
	})
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	g.stopRole(loc)
	g.mu.Lock()
	g.answer = func(_ claim.Token, command shimwire.Frame) ([]shimwire.Frame, bool) {
		read, ok := command.(shimwire.WorkspaceWork)
		if !ok {
			return nil, false
		}
		mu.Lock()
		left := slices.DeleteFunc(slices.Clone(commits), func(commit string) bool { return slices.Contains(read.MergedHeads, commit) })
		mu.Unlock()
		return []shimwire.Frame{shimwire.WorkspaceWorkResult{ID: read.ID, OK: true, AllHeads: true, Head: testHead, Count: len(left), Commits: left}}, true
	}
	g.mu.Unlock()

	work, err := g.r.PodWorkspaceWork(g.ctx, testIssue, nil)
	if err != nil || !slices.Equal(work.Commits, []string{unpushed}) || !slices.Equal(work.OriginHeld, []string{pushed}) {
		t.Fatalf("the read of a pushed and an unpushed commit = %+v, %v; want the unpushed commit and the pushed one origin-held", work, err)
	}
	if err := g.r.CleanupTree(g.ctx, testTree); err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "1 commits") {
		t.Fatalf("CleanupTree with an unpushed commit = %v, want a wait for the one commit", err)
	}

	mu.Lock()
	commits = []string{pushed}
	mu.Unlock()
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("CleanupTree with only a commit origin holds = %v, want the actor deleted", err)
	}
	if _, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || live {
		t.Errorf("the actor's record after the cleanup is live %t (%v), want it closed", live, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) == 0 || slices.ContainsFunc(asked, func(repo string) bool { return repo != "sjawhar/legion-smoke" }) {
		t.Errorf("origin was read for %v, want the actor's repository sjawhar/legion-smoke", asked)
	}
}
