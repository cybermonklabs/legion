package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestHostReviewerUsesCompiledGitBehindTheWorkspaceWrapper(t *testing.T) {
	// Not parallel: t.Setenv changes PATH for the whole process.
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

func TestHostReviewerPreparesObjectsInTheExistingWorkspace(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	const head = "0123456789abcdef0123456789abcdef01234567"
	const base = "1123456789abcdef0123456789abcdef01234567"
	var ensured, headsRead []string
	var refuse, refuseHead error
	repo := ghrepo.MustParse("acme/widgets")
	bot := runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}
	state := t.TempDir()
	s := specs{
		stateDir: state, project: "s1", prompts: composer, appOwners: noAppOwners,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "release/v7.1"}, nil
		},
		identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return bot, nil
		},
		hostWorkspaces: true,
		ensureWorkspace: func(_ context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error {
			ensured = append(ensured, "workspace "+issue+" "+repo.String()+"@"+defaultBranch)
			return nil
		},
		reviewCommits: func(_ context.Context, issue string, _ time.Time) (string, string, error) {
			headsRead = append(headsRead, issue)
			return head, base, refuseHead
		},
		prepareReview: func(_ context.Context, issue string, repo ghrepo.Repository, _, base, at string) error {
			ensured = append(ensured, "review objects "+issue+" "+repo.String()+" "+base+".."+at)
			return refuse
		},
		reviewGit: "/usr/bin/git",
	}
	launch := func(role claim.Role) (runtime.SpawnSpec, error) {
		t.Helper()
		token, err := claim.NewToken("s1", "S1-2", role)
		if err != nil {
			t.Fatal(err)
		}
		return s.SpawnSpec(context.Background(), supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-1", Role: role})
	}

	spec, err := launch(claim.RoleReviewer)
	if err != nil {
		t.Fatalf("SpawnSpec of the reviewer: %v", err)
	}
	if want := []string{"workspace S1-2 acme/widgets@release/v7.1", "review objects S1-2 acme/widgets " + base + ".." + head}; !slices.Equal(ensured, want) {
		t.Errorf("the reviewer's launch ensured %q, want %q", ensured, want)
	}
	if spec.ReviewHead != head || !slices.Equal(headsRead, []string{"S1-2"}) {
		t.Errorf("the reviewer's spec names head %q after reading the heads of %q, want %s read once for S1-2", spec.ReviewHead, headsRead, head)
	}
	for name := range spec.Env {
		if name == "PATH" || strings.HasPrefix(name, "GIT_CONFIG_") {
			t.Errorf("the reviewer is told %s instead of using the runtime's normal Git environment", name)
		}
	}
	if got := spec.Env[workspace.ReviewGitExecEnv]; got != "/usr/bin/git" {
		t.Errorf("the reviewer's %s = %q, want the git that prepared its objects", workspace.ReviewGitExecEnv, got)
	}
	want := bot.Env()
	want[workspace.ReviewHeadEnv], want[workspace.ReviewBaseEnv] = head, base
	for name, value := range want {
		if spec.Env[name] != value {
			t.Errorf("the reviewer's %s = %q, want %q", name, spec.Env[name], value)
		}
	}

	ensured, headsRead = nil, nil
	spec, err = launch(claim.RoleImplementer)
	if err != nil {
		t.Fatalf("SpawnSpec of the implementer: %v", err)
	}
	if want := []string{"workspace S1-2 acme/widgets@release/v7.1"}; !slices.Equal(ensured, want) {
		t.Errorf("the implementer's launch ensured %q, want %q", ensured, want)
	}
	if spec.ReviewHead != "" || len(headsRead) != 0 {
		t.Errorf("the implementer's spec names head %q after reading the heads of %q, want none read", spec.ReviewHead, headsRead)
	}
	for name := range spec.Env {
		if name == "PATH" || strings.HasPrefix(name, "GIT_CONFIG_") {
			t.Errorf("the implementer is told %s instead of using the runtime's normal Git environment", name)
		}
	}

	refuse = errors.New("the recorded commit is unavailable")
	reviewer, err := claim.NewToken("s1", "S1-2", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := launch(claim.RoleReviewer); !errors.Is(err, refuse) || !strings.Contains(err.Error(), string(reviewer)) {
		t.Errorf("SpawnSpec with an unavailable commit = %v, want the refusal naming the claim", err)
	}
	refuse, refuseHead = nil, errors.New("the store did not answer")
	if _, err := launch(claim.RoleReviewer); err == nil || !strings.Contains(err.Error(), string(reviewer)) || !strings.Contains(err.Error(), "the store did not answer") {
		t.Errorf("SpawnSpec with a head read that failed = %v, want the refusal naming the claim", err)
	}

	ensured, headsRead, refuseHead = nil, nil, nil
	s.hostWorkspaces = false
	spec, err = launch(claim.RoleReviewer)
	if err != nil {
		t.Fatalf("SpawnSpec under a runtime that provisions its own: %v", err)
	}
	if len(ensured) != 0 {
		t.Errorf("a pod reviewer's launch ensured %q on the host, want nothing", ensured)
	}
	if spec.ReviewHead != head || spec.ReviewBase != base {
		t.Errorf("pod review commits = %s..%s, want %s..%s", spec.ReviewBase, spec.ReviewHead, base, head)
	}
	for name := range spec.Env {
		if name == "PATH" || strings.HasPrefix(name, "GIT_CONFIG_") {
			t.Errorf("a pod reviewer's spec carries %s, which the Sandbox runtime sets itself", name)
		}
	}
}

// Delivery can read an empty head before an issue has a pull request.
// A repository reviewer cannot launch without that record.
func TestAReviewersHeadIsThePullRequestHeadTheStoreRecords(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := readRuntime(pool, "", quietLogger())
	if head, err := w.reviewHead(context.Background(), "CAPTURE-1"); err != nil || head != "" {
		t.Fatalf("the head of an issue with no pull request recorded = %q, %v; want none", head, err)
	}
	if head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", time.Time{}); err == nil || errors.Is(err, supervise.ErrLaunchWaits) || head != "" || base != "" {
		t.Fatalf("review launch without a pull request = %q..%q, %v; want a refusal that is no wait", base, head, err)
	}
	seedCapture(t, pool, phase.Reviewing, "in_progress")
	if head, err := w.reviewHead(context.Background(), "CAPTURE-1"); err != nil || head != "code" {
		t.Fatalf("the head of CAPTURE-1 = %q, %v; want its pull request's recorded head code", head, err)
	}
}

