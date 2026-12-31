package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

var snapshotHead = strings.Repeat("9", 40)

func recordMergeSnapshot(t *testing.T, pool *store.Pool, records record.Store, issue string, number int, head string) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.PutMergeSnapshot(ctx, tx, issue, record.Merge{Number: number, Head: head, HeadConfirmed: true, SHA: strings.Repeat("e", 40),
			Base: "main", Repo: "acme/widgets"})
		return err
	}); err != nil {
		t.Fatalf("record the merge of %s: %v", issue, err)
	}
}

func recordPullRequest(t *testing.T, pool *store.Pool, records record.Store, issue, branch string, number int, head string, state record.PullRequestState) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: state, Issue: issue, Repo: "acme/widgets", Number: number,
			Branch: branch, HeadSHA: head, HeadConfirmed: state == record.PullRequestMerged, Failing: []string{}})
	}); err != nil {
		t.Fatalf("record pull request #%d of %s: %v", number, issue, err)
	}
}

type podlessRuntime struct{ runtime.Runtime }

func TestAWorkerLaunchCarriesTheMergedHeadsItsRecordNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	st := outboxTreeStore(t, pool)
	for _, key := range []string{"S1-2", "S1-3"} {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "S1", Tree: "S1-1", Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	}
	recordMergeSnapshot(t, pool, records, "S1-2", 7, snapshotHead)
	launch := func(s specs, issue string) (runtime.SpawnSpec, claim.Token, error) {
		token, err := claim.NewToken("s1", issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		spec, err := s.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: issue, Tree: "S1-1", Role: claim.RoleImplementer})
		return spec, token, err
	}

	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners, mergedHeads: launchMergedHeads(fake.NewRuntime(), st, "s1")}
	for issue, want := range map[string][]string{"S1-2": {snapshotHead}, "S1-3": nil} {
		if spec, _, err := launch(s, issue); err != nil || !slices.Equal(spec.MergedHeads, want) || (want == nil) != (spec.MergedHeads == nil) {
			t.Fatalf("the launch of %s carries the merged heads %q, %v; want %q", issue, spec.MergedHeads, err, want)
		}
	}

	s.mergedHeads = launchMergedHeads(podlessRuntime{fake.NewRuntime()}, st, "s1")
	if s.mergedHeads != nil {
		t.Fatal("launchMergedHeads answers a read of the store under a runtime that is no runtime.PodWorkspaceReader")
	}
	if spec, _, err := launch(s, "S1-2"); err != nil || spec.MergedHeads != nil {
		t.Fatalf("the launch of S1-2 under a runtime that is no runtime.PodWorkspaceReader carries the merged heads %q, %v; want none", spec.MergedHeads, err)
	}

	s.mergedHeads = func(context.Context, string) ([]string, error) { return nil, errors.New("the database refused") }
	if _, token, err := launch(s, "S1-2"); err == nil || !strings.Contains(err.Error(), "the merged heads of "+string(token)) ||
		!strings.Contains(err.Error(), "the database refused") {
		t.Fatalf("a launch whose merged heads cannot be read = %v, want its refusal naming the claim and the read", err)
	}
}

