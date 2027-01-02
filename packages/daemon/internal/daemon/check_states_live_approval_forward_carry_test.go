//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/testgo"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

// The case group approval-forward-carry: on acme/legion, Dispatch verification counts at a new head
// of a Legion pull request the attestations and the architect's acceptance of an earlier head only
// where the real conflict worker answers that merges of main alone lead there, and counts a check's
// pass at the new head only where an agent recorded its carry. Its document is
// scripts/e2e/docs/check-states/approval-forward-carry.md.
const (
	statesCarryGroup     = "approval-forward-carry"
	statesCarryRepo      = "acme/legion"
	statesCarryContested = "carry/contested.txt"
	statesCarryCutEnv    = "CHECK_STATES_CUT_MERGE_COMMIT"
	// statesCarryNoChange is the reason an agent gives for each carry that spec R41 asks of it at a
	// new head, before it reads the run there.
	statesCarryNoChange = "no change since H1 reaches an input of this check"
	// The conflict worker at #7549's merge answers with no base_merges_only key, and the one a day
	// before it with no conflict_merges list.
	statesCarryWorkerNoBaseMerges = "89493d705a1e72927e50315e787e43960f7f2f08"
	statesCarryWorkerNoConflicts  = "a28e45060da25a728d72016f478d9ae1c6783778"
	statesCarryPassTitle          = "Checks, attestations and acceptance stand at this commit"
)

var statesCarryReadiness = []string{"absent", "held", "ready"}

var statesCarryRows = []string{"carry-clean", "carry-resolved-conflict", "edited-merge", "three-parents",
	"merge-needs-a-record", "agent-pass", "base-merges-absent", "old-worker", "retro-push", "worker-unread"}

// statesCarryAcceptanceNamespace is the namespace of a person's acceptance id in Dispatch
// (workflowstore.AcceptanceNamespace): the version 5 uuid of "dispatch-acceptance" in the OID
// namespace.
var statesCarryAcceptanceNamespace = uuid.MustParse("defc261e-1c99-5eb3-8b55-0df00d117e45")

// statesCarryNumbers numbers the pull requests of the carry cases, above the numbers the other
// window cases take.
var statesCarryNumbers = 1200

// statesCarryCIJob is the CI job k3 names. It is not the window's job ci: Dispatch reads a check
// of ci from the CI-results workflow's per-check results, which this rig does not write, and reads
// a check of any other job from the listener's record of that job's check run.
const statesCarryCIJob = "carry-unit"

func init() {
	registerStatesCase(statesCase{
		Name: statesCarryGroup, Order: 40, Bound: 220 * time.Minute, Project: "ACME", Repo: statesCarryRepo,
		Stack: []string{statesMergeWindowStack, statesWriterStack},
		Run:   (*statesProof).approvalForwardCarry,
	})
}

// statesCarryRig drives the carry rows on acme/legion. Each run files an issue of its own whose
// pull request is Legion's by its branch, with a plan of steps whose tasks a and b the review step
// of task r attests and whose task accept holds the architect's acceptance. The daemon's records go
// through Dispatch's routes under the daemon's own credential, an agent's results through the
// dispatch CLI, and GitHub's through signed webhook deliveries and the window's stand-in.
type statesCarryRig struct {
	*statesProof
	w          *rankWindow
	daemon     *dispatch.HTTPClient
	raw        *http.Client
	agent      cliShell
	cli        string
	ciRuns     int64
	mainMoves  int
	attempts   int64
	holder     *statesCarryPull
	oldWorkers map[string]string
}

type statesCarryPull struct {
	readiness  string
	issue      string
	number     int
	branch     string
	title      string
	heads      []string
	reviewer   string
	acceptance string
	closed     bool
}

func (p *statesCarryPull) head() string { return p.heads[len(p.heads)-1] }

func (p *statesCarryPull) session(role string) string {
	return "carry-" + role + "-" + strings.ToLower(p.issue)
}

type statesCarryRecord struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Commit  string `json:"commit"`
	Source  string `json:"source"`
	Detail  string `json:"detail"`
	Carried *struct {
		From   string `json:"from"`
		Answer string `json:"answer"`
	} `json:"carried"`
}

type statesCarryDecision struct {
	Repo     string              `json:"repo"`
	Number   int                 `json:"number"`
	Head     string              `json:"head"`
	Issue    *string             `json:"issue"`
	Revision int64               `json:"revision"`
	Pass     bool                `json:"pass"`
	LegionPR bool                `json:"legion_pr"`
	Counted  []statesCarryRecord `json:"counted"`
	Missing  []struct {
		Kind   string `json:"kind"`
		Detail string `json:"detail"`
	} `json:"missing"`
}

// statesCarryWant is one record a decision must count: kind and id, the commit it is at, and the
// earlier commit and answer it is carried by, both empty for a record at the head.
type statesCarryWant struct {
	kind, id, commit, from, answer string
}

// statesCarryMiss is one item a decision must list as missing: its kind, a prefix of its detail,
// and words its detail must hold.
type statesCarryMiss struct {
	kind, prefix, holds string
}

func newStatesCarryRig(r *statesProof) *statesCarryRig {
	w := r.windows[statesCarryRepo]
	if w == nil {
		r.t.Fatalf("the carry cases need the stack part %s", statesMergeWindowStack)
	}
	root := proofCheckoutRoot(r.t)
	if info, err := os.Stat(filepath.Join(root, "node_modules")); err != nil || !info.IsDir() {
		r.t.Fatalf("run bun install at %s before running the carry cases: the agent's dispatch CLI needs its node_modules", root)
	}
	ctx := r.t.Context()
	cfg := config.Config{Project: r.cfg.Project, DispatchURL: r.dispatch.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		r.t.Fatalf("authenticate the daemon to scratch Dispatch: %v", err)
	}
	c := &statesCarryRig{statesProof: r, w: w, daemon: daemonDispatchClient(cfg, transport, "", quietLogger()),
		raw: &http.Client{Transport: transport, Timeout: 30 * time.Second}, cli: dispatchCLI(root),
		ciRuns: 5_000_000, oldWorkers: map[string]string{}}
	c.agent = cliShell{t: r.t, dir: r.t.TempDir(), session: "carry-agent-session", base: r.dispatch.base, token: c.mint()}
	return c
}

func (r *statesProof) approvalForwardCarry() {
	started := time.Now()
	fmt.Printf("== %s\n", statesCarryGroup)
	c := newStatesCarryRig(r)
	failed := len(r.failed)
	r.row("k3-form", c.k3Form)
	r.row("holder", c.openHolder)
	defer c.close(c.holder)
	rows := map[string]func(string){
		"carry-clean":             c.carryClean,
		"carry-resolved-conflict": func(readiness string) { c.baseMerge("carry-resolved-conflict", readiness, true, c.conflictMerge) },
		"edited-merge":            func(readiness string) { c.baseMerge("edited-merge", readiness, false, c.editedMerge) },
		"three-parents":           c.threeParents,
		"merge-needs-a-record":    c.mergeNeedsARecord,
		"agent-pass":              c.agentPass,
		"base-merges-absent":      c.baseMergesAbsent,
		"old-worker":              c.oldWorker,
		"retro-push":              c.retroPush,
		"worker-unread":           c.workerUnread,
	}
	for _, name := range statesCarryRows {
		for _, readiness := range statesCarryReadiness {
			r.row(name+"/"+readiness, func() { c.freshBudget(); rows[name](readiness) })
		}
	}
	needed := []statesCarryNeeded{
		{row: "needed-task-own-pr", runner: "t2", onOwn: map[string]bool{"t2/test.1": true, "t2/r.1": true}, pass: true},
		{row: "needed-task-own-pr/third-task", runner: "t3", onOwn: map[string]bool{"t2/test.1": true, "t2/r.1": true},
			missing: []string{"t2/test.1", "t2/r.1"}},
		{row: "own-task-other-pr", runner: "t1", onOwn: map[string]bool{"t1/test.1": true}, missing: []string{"t1/test.1"}},
	}
	for _, n := range needed {
		for _, readiness := range statesCarryReadiness {
			n.readiness = readiness
			r.row(n.row+"/"+readiness, func() { c.freshBudget(); c.neededTask(n) })
		}
	}
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesCarryGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesCarryGroup, int(time.Since(started).Seconds()))
}

