package daemon

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type launchRepositoryDispatch struct {
	*repositoryDispatch
	entered chan struct{}
	release chan struct{}
}

func (d launchRepositoryDispatch) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if key == "LEGION-11" {
		close(d.entered)
		select {
		case <-d.release:
		case <-ctx.Done():
			return dispatch.Issue{}, ctx.Err()
		}
	}
	return d.repositoryDispatch.IssueRow(ctx, key)
}

func TestAnUnrecordedIssuesLaunchWorksItsResolvedRepository(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	var workers sync.WaitGroup
	defer func() {
		cancel()
		testwait.Returns(t, "both repository launches to return", workers.Wait)
	}()
	github := newNamedGitHub(t, map[string]string{
		"acme/widgets": "Acme/Widgets@release/v7.1", "delta/tools": "Delta/Tools@trunk",
		"omega/tools": "Omega/Tools@develop", "zeta/tools": "zeta/tools@main", "zeta/gadgets": "zeta/gadgets@main",
	})
	installs := &installations{missing: map[string]bool{"review zeta/tools": true}}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/gadgets")
	client := launchRepositoryDispatch{
		repositoryDispatch: &repositoryDispatch{
			issues: map[string]dispatch.Issue{
				"LEGION-9":  {Key: "LEGION-9", Project: "LEGION", ResolvedRepo: "acme/widgets"},
				"LEGION-10": {Key: "LEGION-10", Project: "LEGION"},
				"LEGION-12": {Key: "LEGION-12", Project: "LEGION", ResolvedRepo: "zeta/tools"},
				"LEGION-13": {Key: "LEGION-13", Project: "LEGION", ResolvedRepo: "zeta/gadgets"},
				"LEGION-14": {Key: "LEGION-14", Project: "LEGION", ResolvedRepo: "acme/widgets"},
				"LEGION-15": {Key: "LEGION-15", Project: "LEGION", ResolvedRepo: "omega/tools"},
			},
			failing: map[string]error{"LEGION-11": errors.New("Dispatch answered 503")},
		},
		entered: make(chan struct{}), release: make(chan struct{}),
	}
	state := t.TempDir()
	repos := newRepositories("LEGION", ghrepo.Renames{})
	w := &workflowRuntime{pool: isolatedOutboxPool(t), records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
		installs: installs, repositories: repos, log: quietLogger(),
		defaultBranches: newDefaultBranches(roleTokens{}, repos, github.url, defaultBranchTTL, time.Now),
		workspaceHeld:   workspaceHeldBy(nil, state)}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := specs{stateDir: state, project: "legion", prompts: composer, appOwners: noAppOwners, repository: w.issueLaunchRepository}
	launch := func(key string) (runtime.SpawnSpec, error) {
		token, err := claim.NewToken("legion", key, claim.RoleImplementer)
		if err != nil {
			return runtime.SpawnSpec{}, err
		}
		return s.SpawnSpec(withTaskLaunch(ctx, taskLaunchSpec{
			Definition: dispatch.WorkflowTask{Role: "implementer", Type: "implementation"},
		}), supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key, Role: claim.RoleImplementer})
	}
	check := func(key, repo, branch string, reads int) {
		t.Helper()
		got, err := launch(key)
		if err != nil || got.Repository.String() != repo || got.DefaultBranch != branch {
			t.Fatalf("launch of %s = %s@%s, %v; want %s@%s", key, got.Repository, got.DefaultBranch, err, repo, branch)
		}
		if got := client.rowReads(key); got != reads {
			t.Fatalf("launches of %s read Dispatch %d times, want %d", key, got, reads)
		}
		if got := recordedIssue(t, w, key); got != nil {
			t.Fatalf("launch of %s wrote a local issue record: %+v", key, got)
		}
	}

	const issue = "LEGION-9"
	check(issue, "Acme/Widgets", "release/v7.1", 1)
	location, err := workspace.Location(state, ghrepo.MustParse("Acme/Widgets"), issue)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(location.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	client.mu.Lock()
	client.issues[issue] = dispatch.Issue{Key: issue, Project: "LEGION", ResolvedRepo: "delta/tools"}
	client.mu.Unlock()
	check(issue, "Acme/Widgets", "release/v7.1", 1)
	if err := os.Rename(location.Dir, location.Dir+"-released"); err != nil {
		t.Fatal(err)
	}
	check(issue, "Delta/Tools", "trunk", 2)

	for _, tc := range []struct{ key, want string }{
		{"LEGION-10", "LEGION-10 names no repository: set the repository of LEGION-10, or the default repository of project LEGION, in Dispatch"},
		{"LEGION-12", "prepare zeta/tools, the repository Dispatch resolves LEGION-12 to: the review App is not installed on zeta/tools"},
		{"LEGION-13", "prepare zeta/gadgets, the repository Dispatch resolves LEGION-13 to: the implement App's installation on zeta/gadgets could not be read: GitHub answered 502"},
	} {
		if got, err := launch(tc.key); !got.Repository.IsZero() || err == nil || !strings.HasSuffix(err.Error(), tc.want) {
			t.Errorf("launch of %s = %s, %v; want a refusal ending in %q", tc.key, got.Repository, err, tc.want)
		}
	}

	refused := make(chan error, 1)
	workers.Go(func() {
		_, err := launch("LEGION-11")
		refused <- err
	})
	testwait.Receive(t, "LEGION-11 to enter its Dispatch repository read", client.entered)
	type launchAnswer struct {
		spec runtime.SpawnSpec
		err  error
	}
	independent := make(chan launchAnswer, 1)
	workers.Go(func() {
		spec, err := launch("LEGION-15")
		independent <- launchAnswer{spec: spec, err: err}
	})
	ready := testwait.Receive(t, "the independent LEGION-15 launch while LEGION-11 waits", independent)
	if ready.err != nil || ready.spec.Repository.String() != "Omega/Tools" || ready.spec.DefaultBranch != "develop" || client.rowReads("LEGION-15") != 1 {
		t.Errorf("independent launch of LEGION-15 = %s@%s, %v, with %d Dispatch reads; want Omega/Tools@develop after one read",
			ready.spec.Repository, ready.spec.DefaultBranch, ready.err, client.rowReads("LEGION-15"))
	}
	close(client.release)
	if err := testwait.Receive(t, "LEGION-11's refused repository read", refused); err == nil ||
		!strings.HasSuffix(err.Error(), "read the repository of LEGION-11 from Dispatch: Dispatch answered 503") {
		t.Errorf("launch of LEGION-11 = %v, want the refusal naming its Dispatch read", err)
	}
	check("LEGION-14", "Acme/Widgets", "release/v7.1", 1)
}
