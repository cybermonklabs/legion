//go:build e2e

// role's agent, as the registered session it is over HTTP and the holder of its role on Envoy
// (liveSession), and as the turns a step plays on the shim, taking each task from its card
// (liveClaimant); GitHub's REST API for the pull request at the head the driver
// GitHub's synchronize, and a push onto the base. firstLine, the cut of a task a note prints, is
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type liveIssueProof struct {
	liveProof
	rt          *fake.Runtime
	built       *built
	key         string
	number      int
	base, title string
	github      *liveGitHub
	seq         int64
}

func newLiveIssueProof(t *testing.T, script, base, title string) liveIssueProof {
	t.Helper()
	proof := newLiveProof(t, script)
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	return liveIssueProof{
		liveProof: proof, rt: fake.NewRuntime(), built: &built{},
		key: proof.cfg.Project + "-1", number: int(number) + 1, base: base, title: title,
	}
}

func (p *liveIssueProof) seedImplementing(head string) {
	t := p.t
	t.Helper()
	ctx := context.Background()
	p.board.show(p.key, "in_progress")
	p.write("the issue, its pull request and its slot", func(tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, p.records, record.Issue{
			Key: p.key, Repo: liveRepo, DefaultBranch: p.base, GitHubRepo: liveRepo, Tree: p.key, Project: p.cfg.Project,
			Title: p.title, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
		}, phase.Implementing); err != nil {
			return err
		}
		if err := p.records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: p.key, Repo: liveRepo, Number: p.number, Branch: "legion/" + p.key,
			HeadSHA: head, Base: p.base, Failing: []string{},
		}); err != nil {
			return err
		}
		return p.admit(ctx, tx, p.key)
	})
	if _, err := p.st.OpenTreeLifecycle(ctx, p.project, p.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", p.key, err)
	}
	implementer := p.token(claim.RoleImplementer)
	if _, err := p.st.AdmitClaim(ctx, supervise.Claim{
		Token: implementer, Project: p.project, Tree: p.key, Issue: p.key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the implementer's unfinished launch: %v", err)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		writePrompt(t, p.cfg, p.token(role))
	}
}

func (p *liveIssueProof) seedGatedRoot(head string) {
	t := p.t
	t.Helper()
	ctx := context.Background()
	p.seedImplementing(head)
	approved := 1
	p.write("the root's approved design gate", func(tx pgx.Tx) error {
		return p.records.PutGate(ctx, tx, record.DesignGate{
			Issue: p.key, ArtifactID: "spec-" + p.key, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		})
	})
	p.board.approve("spec-"+p.key, approved, 1)
	architect := p.token(claim.RoleArchitect)
	if _, err := p.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: p.project, Tree: p.key, Issue: p.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch: %v", err)
	}
	writePrompt(t, p.cfg, architect)
}

func (p *liveIssueProof) write(what string, body func(tx pgx.Tx) error) {
	p.t.Helper()
	if err := store.Transact(context.Background(), p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return body(tx)
	}); err != nil {
		p.t.Fatalf("seed %s: %v", what, err)
	}
}

func (p *liveIssueProof) boot(tune func(*overrides)) {
	p.t.Helper()
	p.rt.InPod = true
	o := fakeRuntime(p.rt, p.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = p.github.url
	if tune != nil {
		tune(&o)
	}
	p.d = startDaemonLogging(p.t, p.cfg, o, p.log())
}

func (p *liveIssueProof) token(role claim.Role) claim.Token {
	p.t.Helper()
	token, err := claim.NewToken(p.project, p.key, role)
	if err != nil {
		p.t.Fatal(err)
	}
	return token
}

func (p *liveIssueProof) awaitLaunch(token claim.Token) runtime.SpawnSpec {
	p.t.Helper()
	testwait.Eventually(p.t, "the launch of "+string(token), func() bool { return p.launched(token) })
	return lastLaunch(p.t, p.rt, token)
}

func (p *liveIssueProof) launched(token claim.Token) bool {
	for _, call := range p.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			return true
		}
	}
	return false
}

func (p *liveIssueProof) waitFor(what string, want func(api.Issue) bool) api.Issue {
	p.t.Helper()
	var last api.Issue
	testwait.Eventually(p.t, what, func() bool {
		last = p.issue(p.key)
		return want(last)
	})
	return last
}

func (p *liveIssueProof) push(from, to, subject string) {
	p.t.Helper()
	p.pushAs(from, to, subject, "")
}

func (p *liveIssueProof) pushAs(from, to, subject, sender string) {
	p.t.Helper()
	p.github.head(to)
	p.publishPush(from, to, subject, sender)
	p.publishSynchronize(from, to, sender)
	p.waitFor("the pull request at the pushed head "+to, func(got api.Issue) bool {
		return got.PullRequest != nil && got.PullRequest.Head == to
	})
}