// k3Form reads which form of agent-pass's k3 sentence this head takes. The pre-cut form, the one
// this case builds, holds at a head that holds no merge commit of the cut pull request; the cut's
// form needs a seed Dispatch built at the revision the cut pins, which this case does not start.
func (c *statesCarryRig) k3Form() {
	cut := os.Getenv(statesCarryCutEnv)
	if cut == "" {
		c.note("k3 form: pre-cut; %s names no cut pull request's merge commit, so no head under test can hold the cut, and k3 is a CI check that no carry takes", statesCarryCutEnv)
		return
	}
	root := proofCheckoutRoot(c.t)
	shallow := c.gitAt(root, "rev-parse", "--is-shallow-repository")
	if shallow == "true" {
		c.gitAt(root, "fetch", "--quiet", "--unshallow")
		shallow = c.gitAt(root, "rev-parse", "--is-shallow-repository")
	}
	if shallow != "false" {
		c.fail("complete-history", "git rev-parse --is-shallow-repository answers %q at %s, want false", shallow, root)
	}
	head := c.gitAt(root, "rev-parse", "HEAD")
	err := exec.Command("git", "-C", root, "merge-base", "--is-ancestor", cut, "HEAD").Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		c.fail("cut-form", "the head %s holds the cut's merge commit %s; its k3 takes the cut's form, which needs a seed Dispatch this case does not start", head, cut)
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		c.note("k3 form: pre-cut; git merge-base --is-ancestor %s %s exits 1 in a checkout with complete history", cut, head)
	default:
		c.fail("cut-reading", "git merge-base --is-ancestor %s %s: %v; only exit 0 or 1 is an answer", cut, head, err)
	}
}

func (c *statesCarryRig) gitAt(dir string, args ...string) string {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		c.fail("git", "git %s at %s: %v: %s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// openHolder opens the pull request that holds the held runs: an issue filed before every run's
// issue, so it ranks above each, not Legion's, whose change writes the file each held run writes
// too, and which the window passes.
func (c *statesCarryRig) openHolder() {
	key := c.createIssue("Carry holder: a ranked pull request whose change holds the held runs")
	statesCarryNumbers++
	p := &statesCarryPull{readiness: "ready", issue: key, number: statesCarryNumbers, branch: "members/" + strings.ToLower(key),
		title: key + ": the holder"}
	p.heads = []string{c.w.commit(c.w.base, key+": holder", map[string]string{statesCarryContested: "holder\n"})}
	c.putWindow(p)
	c.github.pull(c.pull(p))
	c.pullEvent("opened", p, "")
	c.review(p)
	c.awaitHead(p)
	c.record(p, "k1", "pass", p.head())
	c.assigneeAccept(p)
	c.ci(p, "success")
	c.holder = p
	c.awaitReadiness(p)
	c.note("holder #%d of %s at %.12s: ranked first, passed by the window", p.number, key, p.head())
}

// open files an issue whose Verification document holds the manual check k1 and the CI check k3,
// opens its design gate, writes its plan, opens its Legion pull request at H1 with files added to
// the run's own file (and the contested file where the window holds it), and records at H1 what
// each row starts with: k1's pass, k3's CI success, the implementer's run naming the pull request,
// the reviewer's attestations of tasks a and b, and the architect's acceptance. It waits until
// the decision at H1 passes with every record at H1 and the writer's run there reads success.
func (c *statesCarryRig) open(row, readiness string, files func(key string) map[string]string) *statesCarryPull {
	key := c.createIssue(fmt.Sprintf("Carry %s with the window's readiness %s", row, readiness))
	ctx := c.t.Context()
	open := true
	if err := c.daemon.PutDesignGates(ctx, key, nil, &open); err != nil {
		c.fail("design-gate", "open the design gate of %s: %v", key, err)
	}
	// A task with no needs must send [] and not null: the decider reads a null as needs the plan
	// does not record, and misses the task's attestations for it.
	needs := func(tasks ...string) *[]string { list := append([]string{}, tasks...); return &list }
	attesters := func(tasks ...dispatch.PlanAttester) *[]dispatch.PlanAttester {
		list := append([]dispatch.PlanAttester{}, tasks...)
		return &list
	}
	reviewer := dispatch.PlanAttester{Task: "r", Place: 1}
	plan := dispatch.PlanWrite{Generation: 1, Source: "default", Tasks: []dispatch.PlanTask{
		{ID: "a", Steps: []string{"implementer"}, Needs: needs("b"), Attesters: attesters(reviewer)},
		{ID: "b", Steps: []string{"implementer"}, Needs: needs(), Attesters: attesters(reviewer)},
		{ID: "r", Steps: []string{"reviewer"}, Needs: needs("a", "b"), Attesters: attesters()},
		{ID: "accept", Steps: []string{"architect"}, Needs: needs("r"), Attesters: attesters()},
	}}
	if err := c.daemon.PutPlan(ctx, key, uuid.NewString(), plan); err != nil {
		c.fail("plan", "write the plan of %s: %v", key, err)
	}
	statesCarryNumbers++
	p := &statesCarryPull{readiness: readiness, issue: key, number: statesCarryNumbers, branch: "legion/" + key,
		title: key + ": carry " + row}
	added := map[string]string{"carry/" + key + ".txt": "h1\n"}
	if files != nil {
		maps.Copy(added, files(key))
	}
	if readiness == "held" {
		if c.holder == nil {
			c.fail("holder", "the row holder did not open the holder, so no run can be held")
		}
		added[statesCarryContested] = key + "\n"
	}
	p.heads = []string{c.w.commit(c.w.base, key+": H1", added)}
	if readiness != "absent" {
		c.putWindow(p)
	}
	c.github.pull(c.pull(p))
	c.pullEvent("opened", p, "")
	if readiness != "absent" {
		c.review(p)
	}
	c.awaitHead(p)
	c.daemonStep(p, uuid.NewString(), "a", "implementer", "implementation", "")
	c.attest(p)
	c.accept(p)
	c.record(p, "k1", "pass", p.head())
	c.ci(p, "success")
	c.awaitReadiness(p)
	h1 := p.head()
	d := c.await("h1-pass", p, true, nil, append(c.evidence(p, h1, "", ""),
		statesCarryWant{"check", "k1", h1, "", ""}, statesCarryWant{"check", "k3", h1, "", ""}))
	c.awaitRun("h1-run", p, d)
	if readiness == "absent" {
		if runs := c.w.github.created(h1); len(runs) > 0 {
			c.fail("no-readiness", "the window ran at H1 %.12s of #%d, which its stand-in does not hold: %s", h1, p.number, statesCarryRuns(runs))
		}
	}
	c.note("%s/%s: #%d of %s at H1 %.12s passes with every record at H1", row, readiness, p.number, key, h1)
	return p
}

func (c *statesCarryRig) createIssue(title string) string {
	var created struct {
		Key      string `json:"key"`
		Assignee string `json:"assignee"`
	}
	status, answer := c.asUser(http.MethodPost, "/api/v1/issues", map[string]any{
		"project": c.cfg.Project, "title": title, "repo": statesCarryRepo, "force": true, "assignee": handoffRecordsUser,
	})
	if status != http.StatusCreated || json.Unmarshal(answer, &created) != nil || created.Key == "" || created.Assignee != handoffRecordsUser {
		c.fail("issue", "create %q: %d %s, want 201 with a key and the assignee %s", title, status, answer, handoffRecordsUser)
	}
	if status, answer := c.asUser(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]string{"status": "in_progress"}); status != http.StatusOK {
		c.fail("issue", "start %s: %d %s", created.Key, status, answer)
	}
	checks := statesDoneCheck("k1", "before_merge", "", "") + statesDoneCheck("k3", "before_merge", "", statesCarryCIJob)
	status, answer = c.asUser(http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts",
		map[string]string{"name": "verification.md", "content": "# Verification\n\n" + checks})
	if status != http.StatusCreated {
		c.fail("issue", "post the Verification document of %s: %d %s", created.Key, status, answer)
	}
	return created.Key
}

// asUser sends a request as the person handoffRecordsUser, the issues' assignee, through the
// sign-in header Dispatch's front sets.
func (c *statesCarryRig) asUser(method, path string, body any) (int, []byte) {
	var reader *bytes.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	} else {
		reader = bytes.NewReader(nil)
	}
	request, err := http.NewRequest(method, c.dispatch.base+path, reader)
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	return c.dispatch.do(request)
}

