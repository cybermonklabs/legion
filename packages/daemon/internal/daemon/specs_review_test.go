package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestHostReviewerUsesCompiledGitBehindTheWorkspaceWrapper(t *testing.T) {
	const git = "/usr/bin/git"
	version, err := exec.CommandContext(t.Context(), git, "--version").Output()
	if err != nil {
		t.Skipf("the system Git executable is unavailable: %v", err)
	}
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "git")
	if err := testexec.WriteFile(wrapper, []byte("#!/bin/sh\nprintf 'workspace wrapper\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+filepath.Dir(git))
	p := plan{
		tools: map[string]string{"git": wrapper},
		prepareReview: func(context.Context, string, ghrepo.Repository, string, string, string) error {
			return nil
		},
	}
	s := launchSpecs(config.Config{}, &p, quietLogger(), true, nil, nil, nil)
	s.stateDir = t.TempDir()
	env, err := s.reviewerEnvironment(t.Context(), supervise.Claim{}, runtime.SpawnSpec{
		ReviewHead: "0123456789abcdef0123456789abcdef01234567",
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := exec.CommandContext(t.Context(), env[workspace.ReviewGitExecEnv], "--version").Output()
	if err != nil || string(got) != string(version) {
		t.Fatalf("reviewer Git %q answered %q, %v, want %q", env[workspace.ReviewGitExecEnv], got, err, version)
	}
}

func requirePlanCriticLaunch(t *testing.T, what string, spec runtime.SpawnSpec, marker string) {
	t.Helper()
	if spec.Model != "m-plan" || !spec.PlanRole {
		t.Errorf("%s launches on the model %q as the plan's role %t, want m-plan as the plan's role", what, spec.Model, spec.PlanRole)
	}
	composed, err := runtime.ComposePrompt(spec.Prompt)
	if err != nil {
		t.Fatalf("%s: compose the launch prompt: %v", what, err)
	}
	if !strings.Contains(composed, marker) {
		t.Errorf("%s's launch prompt holds no marker %q of the plan's prompt", what, marker)
	}
}

const (
	assignedHead      = "a5519e0d0000000000000000000000000000a5ed"
	assignedMovedHead = "a5519e0d0000000000000000000000000000b0ed"
	ownHead           = "0b0e000000000000000000000000000000000001"
	assignedBase      = "ba5e000000000000000000000000000000000042"
	ownPullRequest    = 86
	ownBase           = "ba5e000000000000000000000000000000000086"
)

type recordWrite func(ctx context.Context, tx pgx.Tx, records record.Store) error

func seedAssignedReview(t *testing.T, pool *store.Pool, writes ...recordWrite) {
	t.Helper()
	issues := func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		for _, key := range []string{"CAPTURE-1", "CAPTURE-2"} {
			if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: key, Project: "CAPTURE", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Reviewing); err != nil {
				return err
			}
		}
		return nil
	}
	writeRecords(t, pool, append([]recordWrite{issues}, writes...)...)
}

func writeRecords(t *testing.T, pool *store.Pool, writes ...recordWrite) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, write := range writes {
			if err := write(ctx, tx, records); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write the record: %v", err)
	}
}

func assignReview(issue string, number int, head string) recordWrite {
	return assignReviewBeside(issue, number, head, 0)
}

func assignReviewBeside(issue string, number int, head string, own int) recordWrite {
	return func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: issue, Generation: 1, TreeGeneration: 1, OwnPullRequest: own,
			Repo: "acme/widgets", Number: number, Head: head, AssignedBy: "legion-CAPTURE-1-architect", AssignedAt: time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)})
	}
}

type commitsBetweenReads struct {
	record.Store
	t      *testing.T
	pool   *store.Pool
	writes []recordWrite
	done   bool
}

func (c *commitsBetweenReads) MergePullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*record.PullRequest, error) {
	pr, err := c.Store.MergePullRequestRow(ctx, tx, issue)
	if !c.done && len(c.writes) > 0 {
		c.done = true
		writeRecords(c.t, c.pool, c.writes...)
	}
	return pr, err
}