func (p *liveIssueProof) publishPush(from, to, headSubject, sender string) {
	p.t.Helper()
	fields := map[string]string{
		"kind": "push", "repo": liveRepo, "ref": "refs/heads/legion/" + p.key, "before": from, "after": to,
		"changed_paths": "src/widget.go", "changed_paths_truncated": "false", "forced": "false",
		"pusher": "legion-implement[bot]", "commit_count": "1", "head_subject": headSubject,
	}
	if sender != "" {
		fields["pusher"], fields["sender"] = sender, sender
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		p.t.Fatalf("encode the push payload: %v", err)
	}
	subject := fmt.Sprintf("%s.push.branch.legion/%s", p.githubSubjectPrefix(), p.key)
	p.publish(subject, "github", fmt.Sprintf("push-%d-%s", p.number, to), string(payload))
}

func (p *liveIssueProof) publishSynchronize(before, head, sender string) {
	p.t.Helper()
	p.publishPullRequest(livePullRequestEvent{action: "synchronize", number: p.number, issue: p.key, head: head, base: p.base,
		title: p.title, updated: time.Now().UTC(), before: before, sender: sender}, fmt.Sprintf("pr-%d-synchronize-%s", p.number, head))
}

func (p *liveIssueProof) publishBasePush() {
	p.t.Helper()
	p.seq++
	payload, err := json.Marshal(map[string]string{
		"kind": "push", "repo": liveRepo, "ref": "refs/heads/" + p.base,
		"before": fmt.Sprintf("base-%d", p.seq-1), "after": fmt.Sprintf("base-%d", p.seq),
		"changed_paths": "src/widget.go", "changed_paths_truncated": "false", "forced": "false",
		"pusher": "someone-else", "commit_count": "1", "head_subject": "another pull request merged",
	})
	if err != nil {
		p.t.Fatalf("encode the base push payload: %v", err)
	}
	subject := fmt.Sprintf("%s.push.branch.%s", p.githubSubjectPrefix(), p.base)
	p.publish(subject, "github", fmt.Sprintf("base-push-%d-%d", p.number, p.seq), string(payload))
}

// dialled the worker stream with the boot token of the launch the fake runtime recorded, the
// registration that exchanged that token for the session's capability secret, and the queue of
// the tasks Envoy hands the session as the holder of its role. How the agent reads that connection
// and that queue is liveClaimant's, or a driver's own; what it does over HTTP is here.
type liveSession struct {
	p          *liveIssueProof
	token      claim.Token
	role       claim.Role
	session    string
	secret     string
	sh         *shim
	tasks      <-chan rigTask
	generation uint64
}

// stand-in, for notices (noticeListener's holds) and for tasks (takeTasks), as the session's own
// claim of its role at its start makes it the holder the real listener names, dials the worker
// stream with the launch's boot token and registers the session. The holder is marked before the
// registration, so no publish the registration lets through finds the role unheld, which the
// daemon would publish again only at a later trigger. ready then reports it ready.
func (p *liveIssueProof) register(role claim.Role, session string) *liveSession {
	t := p.t
	t.Helper()
	token := p.token(role)
	launch := p.awaitLaunch(token)
	p.built.mu.Lock()
	address := p.built.address
	p.built.mu.Unlock()
	p.notices.holds(string(token), session)
	tasks := p.notices.takeTasks(token, session)
	sh := dialShim(t, address, launch.BootToken)
	status, body := p.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	return &liveSession{p: p, token: token, role: role, session: session, secret: registered.Secret, sh: sh,
		tasks: tasks, generation: launch.Generation}
}

func (c *liveSession) ready() {
	t := c.p.t
	t.Helper()
	if status, body := c.p.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: c.secret, Generation: c.generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", c.token, status, body)
	}
}

func (c *liveSession) grant() string {
	t := c.p.t
	t.Helper()
	status, body := c.p.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: c.session, Secret: c.secret, Tree: c.p.key, Issue: c.p.key}, false)
	if status != http.StatusOK {
		t.Fatalf("the grant of %s = %d %s, want 200", c.token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		t.Fatalf("decode the grant of %s: %v", c.token, err)
	}
	return granted.GrantID
}

func (c *liveSession) report(word string) string {
	return handoffReport(c.p.key, c.session, word)
}

func (c *liveSession) complete(summary, commit, verdict, report string) (int, api.Failure) {
	c.p.t.Helper()
	return c.completeWith(api.HandoffCompleteRequest{Summary: summary, Commit: commit, Verdict: verdict, Report: report})
}