// The base comes from the same answer as the head, and only where that answer names the recorded
// head. GitHub's trouble is a wait the launch is tried again for, charged nothing
// (supervise.ErrLaunchWaits), and so is an answer at another head for the issue's own pull request.
// For an assignment, which only the architect's next assignment updates, an answer at another head
// is a wait while the launch is younger than firstMessageKeepBound from its raise, and a refusal
// past it or where the launch records no raise. An answer with no full base, a refusal GitHub would
// give again and a record whose head is no full commit ID are refusals.
func TestReviewerUsesTheBaseFromTheMatchingPullRequest(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	const base = "1123456789abcdef0123456789abcdef01234567"
	now := time.Now()
	for _, tc := range []struct {
		name, recorded, remoteHead, remoteBase, want string
		status                                       int
		assigned, waits                              bool
		raised                                       time.Time
	}{
		{name: "matched", recorded: head, remoteHead: head, remoteBase: base, want: base},
		{name: "matched, of an assignment", recorded: head, remoteHead: head, remoteBase: base, assigned: true, want: base},
		{name: "moved", recorded: head, remoteHead: base, remoteBase: head, waits: true},
		{name: "moved, of an assignment, a launch raised now", recorded: head, remoteHead: base, remoteBase: head, assigned: true, raised: now, waits: true},
		{name: "moved, of an assignment, a launch raised a minute inside the bound", recorded: head, remoteHead: base, remoteBase: head, assigned: true,
			raised: now.Add(-firstMessageKeepBound + time.Minute), waits: true},
		{name: "moved, of an assignment, a launch raised past the bound", recorded: head, remoteHead: base, remoteBase: head, assigned: true,
			raised: now.Add(-firstMessageKeepBound - time.Minute)},
		{name: "moved, of an assignment, a launch that records no raise", recorded: head, remoteHead: base, remoteBase: head, assigned: true},
		{name: "GitHub's outage", recorded: head, status: http.StatusBadGateway, waits: true},
		{name: "GitHub's outage, of an assignment", recorded: head, status: http.StatusBadGateway, assigned: true, waits: true},
		{name: "missing base", recorded: head, remoteHead: head},
		{name: "GitHub's refusal", recorded: head, status: http.StatusNotFound},
		{name: "a recorded head that is no commit ID", recorded: "code", remoteHead: "code", remoteBase: base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/42" {
					http.NotFound(w, r)
					return
				}
				if tc.status != 0 {
					http.Error(w, `{"message":"no"}`, tc.status)
					return
				}
				fmt.Fprintf(w, `{"number":42,"head":{"sha":%q},"base":{"sha":%q}}`, tc.remoteHead, tc.remoteBase)
			}))
			t.Cleanup(github.Close)
			w := readRuntime(nil, github.URL, quietLogger())
			pr := record.PullRequest{Issue: "LEGION-1", Repo: "acme/widgets", Number: 42, HeadSHA: tc.recorded}
			got, err := w.readReviewBase(t.Context(), pr, tc.assigned, tc.raised)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("review base = %q, %v; want %q, refusal=%v", got, err, tc.want, tc.want == "")
			}
			if waits := errors.Is(err, supervise.ErrLaunchWaits); waits != tc.waits {
				t.Fatalf("review base read %v waits = %t, want %t", err, waits, tc.waits)
			}
		})
	}
}

