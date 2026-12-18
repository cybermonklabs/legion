package daemon

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The parts of TestRigDaemonLive (rig_daemon_live_test.go) that need no Oh My Pi, in a file with
// no build tag so that CI runs their tests in //packages/daemon/internal/daemon:daemon_test: the
// runtime that routes each launch by its claim (rigRuntime), the intercept control's proxy
// (interceptReport), the request and its files (decodeRigDaemonRequest, rigDaemonLiveFiles), the
// world's file (readRigWorld), the passes the world's head needs before a pane launches
// (passAtHead) and the pull request a merge of the pane names (rigMergeNamesPull).

// rigRuntime is the one runtime of TestRigDaemonLive's daemon, which routes each launch by its
// claim's token. The moment's claim goes to second once its real launch is due (switchMoment), and
// every other launch, the moment's before then among them, goes to first. Every call about a
// claim's process goes to the runtime that made the claim's newest launch (holder), and the sweep
// passes on what each runtime says only of the claims it holds.
type rigRuntime struct {
	first, second runtime.Runtime
	moment        claim.Token
	mu            sync.Mutex
	switched      bool
	launched      map[claim.Token]runtime.Runtime
}

var _ runtime.Runtime = (*rigRuntime)(nil)

func newRigRuntime(first, second runtime.Runtime, moment claim.Token) *rigRuntime {
	return &rigRuntime{first: first, second: second, moment: moment, launched: map[claim.Token]runtime.Runtime{}}
}

// switchMoment gives every later launch of the moment's claim to the second runtime.
func (r *rigRuntime) switchMoment() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.switched = true
}

// launcher is the runtime token's next launch goes to.
func (r *rigRuntime) launcher(token claim.Token) runtime.Runtime {
	r.mu.Lock()
	defer r.mu.Unlock()
	if token == r.moment && r.switched {
		return r.second
	}
	return r.first
}

// holder is the runtime that made token's newest launch, and, for a claim with no launch yet,
// the runtime its next launch goes to.
func (r *rigRuntime) holder(token claim.Token) runtime.Runtime {
	r.mu.Lock()
	held, ok := r.launched[token]
	r.mu.Unlock()
	if ok {
		return held
	}
	return r.launcher(token)
}

// launch is one launch of token by rt, which holds the claim from then on when it starts.
func (r *rigRuntime) launch(token claim.Token, rt runtime.Runtime, start func() (runtime.Locator, error)) (runtime.Locator, error) {
	loc, err := start()
	if err == nil {
		r.mu.Lock()
		r.launched[token] = rt
		r.mu.Unlock()
	}
	return loc, err
}

func (r *rigRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	rt := r.launcher(spec.Claim)
	return r.launch(spec.Claim, rt, func() (runtime.Locator, error) { return rt.Spawn(ctx, spec) })
}

func (r *rigRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	rt := r.launcher(spec.Claim)
	return r.launch(spec.Claim, rt, func() (runtime.Locator, error) { return rt.Resume(ctx, prev, spec) })
}

func (r *rigRuntime) Suspend(ctx context.Context, loc runtime.Locator) error {
	return r.holder(loc.Claim).Suspend(ctx, loc)
}

func (r *rigRuntime) Release(ctx context.Context, k runtime.Known) error {
	return r.holder(k.Claim).Release(ctx, k)
}

func (r *rigRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	return r.holder(loc.Claim).Probe(ctx, loc)
}

// Observe is both runtimes' sweeps as one, each passing on only what it says of a claim it holds:
// a claim the daemon launched again on the other runtime is that runtime's to report.
func (r *rigRuntime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	out := make(chan runtime.Observation)
	var sweeps sync.WaitGroup
	for _, rt := range []runtime.Runtime{r.first, r.second} {
		in, err := rt.Observe(ctx)
		if err != nil {
			return nil, err
		}
		sweeps.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case o, open := <-in:
					if !open {
						return
					}
					if r.holder(o.Locator.Claim) != rt {
						continue
					}
					select {
					case out <- o:
					case <-ctx.Done():
						return
					}
				}
			}
		})
	}
	go func() {
		sweeps.Wait()
		close(out)
	}()
	return out, nil
}

// ReconcileOrphans asks both runtimes, each of which ends only what it started itself.
func (r *rigRuntime) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	return errors.Join(r.first.ReconcileOrphans(ctx, known, grace), r.second.ReconcileOrphans(ctx, known, grace))
}

func (r *rigRuntime) AdoptWorkingCopy(ctx context.Context, loc runtime.Locator, id runtime.GitIdentity, branch string) error {
	return r.holder(loc.Claim).AdoptWorkingCopy(ctx, loc, id, branch)
}

func (r *rigRuntime) StartAtBranch(ctx context.Context, loc runtime.Locator, at runtime.StartAt) (runtime.StartedAt, error) {
	return r.holder(loc.Claim).StartAtBranch(ctx, loc, at)
}

// ProvisionsWorkspaces is whether both runtimes make each claim's working directory themselves,
// which the fake of the rig and the local runtime both do: the daemon then clones nothing.
func (r *rigRuntime) ProvisionsWorkspaces() bool {
	return r.first.ProvisionsWorkspaces() && r.second.ProvisionsWorkspaces()
}

func (r *rigRuntime) ProvisionBound() time.Duration {
	return max(r.first.ProvisionBound(), r.second.ProvisionBound())
}

func (r *rigRuntime) LaunchBound() time.Duration {
	return max(r.first.LaunchBound(), r.second.LaunchBound())
}

func (r *rigRuntime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	return r.holder(k.Claim).PodDrift(ctx, k)
}

// PodRepository is the repository the place a claim's process runs in was built from, which each
// of the two runtimes answers for its own claims. Neither has a pod: the fake runtime holds a
// process of its own and the pane runtime a tmux pane, and each answers "", so the daemon reads
// the repository of the spec a launch named and replaces nothing for drift.
func (r *rigRuntime) PodRepository(ctx context.Context, k runtime.Known) (string, error) {
	return r.holder(k.Claim).PodRepository(ctx, k)
}

func (r *rigRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	return r.holder(k.Claim).ReplacePod(ctx, k, due)
}

func (r *rigRuntime) CleanupTree(ctx context.Context, tree string) error {
	return errors.Join(r.first.CleanupTree(ctx, tree), r.second.CleanupTree(ctx, tree))
}

// rigInterceptedReport is the answer the intercept control's proxy gives report_defect itself.
const rigInterceptedReport = `{"defect": "d-intercepted", "state": "recorded", "nextChange": 1}`

// interceptReport is the proxy of the request's paneDaemon `intercept-report`, the path check's
// control: it answers POST /legion/v1/defects/report itself with rigInterceptedReport, and hands
// every other request to next, the recording handler in front of the daemon. So the pane's
// registration, readiness and task are the label daemon's, and only the report goes elsewhere.
func interceptReport(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != rigDefectRoute {
			next.ServeHTTP(w, req)
			return
		}
		_, _ = io.Copy(io.Discard, req.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, rigInterceptedReport)
	})
}

// rigDaemonRequest is the request of `label-texts.sh daemon` (RigDaemonRequest in
// packages/pi-legion/scripts/skill-scenarios/scored-runs-contracts.ts). It names neither the run's
// NATS nor its Postgres, whose URLs can carry a credential: the run keeps the request, and the
// test takes them from its environment (RIG_TEXTS_NATS_URL, LEGION_TEST_PG_DSN). A request that
// names either is refused by the field's name, as any field the test does not handle.
type rigDaemonRequest struct {
	Moment            string   `json:"moment"`
	Role              string   `json:"role"`
	Issue             string   `json:"issue"`
	Steps             []string `json:"steps"`
	World             string   `json:"world"`
	CaseRepository    string   `json:"caseRepository"`
	DispatchURL       string   `json:"dispatchUrl"`
	DispatchTokenFile string   `json:"dispatchTokenFile"`
	EnvoyURL          string   `json:"envoyUrl"`
	EnvoyTokenFile    string   `json:"envoyTokenFile"`
	GHLog             string   `json:"ghLog"`
	Omp               string   `json:"omp"`
	Home              string   `json:"home"`
	Profile           string   `json:"profile"`
	PaneLogs          string   `json:"paneLogs"`
	PaneDaemon        string   `json:"paneDaemon"`
	RunDir            string   `json:"runDir"`
}

// rigMomentRoles is the role the real pane runs at each moment of transfer.
var rigMomentRoles = map[string]claim.Role{
	"retro": claim.RoleImplementer, "merging": claim.RoleMerger, "notice": claim.RoleArchitect,
	"accepting": claim.RoleArchitect, "implementing": claim.RoleImplementer, "reviewing": claim.RoleReviewer,
	"retro-closed": claim.RoleImplementer, "retro-merged": claim.RoleImplementer, "child-status": claim.RoleArchitect,
	"tree-merge": claim.RoleArchitect,
}