func (c *liveSession) completeWith(req api.HandoffCompleteRequest) (int, api.Failure) {
	t := c.p.t
	t.Helper()
	req.GrantID = c.grant()
	status, body := c.p.d.request(http.MethodPost, "/legion/v1/handoff/complete", req, false)
	if status == http.StatusOK {
		return status, api.Failure{}
	}
	var failure api.Failure
	if err := json.Unmarshal(body, &failure); err != nil {
		t.Fatalf("decode the %s's refused completion %s: %v", c.role, body, err)
	}
	return status, failure
}

// liveClaimant is a role's registered session as the turns a step plays on its shim: the test
type liveClaimant struct {
	*liveSession
}

func (p *liveIssueProof) claimant(role claim.Role, session string) *liveClaimant {
	p.t.Helper()
	c := &liveClaimant{liveSession: p.register(role, session)}
	c.ready()
	return c
}

// takeTask answers negotiations and state questions while it waits for the next task Envoy hands
// the session, which must say want. It takes the task as Oh My Pi does, writing the task's card
// and the start of the run that reads it, and the model's answer to it, so the turn's end retires
// the task as worked (workedAnswer). It returns once the daemon holds the claim working on that
// delivery, confirmed.
func (c *liveClaimant) takeTask(want string) rigTask {
	t := c.p.t
	t.Helper()
	task := c.sh.task(c.tasks)
	if !strings.Contains(task.Message, want) {
		t.Fatalf("the %s was sent the task %q, want a task saying %q", c.role, task.Message, want)
	}
	c.sh.send(envoyCard(task.EventID))
	c.sh.send(shimwire.AgentStart{})
	c.sh.send(workedAnswer())
	testwait.Eventually(t, fmt.Sprintf("the %s's turn running on its take of delivery %s", c.role, task.DeliveryID), func() bool {
		held := c.p.d.claim(c.token)
		return held.State == string(supervise.StateWorking) && held.Pending != nil && held.Pending.ID == task.DeliveryID &&
			held.Pending.ConfirmedAt != nil
	})
	return task
}

// startTurn is the agent beginning a turn of its own, which takes no task. It returns once the
// daemon has recorded the claim working.
func (c *liveClaimant) startTurn() {
	t := c.p.t
	t.Helper()
	c.sh.send(shimwire.AgentStart{})
	testwait.Eventually(t, fmt.Sprintf("the %s's turn running", c.role), func() bool {
		return c.p.d.claim(c.token).State == string(supervise.StateWorking)
	})
}

// endTurn reports that no work is running in the background, then sends agent_end, which settles
// a task the turn took. It waits for the daemon to record the claim idle. It logs a refused
// report and continues because the plugin reports activity on a best-effort basis.
func (c *liveClaimant) endTurn() {
	t := c.p.t
	t.Helper()
	if err := c.p.d.reportActivity(c.token, c.session, c.secret, claim.BackgroundWork{}); err != nil {
		t.Logf("the %s's turn-end report was not sent: %v", c.role, err)
	}
	c.sh.send(shimwire.AgentEnd{})
	testwait.Eventually(t, fmt.Sprintf("the %s out of its turn", c.role), func() bool {
		return c.p.d.claim(c.token).State == string(supervise.StateIdle)
	})
}

type liveGitHub struct {
	t                 *testing.T
	url               string
	key               string
	number            int
	base              string
	mergeState        string
	reportEmptyChecks bool
	also              map[string]any
	reviews           githubReviews
	mu                sync.Mutex
	sha               string
	conflicting       bool
}

func (p *liveIssueProof) serveGitHub(g *liveGitHub) {
	p.t.Helper()
	g.t, g.key, g.number, g.base = p.t, p.key, p.number, p.base
	g.url = githubtest.Server(p.t, githubtest.Spec{Handle: g.ServeHTTP})
	p.github = g
}

func (g *liveGitHub) head(sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sha = sha
}

func (g *liveGitHub) conflicts(yes bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.conflicting = yes
}