// The heads of the assigned-review cases: the head the architect assigns, the head GitHub answers
// once that pull request moved on, the head of the issue's own pull request, and the base tips
// GitHub answers for each.
const (
	assignedHead      = "a5519e0d0000000000000000000000000000a5ed"
	assignedMovedHead = "a5519e0d0000000000000000000000000000b0ed"
	ownHead           = "0b0e000000000000000000000000000000000001"
	assignedBase      = "ba5e000000000000000000000000000000000042"
	ownPullRequest    = 86
	ownBase           = "ba5e000000000000000000000000000000000086"
)

// assignedReviewGitHub answers acme/widgets' pull request 42 at head, on assignedBase, and the
// issue's own pull request 86 at ownHead, on ownBase; every other request is a 404.
func assignedReviewGitHub(t *testing.T, head string) string {
	t.Helper()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/42":
			fmt.Fprintf(w, `{"number":42,"head":{"sha":%q},"base":{"sha":%q}}`, head, assignedBase)
		case r.Method == http.MethodGet && r.URL.Path == fmt.Sprintf("/repos/acme/widgets/pulls/%d", ownPullRequest):
			fmt.Fprintf(w, `{"number":%d,"head":{"sha":%q},"base":{"sha":%q}}`, ownPullRequest, ownHead, ownBase)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	return github.URL
}

// recordWrite is one write of a test's record, run with the record store.
type recordWrite func(ctx context.Context, tx pgx.Tx, records record.Store) error

// seedAssignedReview records CAPTURE-1 and CAPTURE-2 on acme/widgets at generation 1, then runs
// each of writes, all in one transaction.
func seedAssignedReview(t *testing.T, pool *store.Pool, writes ...recordWrite) {
	t.Helper()
	issues := func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		for _, key := range []string{"CAPTURE-1", "CAPTURE-2"} {
			if err := records.PutIssue(ctx, tx, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: key, Project: "CAPTURE", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "in_progress", Rank: "U"}); err != nil {
				return err
			}
		}
		return nil
	}
	writeRecords(t, pool, append([]recordWrite{issues}, writes...)...)
}

// writeRecords runs each of writes in one transaction.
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

// assignReview is the write of an assignment of acme/widgets' pull request number at head to the
// reviewer of issue, written while issue had no own pull request.
func assignReview(issue string, number int, head string) recordWrite {
	return assignReviewBeside(issue, number, head, 0)
}