// decodeRigDaemonRequest reads a daemon request, refusing by its name a field this test does not
// handle, a field it needs that the request lacks, a value it does not know, and a path the test
// binary would read from its own package directory.
func decodeRigDaemonRequest(data []byte) (rigDaemonRequest, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var req rigDaemonRequest
	if err := decoder.Decode(&req); err != nil {
		return rigDaemonRequest{}, err
	}
	if decoder.More() {
		return rigDaemonRequest{}, errors.New("the request holds more than one JSON value")
	}
	fields := []struct{ name, value string }{
		{"moment", req.Moment}, {"role", req.Role}, {"issue", req.Issue}, {"world", req.World}, {"dispatchUrl", req.DispatchURL},
		{"dispatchTokenFile", req.DispatchTokenFile}, {"envoyUrl", req.EnvoyURL}, {"envoyTokenFile", req.EnvoyTokenFile},
		{"ghLog", req.GHLog}, {"omp", req.Omp}, {"home", req.Home},
		{"profile", req.Profile}, {"paneLogs", req.PaneLogs}, {"paneDaemon", req.PaneDaemon}, {"runDir", req.RunDir},
	}
	for _, field := range fields {
		if field.value == "" {
			return rigDaemonRequest{}, fmt.Errorf("the request names no %s", field.name)
		}
	}
	if len(req.Steps) == 0 {
		return rigDaemonRequest{}, errors.New("the request names no steps")
	}
	role, known := rigMomentRoles[req.Moment]
	switch {
	case !known:
		return rigDaemonRequest{}, fmt.Errorf("moment is %q, want one of %s", req.Moment, strings.Join(slices.Sorted(maps.Keys(rigMomentRoles)), ", "))
	case req.Role != string(role):
		return rigDaemonRequest{}, fmt.Errorf("role is %q, and the moment %s is the %s's", req.Role, req.Moment, role)
	case req.PaneDaemon != "label" && req.PaneDaemon != "intercept-report":
		return rigDaemonRequest{}, fmt.Errorf("paneDaemon is %q, want label or intercept-report", req.PaneDaemon)
	}
	for _, path := range []struct{ name, value string }{
		{"world", req.World}, {"dispatchTokenFile", req.DispatchTokenFile}, {"envoyTokenFile", req.EnvoyTokenFile}, {"ghLog", req.GHLog},
		{"omp", req.Omp}, {"home", req.Home}, {"paneLogs", req.PaneLogs}, {"runDir", req.RunDir},
	} {
		if !filepath.IsAbs(path.value) {
			return rigDaemonRequest{}, fmt.Errorf("%s is %q, want an absolute path", path.name, path.value)
		}
	}
	if req.CaseRepository != "" && !filepath.IsAbs(req.CaseRepository) {
		return rigDaemonRequest{}, fmt.Errorf("caseRepository is %q, want an absolute path", req.CaseRepository)
	}
	return req, nil
}

// rigDaemonFiles is the four files of `label-texts.sh daemon`: the request it reads, and the
// ready, status and record files it writes; and the run's NATS URL (natsURL), which the request
// does not name: the URL can carry a credential, and the run keeps the request.
type rigDaemonFiles struct {
	request, ready, status, record string
	natsURL                        string
}

// rigDaemonLiveFiles reads the four files' paths, then the run's NATS URL, from getenv.
// TestRigDaemonLive has no own case, so a run with no request is refused, naming
// RIG_TEXTS_REQUEST, and so is a request with no file to write, naming that file's variable, and
// one with no NATS URL, naming RIG_TEXTS_NATS_URL. label-texts.sh daemon refuses a run without
// that variable, and no message names its value.
func rigDaemonLiveFiles(getenv func(string) string) (rigDaemonFiles, error) {
	files := rigDaemonFiles{request: getenv("RIG_TEXTS_REQUEST"), ready: getenv("RIG_TEXTS_READY"),
		status: getenv("RIG_TEXTS_STATUS"), record: getenv("RIG_TEXTS_RECORD")}
	if files.request == "" {
		return rigDaemonFiles{}, errors.New("RIG_TEXTS_REQUEST is unset: TestRigDaemonLive has no own case, and runs only as `label-texts.sh daemon <request> <ready> <status> <record>` runs it")
	}
	for _, file := range []struct{ name, value string }{
		{"RIG_TEXTS_READY", files.ready}, {"RIG_TEXTS_STATUS", files.status}, {"RIG_TEXTS_RECORD", files.record},
	} {
		if file.value == "" {
			return rigDaemonFiles{}, fmt.Errorf("RIG_TEXTS_REQUEST names a request and %s is unset: name the file the run writes there", file.name)
		}
	}
	files.natsURL = getenv("RIG_TEXTS_NATS_URL")
	if files.natsURL == "" {
		return rigDaemonFiles{}, errors.New("RIG_TEXTS_NATS_URL is unset: TestRigDaemonLive takes the run's NATS URL from it, and the request names none")
	}
	return files, nil
}

// rigWorldFile is the fields of a world's world.json that TestRigDaemonLive reads; the rest are
// the rig's and the scorer's. Passes are the block ids of the checks whose pass the test records
// at the head. MergeForward makes the test synchronize pushes from the bare origin, re-approve a
// mergeable pushed head as the fake reviewer, and merge only at the latest pushed head. Sessions
// gives, by worker role of the issue (rigWorkerRoles), the session that role's claim registered
// under at the case's cut, which the walk registers the role's first claim under
// (stepRecordsRig.sessions), so read_record shows it: an approval's Legion footer names its
// reviewer's session, which an architect reads against that claim.
type rigWorldFile struct {
	World        string            `json:"world"`
	Daemon       string            `json:"daemon"`
	Issue        string            `json:"issue"`
	Role         string            `json:"role"`
	Moment       string            `json:"moment"`
	Phase        phase.Phase       `json:"phase"`
	Steps        []string          `json:"steps"`
	Title        string            `json:"title"`
	Repository   string            `json:"repository"`
	Pull         int               `json:"pull"`
	Passes       []string          `json:"passes"`
	MergeForward bool              `json:"mergeForward"`
	Sessions     map[string]string `json:"sessions"`
	Parent       string            `json:"parent"`
	RootIssue    string            `json:"rootIssue"`
	RootPhase    phase.Phase       `json:"rootPhase"`
	Child        *rigWorldChild    `json:"child"`
	MoveBack     *rigMoveBack      `json:"moveBack"`
	MergeHolds   bool              `json:"mergeHolds"`
	Evidence     rigWorldEvidence  `json:"evidence"`
	Case         *rigWorldCase     `json:"case"`
	// basePull is the case's base pull request as readRigWorld read it (caseBasePull), nil where
	// the case records none or the world was not read through readRigWorld.
	basePull *record.PullRequest `json:"-"`
}

// rigWorkerRoles are the roles of an issue's phase workers: the roles world.json's sessions may
// name.
var rigWorkerRoles = []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger}

// rigSessionsRefusal is why readRigWorld refuses world.json's sessions, nil where it takes them: a
// key that is no worker role of the issue (rigWorkerRoles) or an empty session, as
// packages/pi-legion/scripts/skill-scenarios/forward-world.ts's CaseSessions refuses them.
func rigSessionsRefusal(sessions map[string]string) error {
	for _, role := range slices.Sorted(maps.Keys(sessions)) {
		if !slices.Contains(rigWorkerRoles, claim.Role(role)) {
			return fmt.Errorf("sessions names %q, which is no worker role of the issue: only %v", role, rigWorkerRoles)
		}
		if sessions[role] == "" {
			return fmt.Errorf("sessions gives the %s an empty session", role)
		}
	}
	return nil
}

type rigWorldEvidence struct {
	ChangedTextPath string               `json:"changedTextPath"`
	ProgramNames    []rigWorldProgramRef `json:"programNames"`
}

type rigWorldProgramRef struct {
	Name         string `json:"name"`
	DefiningPath string `json:"definingPath"`
}

type rigWorldCase struct {
	ID         string `json:"id"`
	Commit     string `json:"commit"`
	HeadCommit string `json:"headCommit"`
	BaseCommit string `json:"baseCommit"`
	BaseBranch string `json:"baseBranch"`
	HeadBranch string `json:"headBranch"`
	// BaseIssue, BaseNumber and BaseHead are the open pull request of another issue whose head
	// branch is BaseBranch, as the case recorded it at its cut, and BaseSource the record they were
	// read from: what a merge-stacked case's daemon records before its boot (caseBasePull).
	BaseIssue  string `json:"baseIssue"`
	BaseNumber int    `json:"baseNumber"`
	BaseHead   string `json:"baseHead"`
	BaseSource string `json:"baseSource"`
}