func (g *liveGitHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if g.reviews.serve(w, req) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if req.Method == http.MethodPost && req.URL.Path == "/graphql" {
		if asked, batch := liveBatchQuery(req); batch {
			_, _ = io.WriteString(w, liveBatchAnswer(g.t, asked, g.batchNodes()))
			return
		}
		_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		return
	}
	if req.Method == http.MethodPost && req.URL.Path == "/repos/"+liveRepo+"/git/refs" {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{}`)
		return
	}
	if req.Method == http.MethodGet && g.answer(w, req.URL.Path) {
		return
	}
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

func (g *liveGitHub) batchNodes() map[int]map[string]any {
	nodes := map[int]map[string]any{g.number: liveBatchNode(g.number, g.sha, "legion/"+g.key, g.base, !g.conflicting, g.mergeState)}
	if g.reportEmptyChecks {
		nodes[g.number]["commits"] = map[string]any{"nodes": []any{
			map[string]any{"commit": map[string]any{"oid": g.sha, "statusCheckRollup": nil}},
		}}
	}
	for path, answer := range g.also {
		number, isPull := strings.CutPrefix(path, "/pulls/")
		pull, isObject := answer.(map[string]any)
		if !isPull || strings.Contains(number, "/") || !isObject {
			continue
		}
		onto, _ := pull["base"].(map[string]string)
		head, _ := pull["head"].(map[string]string)
		n, _ := pull["number"].(int)
		mergeable, _ := pull["mergeable"].(bool)
		state, _ := pull["mergeable_state"].(string)
		nodes[n] = liveBatchNode(n, head["sha"], head["ref"], onto["ref"], mergeable, state)
	}
	return nodes
}

func (g *liveGitHub) answer(w http.ResponseWriter, path string) bool {
	rest, ours := strings.CutPrefix(path, "/repos/"+liveRepo)
	if !ours {
		other, isRepository := strings.CutPrefix(path, "/repos/")
		if parts := strings.Split(other, "/"); isRepository && len(parts) == 2 {
			g.write(w, map[string]any{"full_name": other, "default_branch": g.base})
			return true
		}
		return false
	}
	switch {
	case rest == "":
		g.write(w, map[string]any{"full_name": liveRepo, "default_branch": g.base})
	case rest == fmt.Sprintf("/pulls/%d", g.number):
		pull := map[string]any{
			"number": g.number, "state": "open", "mergeable": !g.conflicting,
			"base": map[string]string{"ref": g.base, "sha": liveBaseSHA},
			"head": map[string]string{"ref": "legion/" + g.key, "sha": g.sha},
		}
		if g.mergeState != "" {
			pull["mergeable_state"] = g.mergeState
		}
		g.write(w, pull)
	default:
		if answer, answered := g.also[rest]; answered {
			g.write(w, answer)
			return true
		}
		branch, isBranch := strings.CutPrefix(rest, "/git/ref/heads/")
		if !isBranch {
			return false
		}
		sha := liveBaseSHA
		if branch == "legion/"+g.key {
			sha = g.sha
		}
		g.write(w, map[string]any{"ref": "refs/heads/" + branch, "object": map[string]string{"sha": sha}})
	}
	return true
}

const liveBaseSHA = "123456789abcdef0123456789abcdef012345678"

func (g *liveGitHub) write(w http.ResponseWriter, value any) {
	if err := json.NewEncoder(w).Encode(value); err != nil {
		g.t.Errorf("write the GitHub stand-in's answer: %v", err)
	}
}

// firstLine is the first line of a task, for a note that should not carry a whole task.
func firstLine(task string) string {
	line, _, _ := strings.Cut(task, "\n")
	if len(line) > 120 {
		line = line[:120] + "…"
	}
	return line
}

func liveBatchQuery(req *http.Request) ([]int, bool) {
	var sent struct {
		Query string `json:"query"`
	}
	if json.NewDecoder(req.Body).Decode(&sent) != nil {
		return nil, false
	}
	var asked []int
	for _, match := range liveAlias.FindAllStringSubmatch(sent.Query, -1) {
		number, _ := strconv.Atoi(match[1])
		asked = append(asked, number)
	}
	return asked, len(asked) > 0
}

var liveAlias = regexp.MustCompile(`\w+: pullRequest\(number: (\d+)\)`)

func liveBatchNode(number int, head, branch, base string, mergeable bool, state string) map[string]any {
	spelled := "CONFLICTING"
	if mergeable {
		spelled = "MERGEABLE"
	}
	node := map[string]any{"number": number, "state": "OPEN", "headRefOid": head, "headRefName": branch, "baseRefName": base, "mergeable": spelled}
	if state != "" {
		node["mergeStateStatus"] = strings.ToUpper(state)
	}
	return node
}

func liveBatchAnswer(t *testing.T, asked []int, nodes map[int]map[string]any) string {
	t.Helper()
	repository := map[string]any{}
	for _, number := range asked {
		var node any
		if found, ok := nodes[number]; ok {
			node = found
		}
		repository[pullAlias(number)] = node
	}
	body, err := json.Marshal(map[string]any{"data": map[string]any{"repository": repository}})
	if err != nil {
		t.Errorf("encode the batch answer: %v", err)
	}
	return string(body)
}