// assignReviewBeside is assignReview written beside issue's own pull request own (0 for none), as
// the route writes it (record.ReviewAssignment.OwnPullRequest).
func assignReviewBeside(issue string, number int, head string, own int) recordWrite {
	return func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: issue, Generation: 1, TreeGeneration: 1, OwnPullRequest: own,
			Repo: "acme/widgets", Number: number, Head: head, AssignedBy: "legion-CAPTURE-1-architect", AssignedAt: time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)})
	}
}

// A reviewer launches on the commits of the issue's own open pull request, else on the pull request
// and head its tree's architect assigned it, else on the issue's own merged or closed pull request:
// its head, read with no call to GitHub, fences delivery, and its launch reads the base from
// GitHub's answer for that pull request at that head. With none, the launch is refused as before.
// An assignment of another issue assigns nothing here. A head GitHub no longer answers is never the
// head GitHub names: for the issue's own pull request it is a wait, since intake records the push;
// for an assignment, which nothing updates, it is a refusal the launch budget charges, naming the
// head GitHub answers and telling the architect to assign it again. A next change's clear takes
// the assignment away.
func TestAnAssignedReviewLaunchesAtTheAssignedHead(t *testing.T) {
	t.Parallel()
	own := func(state record.PullRequestState) recordWrite {
		return func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			pr := record.PullRequest{State: state, Issue: "CAPTURE-1", Repo: "acme/widgets", Number: ownPullRequest,
				Branch: "legion/CAPTURE-1", HeadSHA: ownHead, Failing: []string{}, Generation: 1}
			if state == record.PullRequestMerged {
				pr.MergeSHA = strings.Repeat("e", 40)
			}
			return records.PutPullRequest(ctx, tx, pr)
		}
	}
	ownOpen, ownMerged, ownClosed := own(record.PullRequestOpen), own(record.PullRequestMerged), own(record.PullRequestClosed)
	nextChange := func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.ClearChangeGeneration(ctx, tx, "CAPTURE-1", 1)
	}
	// The issue's own open pull request recorded at ownPushedOverHead, while GitHub answers ownHead:
	// the record has not caught up with a push yet.
	const ownPushedOverHead = "0b0e000000000000000000000000000000000002"
	ownBehind := func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets",
			Number: ownPullRequest, Branch: "legion/CAPTURE-1", HeadSHA: ownPushedOverHead, Failing: []string{}, Generation: 1})
	}
	assigned := assignReview("CAPTURE-1", 42, assignedHead)
	for _, tc := range []struct {
		name       string
		writes     []recordWrite
		github     string
		head, base string
		waits      bool
		refuses    []string
	}{
		{name: "control: no pull request and no assignment", github: assignedHead},
		{name: "an assignment", writes: []recordWrite{assigned}, github: assignedHead, head: assignedHead, base: assignedBase},
		{name: "an assignment of another issue", writes: []recordWrite{assignReview("CAPTURE-2", 42, assignedHead)}, github: assignedHead},
		{name: "an assignment whose pull request GitHub answers at another head, of a launch that records no raise", writes: []recordWrite{assigned},
			github: assignedMovedHead, head: assignedHead, refuses: []string{assignedMovedHead, assignedHead, "assign_review"}},
		{name: "the issue's own pull request GitHub answers at another head", writes: []recordWrite{ownBehind},
			github: assignedHead, head: ownPushedOverHead, waits: true},
		{name: "an assignment beside the issue's own open pull request", writes: []recordWrite{ownOpen, assigned},
			github: assignedHead, head: ownHead, base: ownBase},
		{name: "an assignment beside the issue's own merged pull request", writes: []recordWrite{ownMerged, assignReviewBeside("CAPTURE-1", 42, assignedHead, ownPullRequest)},
			github: assignedHead, head: assignedHead, base: assignedBase},
		{name: "an assignment beside the issue's own pull request closed unmerged", writes: []recordWrite{ownClosed, assignReviewBeside("CAPTURE-1", 42, assignedHead, ownPullRequest)},
			github: assignedHead, head: assignedHead, base: assignedBase},
		{name: "an assignment written before the issue's own pull request opened and merged", writes: []recordWrite{assigned, ownMerged},
			github: assignedHead, head: ownHead, base: ownBase},
		{name: "the issue's own merged pull request and no assignment", writes: []recordWrite{ownMerged},
			github: assignedHead, head: ownHead, base: ownBase},
		{name: "an assignment a next change cleared", writes: []recordWrite{assigned, nextChange}, github: assignedHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedAssignedReview(t, pool, tc.writes...)
			w := readRuntime(pool, assignedReviewGitHub(t, tc.github), quietLogger())
			if head, err := w.reviewHead(t.Context(), "CAPTURE-1"); err != nil || head != tc.head {
				t.Fatalf("the head that fences delivery to CAPTURE-1's reviewer = %q, %v; want %q", head, err, tc.head)
			}
			head, base, err := w.reviewCommits(t.Context(), "CAPTURE-1", time.Time{})
			switch {
			case tc.head == "":
				if err == nil || errors.Is(err, supervise.ErrLaunchWaits) || head != "" || base != "" {
					t.Fatalf("the reviewer's launch = %q..%q, %v; want a refusal that is no wait", base, head, err)
				}
			case tc.waits:
				if !errors.Is(err, supervise.ErrLaunchWaits) || base != "" || head != tc.head {
					t.Fatalf("the reviewer's launch = %q..%q, %v; want a wait at the recorded head %s", base, head, err, tc.head)
				}
			case len(tc.refuses) > 0:
				if err == nil || errors.Is(err, supervise.ErrLaunchWaits) || base != "" || head == assignedMovedHead {
					t.Fatalf("the reviewer's launch = %q..%q, %v; want a refusal that is no wait, never at GitHub's head %s", base, head, err, assignedMovedHead)
				}
				for _, said := range tc.refuses {
					if !strings.Contains(err.Error(), said) {
						t.Errorf("the refusal %q does not say %q", err, said)
					}
				}
			case err != nil || head != tc.head || base != tc.base:
				t.Fatalf("the reviewer's launch = %q..%q, %v; want %s..%s", base, head, err, tc.base, tc.head)
			}
		})
	}
}