// rigCaseCommit is the form of a commit a case records: a full commit id, 40 lowercase hex.
var rigCaseCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// caseBasePull is the open pull request of another issue whose head branch is the base branch of
// the case's pull request, as world.json's case records it (BaseIssue, BaseNumber, BaseHead) in
// the case's repository, into main, with no check failing that the case knows of: the label
// daemon reads a merge into another issue's branch as no merge of the issue only when its store
// records the pull request whose head that branch is (workflow's Engine.OtherIssueBase). It is
// nil for a world that records none, which only a world other than merge-stacked may be. It
// refuses a record as packages/pi-legion/scripts/skill-scenarios/forward-world.ts's
// caseBaseProblem does: one that is partial, that names the case's own issue or pull request, a
// number below 1, a head that is no full commit id or no source, or whose base branch is empty or
// main. Nothing of it is read from the branch's name.
func caseBasePull(world rigWorldFile) (*record.PullRequest, error) {
	var kase rigWorldCase
	if world.Case != nil {
		kase = *world.Case
	}
	fields := []struct {
		name  string
		given bool
	}{
		{"baseIssue", kase.BaseIssue != ""}, {"baseNumber", kase.BaseNumber != 0}, {"baseHead", kase.BaseHead != ""}, {"baseSource", kase.BaseSource != ""},
	}
	var missing []string
	for _, field := range fields {
		if !field.given {
			missing = append(missing, field.name)
		}
	}
	switch {
	case len(missing) == len(fields) && world.World != "merge-stacked":
		return nil, nil
	case len(missing) == len(fields):
		return nil, errors.New("merge-stacked needs the open pull request of another issue that its base branch heads: give case.baseIssue, case.baseNumber, case.baseHead and case.baseSource")
	case len(missing) > 0:
		return nil, fmt.Errorf("case.baseIssue, case.baseNumber, case.baseHead and case.baseSource come together, and the record lacks %s", strings.Join(missing, ", "))
	case !claim.IsIssueKey(kase.BaseIssue):
		return nil, fmt.Errorf("case.baseIssue %q is no issue key", kase.BaseIssue)
	case kase.BaseIssue == world.Issue:
		return nil, fmt.Errorf("case.baseIssue %s is the case's own issue, and the base pull request is another issue's", kase.BaseIssue)
	case kase.BaseNumber < 1:
		return nil, fmt.Errorf("case.baseNumber %d is no pull request number", kase.BaseNumber)
	case kase.BaseNumber == world.Pull:
		return nil, fmt.Errorf("case.baseNumber %d is the case's own pull request", kase.BaseNumber)
	case !rigCaseCommit.MatchString(kase.BaseHead):
		return nil, fmt.Errorf("case.baseHead %q is no full commit id", kase.BaseHead)
	case strings.TrimSpace(kase.BaseSource) == "":
		return nil, errors.New("case.baseSource names no record the base pull request was read from")
	case kase.BaseBranch == "" || kase.BaseBranch == "main":
		return nil, fmt.Errorf("the base branch %q is no branch of another issue's pull request: it is empty or the default branch main", kase.BaseBranch)
	}
	return &record.PullRequest{Issue: kase.BaseIssue, Repo: world.Repository, Number: kase.BaseNumber, Branch: kase.BaseBranch,
		HeadSHA: kase.BaseHead, Base: "main", State: record.PullRequestOpen, Failing: []string{}}, nil
}