// asDaemon sends a request under the daemon's credential, for a route the daemon's client has no
// method for.
func (c *statesCarryRig) asDaemon(method, path string, body any) (int, []byte) {
	encoded, err := json.Marshal(body)
	if err != nil {
		c.t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(c.t.Context(), method, c.dispatch.base+path, bytes.NewReader(encoded))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.raw.Do(request)
	if err != nil {
		c.fail("daemon-request", "%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	var answer bytes.Buffer
	_, _ = answer.ReadFrom(response.Body)
	return response.StatusCode, answer.Bytes()
}

func (c *statesCarryRig) mint() string {
	status, answer := c.asUser(http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "carry", "scopes": []string{"person"}})
	var reply struct {
		Token string `json:"token"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &reply) != nil || reply.Token == "" {
		c.t.Fatalf("mint the agent's token for %s: %d %s", handoffRecordsUser, status, answer)
	}
	return reply.Token
}

// repository is acme/legion's repository object in a delivery, with the id its stand-in answers
// GET /repos/acme/legion with: Dispatch credits a pull request to an issue only for a repository id
// a project recorded.
func (c *statesCarryRig) repository() map[string]any {
	repository := statesRepository(statesCarryRepo)
	c.w.github.mu.Lock()
	repository["id"] = c.w.github.repoID
	c.w.github.mu.Unlock()
	return repository
}

func (c *statesCarryRig) pull(p *statesCarryPull) statesPull {
	pull := statesPull{number: p.number, repo: statesCarryRepo, head: p.head(), branch: p.branch, title: p.title,
		body: statesClaim(p.issue), updatedAt: time.Now()}
	if p.closed {
		pull.state = "closed"
	}
	return pull
}

// pullEvent posts a signed pull_request delivery of p at its head with action; a synchronize names
// before, the head it moves from. Where p's readiness is absent the pull request is a draft: the
// merge bot's window judges every open pull request that is not a draft, approved or not, so a
// draft is the one open pull request at whose head the window writes no state.
func (c *statesCarryRig) pullEvent(action string, p *statesCarryPull, before string) {
	repository := c.repository()
	pull := statesPullObject(c.pull(p))
	pull["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	pull["base"] = map[string]any{"ref": "main", "repo": repository}
	pull["head"] = map[string]any{"ref": p.branch, "sha": p.head(), "repo": repository}
	pull["draft"] = p.readiness == "absent"
	body := map[string]any{"action": action, "number": p.number, "pull_request": pull,
		"repository": repository, "sender": map[string]any{"login": "check-states-author", "type": "User"}}
	if action == "synchronize" {
		body["before"], body["after"] = before, p.head()
	}
	c.listener.post("pull_request", body)
}

// putWindow places p at its head among the window stand-in's open pull requests, approved there.
func (c *statesCarryRig) putWindow(p *statesCarryPull) {
	c.w.github.put(rankWindowPull{Number: p.number, Head: p.head(), HeadRef: p.branch, BaseRef: "main", Title: p.title,
		Body: statesClaim(p.issue), ApprovedAt: time.Now()})
}

func (c *statesCarryRig) review(p *statesCarryPull) {
	pull := statesPullObject(c.pull(p))
	pull["base"] = map[string]any{"ref": "main", "repo": c.repository()}
	pull["head"] = map[string]any{"ref": p.branch, "sha": p.head(), "repo": c.repository()}
	c.listener.post("pull_request_review", map[string]any{
		"action": "submitted", "repository": c.repository(), "pull_request": pull,
		"review": map[string]any{"id": int64(p.number)*1000 + int64(len(p.heads)), "state": "approved", "commit_id": p.head(),
			"submitted_at": time.Now().UTC().Format(time.RFC3339Nano), "user": map[string]any{"login": "alice", "type": "User"}},
		"sender": map[string]any{"login": "alice", "type": "User"},
	})
}

func (c *statesCarryRig) awaitHead(p *statesCarryPull) {
	c.appWait("pull-head", func() (bool, string) {
		var state, stored, key string
		err := c.dispatchDB.QueryRow(c.t.Context(), `select state, head_sha, coalesce(issue_key, '')
			from pull_request_heads where lower(repo) = lower($1) and number = $2`, statesCarryRepo, p.number).Scan(&state, &stored, &key)
		return err == nil && state == "open" && stored == p.head() && key == p.issue,
			fmt.Sprintf("Dispatch stores #%d as %q at %q for %q (%v), want open at %.12s for %s", p.number, state, stored, key, err, p.head(), p.issue)
	})
}

// advance moves p to head: the stand-ins take the new head and GitHub's synchronize delivery names
// the head it moved from.
func (c *statesCarryRig) advance(p *statesCarryPull, head string) {
	before := p.head()
	p.heads = append(p.heads, head)
	c.github.pull(c.pull(p))
	if p.readiness != "absent" {
		c.putWindow(p)
	}
	c.pullEvent("synchronize", p, before)
	if p.readiness != "absent" {
		c.review(p)
	}
	c.awaitHead(p)
}

func (c *statesCarryRig) close(p *statesCarryPull) {
	if p == nil || p.closed {
		return
	}
	p.closed = true
	c.w.github.mu.Lock()
	delete(c.w.github.pulls, p.number)
	c.w.github.mu.Unlock()
	c.github.pull(c.pull(p))
	c.pullEvent("closed", p, "")
}

// daemonStep writes a run of the plan's generation 1 under the daemon's credential that names p's
// pull request.
func (c *statesCarryRig) daemonStep(p *statesCarryPull, id, task, role, kind, session string) {
	now, passed := time.Now(), "passed"
	write := dispatch.StepWrite{Task: task, Step: 1, Kind: "step", Role: role, Type: kind, Generation: 1,
		StartedAt: &now, EndedAt: &now, Result: &passed,
		StepPullRequest: &dispatch.StepPullRequest{Repo: statesCarryRepo, Number: p.number}}
	if session != "" {
		write.Session = &session
	}
	if err := c.daemon.PutStep(c.t.Context(), p.issue, id, write); err != nil {
		c.fail("daemon-step", "write the %s run of task %s for #%d on %s: %v", role, task, p.number, p.issue, err)
	}
}

// attest writes a reviewer run of task r naming the pull request, and its passing attestations of
// tasks a and b at p's head.
func (c *statesCarryRig) attest(p *statesCarryPull) {
	step := uuid.NewString()
	c.daemonStep(p, step, "r", "reviewer", "review", p.session("reviewer"))
	for _, task := range []string{"a", "b"} {
		c.attestPull(p.issue, p.number, p.head(), task, "r", step)
	}
	p.reviewer = step
}

// accept writes the architect's acceptance of p's head: a daemon run of task accept, role
// acceptance, naming the pull request, acting through the architect's session, whose end commit is
// the head.
func (c *statesCarryRig) accept(p *statesCarryPull) {
	id, now, passed, session := uuid.NewString(), time.Now(), "passed", p.session("architect")
	write := dispatch.StepWrite{Task: "accept", Step: 1, Kind: "step", Role: "acceptance", Type: "review", Generation: 1,
		Session: &session, StartedAt: &now, EndedAt: &now, Result: &passed,
		StepPullRequest: &dispatch.StepPullRequest{Repo: statesCarryRepo, Number: p.number}}
	ctx := c.t.Context()
	if err := c.daemon.PutStep(ctx, p.issue, id, write); err != nil {
		c.fail("acceptance", "write the acceptance of #%d on %s: %v", p.number, p.issue, err)
	}
	if err := c.daemon.PutStepCommits(ctx, p.issue, id, write, dispatch.StepCommits{EndCommit: p.head()}); err != nil {
		c.fail("acceptance", "write the accepted head %.12s of #%d: %v", p.head(), p.number, err)
	}
	p.acceptance = id
}

// assigneeAccept records the assignee's acceptance of a pull request that is not Legion's.
func (c *statesCarryRig) assigneeAccept(p *statesCarryPull) {
	id := uuid.NewSHA1(statesCarryAcceptanceNamespace, fmt.Appendf(nil, "%s/%s/%d/%s", p.issue, statesCarryRepo, p.number, p.head())).String()
	now := time.Now().UTC().Format(time.RFC3339)
	status, answer := c.asUser(http.MethodPut, "/api/v2/issues/"+p.issue+"/steps/"+id, map[string]any{
		"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1,
		"started_at": now, "ended_at": now, "result": "passed",
		"repo": statesCarryRepo, "pull_request": p.number, "end_commit": p.head(),
	})
	if status != http.StatusOK {
		c.fail("assignee-acceptance", "record the acceptance of #%d at %.12s: %d %s", p.number, p.head(), status, answer)
	}
	p.acceptance = id
}

func (c *statesCarryRig) dispatchCLI(args ...string) (string, int) {
	out, code := c.agent.bun(nil, c.cli, args...)
	return string(out.stdout) + string(out.stderr), code
}

// record runs a check and records its verdict at commit as the agent does, through dispatch result.
func (c *statesCarryRig) record(p *statesCarryPull, check, verdict, commit string) {
	out, code := c.dispatchCLI("result", "--issue", p.issue, "--check", check, "--verdict", verdict, "--commit", commit,
		"--surface", "cli", "--run", "check "+check, "--observed", "observed "+verdict, "--negative-control", "a broken check fails")
	if code != 0 {
		c.fail("record", "dispatch result --check %s --verdict %s at %.12s of %s exited %d: %s", check, verdict, commit, p.issue, code, out)
	}
}

// carry records, as the agent that decides under spec R41, the carry of check's pass from an
// earlier head to p's head.
func (c *statesCarryRig) carry(p *statesCarryPull, check, from, reason string) {
	out, code := c.dispatchCLI("result", "--issue", p.issue, "--check", check, "--commit", p.head(), "--carried-from", from, "--reason", reason)
	if code != 0 {
		c.fail("carry", "dispatch result --check %s --carried-from %.12s at %.12s of %s exited %d: %s", check, from, p.head(), p.issue, code, out)
	}
}

// ci posts CI's completed runs at p's head, each with its check run, workflow run and suite: the
// window's required job and the job k3 names.
func (c *statesCarryRig) ci(p *statesCarryPull, conclusion string) {
	for _, name := range []string{statesWindowCIJob, statesCarryCIJob} {
		c.ciRuns++
		now := time.Now()
		run := statesRun{id: c.ciRuns, name: name, status: "completed", conclusion: conclusion, startedAt: now, completedAt: now}
		pull := c.pull(p)
		repository := c.repository()
		check := checkRunHook("completed", pull, pull.head, run)
		check["repository"] = repository
		job := fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", statesCarryRepo, run.workflowRunID(), run.id)
		check["check_run"].(map[string]any)["html_url"] = job
		check["check_run"].(map[string]any)["details_url"] = job
		c.listener.post("check_run", check)
		workflow := workflowRunHook(pull, pull.head, run)
		workflow["repository"] = repository
		workflowRun := workflow["workflow_run"].(map[string]any)
		workflowRun["repository"], workflowRun["head_repository"] = repository, repository
		workflowRun["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d", statesCarryRepo, run.workflowRunID())
		c.listener.post("workflow_run", workflow)
		suite := checkSuiteHook(pull, pull.head, run)
		suite["repository"] = repository
		suite["check_suite"].(map[string]any)["repository"] = repository
		c.listener.post("check_suite", suite)
		if name == statesWindowCIJob {
			// The merge bot reads a pull request's own ci from GitHub's runs and jobs, not from
			// the deliveries.
			c.github.holds(p.head(), run)
		}
	}
}

// awaitReadiness waits for the window's state at p's head that p.readiness names: a success where
// it is ready, a hold by the holder where it is held, and nothing where it is absent.
func (c *statesCarryRig) awaitReadiness(p *statesCarryPull) {
	head := p.head()
	switch p.readiness {
	case "ready":
		c.appWait("window-ready", func() (bool, string) {
			runs := c.w.github.created(head)
			return slices.ContainsFunc(runs, func(run rankCheckRun) bool { return run.Conclusion == "success" }),
				fmt.Sprintf("the window's runs at %.12s of #%d: %s, want a success", head, p.number, statesCarryRuns(runs))
		})
	case "held":
		holder := "#" + strconv.Itoa(c.holder.number)
		c.appWait("window-held", func() (bool, string) {
			runs := c.w.github.created(head)
			return slices.ContainsFunc(runs, func(run rankCheckRun) bool {
					return strings.HasPrefix(run.Title, "Held by ") && strings.Contains(run.Title, holder)
				}),
				fmt.Sprintf("the window's runs at %.12s of #%d: %s, want one held by %s", head, p.number, statesCarryRuns(runs), holder)
		})
	}
}

func statesCarryRuns(runs []rankCheckRun) string {
	if len(runs) == 0 {
		return "none"
	}
	words := make([]string, 0, len(runs))
	for _, run := range runs {
		words = append(words, fmt.Sprintf("%d %s %q", run.ID, run.Conclusion, run.Title))
	}
	return strings.Join(words, "; ")
}

// moveMain pushes a commit to main that adds files and a file of its own, delivers GitHub's push of
// it, and waits until Dispatch reads main there as the base of a carry: the worker takes a merge as
// a merge of the base only where the merged commit is in that base.
func (c *statesCarryRig) moveMain(label string, files map[string]string) string {
	before := c.w.base
	c.mainMoves++
	added := map[string]string{fmt.Sprintf("main/%d.txt", c.mainMoves): label + "\n"}
	maps.Copy(added, files)
	moved := c.w.commit(before, "main: "+label, added)
	c.w.git.Run(c.w.work, "git", "push", "--quiet", "origin", moved+":refs/heads/main")
	c.w.base = moved
	c.w.github.mu.Lock()
	c.w.github.base = moved
	c.w.github.mu.Unlock()
	names := slices.Sorted(maps.Keys(added))
	repository := c.repository()
	repository["pushed_at"] = time.Now().Unix()
	person := map[string]any{"name": "Delivery rank", "email": "rank@example.test"}
	commit := map[string]any{"id": moved, "message": "main: " + label, "timestamp": time.Now().UTC().Format(time.RFC3339),
		"added": names, "removed": []string{}, "modified": []string{}, "author": person, "committer": person}
	c.listener.post("push", map[string]any{"ref": "refs/heads/main", "before": before, "after": moved,
		"created": false, "deleted": false, "forced": false, "commits": []any{commit}, "head_commit": commit,
		"repository": repository, "pusher": person, "sender": map[string]any{"login": "check-states-author", "type": "User"}})
	c.appWait("main-base", func() (bool, string) {
		var base string
		err := c.dispatchDB.QueryRow(c.t.Context(), `select coalesce(workflow_task_readiness_base_tip('main', tip.sha, tip.observed_at,
				r.default_branch, coalesce(r.base_sha, ''), greatest(r.read_at, r.base_moved_at)), '')
			from merge_window_repositories r
			left join workflow_task_readiness_base_tips tip on tip.repo = r.repo and tip.base_ref = 'main'
			where r.repo = lower($1)`, statesCarryRepo).Scan(&base)
		return err == nil && base == moved, fmt.Sprintf("Dispatch reads main of %s at %q (%v), want %.12s", statesCarryRepo, base, err, moved)
	})
	return moved
}

func (c *statesCarryRig) push(head string) {
	c.w.git.Run(c.w.work, "git", "push", "--quiet", "origin", head+":refs/fixture/"+head)
}

// cleanMerge merges main at base into from with a merge commit whose tree is the tree that git
// merge-tree --write-tree writes of its parents, and pushes it unless pushed is false.
func (c *statesCarryRig) cleanMerge(from, base string, pushed bool) string {
	w := c.w
	w.git.Run(w.work, "git", "checkout", "--quiet", "--detach", from)
	w.git.Run(w.work, "git", "merge", "--quiet", "--no-ff", "--no-edit", base)
	head := w.git.Run(w.work, "git", "rev-parse", "HEAD")
	if tree, remerged := w.git.Run(w.work, "git", "rev-parse", head+"^{tree}"), w.git.Run(w.work, "git", "merge-tree", "--write-tree", from, base); tree != remerged {
		c.fail("clean-merge", "the merge %.12s has the tree %s, not %s, the tree git merge-tree writes of its parents", head, tree, remerged)
	}
	if pushed {
		c.push(head)
	}
	return head
}

// conflictMerge merges main at base into from where both change the run's shared file, and
// resolves the conflict.
func (c *statesCarryRig) conflictMerge(p *statesCarryPull, from, base string) string {
	w := c.w
	w.git.Run(w.work, "git", "checkout", "--quiet", "--detach", from)
	if out, err := w.git.Try(w.work, "git", "merge", "--no-ff", "--no-edit", base); err == nil {
		c.fail("conflict-merge", "merging %.12s into %.12s did not conflict: %s", base, from, out)
	}
	c.writeFile(statesCarryShared(p.issue), "resolved\n")
	w.git.Run(w.work, "git", "add", "-A")
	w.git.Run(w.work, "git", "commit", "--quiet", "--no-edit")
	head := w.git.Run(w.work, "git", "rev-parse", "HEAD")
	if _, err := w.git.Try(w.work, "git", "merge-tree", "--write-tree", from, base); err == nil {
		c.fail("conflict-merge", "git merge-tree of the parents of %.12s merges them cleanly", head)
	}
	c.push(head)
	return head
}

// editedMerge merges main at base into from cleanly and adds an edit to the merge commit, so its
// parents' clean re-merge writes another tree.
func (c *statesCarryRig) editedMerge(p *statesCarryPull, from, base string) string {
	w := c.w
	w.git.Run(w.work, "git", "checkout", "--quiet", "--detach", from)
	w.git.Run(w.work, "git", "merge", "--quiet", "--no-ff", "--no-commit", base)
	c.writeFile("carry/"+p.issue+".txt", "edited in the merge\n")
	w.git.Run(w.work, "git", "add", "-A")
	w.git.Run(w.work, "git", "commit", "--quiet", "--no-edit")
	head := w.git.Run(w.work, "git", "rev-parse", "HEAD")
	if tree, remerged := w.git.Run(w.work, "git", "rev-parse", head+"^{tree}"), w.git.Run(w.work, "git", "merge-tree", "--write-tree", from, base); tree == remerged {
		c.fail("edited-merge", "the merge %.12s has the tree git merge-tree writes of its parents", head)
	}
	c.push(head)
	return head
}

// octopus makes a merge of three parents: from, main at base and the main before it, with the tree
// git merge-tree writes of from and base.
func (c *statesCarryRig) octopus(from, base, earlier string) string {
	w := c.w
	tree := w.git.Run(w.work, "git", "merge-tree", "--write-tree", from, base)
	head := w.git.Run(w.work, "git", "commit-tree", tree, "-p", from, "-p", base, "-p", earlier, "-m", "merge main and its earlier tip")
	c.push(head)
	return head
}

// ordinary makes a commit on from that is no merge.
func (c *statesCarryRig) ordinary(p *statesCarryPull, from string) string {
	return c.w.commit(from, p.issue+": an ordinary commit", map[string]string{"carry/" + p.issue + ".txt": fmt.Sprintf("h%d\n", len(p.heads)+1)})
}

func (c *statesCarryRig) writeFile(name, content string) {
	path := filepath.Join(c.w.work, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func statesCarryShared(key string) string { return "carry/" + key + "-shared.txt" }

func statesCarrySharedFile(key string) map[string]string {
	return map[string]string{statesCarryShared(key): "branch\n"}
}

// evidence is the attestations and the acceptance of p that a decision counts: at commit, and
// carried from from by answer, or at the head where both are empty.
func (c *statesCarryRig) evidence(p *statesCarryPull, commit, from, answer string) []statesCarryWant {
	return []statesCarryWant{
		{"attestation", "a/r.1", commit, from, answer},
		{"attestation", "b/r.1", commit, from, answer},
		{"acceptance", p.acceptance, commit, from, answer},
	}
}

// unreached is the attestations and the acceptance of p listed as missing, each naming why: an
// unread carry names the range it could not read, and a carry the answer refuses names the record
// that does not reach the head.
func (c *statesCarryRig) unreached(p *statesCarryPull, why string) []statesCarryMiss {
	acceptance := fmt.Sprintf("the acceptance of #%d at ", p.number)
	if strings.Contains(why, "unread") {
		acceptance = fmt.Sprintf("the carry of the acceptance of #%d from ", p.number)
	}
	return []statesCarryMiss{
		{"attestation", "task a: step 1 of task r: ", why},
		{"attestation", "task b: step 1 of task r: ", why},
		{"acceptance", acceptance, why},
	}
}

func (c *statesCarryRig) read(p *statesCarryPull, revision int64) (statesCarryDecision, int, []byte) {
	path := "/api/v2/verification?repo=" + url.QueryEscape(statesCarryRepo) + "&number=" + strconv.Itoa(p.number)
	if revision > 0 {
		path += "&revision=" + strconv.FormatInt(revision, 10)
	}
	request, err := http.NewRequest(http.MethodGet, c.dispatch.base+path, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+c.dispatch.token)
	status, answer := c.dispatch.do(request)
	var d statesCarryDecision
	if status == http.StatusOK {
		if err := json.Unmarshal(answer, &d); err != nil {
			return d, 0, answer
		}
	}
	return d, status, answer
}

func statesCarryWords(d statesCarryDecision) string {
	counted := make([]string, 0, len(d.Counted))
	for _, record := range d.Counted {
		word := fmt.Sprintf("%s %s at %.10s", record.Kind, record.ID, record.Commit)
		if record.Carried != nil {
			word += fmt.Sprintf(" carried from %.10s by %s", record.Carried.From, record.Carried.Answer)
		}
		counted = append(counted, word)
	}
	missing := make([]string, 0, len(d.Missing))
	for _, item := range d.Missing {
		missing = append(missing, item.Kind+": "+item.Detail)
	}
	return fmt.Sprintf("revision %d at %.12s, pass=%t, counted [%s], missing [%s]", d.Revision, d.Head, d.Pass, strings.Join(counted, "; "), strings.Join(missing, "; "))
}

// judge answers "" where d decides pass exactly as asked: it misses exactly the items missing
// names, and counts each record want names as it names it.
func statesCarryJudge(d statesCarryDecision, pass bool, missing []statesCarryMiss, want []statesCarryWant) string {
	if d.Pass != pass {
		return fmt.Sprintf("pass is %t, want %t", d.Pass, pass)
	}
	if len(d.Missing) != len(missing) {
		return fmt.Sprintf("%d items are missing, want %d", len(d.Missing), len(missing))
	}
	used := make([]bool, len(d.Missing))
	for _, item := range missing {
		found := false
		for i, got := range d.Missing {
			if !used[i] && got.Kind == item.kind && strings.HasPrefix(got.Detail, item.prefix) && strings.Contains(got.Detail, item.holds) {
				used[i], found = true, true
				break
			}
		}
		if !found {
			return fmt.Sprintf("no missing %s starts %q and holds %q", item.kind, item.prefix, item.holds)
		}
	}
	for _, record := range want {
		if why := statesCarryCounts(d, record); why != "" {
			return why
		}
	}
	return ""
}

func statesCarryCounts(d statesCarryDecision, want statesCarryWant) string {
	found := false
	for _, record := range d.Counted {
		if record.Kind != want.kind || record.ID != want.id {
			continue
		}
		found = true
		from, answer := "", ""
		if record.Carried != nil {
			from, answer = record.Carried.From, record.Carried.Answer
		}
		if record.Commit != want.commit || from != want.from || answer != want.answer {
			return fmt.Sprintf("%s %s is counted at %.10s carried from %.10s by %q, want at %.10s carried from %.10s by %q",
				want.kind, want.id, record.Commit, from, answer, want.commit, want.from, want.answer)
		}
	}
	if !found {
		return fmt.Sprintf("no %s %s is counted", want.kind, want.id)
	}
	return ""
}

// await waits until the newest decision the writer stored of p is at p's head and decides as
// asked, and answers it.
func (c *statesCarryRig) await(assertion string, p *statesCarryPull, pass bool, missing []statesCarryMiss, want []statesCarryWant) statesCarryDecision {
	var decided statesCarryDecision
	c.appWait(assertion, func() (bool, string) {
		d, status, answer := c.read(p, 0)
		if status != http.StatusOK {
			return false, fmt.Sprintf("GET /api/v2/verification of #%d = %d %s", p.number, status, answer)
		}
		if d.Head != p.head() || d.Revision == 0 {
			return false, fmt.Sprintf("the newest decision of #%d is %s, want one the writer stored at %.12s", p.number, statesCarryWords(d), p.head())
		}
		issue := ""
		if d.Issue != nil {
			issue = *d.Issue
		}
		why := statesCarryJudge(d, pass, missing, want)
		if why == "" && (issue != p.issue || !d.LegionPR) {
			why = fmt.Sprintf("the decision names the issue %q, legion_pr=%t, want %s and Legion's", issue, d.LegionPR, p.issue)
		}
		if why != "" {
			return false, fmt.Sprintf("#%d: %s; %s", p.number, why, statesCarryWords(d))
		}
		decided = d
		return true, ""
	})
	return decided
}

// statesCarryRevision is the revision the run's summary tells the reader to read for #number.
func statesCarryRevision(summary string, number int) int64 {
	_, rest, ok := strings.Cut(summary, fmt.Sprintf("--pr %d --revision ", number))
	if !ok {
		return 0
	}
	if end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' }); end >= 0 {
		rest = rest[:end]
	}
	revision, _ := strconv.ParseInt(rest, 10, 64)
	return revision
}

// awaitRun waits until the writer's run at p's head reads d's verdict: its conclusion and title
// come from the stored decision whose revision its summary names, that revision is d's or newer,
// and that decision is at the same head with the same verdict.
func (c *statesCarryRig) awaitRun(assertion string, p *statesCarryPull, d statesCarryDecision) rankCheckRun {
	head := p.head()
	conclusion := "failure"
	if d.Pass {
		conclusion = "success"
	}
	var got rankCheckRun
	c.appWait(assertion, func() (bool, string) {
		run, ok := c.verificationRun(statesCarryRepo, head)
		if !ok {
			return false, fmt.Sprintf("no %s run at %.12s of #%d; %s", statesVerificationCheck, head, p.number, c.checkWrites())
		}
		revision := statesCarryRevision(run.Summary, p.number)
		if run.Conclusion != conclusion || revision < d.Revision {
			return false, fmt.Sprintf("the run %d at %.12s reads %s %q naming revision %d, want %s naming revision %d or newer",
				run.ID, head, run.Conclusion, run.Title, revision, conclusion, d.Revision)
		}
		stored, status, answer := c.read(p, revision)
		if status != http.StatusOK || stored.Head != head || stored.Pass != d.Pass {
			return false, fmt.Sprintf("the run %d names revision %d: %d %s, want a decision at %.12s with pass=%t", run.ID, revision, status, answer, head, d.Pass)
		}
		title := statesCarryPassTitle
		if !stored.Pass {
			title = fmt.Sprintf("Missing for #%d: %s", p.number, stored.Missing[0].Detail)
		}
		if run.Title == "" || !strings.HasPrefix(title, strings.TrimSuffix(run.Title, "…")) {
			return false, fmt.Sprintf("the run %d at %.12s is titled %q, want %q", run.ID, head, run.Title, title)
		}
		got = run
		return true, ""
	})
	return got
}

// checkWrites counts the check-run writes the window's stand-in took in the last hour, by check:
// Dispatch holds the window's and the writer's writes to one rolling budget per installation.
func (c *statesCarryRig) checkWrites() string {
	g := c.w.github
	g.mu.Lock()
	defer g.mu.Unlock()
	counts := map[string]int{}
	total := 0
	for _, write := range g.writes {
		if time.Since(write.At) < time.Hour {
			counts[write.Name]++
			total++
		}
	}
	return fmt.Sprintf("the stand-in took %d check-run writes in the last hour: %v", total, counts)
}

// freshBudget deletes Dispatch's resolved check-run write attempts, as Dispatch does once each is an
// hour old. Dispatch holds the window's and the writer's check-run writes to 480 an hour per
// installation (mergewindow.PostsPerHour), and this group's rows spend that in minutes: without it
// the writer holds the later rows' runs back for the rest of the hour.
func (c *statesCarryRig) freshBudget() {
	for _, table := range []string{"merge_window_post_attempts", "check_run_post_attempts"} {
		if _, err := c.dispatchDB.Exec(c.t.Context(), "delete from "+table+" where not unresolved"); err != nil {
			c.fail("check-write-budget", "delete the resolved attempts of %s: %v", table, err)
		}
	}
}

// noNewRecords requires that the issue holds no attestation at another head than from.
func (c *statesCarryRig) noNewRecords(p *statesCarryPull, from string) {
	status, answer := c.asUser(http.MethodGet, "/api/v2/issues/"+p.issue+"/attestations", nil)
	var listed struct {
		Attestations []struct {
			Task     string `json:"task"`
			ReadHead string `json:"read_head"`
		} `json:"attestations"`
	}
	if status != http.StatusOK || json.Unmarshal(answer, &listed) != nil {
		c.fail("no-new-attestation", "GET the attestations of %s: %d %s", p.issue, status, answer)
	}
	if len(listed.Attestations) != 2 {
		c.fail("no-new-attestation", "%s holds %d attestations, want the 2 of H1: %s", p.issue, len(listed.Attestations), answer)
	}
	for _, attestation := range listed.Attestations {
		if attestation.ReadHead != from {
			c.fail("no-new-attestation", "%s holds an attestation of task %s at %.12s, not at H1 %.12s", p.issue, attestation.Task, attestation.ReadHead, from)
		}
	}
}

// carried is what a decision at p's head counts where the attestations and the acceptance are
// carried from from by answer, the agent carried k1's pass from from, and CI proves k3 at the head.
func (c *statesCarryRig) carried(p *statesCarryPull, from, answer string) []statesCarryWant {
	return append(c.evidence(p, from, from, answer),
		statesCarryWant{"check", "k1", p.head(), from, "agent"}, statesCarryWant{"check", "k3", p.head(), "", ""})
}

func (c *statesCarryRig) carryClean(readiness string) {
	p := c.open("carry-clean", readiness, nil)
	defer c.close(p)
	h1 := p.head()
	h1Run, _ := c.verificationRun(statesCarryRepo, h1)
	for _, label := range []string{"h2", "h3"} {
		base := c.moveMain("carry-clean "+p.issue+" "+label, nil)
		c.advance(p, c.cleanMerge(p.head(), base, true))
		c.carry(p, "k1", h1, statesCarryNoChange)
		c.ci(p, "success")
		d := c.await(label+"-pass", p, true, nil, c.carried(p, h1, "forward_merge_only"))
		c.noNewRecords(p, h1)
		run := c.awaitRun(label+"-run", p, d)
		if run.ID == h1Run.ID || run.Head != p.head() {
			c.fail(label+"-own-run", "the run at %.12s is %d at %.12s; H1's run %d stands for it", p.head(), run.ID, run.Head, h1Run.ID)
		}
		c.note("carry-clean/%s: %s %.12s passes from H1 by forward_merge_only in its own run %d, decision %d", readiness, label, p.head(), run.ID, d.Revision)
	}
}

// baseMerge is carry-resolved-conflict and edited-merge: H2 merges main with a merge whose
// re-merge conflicts or writes another tree, a CI failure at H2 fails k3 alone, and CI's pass there
// then makes H2 pass from H1 by base_merges_only. Where conflicting, H1 and the new main both write
// the run's shared file; otherwise main leaves it alone, so the merge itself is clean.
func (c *statesCarryRig) baseMerge(row, readiness string, conflicting bool, merge func(*statesCarryPull, string, string) string) {
	p := c.open(row, readiness, statesCarrySharedFile)
	defer c.close(p)
	h1 := p.head()
	var onMain map[string]string
	if conflicting {
		onMain = map[string]string{statesCarryShared(p.issue): "main\n"}
	}
	base := c.moveMain(row+" "+p.issue, onMain)
	c.advance(p, merge(p, h1, base))
	c.carry(p, "k1", h1, statesCarryNoChange)
	c.ci(p, "failure")
	d := c.await("h2-ci-failure", p, false, []statesCarryMiss{{"check", "k3 ", ""}}, append(c.evidence(p, h1, h1, "base_merges_only"),
		statesCarryWant{"check", "k1", p.head(), h1, "agent"}))
	c.awaitRun("h2-failure-run", p, d)
	c.ci(p, "success")
	d = c.await("h2-pass", p, true, nil, c.carried(p, h1, "base_merges_only"))
	c.noNewRecords(p, h1)
	c.awaitRun("h2-run", p, d)
	c.note("%s/%s: H2 %.12s fails k3 on CI's failure, then passes from H1 by base_merges_only, decision %d", row, readiness, p.head(), d.Revision)
}

func (c *statesCarryRig) threeParents(readiness string) {
	p := c.open("three-parents", readiness, nil)
	defer c.close(p)
	h1 := p.head()
	earlier := c.w.base
	base := c.moveMain("three-parents "+p.issue, nil)
	c.advance(p, c.octopus(h1, base, earlier))
	c.carry(p, "k1", h1, statesCarryNoChange)
	c.ci(p, "success")
	d := c.await("h2-unreached", p, false, c.unreached(p, "does not reach"), nil)
	c.awaitRun("h2-failure-run", p, d)
	c.attest(p)
	c.accept(p)
	d = c.await("h2-pass", p, true, nil, append(c.evidence(p, p.head(), "", ""),
		statesCarryWant{"check", "k1", p.head(), h1, "agent"}, statesCarryWant{"check", "k3", p.head(), "", ""}))
	c.awaitRun("h2-run", p, d)
	c.note("three-parents/%s: H2 %.12s misses the attestations and the acceptance of H1, then passes on its own, decision %d", readiness, p.head(), d.Revision)
}

// k1Results is every result of k1 that dispatch results --issue --json lists for p's issue.
func (c *statesCarryRig) k1Results(p *statesCarryPull) []map[string]any {
	out, code := c.dispatchCLI("results", "--issue", p.issue, "--json")
	if code != 0 {
		c.fail("results", "dispatch results --issue %s --json exited %d: %s", p.issue, code, out)
	}
	var tree any
	if err := json.Unmarshal([]byte(out), &tree); err != nil {
		c.fail("results", "dispatch results --issue %s --json printed no JSON (%v): %s", p.issue, err, out)
	}
	seen := map[string]bool{}
	var results []map[string]any
	var walk func(any)
	walk = func(node any) {
		switch v := node.(type) {
		case map[string]any:
			if v["check_block_id"] == "k1" {
				if id, _ := v["id"].(string); !seen[id] {
					seen[id] = true
					results = append(results, v)
				}
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(tree)
	return results
}

func (c *statesCarryRig) mergeNeedsARecord(readiness string) {
	p := c.open("merge-needs-a-record", readiness, nil)
	defer c.close(p)
	h1 := p.head()
	base := c.moveMain("merge-needs-a-record "+p.issue, nil)
	c.advance(p, c.cleanMerge(h1, base, true))
	h2 := p.head()
	c.ci(p, "success")
	d := c.await("h2-needs-k1", p, false, []statesCarryMiss{{"check", "k1 ", ""}}, c.evidence(p, h1, h1, "forward_merge_only"))
	c.awaitRun("h2-failure-run", p, d)
	c.noNewRecords(p, h1)
	if results := c.k1Results(p); len(results) != 1 || results[0]["commit_sha"] != h1 {
		c.fail("one-k1-result", "dispatch results --issue %s --json lists %d results of k1 (%v), want one at H1 %.12s", p.issue, len(results), results, h1)
	}
	if out, code := c.dispatchCLI("results", "--issue", p.issue, "--check", "k1"); code == 0 {
		c.fail("results-check-refused", "dispatch results --issue %s --check k1 exited 0: %s", p.issue, out)
	}
	reason := "the merge changes no file that k1 drives"
	c.carry(p, "k1", h1, reason)
	d = c.await("h2-carried", p, true, nil, c.carried(p, h1, "forward_merge_only"))
	c.awaitRun("h2-run", p, d)
	var stored map[string]any
	for _, result := range c.k1Results(p) {
		if result["commit_sha"] == h2 {
			stored = result
		}
	}
	if stored == nil || stored["carried_from"] != h1 || stored["observed"] != "carried from "+h1+": "+reason {
		c.fail("stored-carry", "the pass of k1 at H2 %.12s is %v, want carried_from H1 and the observed text %q", h2, stored, "carried from "+h1+": "+reason)
	}
	base = c.moveMain("merge-needs-a-record "+p.issue+" h3", nil)
	c.advance(p, c.cleanMerge(h2, base, true))
	c.ci(p, "success")
	d = c.await("h3-needs-k1", p, false, []statesCarryMiss{{"check", "k1 ", ""}}, c.evidence(p, h1, h1, "forward_merge_only"))
	c.awaitRun("h3-failure-run", p, d)
	c.note("merge-needs-a-record/%s: H2 %.12s needs k1 alone until the agent's carry, H3 %.12s needs it again", readiness, h2, p.head())

	q := c.open("merge-needs-a-record (a second run)", readiness, nil)
	defer c.close(q)
	h1 = q.head()
	base = c.moveMain("merge-needs-a-record "+q.issue, nil)
	c.advance(q, c.cleanMerge(h1, base, true))
	c.ci(q, "success")
	c.record(q, "k1", "pass", q.head())
	d = c.await("rerun-pass", q, true, nil, append(c.evidence(q, h1, h1, "forward_merge_only"),
		statesCarryWant{"check", "k1", q.head(), "", ""}, statesCarryWant{"check", "k3", q.head(), "", ""}))
	c.awaitRun("rerun-run", q, d)
	c.note("merge-needs-a-record/%s: the second run's H2 %.12s passes from k1's own pass there", readiness, q.head())
}

func (c *statesCarryRig) agentPass(readiness string) {
	p := c.open("agent-pass", readiness, nil)
	defer c.close(p)
	h1 := p.head()
	c.advance(p, c.ordinary(p, h1))
	h2 := p.head()
	c.attest(p)
	c.accept(p)
	c.ci(p, "success")
	d := c.await("h2-needs-k1", p, false, []statesCarryMiss{{"check", "k1 ", ""}}, c.evidence(p, h2, "", ""))
	c.awaitRun("h2-failure-run", p, d)
	c.carry(p, "k1", h1, "the commit changes no file that k1 drives")
	d = c.await("h2-carried", p, true, nil, append(c.evidence(p, h2, "", ""),
		statesCarryWant{"check", "k1", h2, h1, "agent"}, statesCarryWant{"check", "k3", h2, "", ""}))
	c.awaitRun("h2-run", p, d)
	out, code := c.dispatchCLI("result", "--issue", p.issue, "--check", "k3", "--commit", h2, "--carried-from", h1, "--reason", "the commit changes no file that k3 drives")
	if code == 0 || !strings.Contains(out, "CHECK_PROVED_BY_CI") {
		c.fail("k3-carry-refused", "dispatch result --check k3 --carried-from H1 exited %d: %s, want a refusal CHECK_PROVED_BY_CI", code, out)
	}
	c.record(p, "k1", "fail", h2)
	d = c.await("h2-k1-fail", p, false, []statesCarryMiss{{"check", "k1 ", ""}}, c.evidence(p, h2, "", ""))
	c.awaitRun("h2-fail-run", p, d)
	c.note("agent-pass/%s: H2 %.12s needs k1 until the agent's carry, k3's carry is refused CHECK_PROVED_BY_CI, and k1's fail at H2 decides", readiness, h2)
}

func (c *statesCarryRig) retroPush(readiness string) {
	p := c.open("retro-push", readiness, nil)
	defer c.close(p)
	h1 := p.head()
	c.advance(p, c.ordinary(p, h1))
	c.carry(p, "k1", h1, statesCarryNoChange)
	c.ci(p, "success")
	d := c.await("h2-unreached", p, false, c.unreached(p, "does not reach"), nil)
	c.awaitRun("h2-failure-run", p, d)
	c.note("retro-push/%s: the ordinary commit H2 %.12s misses the attestations and the acceptance of H1", readiness, p.head())
}

// workerUnread serves H2 of one run as a commit the origin does not hold, so the worker answers the
// range with an error, and stops the worker for another run's H2.
func (c *statesCarryRig) workerUnread(readiness string) {
	p := c.open("worker-unread", readiness, nil)
	defer c.close(p)
	h1 := p.head()
	base := c.moveMain("worker-unread "+p.issue, nil)
	c.advance(p, c.cleanMerge(h1, base, false))
	c.carry(p, "k1", h1, statesCarryNoChange)
	c.ci(p, "success")
	d := c.await("h2-error", p, false, c.unreached(p, "is unread: the conflict worker answered "), nil)
	c.awaitRun("h2-error-run", p, d)
	c.close(p)

	q := c.open("worker-unread (worker stopped)", readiness, nil)
	defer c.close(q)
	h1 = q.head()
	base = c.moveMain("worker-unread "+q.issue, nil)
	h2 := c.cleanMerge(h1, base, true)
	c.w.stopWorker()
	defer c.restoreWorker()
	c.advance(q, h2)
	c.carry(q, "k1", h1, statesCarryNoChange)
	c.ci(q, "success")
	d = c.await("h2-stopped", q, false, c.unreached(q, "is unread: the conflict worker did not answer"), nil)
	c.awaitRun("h2-stopped-run", q, d)
	c.note("worker-unread/%s: H2 misses the attestations and the acceptance when the worker answers an error and when it is stopped", readiness)
}

func (c *statesCarryRig) baseMergesAbsent(readiness string) {
	p := c.open("base-merges-absent", readiness, statesCarrySharedFile)
	defer c.close(p)
	h1 := p.head()
	binary := c.oldWorkerBinary(statesCarryWorkerNoBaseMerges)
	base := c.moveMain("base-merges-absent "+p.issue, map[string]string{statesCarryShared(p.issue): "main\n"})
	h2 := c.conflictMerge(p, h1, base)
	c.w.stopWorker()
	defer c.restoreWorker()
	c.w.runWorker(binary)
	c.advance(p, h2)
	c.carry(p, "k1", h1, statesCarryNoChange)
	c.ci(p, "success")
	d := c.await("h2-unread-resolution", p, false, c.unreached(p, "is unread: the conflict worker's answer has no base_merges_only"), nil)
	c.awaitRun("h2-failure-run", p, d)
	c.note("base-merges-absent/%s: the worker at %.12s leaves the resolution of H2 %.12s unread", readiness, statesCarryWorkerNoBaseMerges, h2)
}

func (c *statesCarryRig) oldWorker(readiness string) {
	p := c.open("old-worker", readiness, nil)
	defer c.close(p)
	h1 := p.head()
	binary := c.oldWorkerBinary(statesCarryWorkerNoConflicts)
	base := c.moveMain("old-worker "+p.issue, nil)
	h2 := c.cleanMerge(h1, base, true)
	c.w.stopWorker()
	defer c.restoreWorker()
	c.w.runWorker(binary)
	c.advance(p, h2)
	c.carry(p, "k1", h1, statesCarryNoChange)
	c.ci(p, "success")
	d := c.await("h2-unread-answer", p, false, c.unreached(p, "is unread: the conflict worker's answer has no conflict_merges list"), nil)
	c.awaitRun("h2-failure-run", p, d)
	c.note("old-worker/%s: the worker at %.12s answers H2 %.12s with no conflict_merges list, which is unread", readiness, statesCarryWorkerNoConflicts, h2)
}

// statesCarryNeededPlan is the plan of the rows needed-task-own-pr and own-task-other-pr: #70's
// own task t1 needs t2, the tester's step of task test and the reviewer's step of task r attest
// both, and t3 is a task no own task needs.
func statesCarryNeededPlan() dispatch.PlanWrite {
	list := func(tasks ...string) *[]string { return &tasks }
	attested := &[]dispatch.PlanAttester{{Task: "test", Place: 1}, {Task: "r", Place: 1}}
	none := &[]dispatch.PlanAttester{}
	return dispatch.PlanWrite{Generation: 1, Source: "default", Tasks: []dispatch.PlanTask{
		{ID: "t1", Steps: []string{"implementer"}, Needs: list("t2"), Attesters: attested},
		{ID: "t2", Steps: []string{"implementer"}, Needs: &[]string{}, Attesters: attested},
		{ID: "t3", Steps: []string{"implementer"}, Needs: &[]string{}, Attesters: none},
		{ID: "test", Steps: []string{"tester"}, Needs: list("t1", "t2"), Attesters: none},
		{ID: "r", Steps: []string{"reviewer"}, Needs: list("t1", "t2"), Attesters: none},
		{ID: "accept", Steps: []string{"architect"}, Needs: list("r"), Attesters: none},
	}}
}

// statesCarryNeeded is one run of the rows needed-task-own-pr and own-task-other-pr.
type statesCarryNeeded struct {
	row, readiness string
	// runner is the task a daemon run of names #71, so Dispatch attributes #71 to it.
	runner string
	// onOwn names, as task/attester.place, the attestations that name #71 at H3; every other
	// attestation of t1 and t2 names #70 at H1.
	onOwn map[string]bool
	pass  bool
	// missing is the attestations the decision at H1 lists as missing, as task/attester.place.
	missing []string
}

// neededTask opens #71 at H3, which a daemon run of n.runner names, moves main, and opens #70 at H1,
// a two-parent merge of main into H3, whose own task t1 needs t2. Each attestation of t1 and t2
// names #71 at H3 where n.onOwn says so and #70 at H1 otherwise. With every check passing and the
// architect's acceptance at H1, the first decision at H1 counts the attestations at H3 carried
// by the worker's answer for H3 to H1 and lists n.missing, and the writer's run at H1 reads it.
func (c *statesCarryRig) neededTask(n statesCarryNeeded) {
	key := c.createIssue(fmt.Sprintf("Carry %s with the window's readiness %s", n.row, n.readiness))
	ctx := c.t.Context()
	open := true
	if err := c.daemon.PutDesignGates(ctx, key, nil, &open); err != nil {
		c.fail("design-gate", "open the design gate of %s: %v", key, err)
	}
	if err := c.daemon.PutPlan(ctx, key, uuid.NewString(), statesCarryNeededPlan()); err != nil {
		c.fail("plan", "write the plan of %s: %v", key, err)
	}
	files := map[string]string{"carry/" + key + ".txt": "h3\n"}
	if n.readiness == "held" {
		if c.holder == nil {
			c.fail("holder", "the row holder did not open the holder, so no run can be held")
		}
		files[statesCarryContested] = key + "\n"
	}
	statesCarryNumbers++
	own := &statesCarryPull{readiness: "absent", issue: key, number: statesCarryNumbers, branch: "members/" + strings.ToLower(key) + "-" + n.runner,
		title: key + ": " + n.runner + "'s own pull request"}
	own.heads = []string{c.w.commit(c.w.base, key+": H3", files)}
	c.github.pull(c.pull(own))
	c.pullEvent("opened", own, "")
	c.awaitHead(own)
	defer c.close(own)
	h3 := own.head()
	c.daemonStep(own, uuid.NewString(), n.runner, "implementer", "implementation", "")

	base := c.moveMain(n.row+" "+key, nil)
	statesCarryNumbers++
	p := &statesCarryPull{readiness: n.readiness, issue: key, number: statesCarryNumbers, branch: "legion/" + key, title: key + ": carry " + n.row}
	p.heads = []string{c.cleanMerge(h3, base, true)}
	h1 := p.head()
	if n.readiness != "absent" {
		c.putWindow(p)
	}
	c.github.pull(c.pull(p))
	c.pullEvent("opened", p, "")
	if n.readiness != "absent" {
		c.review(p)
	}
	c.awaitHead(p)
	defer c.close(p)
	c.daemonStep(p, uuid.NewString(), "t1", "implementer", "implementation", "")

	steps := map[*statesCarryPull]map[string]string{}
	for _, pull := range []*statesCarryPull{own, p} {
		steps[pull] = map[string]string{"test": uuid.NewString(), "r": uuid.NewString()}
		c.daemonStep(pull, steps[pull]["test"], "test", "tester", "test", pull.session("tester"))
		c.daemonStep(pull, steps[pull]["r"], "r", "reviewer", "review", pull.session("reviewer"))
	}
	var want []statesCarryWant
	for _, task := range []string{"t1", "t2"} {
		for _, attester := range []string{"test", "r"} {
			id := task + "/" + attester + ".1"
			at, from, answer := p, "", ""
			if n.onOwn[id] {
				at, from, answer = own, h3, "forward_merge_only"
			}
			c.attestPull(key, at.number, at.head(), task, attester, steps[at][attester])
			if !slices.Contains(n.missing, id) {
				want = append(want, statesCarryWant{"attestation", id, at.head(), from, answer})
			}
		}
	}
	c.accept(p)
	c.record(p, "k1", "pass", h1)
	c.ci(p, "success")
	c.awaitReadiness(p)
	want = append(want, statesCarryWant{"acceptance", p.acceptance, h1, "", ""},
		statesCarryWant{"check", "k1", h1, "", ""}, statesCarryWant{"check", "k3", h1, "", ""})
	var missing []statesCarryMiss
	for _, id := range n.missing {
		task, attester, _ := strings.Cut(strings.TrimSuffix(id, ".1"), "/")
		missing = append(missing, statesCarryMiss{"attestation", fmt.Sprintf("task %s: step 1 of task %s has no attestation record at %.10s", task, attester, h1), ""})
	}
	assertion := "h1-fail"
	if n.pass {
		assertion = "h1-pass"
	}
	d := c.await(assertion, p, n.pass, missing, want)
	run := c.awaitRun(assertion+"-run", p, d)
	if n.readiness == "absent" {
		if runs := c.w.github.created(h1); len(runs) > 0 {
			c.fail("no-readiness", "the window ran at H1 %.12s of #%d, which its stand-in does not hold: %s", h1, p.number, statesCarryRuns(runs))
		}
	}
	c.note("%s/%s: #%d's task t1 needs t2, #%d at H3 %.12s is %s's; the first run %d at H1 %.12s reads %s, decision %d: %s",
		n.row, n.readiness, p.number, own.number, h3, n.runner, run.ID, h1, run.Conclusion, d.Revision, statesCarryWords(d))
}

// attestPull writes a passing attestation of task by step 1 of the task attester, the run step,
// under the pull request number at head, at a newer attempt than the one before.
func (c *statesCarryRig) attestPull(issue string, number int, head, task, attester, step string) {
	c.attempts++
	path := fmt.Sprintf("/api/v2/issues/%s/pull-request-attestations/1/%s/%s/1/%s/%d", issue, task, attester, statesCarryRepo, number)
	status, answer := c.asDaemon(http.MethodPut, path, map[string]any{
		"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(issue)},
		"step":  step, "entry": c.attempts, "attempt": c.attempts, "source_head": head, "read_head": head,
		"verdict": "pass", "report": uuid.NewString(),
	})
	if status != http.StatusOK {
		c.fail("attestation", "attest task %s by task %s of %s under #%d at %.12s: %d %s", task, attester, issue, number, head, status, answer)
	}
}

// restoreWorker serves the origin again with the worker built from the tree under test.
func (c *statesCarryRig) restoreWorker() {
	c.w.stopWorker()
	c.w.runWorker(testbuild.EnvoyBinary(c.t, "./cmd/merge-window"))
}

// oldWorkerBinary builds the conflict worker at commit, in a detached worktree of the checkout.
func (c *statesCarryRig) oldWorkerBinary(commit string) string {
	if binary, built := c.oldWorkers[commit]; built {
		return binary
	}
	root := proofCheckoutRoot(c.t)
	dir := c.t.TempDir()
	tree := filepath.Join(dir, "tree")
	c.gitAt(root, "worktree", "add", "--quiet", "--detach", tree, commit)
	c.t.Cleanup(func() { _ = exec.Command("git", "-C", root, "worktree", "remove", "--force", tree).Run() })
	binary := filepath.Join(dir, "merge-window")
	build := exec.Command("go", "build", "-C", filepath.Join(tree, "packages", "envoy"), "-o", binary, "./cmd/merge-window")
	if out, err := testgo.Output(build); err != nil {
		c.fail("old-worker-build", "build the conflict worker at %s: %v: %s", commit, err, out)
	}
	c.oldWorkers[commit] = binary
	return binary
}