// commitsBetweenReads is a record store that, once, after the launch read's read of the issue's own
// pull request and before its read of the assignment, commits writes on another connection of pool.
type commitsBetweenReads struct {
	record.Store
	t      *testing.T
	pool   *store.Pool
	writes []recordWrite
	done   bool
}

func (c *commitsBetweenReads) PullRequest(ctx context.Context, tx pgx.Tx, issue string) (*record.PullRequest, error) {
	pr, err := c.Store.PullRequest(ctx, tx, issue)
	if !c.done && len(c.writes) > 0 {
		c.done = true
		writeRecords(c.t, c.pool, c.writes...)
	}
	return pr, err
}

// The launch read is one snapshot of the record: the issue's own open pull request and an
// assignment, both committed between its two reads, give neither, the state before them, and the
// next read gives the own pull request. Read at two snapshots, the first read answered the
// assignment, a state no snapshot held. The control commits nothing between the reads.
func TestTheLaunchReadIsOneSnapshot(t *testing.T) {
	t.Parallel()
	ownOpen := func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets",
			Number: ownPullRequest, Branch: "legion/CAPTURE-1", HeadSHA: ownHead, Failing: []string{}, Generation: 1})
	}
	for _, tc := range []struct {
		name          string
		writes        []recordWrite
		first, second string
	}{
		{name: "control: nothing commits between the reads"},
		{name: "the own pull request and an assignment commit between the reads", writes: []recordWrite{ownOpen, assignReview("CAPTURE-1", 42, assignedHead)},
			second: ownHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seedAssignedReview(t, pool)
			w := readRuntime(pool, assignedReviewGitHub(t, assignedHead), quietLogger())
			w.records = &commitsBetweenReads{Store: w.records, t: t, pool: pool, writes: tc.writes}
			first, err := w.reviewHead(t.Context(), "CAPTURE-1")
			if err != nil || first != tc.first {
				t.Fatalf("the first read = %q, %v; want %q (own head %s, assigned %s)", first, err, tc.first, ownHead, assignedHead)
			}
			if second, err := w.reviewHead(t.Context(), "CAPTURE-1"); err != nil || second != tc.second {
				t.Fatalf("the next read = %q, %v; want %q", second, err, tc.second)
			}
		})
	}
}