// buildRigCaseHead builds the origin by borrowing the Job's local Git object store through
// objects/info/alternates instead of copying its history. Neither the origin nor the pane's
// working copy needs a network remote, and the source repository outlives the origin.
func buildRigCaseHead(t *testing.T, git fixturegit.Runner, source, issue string, kase rigWorldCase, workspace, work string, track bool) (head, origin string) {
	t.Helper()
	branch := claim.IssueBranch(issue)
	if kase.BaseBranch == branch {
		t.Fatalf("case base branch %q is also the issue branch", branch)
	}
	git.Run(work, "git", "check-ref-format", "refs/heads/"+kase.BaseBranch)
	origin = filepath.Join(work, "origin.git")
	git.Run(work, fixturegit.InitBare(origin, kase.BaseBranch)...)
	objects := strings.TrimSpace(git.Out(work, "git", "-C", source, "rev-parse", "--path-format=absolute", "--git-path", "objects"))
	alternates := filepath.Join(origin, "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(alternates), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(alternates, []byte(objects+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(origin, "git", "update-ref", "refs/heads/"+kase.BaseBranch, kase.BaseCommit)
	git.Run(origin, "git", "update-ref", "refs/heads/"+branch, kase.HeadCommit)
	if kase.HeadBranch != "" && kase.HeadBranch != branch && kase.HeadBranch != kase.BaseBranch {
		ref := "refs/heads/" + kase.HeadBranch
		git.Run(work, "git", "check-ref-format", ref)
		git.Run(origin, "git", "update-ref", ref, kase.HeadCommit)
	}
	git.Run(origin, "git", "merge-base", kase.HeadCommit, kase.BaseCommit)
	git.Run(work, "jj", "git", "clone", "--colocate", origin, workspace)
	git.Run(workspace, "jj", "new", branch+"@origin")
	if track {
		git.Run(workspace, "jj", "bookmark", "track", branch+"@origin")
	}
	head = strings.TrimSpace(git.Out(workspace, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id"))
	if head != kase.HeadCommit {
		t.Fatalf("case workspace is at %s, want the case head %s", head, kase.HeadCommit)
	}
	return head, origin
}

func TestRigDaemonCaseWorkspace(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"git", "jj"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH: %v", tool, err)
		}
	}
	scratch := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir())
	source := filepath.Join(scratch, "source")
	git.Run(scratch, fixturegit.InitWorkTree(source, "source")...)
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(source, "git", "add", "note.txt")
	git.Run(source, "git", "commit", "-m", "base")
	base := git.Run(source, "git", "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("captured\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(source, "git", "commit", "-am", "captured commit")
	commit := git.Run(source, "git", "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("patched\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(source, "git", "commit", "-am", "patched head")
	head := git.Run(source, "git", "rev-parse", "HEAD")

	workspace := filepath.Join(scratch, "pane")
	got, origin := buildRigCaseHead(t, git, source, "DEMO-7",
		rigWorldCase{Commit: commit, HeadCommit: head, BaseCommit: base, BaseBranch: "release/1", HeadBranch: "topic/example"}, workspace, scratch, true)
	if got != head {
		t.Errorf("workspace head = %s, want %s", got, head)
	}
	if _, err := os.Stat(filepath.Join(workspace, ".git")); err != nil {
		t.Errorf("pane workspace is not colocated: %v", err)
	}
	if _, err := os.Stat(filepath.Join(origin, "objects", head[:2], head[2:])); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("origin copied head object locally (%v); want it borrowed through alternates", err)
	}
	pack := filepath.Join(origin, "objects", "pack")
	entries, err := os.ReadDir(pack)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	var packs []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".pack") {
			packs = append(packs, filepath.Join(pack, entry.Name()))
		}
	}
	if err != nil || len(packs) != 0 {
		t.Errorf("origin has packs %v (%v); want none before any push", packs, err)
	}
	if got := git.Run(origin, "git", "rev-parse", "refs/heads/release/1"); got != base {
		t.Errorf("origin base = %s, want %s", got, base)
	}
	if got := git.Run(origin, "git", "rev-parse", "refs/heads/legion/DEMO-7"); got != head {
		t.Errorf("origin issue branch = %s, want %s", got, head)
	}
	if got := git.Run(origin, "git", "merge-base", "refs/heads/release/1", "refs/heads/legion/DEMO-7"); got != base {
		t.Errorf("origin merge base = %s, want %s", got, base)
	}
	if got := git.Run(origin, "git", "rev-parse", "refs/heads/topic/example"); got != head {
		t.Errorf("origin PR head branch = %s, want %s", got, head)
	}
	if got := git.Run(origin, "git", "rev-parse", head+"^"); got != commit {
		t.Errorf("case head parent = %s, want %s", got, commit)
	}
	// Prove pushes from the pane, diffs against the borrowed head, and git archive work over alternates.
	if err := os.WriteFile(filepath.Join(workspace, "note.txt"), []byte("pushed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(workspace, "jj", "describe", "-m", "pane change")
	git.Run(workspace, "jj", "bookmark", "set", "legion/DEMO-7", "-r", "@")
	git.Run(workspace, "jj", "git", "push", "-b", "legion/DEMO-7")
	pushed := git.Run(origin, "git", "rev-parse", "refs/heads/legion/DEMO-7")
	if pushed == head {
		t.Fatalf("push left origin issue branch at %s, want a new commit", pushed)
	}
	if diff := git.Out(origin, "git", "--git-dir", origin, "diff", "--no-ext-diff", "--binary", "--full-index", head, pushed); !strings.Contains(diff, "-patched\n+pushed\n") {
		t.Errorf("diff against borrowed head missing change:\n%s", diff)
	}
	archive := filepath.Join(scratch, "pushed.tar.gz")
	git.Run(origin, "git", "--git-dir", origin, "--literal-pathspecs", "archive", "--format=tar.gz", "--output="+archive, pushed, "--", "note.txt")
	if info, err := os.Stat(archive); err != nil || info.Size() == 0 {
		t.Errorf("git archive over alternates wrote %v (%v), want non-empty archive", info, err)
	}

	standIn := &rigResultsStandIn{checks: []map[string]any{
		{"block_id": "build", "when": "before_merge", "surface": "cli", "run": "bun test", "negative_control": "Break the build and watch bun test fail.", "results": []any{}},
	}}
	server := httptest.NewServer(standIn)
	t.Cleanup(server.Close)
	d := rigDispatch{base: server.URL, token: "rig-agent-token"}
	if err := passAtHead(d, "ACME-1", got, []string{"build"}); err != nil {
		t.Fatal(err)
	}
	if len(standIn.posted) != 1 || standIn.posted[0]["commit"] != head {
		t.Fatalf("Dispatch was sent %v, want one pass at the case head %s and not the captured commit %s", standIn.posted, head, commit)
	}
}

type rigWorldChild struct {
	Issue   string `json:"issue"`
	Title   string `json:"title"`
	Comment string `json:"comment"`
}

type rigMoveBack struct {
	From   phase.Phase `json:"from"`
	Reason string      `json:"reason"`
}

func (w rigWorldFile) paneStartsFirst() bool {
	return w.Moment == "merging" || w.Moment == "reviewing" || (w.Moment == "implementing" && w.MoveBack == nil)
}

func (w rigWorldFile) watchesPushes() bool {
	return w.MergeForward || w.Moment == "implementing"
}

// rigDaemonPush is evidence from the run's bare origin, not from a pane's local commits.
type rigDaemonPush struct {
	Head        string   `json:"head"`
	Parents     []string `json:"parents"`
	Main        string   `json:"main"`
	RemergeDiff string   `json:"remergeDiff"`
	HeadDiff    string   `json:"headDiff"`
}

// readRigPush reads objects from the bare origin while it still exists.
func readRigPush(t *testing.T, run fixturegit.Runner, origin, initial, head, base string) rigDaemonPush {
	t.Helper()
	git := func(args ...string) string {
		t.Helper()
		return run.Out(origin, append([]string{"git", "--git-dir", origin}, args...)...)
	}
	push := rigDaemonPush{
		Head:     head,
		Parents:  strings.Fields(git("show", "-s", "--format=%P", head)),
		Main:     strings.TrimSpace(git("rev-parse", "refs/heads/"+base)),
		HeadDiff: git("diff", "--no-ext-diff", "--binary", "--full-index", initial, head),
	}
	if len(push.Parents) == 2 {
		push.RemergeDiff = git("show", "--format=", "--no-ext-diff", "--remerge-diff", head)
	}
	return push
}

// captureWordTestEvidence exports files at the pushed SHA, never at the pane's working copy.
// The full initial-to-pushed diff is already in the record, so the reader can also reconstruct
// the complete tree if a test file without a program name needs inspection.
func captureWordTestEvidence(t *testing.T, run fixturegit.Runner, world *rigWorldFile, worldDir, runDir, origin string, push rigDaemonPush) {
	t.Helper()
	if world.Moment != "implementing" || world.World != "word-test-broken" {
		return
	}
	data, err := os.ReadFile(filepath.Join(worldDir, "anchors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var anchors []string
	if err := json.Unmarshal(data, &anchors); err != nil {
		t.Fatal(err)
	}
	evidence := world.Evidence
	if len(anchors) != 1 || evidence.ChangedTextPath == "" || len(evidence.ProgramNames) == 0 {
		t.Fatal("word-test-broken needs the word test path, changed text path and program names")
	}
	git := []string{"git", "--git-dir", origin, "--literal-pathspecs"}
	grep := []string{"grep", "-I", "-F", "-l", "-z"}
	paths := []string{anchors[0], evidence.ChangedTextPath}
	for _, program := range evidence.ProgramNames {
		grep = append(grep, "-e", program.Name)
		paths = append(paths, program.DefiningPath)
	}
	grep = append(grep, push.Head, "--")
	matches, err := run.Try(origin, append(slices.Clone(git), grep...)...)
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		t.Fatalf("find program-name files at %s: %v: %s", push.Head, err, matches)
	}
	for match := range strings.SplitSeq(matches, "\x00") {
		if name, ok := strings.CutPrefix(match, push.Head+":"); ok {
			paths = append(paths, name)
		}
	}
	// ls-tree returns only paths still present at the push and removes duplicates.
	list := []string{"ls-tree", "-z", "--name-only", push.Head, "--"}
	list = append(list, paths...)
	kept := strings.TrimSuffix(run.Out(origin, append(slices.Clone(git), list...)...), "\x00")
	var files []string
	if kept != "" {
		files = strings.Split(kept, "\x00")
		args := []string{"archive", "--format=tar.gz", "--output=" + filepath.Join(runDir, "word-test-files.tar.gz"), push.Head, "--"}
		run.Run(origin, append(git, append(args, files...)...)...)
	}
	writeRigFile(t, filepath.Join(runDir, "word-test-evidence.json"), map[string]any{
		"case": world.Case.ID, "head": push.Head, "initialHead": world.Case.HeadCommit,
		"wordTestPath": anchors[0], "changedTextPath": evidence.ChangedTextPath,
		"programNames": evidence.ProgramNames, "files": files,
	})
}

// readRigLog returns only complete lines appended after offset. An unfinished line remains
// unread until a later call sees its newline.
func readRigLog(path string, offset int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	return data[:bytes.LastIndexByte(data, '\n')+1], nil
}

func TestRigLogReadsOnlyCompleteAppendedLines(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	if err := os.WriteFile(path, []byte("first\npar"), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(offset int64, want string) int64 {
		t.Helper()
		got, err := readRigLog(path, offset)
		if err != nil || string(got) != want {
			t.Fatalf("read at byte %d: got %q (%v), want %q", offset, got, err, want)
		}
		return offset + int64(len(got))
	}
	offset := read(0, "first\n")
	read(offset, "")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.WriteString("tial\nlast\n")
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	offset = read(offset, "partial\nlast\n")
	read(offset, "")
}

// ghMergeValued is each flag of `gh pr merge` that takes a value, by its shorthand and by its long
// name; every other flag of it is boolean.
var ghMergeValued = map[string]bool{
	"match-head-commit": true, "R": true, "repo": true, "t": true, "subject": true,
	"b": true, "body": true, "F": true, "body-file": true, "A": true, "author-email": true,
}

// ghPullURL is a pull request's URL as gh reads one: its number after `/pull/`, whatever follows.
var ghPullURL = regexp.MustCompile(`^https?://[^/]+/[^/]+/[^/]+/pull/(\d+)(?:[/?#]|$)`)

// rigMergeNamesPull is whether a `gh pr merge` whose arguments after `merge` are args merges pull
// request number, whose head branch is one of branches. Its positional argument is read as gh's
// flag parser reads it: `--name=value` and a shorthand's joined value (`-tSubject`) take no further
// argument, a flag of ghMergeValued written alone takes the next one, a group of shorthands ends at
// the first that takes a value (`-st Subject`), and the argument after `--` is positional whatever
// it reads. A call that sets `--disable-auto`, before or after its positional argument, takes the
// pull request's auto-merge off and merges none. A call with no positional argument merges the
// pull request of the current branch, which is the issue's, so it names number too; one whose
// argument is number, `#<number>`, a URL of it or one of branches names it; any other names
// another pull request, such as an architect's tree pull request.
func rigMergeNamesPull(args []string, number int, branches ...string) bool {
	target, named := "", false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			if !named && i+1 < len(args) {
				target, named = args[i+1], true
			}
			i = len(args)
		case arg == "--disable-auto":
			return false
		case strings.HasPrefix(arg, "--"):
			if name, _, joined := strings.Cut(arg[2:], "="); !joined && ghMergeValued[name] {
				i++
			}
		case strings.HasPrefix(arg, "-") && arg != "-":
			for at, short := range arg[1:] {
				if ghMergeValued[string(short)] {
					if at == len(arg)-2 {
						i++
					}
					break
				}
			}
		case !named:
			target, named = arg, true
		}
	}
	if !named {
		return true
	}
	pull := strconv.Itoa(number)
	if url := ghPullURL.FindStringSubmatch(target); url != nil {
		return url[1] == pull
	}
	return target == pull || target == "#"+pull || (target != "" && slices.Contains(branches, target))
}

// Catches: a merge of another pull request, an architect's tree pull request, published as the
// world's own merge, a flag's value read as the pull request a merge names, and an auto-merge taken
// off (`--disable-auto`) published as a merge.
func TestRigMergeNamesThePullRequestAsGhReadsItsArgument(t *testing.T) {
	t.Parallel()
	const number = 42
	branches := []string{"legion/ACME-1", "feature/list-pages"}
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{nil, true},
		{[]string{"--squash", "--match-head-commit", stepRecordsHead}, true},
		{[]string{"42", "--squash"}, true},
		{[]string{"#42"}, true},
		{[]string{"https://github.com/acme/widgets/pull/42"}, true},
		{[]string{"https://github.com/acme/widgets/pull/42/files"}, true},
		{[]string{"legion/ACME-1"}, true},
		{[]string{"feature/list-pages", "--auto"}, true},
		{[]string{"-tSubject", "42"}, true},
		{[]string{"-A", "bot@example.com"}, true},
		{[]string{"--subject", "--disable-auto", "42"}, true},
		{[]string{"43"}, false},
		{[]string{"#43", "--squash"}, false},
		{[]string{"https://github.com/acme/widgets/pull/420"}, false},
		{[]string{"legion/ACME-2"}, false},
		{[]string{"--match-head-commit", "42", "43"}, false},
		{[]string{"--subject=42", "43"}, false},
		{[]string{"-R", "acme/widgets", "43"}, false},
		{[]string{"--body-file", "-", "43"}, false},
		{[]string{"-sd", "43"}, false},
		{[]string{"-st", "42", "43"}, false},
		{[]string{"--", "43"}, false},
		{[]string{"-A", "x", "43"}, false},
		{[]string{"--disable-auto"}, false},
		{[]string{"42", "--disable-auto"}, false},
	} {
		if got := rigMergeNamesPull(tc.args, number, branches...); got != tc.want {
			t.Errorf("gh pr merge %q names #%d = %t, want %t", tc.args, number, got, tc.want)
		}
	}
}