func TestMergedHeadsTrustBoundaryReachesWorkReading(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	st := outboxTreeStore(t, pool)
	jj := fixturegit.CompiledJJ(t)
	for _, tc := range []struct {
		name      string
		issue     string
		format    string
		confirmed bool
		wantWork  bool
	}{
		{name: "unconfirmed SHA-1 snapshot still counts work", issue: "S1-101", format: "sha1", confirmed: false, wantWork: true},
		{name: "confirmed SHA-256 snapshot excludes merged work", issue: "S1-102", format: "sha256", confirmed: true, wantWork: false},
		{name: "confirmed SHA-1 snapshot excludes merged work", issue: "S1-103", format: "sha1", confirmed: true, wantWork: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "home")
			remote, seed := filepath.Join(root, "remote.git"), filepath.Join(root, "seed")
			located, err := workspace.Location(filepath.Join(root, "state"), ghrepo.MustParse("acme/widgets"), tc.issue)
			if err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{home, filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			env := fixtureenv.Isolated(home)
			run := fixturegit.Isolated(t, home)
			run.Run(root, "git", "init", "--quiet", "--bare", "--object-format="+tc.format, "--initial-branch=main", remote)
			run.Run(root, "git", "init", "--quiet", "--object-format="+tc.format, "--initial-branch=main", seed)
			if err := os.WriteFile(filepath.Join(seed, "base.txt"), []byte("base\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run.Run(seed, "git", "add", "base.txt")
			run.Run(seed, "git", "commit", "--quiet", "-m", "base")
			run.Run(seed, "git", "remote", "add", "origin", remote)
			run.Run(seed, "git", "push", "--quiet", "-u", "origin", "main")

			branch := "legion/" + tc.issue
			run.Run(seed, "git", "switch", "--quiet", "-c", branch)
			if err := os.WriteFile(filepath.Join(seed, "change.txt"), []byte("change\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run.Run(seed, "git", "add", "change.txt")
			run.Run(seed, "git", "commit", "--quiet", "-m", "change")
			run.Run(seed, "git", "push", "--quiet", "origin", branch)
			prHead := run.Run(seed, "git", "rev-parse", "HEAD")

			run.Run(root, "git", "clone", "--quiet", "--no-local", remote, located.Clone)
			run.Run(located.Clone, append([]string{jj}, fixturegit.JJInit(located.Clone, true)[1:]...)...)
			run.Run(located.Clone, jj, "config", "set", "-R", located.Clone, "--repo", "git.abandon-unreachable-commits", "false")
			run.Run(located.Clone, jj, "config", "set", "-R", located.Clone, "--repo", "remotes.origin.fetch-tags", "~*")
			run.Run(located.Clone, jj, "bookmark", "track", "-R", located.Clone, "main@origin", branch+"@origin")
			run.Run(located.Clone, jj, "workspace", "add", "-R", located.Clone, "--name", filepath.Base(located.Dir), located.Dir)
			run.Run(located.Dir, jj, "new", "-R", located.Dir, branch)

			run.Run(seed, "git", "switch", "--quiet", "main")
			if err := os.WriteFile(filepath.Join(seed, "change.txt"), []byte("change\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run.Run(seed, "git", "add", "change.txt")
			run.Run(seed, "git", "commit", "--quiet", "-m", "squash merge")
			run.Run(seed, "git", "push", "--quiet", "origin", "main")
			squashSHA := run.Run(seed, "git", "rev-parse", "HEAD")
			run.Run(root, "git", "--git-dir="+remote, "update-ref", "-d", "refs/heads/"+branch)
			run.Run(located.Dir, jj, "git", "fetch", "-R", located.Dir)

			putOutboxIssue(t, pool, records, record.Issue{Key: tc.issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "S1", Tree: tc.issue, Title: tc.issue, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := records.PutMergeSnapshot(ctx, tx, tc.issue, record.Merge{Number: 11, Head: prHead, HeadConfirmed: tc.confirmed, SHA: squashSHA, Base: "main", Repo: "acme/widgets"})
				return err
			}); err != nil {
				t.Fatalf("record merge snapshot: %v", err)
			}

			var sent []string
			work, err := readWithMergedHeads(ctx, st, "s1", tc.issue, func(heads []string) (runtime.WorkspaceWork, error) {
				sent = slices.Clone(heads)
				head, changed, commits, err := workspace.ReadWork(func(args ...string) (string, error) {
					return workspace.RunCommand(ctx, procgroup.NoReaper, time.Minute, time.Now(), env, located.Dir, nil, args)
				}, jj, located.Dir, t.TempDir(), heads)
				return runtime.WorkspaceWork{Head: head, Changed: changed, Commits: commits, Count: len(commits)}, err
			})
			if err != nil {
				t.Fatalf("readWithMergedHeads: %v", err)
			}
			if tc.wantWork {
				if len(sent) != 0 || !slices.Contains(work.Commits, prHead) {
					t.Fatalf("unconfirmed snapshot sent %q and read %+v; want no merged head and %s counted as work", sent, work, prHead)
				}
				return
			}
			if !slices.Equal(sent, []string{prHead}) || work.Changed || len(work.Commits) != 0 {
				t.Fatalf("confirmed snapshot sent %q and read %+v; want [%s] and no work", sent, work, prHead)
			}
		})
	}
}
