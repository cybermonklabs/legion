package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

// The parts of TestRigDaemonLive (rig_daemon_live_test.go) that need no Oh My Pi, in a file with
// no build tag: the runtime that routes each launch by its claim (rigRuntime), the intercept
// control's proxy (interceptReport), the request and its files (decodeRigDaemonRequest,
// rigDaemonLiveFiles), the world's file (readRigWorld) and the passes the world's head needs
// before a pane launches (passAtHead).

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
	// BrokerURL is the run's secrets broker (rig.sh's e2e/fake-broker.ts), where the daemon trades
	// its machine identity for its own Dispatch token, and which the run's Dispatch reads it back at.
	BrokerURL      string `json:"brokerUrl"`
	EnvoyURL       string `json:"envoyUrl"`
	EnvoyTokenFile string `json:"envoyTokenFile"`
	GHLog          string `json:"ghLog"`
	Omp            string `json:"omp"`
	Home           string `json:"home"`
	Profile        string `json:"profile"`
	PaneLogs       string `json:"paneLogs"`
	PaneDaemon     string `json:"paneDaemon"`
	RunDir         string `json:"runDir"`
}

// rigMomentRoles is the role the real pane runs at each moment of transfer.
var rigMomentRoles = map[string]claim.Role{
	"retro": claim.RoleImplementer, "merging": claim.RoleMerger, "notice": claim.RoleArchitect,
	"accepting": claim.RoleArchitect, "implementing": claim.RoleImplementer, "reviewing": claim.RoleReviewer,
	"retro-closed": claim.RoleImplementer, "retro-merged": claim.RoleImplementer, "child-status": claim.RoleArchitect,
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
		{"dispatchTokenFile", req.DispatchTokenFile}, {"brokerUrl", req.BrokerURL}, {"envoyUrl", req.EnvoyURL}, {"envoyTokenFile", req.EnvoyTokenFile},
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
// mergeable pushed head as the fake reviewer, and merge only at the latest pushed head.
type rigWorldFile struct {
	World        string           `json:"world"`
	Daemon       string           `json:"daemon"`
	Issue        string           `json:"issue"`
	Role         string           `json:"role"`
	Moment       string           `json:"moment"`
	Phase        phase.Phase      `json:"phase"`
	Steps        []string         `json:"steps"`
	Title        string           `json:"title"`
	Repository   string           `json:"repository"`
	Pull         int              `json:"pull"`
	Passes       []string         `json:"passes"`
	MergeForward bool             `json:"mergeForward"`
	Parent       string           `json:"parent"`
	RootIssue    string           `json:"rootIssue"`
	RootPhase    phase.Phase      `json:"rootPhase"`
	Child        *rigWorldChild   `json:"child"`
	MoveBack     *rigMoveBack     `json:"moveBack"`
	MergeHolds   bool             `json:"mergeHolds"`
	Evidence     rigWorldEvidence `json:"evidence"`
	Case         *rigWorldCase    `json:"case"`
	// basePull is the case's base pull request as readRigWorld read it (caseBasePull), nil where
	// the case records none or the world was not read through readRigWorld.
	basePull *record.PullRequest `json:"-"`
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

// readRigWorld reads the label daemon's fields from world.json in the world's directory, and
// refuses a case whose record of its base pull request the daemon cannot seed (caseBasePull)
// before anything starts. It keeps the base pull request it read in basePull.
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