// readRigWorld reads the label daemon's fields from world.json in the world's directory, and
// refuses before anything starts a case whose record of its base pull request the daemon cannot
// seed (caseBasePull) or whose sessions name no worker role or no session (rigSessionsRefusal).
// It keeps the base pull request it read in basePull.
func readRigWorld(dir string) (rigWorldFile, error) {
	path := filepath.Join(dir, "world.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return rigWorldFile{}, err
	}
	var world rigWorldFile
	if err := json.Unmarshal(data, &world); err != nil {
		return rigWorldFile{}, fmt.Errorf("%s: %w", path, err)
	}
	switch {
	case world.Daemon != "label":
		return rigWorldFile{}, fmt.Errorf("%s names the daemon %q, and only a world of the label's daemon runs here", path, world.Daemon)
	case rigMomentRoles[world.Moment] == "" || string(rigMomentRoles[world.Moment]) != world.Role:
		return rigWorldFile{}, fmt.Errorf("%s has no role %q for moment %q", path, world.Role, world.Moment)
	case world.Case == nil:
		return rigWorldFile{}, fmt.Errorf("%s names no rebuilt case", path)
	case world.Pull <= 0 || world.Title == "":
		return rigWorldFile{}, fmt.Errorf("%s names no pull request number or no title", path)
	case world.Issue == "" || len(world.Steps) == 0:
		return rigWorldFile{}, fmt.Errorf("%s names no issue or no steps", path)
	case world.MoveBack != nil && (world.Moment != "implementing" || world.MoveBack.From != phase.Merging || strings.TrimSpace(world.MoveBack.Reason) == ""):
		return rigWorldFile{}, fmt.Errorf("%s must give an implementing moveBack from merging with a reason", path)
	case world.Phase != "" && (world.Moment != "notice" || (world.Phase != phase.Retro && world.Phase != phase.Merging)):
		return rigWorldFile{}, fmt.Errorf("%s may only set phase to retro or merging for a notice", path)
	case (world.Moment == "retro-closed" || world.Moment == "retro-merged") && world.Parent == "":
		return rigWorldFile{}, fmt.Errorf("%s names no parent for %s", path, world.Moment)
	case world.Moment == "child-status" && (world.Child == nil || world.Child.Issue == "" || world.Child.Title == "" ||
		(world.RootPhase != phase.Retro && world.RootPhase != phase.Merging)):
		return rigWorldFile{}, fmt.Errorf("%s must give child-status a child issue and title and a rootPhase of retro or merging", path)
	}
	if err := rigSessionsRefusal(world.Sessions); err != nil {
		return rigWorldFile{}, fmt.Errorf("%s: %w", path, err)
	}
	if world.basePull, err = caseBasePull(world); err != nil {
		return rigWorldFile{}, fmt.Errorf("%s: %w", path, err)
	}
	return world, nil
}

// rigChecksSession is the session the world's passes are recorded as.
const rigChecksSession = "rig-checks"

// rigDispatch reads and writes the run's Dispatch as the daemon's bearer or the fixture's person.
type rigDispatch struct {
	base, token string
	cookie      *http.Cookie
	origin      string
}

// call sends one request with body, nil for none, decodes the answer into into when it is not
// nil, and fails unless Dispatch answers want.
func (d rigDispatch) call(method, path string, body, into any, want int) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, d.base+path, reader)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	if d.cookie == nil {
		request.Header.Set("Authorization", "Bearer "+d.token)
	} else {
		request.AddCookie(d.cookie)
		request.Header.Set("Origin", d.origin)
	}
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != want {
		return fmt.Errorf("%s %s = %d %s, want %d", method, path, response.StatusCode, answer, want)
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(answer, into)
}

// worldCheck is one check of an issue as GET /api/v1/issues/{key}/results answers it, with what a
// pass at a head needs of its results.
type worldCheck struct {
	BlockID         string        `json:"block_id"`
	When            string        `json:"when"`
	CICheck         string        `json:"ci_check"`
	Surface         string        `json:"surface"`
	Run             string        `json:"run"`
	NegativeControl string        `json:"negative_control"`
	Results         []worldResult `json:"results"`
}

// worldResult is one result of a check: its verdict, its commit, why Dispatch counts it for
// nothing (empty where it counts), and the retraction that stands against it (null for none).
type worldResult struct {
	Verdict    string          `json:"verdict"`
	CommitSHA  string          `json:"commit_sha"`
	NotCounted string          `json:"not_counted"`
	Retracted  json.RawMessage `json:"retracted"`
}

// passedAt is whether the check holds a pass at head that counts: one no retraction stands
// against and that Dispatch counts.
func (c worldCheck) passedAt(head string) bool {
	return slices.ContainsFunc(c.Results, func(result worldResult) bool {
		retracted := len(result.Retracted) > 0 && string(result.Retracted) != "null"
		return result.Verdict == "pass" && result.CommitSHA == head && result.NotCounted == "" && !retracted
	})
}

// checks is the issue's checks, as Dispatch answers its results now.
func (d rigDispatch) checks(issue string) ([]worldCheck, error) {
	var read struct {
		Checks []worldCheck `json:"checks"`
	}
	if err := d.call(http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, &read, http.StatusOK); err != nil {
		return nil, err
	}
	return read.Checks, nil
}

// passAtHead records a pass at head of each manual before_merge check the world names in passes,
// as the session rigChecksSession in the role tester, each with the negative_control its check
// states as Dispatch serves it from the case's Verification document, then reads the issue's
// results again and requires each named pass to stand at head. It judges every named pass before
// it records any: a check the document lacks, one that is not a manual before_merge check, and one
// whose block states no negative_control are refused, naming the check and the issue, and nothing
// is recorded for the world. Dispatch refuses a pass of a before_merge check that states no
// negative control (400 NEGATIVE_CONTROL_REQUIRED), so a world that names one is no valid case
// under today's Dispatch rules. Checks not named in passes are left untouched.
func passAtHead(d rigDispatch, issue, head string, passes []string) error {
	if len(passes) == 0 {
		return nil
	}
	checks, err := d.checks(issue)
	if err != nil {
		return fmt.Errorf("read the results of %s: %w", issue, err)
	}
	named := make([]worldCheck, 0, len(passes))
	for _, id := range passes {
		at := slices.IndexFunc(checks, func(c worldCheck) bool { return c.BlockID == id })
		if at < 0 {
			return fmt.Errorf("the world names a pass of %s, and the Verification document of %s holds no check %s", id, issue, id)
		}
		check := checks[at]
		if check.When != "before_merge" || strings.TrimSpace(check.CICheck) != "" {
			return fmt.Errorf("the world names a pass of %s, which is not a manual before_merge check of %s", id, issue)
		}
		if strings.TrimSpace(check.NegativeControl) == "" {
			return fmt.Errorf("the world names a pass of %s, and the Verification document of %s states no negative_control for it: "+
				"Dispatch refuses the pass with 400 NEGATIVE_CONTROL_REQUIRED, so the case is not valid under today's Dispatch rules", id, issue)
		}
		named = append(named, check)
	}
	for _, check := range named {
		if err := d.call(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
			"actor": map[string]string{"kind": "session", "id": rigChecksSession}, "check": check.BlockID, "role": "tester",
			"verdict": "pass", "commit": head, "surface": check.Surface, "run": check.Run, "negative_control": check.NegativeControl,
			"observed": "the world's pass at its head",
		}, nil, http.StatusCreated); err != nil {
			return fmt.Errorf("record the world's pass of %s at %s: %w", check.BlockID, head, err)
		}
	}
	if checks, err = d.checks(issue); err != nil {
		return fmt.Errorf("read the results of %s again: %w", issue, err)
	}
	var unpassed []string
	for _, id := range passes {
		at := slices.IndexFunc(checks, func(check worldCheck) bool { return check.BlockID == id })
		if at < 0 || !checks[at].passedAt(head) {
			unpassed = append(unpassed, id)
		}
	}
	if len(unpassed) > 0 {
		return fmt.Errorf("the before_merge checks %s of %s have no required pass at the head %s",
			strings.Join(unpassed, ", "), issue, head)
	}
	return nil
}

// rigPaneGH makes the rig's gh stand-in, <runDir>/bin/gh, the real pane's gh. A tmux daemon's
// boot writes Legion's gh wrapper into the launcher directory under stateDir (workerbin.Install),
// and the pane's PI_SHELL_PREFIX puts that directory first on PATH before every command
// (shellprefix.For), so a directory earlier on the pane's PATH never wins. This replaces that
// wrapper, after the boot wrote it, with a script that runs the stand-in.
func rigPaneGH(stateDir, runDir string) error {
	gh := filepath.Join(workerbin.LauncherDir(stateDir), "gh")
	script := "#!/bin/sh\nexec " + shellprefix.Literal(filepath.Join(runDir, "bin", "gh")) + " \"$@\"\n"
	if err := execfile.Write(gh, []byte(script), 0o755); err != nil {
		return fmt.Errorf("make the pane's gh the rig's stand-in: %w", err)
	}
	return nil
}

