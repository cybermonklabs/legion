package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// Under a runtime that leaves workspaces to the daemon's host (tmux), a reviewer's launch makes
// sure of the issue's workspace and then of the reviewer's own clone (ensureReviewClone) at the
// head of the issue's pull request the daemon records (reviewHead), and is told its git
// (workspace/reviewgit.go): the shim InstallReviewGit writes first on its PATH, no global or
// system configuration, and the pod's own git pairs followed by the fsmonitor off, the hooks at
// /dev/null, gc.auto=0 and maintenance.auto=false (workspace.ReviewGitConfig), after the role's git
// identity. Another role's launch is told none of it, makes no review clone and reads no head. A
// launch whose review clone cannot be made is not refused: the daemon logs a warning naming the
// claim and the error, makes the clone's directory, where the tmux runtime starts the pane, and
// tells the reviewer the error (workspace.ReviewCloneErrorEnv), which a launch whose clone was made
// is not told. A launch whose head cannot be read, or whose context ended while its clone was
// made, is refused, naming the claim. Under a runtime that provisions its own (a Sandbox pod),
// which refuses PATH and the GIT_CONFIG names in a spec, nothing of it is asked of the host or told
// the spec but the head, which the spec carries to the pod's reviewer (runtime.SpawnSpec.ReviewHead).
func TestAHostReviewerWorksInACloneOfItsOwnWithItsOwnGit(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	const head = "0123456789abcdef0123456789abcdef01234567"
	var ensured, headsRead []string
	var refuse, refuseHead error
	var logged bytes.Buffer
	repo := ghrepo.MustParse("acme/widgets")
	bot := runtime.GitIdentity{Name: "legion-review[bot]", Email: "9+legion-review[bot]@users.noreply.github.com"}
	state := t.TempDir()
	s := specs{
		stateDir: state, project: "s1", prompts: composer, appOwners: noAppOwners,
		log: slog.New(slog.NewJSONHandler(&logged, nil)),
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "release/v7.1"}, nil
		},
		identity:       func(context.Context, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) { return bot, nil },
		hostWorkspaces: true,
		ensureWorkspace: func(_ context.Context, issue string, repo ghrepo.Repository, defaultBranch string) error {
			ensured = append(ensured, "workspace "+issue+" "+repo.String()+"@"+defaultBranch)
			return nil
		},
		reviewHead: func(_ context.Context, issue string) (string, error) {
			headsRead = append(headsRead, issue)
			return head, refuseHead
		},
		ensureReviewClone: func(_ context.Context, issue string, repo ghrepo.Repository, defaultBranch, at string) error {
			ensured = append(ensured, "review clone "+issue+" "+repo.String()+"@"+defaultBranch+" at "+at)
			return refuse
		},
	}
	launchCtx := context.Background()
	launch := func(role claim.Role) (runtime.SpawnSpec, error) {
		t.Helper()
		token, err := claim.NewToken("s1", "S1-2", role)
		if err != nil {
			t.Fatal(err)
		}
		return s.SpawnSpec(launchCtx, supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-1", Role: role})
	}

	spec, err := launch(claim.RoleReviewer)
	if err != nil {
		t.Fatalf("SpawnSpec of the reviewer: %v", err)
	}
	if want := []string{"workspace S1-2 acme/widgets@release/v7.1", "review clone S1-2 acme/widgets@release/v7.1 at " + head}; !slices.Equal(ensured, want) {
		t.Errorf("the reviewer's launch ensured %q, want %q", ensured, want)
	}
	if spec.ReviewHead != head || !slices.Equal(headsRead, []string{"S1-2"}) {
		t.Errorf("the reviewer's spec names head %q after reading the heads of %q, want %s read once for S1-2", spec.ReviewHead, headsRead, head)
	}
	bin := filepath.Join(workspace.ReviewGitDir(state), "bin")
	if first := strings.Split(spec.Env["PATH"], ":")[0]; first != bin {
		t.Errorf("the reviewer's PATH starts %q, want the shim's directory %s", first, bin)
	}
	if info, err := os.Stat(filepath.Join(bin, "git")); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("the reviewer's git shim at %s is no executable file: %v", filepath.Join(bin, "git"), err)
	}
	pairs := slices.Concat(sandbox.GitConfigPairs(), workspace.ReviewGitConfig())
	want := map[string]string{"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_COUNT": strconv.Itoa(len(pairs))}
	for i, pair := range pairs {
		want["GIT_CONFIG_KEY_"+strconv.Itoa(i)], want["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = pair[0], pair[1]
	}
	for name, value := range bot.Env() {
		want[name] = value
	}
	for name, value := range want {
		if spec.Env[name] != value {
			t.Errorf("the reviewer's %s = %q, want %q", name, spec.Env[name], value)
		}
	}
	if told, ok := spec.Env[workspace.ReviewCloneErrorEnv]; ok {
		t.Errorf("the reviewer whose clone was made is told the review clone error %q", told)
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
			t.Errorf("the implementer is told %s, which is the reviewer's alone", name)
		}
	}

	refuse = errors.New("the shared clone records no branch")
	reviewer, err := claim.NewToken("s1", "S1-2", claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	review, err := workspace.ReviewLocation(state, repo, "S1-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(review); !os.IsNotExist(err) {
		t.Fatalf("the review clone's directory %s is there before the launch whose clone fails (%v), so this test would not see the launch make it", review, err)
	}
	logged.Reset()
	spec, err = launch(claim.RoleReviewer)
	if err != nil {
		t.Fatalf("SpawnSpec with a review clone that failed = %v, want the launch: the reviewer starts and is told why", err)
	}
	if told := spec.Env[workspace.ReviewCloneErrorEnv]; !strings.Contains(told, "records no branch") {
		t.Errorf("the reviewer whose clone failed is told the review clone error %q, want the provision's error", told)
	}
	if first := strings.Split(spec.Env["PATH"], ":")[0]; first != bin {
		t.Errorf("the reviewer whose clone failed has a PATH starting %q, want its git's directory %s", first, bin)
	}
	if info, err := os.Stat(review); err != nil || !info.IsDir() {
		t.Errorf("the review clone's directory %s after the launch whose clone failed: %v, want a directory the pane starts in", review, err)
	}
	warned := false
	for line := range strings.Lines(logged.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("the launch logged %q, which is no JSON record: %v", line, err)
		}
		warned = warned || record["level"] == "WARN" && record["claim"] == string(reviewer) && record["error"] == refuse.Error()
	}
	if !warned {
		t.Errorf("the launch whose clone failed logged %q, want a warning naming the claim %s and the error %q", logged.String(), reviewer, refuse)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	launchCtx = ended
	if _, err := launch(claim.RoleReviewer); err == nil || !strings.Contains(err.Error(), "the review clone of "+string(reviewer)) || !strings.Contains(err.Error(), "records no branch") {
		t.Errorf("SpawnSpec whose context ended while its review clone failed = %v, want the refusal naming the claim", err)
	}
	launchCtx = context.Background()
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
	if spec.ReviewHead != head {
		t.Errorf("a pod reviewer's spec names head %q, want %s, which its role-init checks its own clone out at", spec.ReviewHead, head)
	}
	for name := range spec.Env {
		if name == "PATH" || strings.HasPrefix(name, "GIT_CONFIG_") {
			t.Errorf("a pod reviewer's spec carries %s, which the Sandbox runtime sets itself", name)
		}
	}
}

// A reviewer's head is the head of its issue's pull request as the store records it at the
// launch (record.PullRequest's HeadSHA), and none for an issue the store records no pull request
// of, whose reviewer stands on the branch its shared clone records.
func TestAReviewersHeadIsThePullRequestHeadTheStoreRecords(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := readRuntime(pool, "", quietLogger())
	if head, err := w.reviewHead(context.Background(), "CAPTURE-1"); err != nil || head != "" {
		t.Fatalf("the head of an issue with no pull request recorded = %q, %v; want none", head, err)
	}
	seedCapture(t, pool, phase.Reviewing, "in_progress")
	if head, err := w.reviewHead(context.Background(), "CAPTURE-1"); err != nil || head != "code" {
		t.Fatalf("the head of CAPTURE-1 = %q, %v; want its pull request's recorded head code", head, err)
	}
}