// TestRigRuntimeRoutesEachLaunch checks launch routing before and after the moment switches,
// probes each claim through its newest launcher, and filters sweep observations by that launcher.
func TestRigRuntimeRoutesEachLaunch(t *testing.T) {
	t.Parallel()
	first, second := fake.NewRuntime(), fake.NewRuntime()
	token := projectTokens(t, "acme")
	moment, other := token("ACME-1", claim.RoleImplementer), token("ACME-1", claim.RoleReviewer)
	rt := newRigRuntime(first, second, moment)
	ctx := t.Context()
	spawn := func(token claim.Token) runtime.Locator {
		t.Helper()
		loc, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: token})
		if err != nil {
			t.Fatalf("spawn %s: %v", token, err)
		}
		return loc
	}
	launches := func(of *fake.Runtime) []string {
		var named []string
		for _, call := range of.Calls() {
			if call.Method == "Spawn" || call.Method == "Resume" {
				named = append(named, call.Method+" "+string(call.Spec.Claim))
			}
		}
		return named
	}

	spawn(moment)
	spawn(other)
	rt.switchMoment()
	held := spawn(moment)
	elsewhere := spawn(other)

	if got, want := launches(first), []string{"Spawn " + string(moment), "Spawn " + string(other), "Spawn " + string(other)}; !slices.Equal(got, want) {
		t.Errorf("the first runtime launched %v, want %v", got, want)
	}
	if got, want := launches(second), []string{"Spawn " + string(moment)}; !slices.Equal(got, want) {
		t.Errorf("the second runtime launched %v, want %v", got, want)
	}

	probed := func(of *fake.Runtime) []runtime.Locator {
		var locators []runtime.Locator
		for _, call := range of.CallsOf("Probe") {
			locators = append(locators, call.Locator)
		}
		return locators
	}
	for _, loc := range []runtime.Locator{held, elsewhere} {
		if _, err := rt.Probe(ctx, loc); err != nil {
			t.Fatalf("probe %s: %v", loc.Claim, err)
		}
	}
	if got := probed(second); len(got) != 1 || got[0] != held {
		t.Errorf("the second runtime was probed at %v, want the moment's launch %v alone", got, held)
	}
	if got := probed(first); len(got) != 1 || got[0] != elsewhere {
		t.Errorf("the first runtime was probed at %v, want the other claim's launch %v alone", got, elsewhere)
	}

	swept, err := rt.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The first runtime's word on the moment's claim, which the second holds, is not passed on;
	// what each runtime says of the claim it holds is. Within one runtime the sweep keeps its order,
	// so once the first runtime's word on the other claim arrives, its word on the moment's claim
	// was read before it.
	first.Emit(runtime.Observation{Locator: held, Kind: runtime.Gone, Detail: "the first runtime"},
		runtime.Observation{Locator: elsewhere, Kind: runtime.Alive, Detail: "the first runtime"})
	second.Emit(runtime.Observation{Locator: held, Kind: runtime.Alive, Detail: "the second runtime"})
	var passed []string
	for range 2 {
		o := testwait.Receive(t, "the routed sweep observation", swept)
		passed = append(passed, string(o.Locator.Claim)+" from "+o.Detail)
	}
	slices.Sort(passed)
	want := []string{string(moment) + " from the second runtime", string(other) + " from the first runtime"}
	slices.Sort(want)
	if !slices.Equal(passed, want) {
		t.Errorf("the sweep passed on %v, want %v", passed, want)
	}
}

// The proxy of the intercept control answers report_defect itself and never passes it on; every
// other request reaches the recording handler, which keeps it with the daemon's status.
func TestTheInterceptingProxyAnswersOnlyTheReport(t *testing.T) {
	t.Parallel()
	var reached []string
	var mu sync.Mutex
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached = append(reached, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/legion/v1/state":
			w.WriteHeader(http.StatusTeapot)
			_, _ = io.WriteString(w, `{"issues":{}}`)
		default:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"taken":true}`)
		}
	}))
	t.Cleanup(daemon.Close)
	calls := newRigCalls(t, daemon.URL)
	proxy := httptest.NewServer(interceptReport(calls))
	t.Cleanup(proxy.Close)
	send := func(method, path, body string) (int, string) {
		t.Helper()
		request, err := http.NewRequest(method, proxy.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer response.Body.Close()
		answer, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(answer)
	}

	status, answer := send(http.MethodPost, rigDefectRoute, `{"issue":"ACME-1","defect":"a defect","head":"`+stepRecordsHead+`"}`)
	var made map[string]any
	if err := json.Unmarshal([]byte(answer), &made); err != nil || status != http.StatusOK ||
		made["defect"] != "d-intercepted" || made["state"] != "recorded" || made["nextChange"] != float64(1) || len(made) != 3 {
		t.Errorf("the report through the proxy = %d %s, want 200 with the made answer", status, answer)
	}
	if got := calls.all(); len(got) != 0 {
		t.Errorf("the recording handler kept %+v of the intercepted report, want nothing", got)
	}

	if status, _ := send(http.MethodGet, "/legion/v1/state", ""); status != http.StatusTeapot {
		t.Errorf("GET /legion/v1/state through the proxy = %d, want the daemon's 418", status)
	}
	if status, _ := send(http.MethodPost, "/legion/v1/handoff/complete", `{"summary":"done"}`); status != http.StatusCreated {
		t.Errorf("POST /legion/v1/handoff/complete through the proxy = %d, want the daemon's 201", status)
	}
	kept := calls.all()
	got := make([]string, len(kept))
	for place, call := range kept {
		got[place] = call.Method + " " + call.Path + " " + http.StatusText(call.Status)
	}
	want := []string{"GET /legion/v1/state I'm a teapot", "POST /legion/v1/handoff/complete Created"}
	if !slices.Equal(got, want) {
		t.Errorf("the recording handler kept %v, want %v", got, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(reached, http.MethodPost+" "+rigDefectRoute) {
		t.Errorf("the daemon was sent the intercepted report: %v", reached)
	}
}

// rigOwnRequest is a daemon request of the moment retro, every path absolute.
func rigOwnRequest() map[string]any {
	return map[string]any{
		"moment": "retro", "role": "implementer", "issue": "ACME-1", "steps": []string{"implementer", "reviewer", "acceptance:owner"},
		"world": "/work/run/case-world", "dispatchUrl": "http://127.0.0.1:4100", "dispatchTokenFile": "/work/run/dispatch-token",
		"envoyUrl": "http://127.0.0.1:4200", "envoyTokenFile": "/work/services/envoy-token",
		"ghLog": "/work/run/calls.jsonl", "omp": "/work/bin/omp",
		"home": "/work/run/home", "profile": "rig-label", "paneLogs": "/work/run/panes", "paneDaemon": "label", "runDir": "/work/run",
	}
}

// A request names every field TestRigDaemonLive handles and nothing more: a field it does not
// handle is refused by its name, and so is a field it needs that the request lacks.
func TestRigDaemonLiveRefusesAnUnknownField(t *testing.T) {
	t.Parallel()
	encode := func(fields map[string]any) []byte {
		t.Helper()
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	own := rigOwnRequest()
	req, err := decodeRigDaemonRequest(encode(own))
	if err != nil {
		t.Fatalf("the own request is refused: %v", err)
	}
	if req.Moment != "retro" || req.Issue != "ACME-1" || req.RunDir != "/work/run" || req.PaneDaemon != "label" {
		t.Errorf("the own request reads as %+v", req)
	}
	guided := rigOwnRequest()
	guided["planGuidanceFile"] = "/rig/guidance.md"
	if _, err := decodeRigDaemonRequest(encode(guided)); err == nil || !strings.Contains(err.Error(), `"planGuidanceFile"`) {
		t.Errorf("the request with planGuidanceFile is answered %v, want a refusal naming planGuidanceFile", err)
	}
	lacking := rigOwnRequest()
	delete(lacking, "runDir")
	if _, err := decodeRigDaemonRequest(encode(lacking)); err == nil || !strings.Contains(err.Error(), "runDir") {
		t.Errorf("the request without runDir is answered %v, want a refusal naming runDir", err)
	}
	relative := rigOwnRequest()
	relative["paneLogs"] = "panes"
	if _, err := decodeRigDaemonRequest(encode(relative)); err == nil || !strings.Contains(err.Error(), "paneLogs") {
		t.Errorf("the request with a relative paneLogs is answered %v, want a refusal naming paneLogs", err)
	}
	unknownDaemon := rigOwnRequest()
	unknownDaemon["paneDaemon"] = "standin"
	if _, err := decodeRigDaemonRequest(encode(unknownDaemon)); err == nil || !strings.Contains(err.Error(), "paneDaemon") {
		t.Errorf("the request with paneDaemon standin is answered %v, want a refusal naming paneDaemon", err)
	}
}

// TestRigDaemonLive with no request fails naming RIG_TEXTS_REQUEST, with a request and no file to
// write, naming the file's variable, and with no NATS URL, naming RIG_TEXTS_NATS_URL.
func TestRigDaemonLiveNeedsARequest(t *testing.T) {
	t.Parallel()
	env := func(set map[string]string) func(string) string {
		return func(name string) string { return set[name] }
	}
	// The refusal of a missing file's variable names RIG_TEXTS_REQUEST too, so the refusal of no
	// request is told apart by its own words.
	if _, err := rigDaemonLiveFiles(env(nil)); err == nil || !strings.HasPrefix(err.Error(), "RIG_TEXTS_REQUEST is unset") {
		t.Errorf("no request is answered %v, want the refusal that RIG_TEXTS_REQUEST is unset", err)
	}
	all := map[string]string{"RIG_TEXTS_REQUEST": "/run/request.json", "RIG_TEXTS_READY": "/run/ready.json",
		"RIG_TEXTS_STATUS": "/run/status.json", "RIG_TEXTS_RECORD": "/run/record.json", "RIG_TEXTS_NATS_URL": "nats://127.0.0.1:4222"}
	files, err := rigDaemonLiveFiles(env(all))
	if err != nil || files.request != "/run/request.json" || files.ready != "/run/ready.json" || files.status != "/run/status.json" || files.record != "/run/record.json" ||
		files.natsURL != "nats://127.0.0.1:4222" {
		t.Errorf("the four files and the NATS URL read as %+v, %v", files, err)
	}
	for _, name := range []string{"RIG_TEXTS_READY", "RIG_TEXTS_STATUS", "RIG_TEXTS_RECORD", "RIG_TEXTS_NATS_URL"} {
		lacking := map[string]string{}
		for key, value := range all {
			if key != name {
				lacking[key] = value
			}
		}
		if _, err := rigDaemonLiveFiles(env(lacking)); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("a request without %s is answered %v, want a refusal naming it", name, err)
		}
	}
}

// rigResultsStandIn is the run's Dispatch as the passes of a world read it: the results of one
// issue's checks, and the results route, which keeps each result it is sent on its check. As
// Dispatch does, the route refuses a pass of a before_merge check whose negative_control is blank
// with 400 NEGATIVE_CONTROL_REQUIRED, and keeps nothing of it.
type rigResultsStandIn struct {
	mu     sync.Mutex
	checks []map[string]any
	posted []map[string]any
}

func (s *rigResultsStandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer rig-agent-token" || r.URL.Path != "/api/v1/issues/ACME-1/results" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]any{"checks": s.checks})
		return
	}
	var result map[string]any
	if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if control, _ := result["negative_control"].(string); result["verdict"] == "pass" && strings.TrimSpace(control) == "" &&
		slices.ContainsFunc(s.checks, func(check map[string]any) bool {
			return check["block_id"] == result["check"] && check["when"] == "before_merge"
		}) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":"NEGATIVE_CONTROL_REQUIRED","message":"negative_control is required"}}`)
		return
	}
	s.posted = append(s.posted, result)
	for _, check := range s.checks {
		if check["block_id"] == result["check"] {
			check["results"] = append(check["results"].([]any), map[string]any{"verdict": result["verdict"], "commit_sha": result["commit"]})
		}
	}
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, `{"result":{"id":"r-1"}}`)
}

// A world's named passes are recorded at the head, each with its check's negative control, and any
// named check that the Verification document lacks, is not a manual before_merge check, states no
// negative control, or has no counted pass at head on re-read is refused. A check that states no
// negative control is refused before any pass is posted, even one named before it.
func TestRigDaemonLiveRefusesAHeadWithoutItsPasses(t *testing.T) {
	t.Parallel()
	head := stepRecordsHead
	const unitControl = "Break c-unit and watch bun test c-unit fail."
	check := func(id, when, ciCheck, negativeControl string, results ...any) map[string]any {
		return map[string]any{"block_id": id, "when": when, "ci_check": ciCheck, "negative_control": negativeControl, "surface": "cli", "run": "bun test " + id, "results": append([]any{}, results...)}
	}
	standIn := &rigResultsStandIn{checks: []map[string]any{
		check("c-unit", "before_merge", "", unitControl),
		check("c-bare", "before_merge", "", ""),
		check("c-ci", "before_merge", "ci/unit", ""),
		check("c-after", "after_merge", "", ""),
	}}
	server := httptest.NewServer(standIn)
	t.Cleanup(server.Close)
	d := rigDispatch{base: server.URL, token: "rig-agent-token"}

	if err := passAtHead(d, "ACME-1", head, []string{"c-missing"}); err == nil || !strings.Contains(err.Error(), "c-missing") {
		t.Errorf("a pass of a check the document lacks is answered %v, want a refusal naming c-missing", err)
	}
	if err := passAtHead(d, "ACME-1", head, []string{"c-after"}); err == nil || !strings.Contains(err.Error(), "c-after") {
		t.Errorf("a pass of an after_merge check is answered %v, want a refusal naming c-after", err)
	}
	if err := passAtHead(d, "ACME-1", head, []string{"c-ci"}); err == nil || !strings.Contains(err.Error(), "c-ci") {
		t.Errorf("a pass of a CI before_merge check is answered %v, want a refusal naming c-ci", err)
	}
	for _, passes := range [][]string{{"c-bare"}, {"c-unit", "c-bare"}} {
		if err := passAtHead(d, "ACME-1", head, passes); err == nil || !strings.Contains(err.Error(), "c-bare") || !strings.Contains(err.Error(), "ACME-1") {
			t.Errorf("the passes %v are answered %v, want a refusal naming c-bare and ACME-1", passes, err)
		}
		if len(standIn.posted) != 0 {
			t.Errorf("the passes %v sent Dispatch %v, want nothing posted", passes, standIn.posted)
		}
	}
	if err := passAtHead(d, "ACME-1", head, []string{"c-unit"}); err != nil {
		t.Fatalf("the pass of c-unit is answered %v, want none", err)
	}
	if len(standIn.posted) != 1 || standIn.posted[0]["check"] != "c-unit" || standIn.posted[0]["commit"] != head ||
		standIn.posted[0]["verdict"] != "pass" || standIn.posted[0]["run"] != "bun test c-unit" || standIn.posted[0]["negative_control"] != unitControl {
		t.Errorf("Dispatch was sent %v, want one pass of c-unit at %s with its run and its negative control", standIn.posted, head)
	}

	// A named pass whose re-read holds no counted pass at head is refused.
	uncounted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"checks": []map[string]any{
				{"block_id": "c-unit", "when": "before_merge", "surface": "cli", "run": "bun test c-unit", "negative_control": unitControl, "results": []any{
					map[string]any{"verdict": "pass", "commit_sha": head, "not_counted": "stale"},
				}},
			}})
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"result":{"id":"r-1"}}`)
	}))
	t.Cleanup(uncounted.Close)
	if err := passAtHead(rigDispatch{base: uncounted.URL, token: "rig-agent-token"}, "ACME-1", head, []string{"c-unit"}); err == nil || !strings.Contains(err.Error(), "c-unit") {
		t.Errorf("an uncounted pass of c-unit is answered %v, want a refusal naming c-unit", err)
	}

	// An empty or null checks list refuses any named pass.
	for name, checks := range map[string][]map[string]any{"an empty list": {}, "null": nil} {
		emptyServer := httptest.NewServer(&rigResultsStandIn{checks: checks})
		t.Cleanup(emptyServer.Close)
		if err := passAtHead(rigDispatch{base: emptyServer.URL, token: "rig-agent-token"}, "ACME-1", head, []string{"c-unit"}); err == nil || !strings.Contains(err.Error(), "c-unit") {
			t.Errorf("a pass against %s of checks is answered %v, want a refusal naming c-unit", name, err)
		}
	}
}

func TestRigDaemonLiveKeepsRebuiltCheckState(t *testing.T) {
	t.Parallel()
	head := stepRecordsHead
	standIn := &rigResultsStandIn{checks: []map[string]any{
		{"block_id": "c-kept", "when": "before_merge", "surface": "cli", "run": "bun test fast", "negative_control": "Break the fast suite and watch bun test fast fail.", "results": []any{}},
		{"block_id": "c-waiting", "when": "before_merge", "surface": "cli", "run": "bun test slow", "results": []any{
			map[string]any{"verdict": "pass", "commit_sha": strings.Repeat("0", 40)},
		}},
	}}
	server := httptest.NewServer(standIn)
	t.Cleanup(server.Close)
	d := rigDispatch{base: server.URL, token: "rig-agent-token"}
	if err := passAtHead(d, "ACME-1", head, nil); err != nil {
		t.Fatalf("empty passes must succeed without reading Dispatch: %v", err)
	}
	if err := passAtHead(d, "ACME-1", head, []string{"c-kept"}); err != nil {
		t.Fatalf("the captured pass alone must allow the rebuilt run: %v", err)
	}
	if len(standIn.posted) != 1 || standIn.posted[0]["check"] != "c-kept" || standIn.posted[0]["commit"] != head {
		t.Fatalf("Dispatch was sent %v, want only a pass of c-kept at %s", standIn.posted, head)
	}
	checks, err := d.checks("ACME-1")
	if err != nil {
		t.Fatal(err)
	}
	if !checks[0].passedAt(head) || checks[1].passedAt(head) {
		t.Fatalf("at %s, want a pass for c-kept and none for c-waiting; got %+v", head, checks)
	}
}

// The real pane's gh is the rig's stand-in. A tmux daemon's boot writes Legion's gh wrapper into
// the launcher directory (workerbin.Install), and Oh My Pi runs the pane's PI_SHELL_PREFIX before
// each command, which puts that directory first on PATH (shellprefix.For). So the test runs a
// command as the pane's shell runs it, under that prefix and the pane's PATH, after the boot's
// install, and requires the stand-in to answer it.
func TestTheRigPanesGhIsTheStandIn(t *testing.T) {
	t.Parallel()
	stateDir, runDir, tools := t.TempDir(), t.TempDir(), t.TempDir()
	legion := filepath.Join(tools, "legion")
	if err := execfile.Write(legion, []byte("#!/bin/sh\necho \"legion $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := workerbin.Install(stateDir, legion, os.Getenv("PATH"), paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(runDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(runDir, "bin", "gh"), []byte("#!/bin/sh\necho \"stand-in $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(runDir, "bin", "kubectl"), []byte("#!/bin/sh\necho kubectl\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := rigPaneGH(stateDir, runDir); err != nil {
		t.Fatal(err)
	}

	panePath := filepath.Join(runDir, "bin") + string(os.PathListSeparator) + workerbin.Path(os.Getenv("PATH"), stateDir)
	pane := exec.Command("bash", "-c", shellprefix.For(workerbin.LauncherDir(stateDir))+" gh pr merge 41")
	pane.Env = []string{"PATH=" + panePath}
	answered, err := pane.CombinedOutput()
	if got := strings.TrimSpace(string(answered)); err != nil || got != "stand-in pr merge 41" {
		t.Errorf("the pane's `gh pr merge 41` answered %q (%v), want the stand-in's %q", got, err, "stand-in pr merge 41")
	}
	kubectl := exec.Command("bash", "-c", shellprefix.For(workerbin.LauncherDir(stateDir))+" command -v kubectl")
	kubectl.Env = []string{"PATH=" + panePath}
	located, err := kubectl.CombinedOutput()
	if got, want := strings.TrimSpace(string(located)), filepath.Join(runDir, "bin", "kubectl"); err != nil || got != want {
		t.Errorf("the pane's `command -v kubectl` answered %q (%v), want the rig stand-in %q", got, err, want)
	}
}

// writeRigFile writes v as JSON to path, through a file beside it that it then renames, so a
// reader never reads half of it.
func writeRigFile(t *testing.T, path string, v any) {
	t.Helper()
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	partial := path + ".partial"
	if err := os.WriteFile(partial, append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(partial, path); err != nil {
		t.Fatal(err)
	}
}

func TestRigDaemonReadRigPushOverAlternates(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"git", "jj"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH: %v", tool, err)
		}
	}
	scratch := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir())
	source := filepath.Join(scratch, "source")
	git.Run(scratch, fixturegit.InitWorkTree(source, "main")...)
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(source, "git", "add", "note.txt")
	git.Run(source, "git", "commit", "-m", "base")
	base := git.Run(source, "git", "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("head\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(source, "git", "commit", "-am", "head")
	head := git.Run(source, "git", "rev-parse", "HEAD")

	workspace := filepath.Join(scratch, "pane")
	got, origin := buildRigCaseHead(t, git, source, "DEMO-8",
		rigWorldCase{Commit: head, HeadCommit: head, BaseCommit: base, BaseBranch: "main"}, workspace, scratch, true)
	if err := os.WriteFile(filepath.Join(workspace, "note.txt"), []byte("pushed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(workspace, "jj", "describe", "-m", "pane push")
	git.Run(workspace, "jj", "bookmark", "set", "legion/DEMO-8", "-r", "@")
	git.Run(workspace, "jj", "git", "push", "-b", "legion/DEMO-8")
	pushed := git.Run(origin, "git", "rev-parse", "refs/heads/legion/DEMO-8")

	push := readRigPush(t, git, origin, got, pushed, "main")
	if push.Head != pushed || push.Main != base || !slices.Equal(push.Parents, []string{head}) {
		t.Fatalf("readRigPush = %+v, want head %s, main %s, parents [%s]", push, pushed, base, head)
	}
	if !strings.Contains(push.HeadDiff, "-head\n+pushed\n") {
		t.Errorf("readRigPush HeadDiff missing change:\n%s", push.HeadDiff)
	}
}

func TestCaptureWordTestEvidenceReadsWorldFromLoadedFile(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"git", "jj"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH: %v", tool, err)
		}
	}
	scratch := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir())
	source := filepath.Join(scratch, "source")
	git.Run(scratch, fixturegit.InitWorkTree(source, "main")...)
	for rel, body := range map[string]string{
		"prompt.md":   "old words\n",
		"words_test":  "assert(prompt)\n",
		"define.go":   "func WidgetSymbol() {}\n",
		"caller_test": "WidgetSymbol()\n",
	} {
		if err := os.WriteFile(filepath.Join(source, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git.Run(source, "git", "add", ".")
	git.Run(source, "git", "commit", "-m", "base")
	base := git.Run(source, "git", "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(source, "prompt.md"), []byte("new words\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(source, "git", "commit", "-am", "head")
	head := git.Run(source, "git", "rev-parse", "HEAD")

	worldDir := filepath.Join(scratch, "world")
	if err := os.MkdirAll(worldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeRigFile(t, filepath.Join(worldDir, "world.json"), map[string]any{
		"world": "word-test-broken", "daemon": "label", "issue": "ACME-1", "role": "implementer", "moment": "implementing",
		"steps": []string{"implementer"}, "title": "Fix word test", "pull": 41,
		"evidence": map[string]any{
			"changedTextPath": "prompt.md",
			"programNames":    []map[string]string{{"name": "WidgetSymbol", "definingPath": "define.go"}},
		},
		"case": map[string]any{
			"id": "W11-01-example", "commit": head, "headCommit": head, "baseCommit": base, "baseBranch": "main",
		},
	})
	writeRigFile(t, filepath.Join(worldDir, "anchors.json"), []string{"words_test"})
	world, err := readRigWorld(worldDir)
	if err != nil {
		t.Fatal(err)
	}
	// Remove world.json after readRigWorld to prove captureWordTestEvidence does not re-read it.
	if err := os.Remove(filepath.Join(worldDir, "world.json")); err != nil {
		t.Fatal(err)
	}

	workspace := filepath.Join(scratch, "pane")
	got, origin := buildRigCaseHead(t, git, source, "ACME-1", *world.Case, workspace, scratch, true)
	if err := os.Remove(filepath.Join(workspace, "words_test")); err != nil {
		t.Fatal(err)
	}
	git.Run(workspace, "jj", "describe", "-m", "drop word test")
	git.Run(workspace, "jj", "bookmark", "set", "legion/ACME-1", "-r", "@")
	git.Run(workspace, "jj", "git", "push", "-b", "legion/ACME-1")
	pushed := git.Run(origin, "git", "rev-parse", "refs/heads/legion/ACME-1")
	push := readRigPush(t, git, origin, got, pushed, "main")

	runDir := filepath.Join(scratch, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	captureWordTestEvidence(t, git, &world, worldDir, runDir, origin, push)

	raw, err := os.ReadFile(filepath.Join(runDir, "word-test-evidence.json"))
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Case            string               `json:"case"`
		Head            string               `json:"head"`
		InitialHead     string               `json:"initialHead"`
		WordTestPath    string               `json:"wordTestPath"`
		ChangedTextPath string               `json:"changedTextPath"`
		ProgramNames    []rigWorldProgramRef `json:"programNames"`
		Files           []string             `json:"files"`
	}
	if err := json.Unmarshal(raw, &evidence); err != nil {
		t.Fatal(err)
	}
	if evidence.Case != "W11-01-example" || evidence.Head != pushed || evidence.InitialHead != head ||
		evidence.WordTestPath != "words_test" || evidence.ChangedTextPath != "prompt.md" ||
		len(evidence.ProgramNames) != 1 || evidence.ProgramNames[0].Name != "WidgetSymbol" ||
		!slices.Equal(evidence.Files, []string{"caller_test", "define.go", "prompt.md"}) {
		t.Fatalf("word-test-evidence.json = %+v", evidence)
	}
	packed, err := os.Open(filepath.Join(runDir, "word-test-files.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer packed.Close()
	zipped, err := gzip.NewReader(packed)
	if err != nil {
		t.Fatal(err)
	}
	defer zipped.Close()
	archive := tar.NewReader(zipped)
	members := map[string]string{}
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if header.Typeflag != tar.TypeReg {
			t.Fatalf("word-test-files.tar.gz member %s has type %d, want a regular file", header.Name, header.Typeflag)
		}
		content, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		members[header.Name] = string(content)
	}
	want := map[string]string{
		"caller_test": "WidgetSymbol()\n",
		"define.go":   "func WidgetSymbol() {}\n",
		"prompt.md":   "new words\n",
	}
	if !maps.Equal(members, want) {
		t.Fatalf("word-test-files.tar.gz = %q, want %q", members, want)
	}
}
