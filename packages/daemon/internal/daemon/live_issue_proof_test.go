//go:build e2e

// The harness of this package's live proofs of one issue on an open pull request, whose roles the
// fake runtime launches and the driver plays over the daemon's worker stream and HTTP routes:
// behind_entry_fence_live_test.go, conflict_no_takeover_live_test.go,
// conflict_merger_live_test.go, phase_entry_converge_live_test.go, parent_waits_live_test.go and
// held_merge_close_live_test.go,
// each built with `-tags e2e` by the script under scripts/e2e/ that bears its name. Each driver
// embeds liveIssueProof, liveProof (live_proof_test.go) grown for that one issue: the issue's seed,
// alone (seedImplementing) or as a root whose children run (seedGatedRoot), and the daemon's boot
// over the fake runtime; the reads of a claim's token, its launch and the issue's state; each
// role's agent, as the registered session it is over HTTP (liveSession) and as the turns a step
// plays on the shim (liveClaimant); GitHub's REST API for the pull request at the head the driver
// last pushed, and the create of a branch (liveGitHub); and a push to the issue's branch with
// GitHub's synchronize, and a push onto the base. firstLine, the cut of a prompt a note prints, is
// here too, for these drivers and the other e2e ones. What one proof alone drives stays in its
// driver.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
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

// liveIssueProof is what a live proof of one issue on an open pull request holds beyond
// liveProof: the fake runtime that launches every claim and the record of the worker stream it was
// built over, the issue and its pull request, GitHub's stand-in for that pull request, and the
// base pushes the proof has published.
type liveIssueProof struct {
	liveProof
	rt    *fake.Runtime
	built *built
	// key is the issue, its own tree, and number its pull request's — the run's own, since the
	// store a pod re-runs the proof against holds every earlier run's pull requests and a fact
	// names a pull request by its repository and number.
	key    string
	number int
	// base is the pull request's base branch, the repository's default, and title the issue's
	// title, which GitHub's events of its pull request carry too.
	base, title string
	// github is GitHub as this proof's daemon reads it, once serveGitHub has started it.
	github *liveGitHub
	// seq numbers the base pushes publishBasePush publishes, so each is its own envelope with its
	// own before and after commits rather than a second report of the one before it.
	seq int64
}

// newLiveIssueProof readies a proof of one issue over the broker newLiveProof reads, skipping as
// it does and naming script: the issue is the run's project's first, titled title, and its pull
// request, on base, is numbered from the run's own suffix.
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

// seedImplementing records the issue as the daemon would hold it at the moment its implementer
// began work: a root handed to Legion, implementing, holding its tree's admission slot, its
// lifecycle open under the workflow, on an open pull request at head, and its implementer's claim
// as a launch a previous daemon began and never recorded, serving run 1, which the boot
// relaunches. That last one is how a proof reaches a live implementer session without an
// operator's spawn. No phases row is written; each driver says why its proof wants none.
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
	// Every role the proof launches needs its prompt on disk, as the daemon's own launch writes it.
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		writePrompt(t, p.cfg, p.token(role))
	}
}

// seedGatedRoot records the issue as seedImplementing does, on an open pull request at head, as a
// root whose children run: its design gate is approved, in the store and on the board, so a child
// under it starts its phases; and its architect's claim is a launch a previous daemon began and
// never recorded, which the boot relaunches, with its prompt on disk as the daemon's own launch
// writes it.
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

// write runs body in one transaction against the daemon's own database, failing the test with what
// it was seeding on an error.
func (p *liveIssueProof) write(what string, body func(tx pgx.Tx) error) {
	p.t.Helper()
	if err := store.Transact(context.Background(), p.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return body(tx)
	}); err != nil {
		p.t.Fatalf("seed %s: %v", what, err)
	}
}

// boot starts the whole daemon on the seeded store through this package's whole-daemon harness
// (startDaemonLogging), with GitHub the stand-in serveGitHub started (the proof's github) and the
// two Apps' tokens workflowTokenRecorder's placeholders. The runtime provisions each claim's
// workspace itself (fake.Runtime's InPod), so a start reaches the fake's launch without the daemon
// cloning acme/widgets from github.com, which the tmux answer would have it try. tune, when not
// nil, sets what one proof's boot needs beyond that.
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

// token is the claim token of role on the proof's issue, as the daemon spells it.
func (p *liveIssueProof) token(role claim.Role) claim.Token {
	p.t.Helper()
	token, err := claim.NewToken(p.project, p.key, role)
	if err != nil {
		p.t.Fatal(err)
	}
	return token
}

// awaitLaunch waits for the running daemon to launch token's claim and returns that launch.
func (p *liveIssueProof) awaitLaunch(token claim.Token) runtime.SpawnSpec {
	p.t.Helper()
	testwait.Eventually(p.t, "the launch of "+string(token), func() bool { return p.launched(token) })
	return lastLaunch(p.t, p.rt, token)
}

// launched is whether the fake runtime has been asked to start a process for token.
func (p *liveIssueProof) launched(token claim.Token) bool {
	for _, call := range p.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			return true
		}
	}
	return false
}

// waitFor polls the state until want is true of the issue, and returns what it last saw.
func (p *liveIssueProof) waitFor(what string, want func(api.Issue) bool) api.Issue {
	p.t.Helper()
	var last api.Issue
	testwait.Eventually(p.t, what, func() bool {
		last = p.issue(p.key)
		return want(last)
	})
	return last
}

// push is the implementer's push of to onto from, subject the pushed commit's: GitHub's own copy
// of the pull request moves first, as it does on github.com, then the push and the synchronize
// Envoy relays (publishPush, publishSynchronize), and it returns once the head the daemon's record
// holds is the pushed one. The envelopes name no sender, as Envoy's did before it relayed one.
func (p *liveIssueProof) push(from, to, subject string) {
	p.t.Helper()
	p.pushAs(from, to, subject, "")
}

// pushAs is push made by sender, the GitHub account that pushed: the push names it as its pusher
// and its sender, and the synchronize names it as its sender with the head it moved from, as
// Envoy's relay of the two webhooks names them (packages/envoy/internal/contracts/normalize.go).
// The daemon takes the move's push by that sender (classify's arrivalPushes). An empty sender is
// push's envelopes.
func (p *liveIssueProof) pushAs(from, to, subject, sender string) {
	p.t.Helper()
	p.github.head(to)
	p.publishPush(from, to, subject, sender)
	p.publishSynchronize(from, to, sender)
	p.waitFor("the pull request at the pushed head "+to, func(got api.Issue) bool {
		return got.PullRequest != nil && got.PullRequest.Head == to
	})
}

// publishPush publishes the push of to onto from on the issue's branch, changing code, as Envoy
// relays a GitHub push (intake's decodePush reads it): the implementer's, with no sender, or
// sender's, which it names as its pusher and its sender. headSubject is the subject of the commit
// pushed, which the envelope carries and the daemon does not read.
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

// publishSynchronize publishes GitHub's synchronize of the pull request to head, as Envoy relays a
// GitHub pull-request event (intake's decodePullRequest reads it). With a sender it names that
// sender and before, the head the move left; with none it names neither.
func (p *liveIssueProof) publishSynchronize(before, head, sender string) {
	p.t.Helper()
	p.publishPullRequest(livePullRequestEvent{action: "synchronize", number: p.number, issue: p.key, head: head, base: p.base,
		title: p.title, updated: time.Now().UTC(), before: before, sender: sender}, fmt.Sprintf("pr-%d-synchronize-%s", p.number, head))
}

// publishBasePush publishes another pull request's merge onto the issue's base branch, as Envoy
// relays a GitHub push (intake's decodePush reads it as a BasePush, the notice that the base
// moved). Each is the next of seq, with before and after commits of its own.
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

// liveSession is one role's claim as its agent reaches the daemon's HTTP routes: the shim that
// dialled the worker stream with the boot token of the launch the fake runtime recorded, and the
// registration that exchanged that token for the session's capability secret. How the agent reads
// that connection is liveClaimant's, or a driver's own; what it does over HTTP is here.
type liveSession struct {
	p       *liveIssueProof
	token   claim.Token
	role    claim.Role
	session string
	secret  string
	sh      *shim
	// generation is the launch's, which the readiness names.
	generation uint64
}

// register brings the launched claim of role to a registered session, as its pane's shim and its
// agent do: it waits for the launch, makes the session the holder of its role on the proof's Envoy
// stand-in (noticeListener's holds), as the session's own claim of its role at its start makes it
// the holder the real listener names, dials the worker stream with the launch's boot token and
// registers the session. The holder is marked before the registration, so no publish the
// registration lets through finds the role unheld. ready then reports it ready.
func (p *liveIssueProof) register(role claim.Role, session string) *liveSession {
	t := p.t
	t.Helper()
	token := p.token(role)
	launch := p.awaitLaunch(token)
	p.built.mu.Lock()
	address := p.built.address
	p.built.mu.Unlock()
	p.notices.holds(string(token), session)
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
		generation: launch.Generation}
}

// ready reports the registered session ready on the launch it registered from.
func (c *liveSession) ready() {
	t := c.p.t
	t.Helper()
	if status, body := c.p.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: c.secret, Generation: c.generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", c.token, status, body)
	}
}

// grant is a capability grant minted for this session now, as its `legion` tool mints one per
// operation.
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

// handoff seeds on the run's Dispatch board version 1 of this claim's record of phase word,
// written by this claim's own registered session, as `dispatch handoff-write` leaves it, and
// answers its id. A completion of a file-backed phase names a record, and the daemon reads it
// back from Dispatch and refuses one another session wrote (api/handoff.go's handoffRecord), so
// a completion that names one writes its own first, as a worker does.
func (c *liveSession) handoff(word string) string {
	return c.p.board.handoff(c.p.key, word, c.session)
}

// complete reports this role's completion of the phase it works, from the turn it is in, naming
// handoffID, a handoff record of that phase this claim wrote, and returns the status and the
// refusal the daemon answered. Every record the board seeds is version 1 of its own id, so each
// completion that names one names version 1 and a record of its own, and no two are the same one;
// a completion with handoffID "" names no record and no version.
func (c *liveSession) complete(summary, commit, verdict, handoffID string) (int, api.Failure) {
	c.p.t.Helper()
	req := api.HandoffCompleteRequest{Summary: summary, Commit: commit, Verdict: verdict, HandoffID: handoffID}
	if handoffID != "" {
		req.HandoffVersion = 1
	}
	return c.completeWith(req)
}

// completeWith posts req, the completion whole as a pane sends it, with a grant minted for this
// session now, and returns the status and the refusal the daemon answered: what complete sends,
// and what a completion complete cannot name sends itself, as a retro's rating of the plan.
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

// liveClaimant is a role's registered session and the prompt whose turn it is working. The test
// goroutine reads the worker stream, answers state questions while taking a task, and posts an
// activity report before ending each turn.
type liveClaimant struct {
	*liveSession
	// turn is the id of the prompt the running turn answers, "" for a turn of the agent's own.
	turn string
}

// claimant brings the launched claim of role to ready, as its pane's shim and its agent do: it
// waits for the launch, dials the worker stream with the launch's boot token, registers the
// session and reports it ready.
func (p *liveIssueProof) claimant(role claim.Role, session string) *liveClaimant {
	p.t.Helper()
	c := &liveClaimant{liveSession: p.register(role, session)}
	c.ready()
	return c
}

// takeTask answers negotiations and state questions while reading the next task's prompt. It
// acknowledges the prompt as Oh My Pi does, starts the turn, and waits for the daemon to record
// the claim working on that delivery.
func (c *liveClaimant) takeTask(want string) shimwire.Prompt {
	t := c.p.t
	t.Helper()
	for {
		switch frame := c.sh.next().(type) {
		case shimwire.NegotiateProtocol:
			c.sh.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			c.sh.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeGetState, Success: true,
				Data: json.RawMessage(`{"isStreaming":false}`)})
		case shimwire.Prompt:
			if !strings.Contains(frame.Message, want) {
				t.Fatalf("the %s was prompted %q, want a task saying %q", c.role, frame.Message, want)
			}
			c.sh.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
			c.startTurn(frame.ID)
			return frame
		default:
			t.Fatalf("the daemon sent %#v while the %s was idle, want a prompt", frame, c.role)
		}
	}
}

// startTurn is the agent beginning a turn, on the prompt id when the daemon sent one and on
// nothing when the turn is its own. It returns once the daemon has recorded the claim working.
func (c *liveClaimant) startTurn(prompt string) {
	t := c.p.t
	t.Helper()
	c.sh.send(shimwire.AgentStart{})
	c.turn = prompt
	testwait.Eventually(t, fmt.Sprintf("the %s's turn running", c.role), func() bool {
		return c.p.d.claim(c.token).State == string(supervise.StateWorking)
	})
}

// endTurn reports that no work is running in the background, then sends agent_end. A turn that
// answers a prompt also sends its result (shimwire.PromptResult) to retire the task. It waits
// for the daemon to record the claim idle. It logs a refused report and continues because the
// plugin reports activity on a best-effort basis.
func (c *liveClaimant) endTurn() {
	t := c.p.t
	t.Helper()
	if err := c.p.d.reportActivity(c.token, c.session, c.secret, claim.BackgroundWork{}); err != nil {
		t.Logf("the %s's turn-end report was not sent: %v", c.role, err)
	}
	c.sh.send(shimwire.AgentEnd{})
	if c.turn != "" {
		c.sh.send(shimwire.PromptResult{ID: c.turn, AgentInvoked: true})
	}
	c.turn = ""
	testwait.Eventually(t, fmt.Sprintf("the %s out of its turn", c.role), func() bool {
		return c.p.d.claim(c.token).State == string(supervise.StateIdle)
	})
}

// liveGitHub is GitHub's REST API for acme/widgets as a live proof's daemon reads it: the one
// pull request at the head the driver last pushed, with its base, the `mergeable_state` a proof
// sets (mergeState, answers) with the head's check run beside it (answers), and its reviews as
// none (readReviews). Its GraphQL endpoint answers a batch's
// query of pull requests by number (the daemon's chunkQuery) with each it serves, as GraphQL
// spells the same answer (liveBatchNode), null for any other, and every other query as knowing no
// pull request. It also answers what a launch and a disarm read: any repository, with the proof's
// base as its default branch, and each branch of the proof's repository its also does not answer
// at a commit (the issue's branch at the pull request's head, any other at liveBaseSHA), at which
// no role file stands (404), which a launch reads before it composes the role
// (repositoryRoles.fetch); and the create of a branch (POST /git/refs) with 201, as GitHub answers
// a new ref (ghbranch.Create): the create of a child's issue branch, or of the branch of an issue
// that runs again. It answers a move read's reads (the daemon's readMoves) as GitHub does: a commit
// (GET /commits/{sha}) with its parents, and a compare (GET /compare/{base}...{head}) with how head
// stands to base, from the proof's repository (history, else origin) where it has one, else from
// the commits the proof made (commit); a proof can hold every read of a commit (holdCommits).
// Anything else is answered 404 unless the proof's also answers it, so a read the
// proof did not foresee fails the step that waited on it rather than reaching github.com. A
// liveIssueProof starts it with serveGitHub; late_completion_live_test.go, whose panes are real,
// starts one of its own.
type liveGitHub struct {
	t      *testing.T
	url    string
	key    string
	number int
	base   string
	// mergeState, when set, is the pull request's `mergeable_state`, which GitHub computes beside
	// `mergeable` ("clean" for one it would merge); unset, the answer carries none.
	mergeState string
	// reportEmptyChecks makes the batch show its head with no check runs or commit statuses.
	reportEmptyChecks bool
	// also is what one proof's stand-in answers beyond that, each answer by its path under
	// /repos/acme/widgets.
	also map[string]any
	mu   sync.Mutex
	// sha is the pull request's head on GitHub, which a push moves.
	sha string
	// conflicting is what GitHub's lazily computed `mergeable` answers: false once the base has
	// moved past the head, which the daemon reads twice to confirm and then decides on in the phase
	// the issue stands in (workflow's mergeability).
	conflicting bool
	// rollup, once a proof sets it (answers), is the state of the head's one check run as the
	// batch counts it in the head commit's statusCheckRollup, IN_PROGRESS or SUCCESS; "" leaves the
	// rollup to reportEmptyChecks.
	rollup string
	// origin, when set, is the bare repository whose Git merge of the base answers `mergeable`.
	origin string
	git    fixturegit.Runner
	// history, when set, is the bare repository whose commits answer a move read where origin,
	// whose merge answers `mergeable` too, is unset; commits is each commit a proof with neither
	// made, by sha, with its parents (commit).
	history string
	commits map[string][]string
	// heldCommits, while set, holds every read of a commit (holdCommits); moveReads is each read of
	// a commit or a compare the stand-in answered, oldest first, by its path under the repository.
	heldCommits chan struct{}
	moveReads   []string
}

// serveGitHub starts g as GitHub for this proof's pull request, at the head g's sha names and with
// what its also adds, and holds it as the proof's github.
func (p *liveIssueProof) serveGitHub(g *liveGitHub) {
	p.t.Helper()
	g.t, g.key, g.number, g.base = p.t, p.key, p.number, p.base
	g.url = githubtest.Server(p.t, githubtest.Spec{Handle: g.ServeHTTP})
	p.github = g
}

// head moves the pull request to sha, as a push does on GitHub.
func (g *liveGitHub) head(sha string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sha = sha
}

// conflicts makes GitHub answer `mergeable: false` for the head, as it does once the base has
// moved past it, and answer it mergeable again once the base has been merged forward.
func (g *liveGitHub) conflicts(yes bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.conflicting = yes
}

// answers makes GitHub answer the head's `mergeable_state` as state, and its one check run as
// still running or concluded a success in the rollup the batch carries beside it: GitHub's answer
// for a head whose required check runs (`blocked`, running) and once it passed (`clean`).
func (g *liveGitHub) answers(state string, running bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mergeState, g.rollup = state, "SUCCESS"
	if running {
		g.rollup = "IN_PROGRESS"
	}
}

// mergeable is the head's `mergeable`: origin's merge-tree with the base, else !conflicting.
func (g *liveGitHub) mergeable() bool {
	if g.origin == "" {
		return !g.conflicting
	}
	out, err := g.git.Try(g.origin, "git", "--git-dir", g.origin, "merge-tree", "--write-tree", "refs/heads/"+g.base, g.sha)
	// Exit 1 is a conflict only beside its CONFLICT line: Git exits 1 for a name it cannot merge too.
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 1 && strings.Contains(out, "CONFLICT (") {
		return false
	}
	if err != nil {
		g.t.Errorf("merge %s into %s in %s: %v\n%s", g.sha, g.base, g.origin, err, out)
	}
	return err == nil
}

func (g *liveGitHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !g.waitCommitHold(w, req) {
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

// batchNodes is every pull request the stand-in answers, by number, as the batch query spells
// each (liveBatchNode): its own pull request, on its base, and each one a proof's also answers at
// /pulls/<number> in GET /pulls/{number}'s shape.
func (g *liveGitHub) batchNodes() map[int]map[string]any {
	nodes := map[int]map[string]any{g.number: liveBatchNode(g.number, g.sha, "legion/"+g.key, g.base, g.mergeable(), g.mergeState)}
	switch {
	case g.rollup != "":
		nodes[g.number]["commits"] = map[string]any{"nodes": []any{
			map[string]any{"commit": map[string]any{"oid": g.sha, "statusCheckRollup": map[string]any{"contexts": map[string]any{
				"checkRunCountsByState":      []map[string]any{{"state": g.rollup, "count": 1}},
				"statusContextCountsByState": []map[string]any{},
			}}}},
		}}
	case g.reportEmptyChecks:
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

// answer writes the stand-in's answer to a GET of path, and says whether it had one.
func (g *liveGitHub) answer(w http.ResponseWriter, path string) bool {
	rest, ours := strings.CutPrefix(path, "/repos/"+liveRepo)
	if !ours {
		// Any other repository is answered as the launch reads it: a name and its default branch.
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
	case rest == fmt.Sprintf("/pulls/%d/reviews", g.number):
		g.write(w, []any{})
	case rest == fmt.Sprintf("/pulls/%d", g.number):
		pull := map[string]any{
			"number": g.number, "state": "open", "mergeable": g.mergeable(),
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
		if sha, isCommit := strings.CutPrefix(rest, "/commits/"); isCommit && !strings.Contains(sha, "/") {
			return g.answerCommit(w, rest, sha)
		}
		if basehead, isCompare := strings.CutPrefix(rest, "/compare/"); isCompare {
			return g.answerCompare(w, rest, basehead)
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

// liveBaseSHA is the commit the stand-in names for the base of its pull request and for every
// branch of its repository but the issue's.
const liveBaseSHA = "123456789abcdef0123456789abcdef012345678"

// liveForkSHA is the commit of the base an issue branch of the stand-in's was cut from, before the
// base moved on to liveBaseSHA (mergeOfBase). The stand-in gives liveBaseSHA no parents, so it does
// not reach liveForkSHA, and a compare of a head on liveForkSHA with liveBaseSHA answers diverged,
// as GitHub's does once the base has moved past the branch.
const liveForkSHA = "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0"

// write encodes value as the answer.
func (g *liveGitHub) write(w http.ResponseWriter, value any) {
	if err := json.NewEncoder(w).Encode(value); err != nil {
		g.t.Errorf("write the GitHub stand-in's answer: %v", err)
	}
}

// commit makes sha a commit of GitHub whose parents are parents, for a proof with no repository:
// a move read reads them (answerCommit), and a compare walks them (answerCompare).
func (g *liveGitHub) commit(sha string, parents ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.commits == nil {
		g.commits = map[string][]string{}
	}
	g.commits[sha] = parents
}

// mergeOfBase makes merge a commit that merges the base's head, liveBaseSHA, into head, a head of an
// issue branch cut from the base at liveForkSHA (commit): the merge brings commits of the base that
// head does not hold, so a move read finds liveBaseSHA the merge's parent of the base
// (GET /compare/{main}...liveBaseSHA identical) that brings something head lacks
// (GET /compare/{head}...liveBaseSHA diverged), as it does for a real merge of the base.
func (g *liveGitHub) mergeOfBase(merge, head string) {
	g.commit(head, liveForkSHA)
	g.commit(merge, head, liveBaseSHA)
}

// holdCommits holds every read of a commit, a move read's first read, from now until the returned
// release runs, which the test's end runs too, so a proof can read what the daemon does while the
// judgement of a move is on its way.
func (g *liveGitHub) holdCommits() (release func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	hold := make(chan struct{})
	g.heldCommits = hold
	var once sync.Once
	release = func() {
		once.Do(func() {
			g.mu.Lock()
			g.heldCommits = nil
			g.mu.Unlock()
			close(hold)
		})
	}
	g.t.Cleanup(release)
	return release
}

// waitCommitHold waits, where req reads a commit, while a proof holds those reads (holdCommits). It
// returns false if the daemon hangs up first, answering that request 503.
func (g *liveGitHub) waitCommitHold(w http.ResponseWriter, req *http.Request) bool {
	sha, isCommit := strings.CutPrefix(req.URL.Path, "/repos/"+liveRepo+"/commits/")
	if req.Method != http.MethodGet || !isCommit || strings.Contains(sha, "/") {
		return true
	}
	g.mu.Lock()
	hold := g.heldCommits
	g.mu.Unlock()
	if hold == nil {
		return true
	}
	select {
	case <-hold:
		return true
	case <-req.Context().Done():
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return false
	}
}

// movesRead is each read of a commit or a compare the stand-in answered, oldest first, by its path
// under the repository (/commits/{sha}, /compare/{base}...{head}).
func (g *liveGitHub) movesRead() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.moveReads)
}

// repository is the bare repository whose commits answer a move read: history, else origin, ""
// for a proof with neither, whose commits are those it made (commit).
func (g *liveGitHub) repository() string {
	if g.history != "" {
		return g.history
	}
	return g.origin
}

// answerCommit answers GET /commits/{sha} (rest, under the repository) with the commit's parents,
// and says whether it knows the commit: a commit it does not know is answered 404.
func (g *liveGitHub) answerCommit(w http.ResponseWriter, rest, sha string) bool {
	var parents []string
	if repo := g.repository(); repo != "" {
		out, err := g.git.Try(repo, "git", "--git-dir", repo, "rev-list", "--parents", "-n", "1", sha)
		fields := strings.Fields(out)
		if err != nil || len(fields) == 0 || fields[0] != sha {
			return false
		}
		parents = fields[1:]
	} else {
		known := false
		if parents, known = g.commits[sha]; !known {
			return false
		}
	}
	g.moveReads = append(g.moveReads, rest)
	listed := []map[string]string{}
	for _, parent := range parents {
		listed = append(listed, map[string]string{"sha": parent})
	}
	g.write(w, map[string]any{"sha": sha, "parents": listed})
	return true
}

// answerCompare answers GET /compare/{base}...{head} (rest, under the repository) with the status
// GitHub gives: identical, behind where head is an ancestor of base, ahead where base is one of
// head, else diverged. In the proof's repository each name is resolved as Git resolves it, a branch
// by its ref; with none, a branch stands where GET /git/ref/heads/{branch} says (the issue's at the
// head, every other at liveBaseSHA), a commit name is one the proof made (commit) or liveBaseSHA,
// and ancestry walks the commits the proof made. It says whether it could resolve both: a name it
// cannot is answered 404, as GitHub answers a commit it does not hold.
func (g *liveGitHub) answerCompare(w http.ResponseWriter, rest, basehead string) bool {
	baseRef, headRef, cut := strings.Cut(basehead, "...")
	if !cut {
		return false
	}
	var base, head string
	var behind, ahead bool
	if repo := g.repository(); repo != "" {
		resolve := func(ref string) string {
			out, err := g.git.Try(repo, "git", "--git-dir", repo, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
			if err != nil {
				return ""
			}
			return strings.TrimSpace(out)
		}
		if base, head = resolve(baseRef), resolve(headRef); base == "" || head == "" {
			return false
		}
		ancestor := func(a, b string) bool {
			_, err := g.git.Try(repo, "git", "--git-dir", repo, "merge-base", "--is-ancestor", a, b)
			return err == nil
		}
		behind, ahead = ancestor(head, base), ancestor(base, head)
	} else {
		resolve := func(ref string) string {
			_, made := g.commits[ref]
			switch {
			case made || ref == liveBaseSHA:
				return ref
			case ref == "legion/"+g.key:
				return g.sha
			case liveSHA.MatchString(ref):
				return ""
			}
			return liveBaseSHA
		}
		if base, head = resolve(baseRef), resolve(headRef); base == "" || head == "" {
			return false
		}
		behind, ahead = g.madeAncestor(head, base), g.madeAncestor(base, head)
	}
	status := "diverged"
	switch {
	case base == head:
		status = "identical"
	case behind:
		status = "behind"
	case ahead:
		status = "ahead"
	}
	g.moveReads = append(g.moveReads, rest)
	g.write(w, map[string]any{"status": status, "base_commit": map[string]string{"sha": base}})
	return true
}

// madeAncestor says whether ancestor is commit or reachable from it over the parents of the commits
// the proof made (commit).
func (g *liveGitHub) madeAncestor(ancestor, commit string) bool {
	if commit == ancestor {
		return true
	}
	for _, parent := range g.commits[commit] {
		if g.madeAncestor(ancestor, parent) {
			return true
		}
	}
	return false
}

// liveSHA is a full commit name.
var liveSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// firstLine is the first line of a task, for a note that should not carry a whole prompt.
func firstLine(task string) string {
	line, _, _ := strings.Cut(task, "\n")
	if len(line) > 120 {
		line = line[:120] + "…"
	}
	return line
}

// liveBatchQuery reads req, a POST to the GraphQL endpoint, as a batch's query of pull requests by
// number (the daemon's chunkQuery), and answers the numbers it asks for and whether it is one: any
// other query is none.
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

// liveAlias is one pull request a batch's query asks for by number, under its alias.
var liveAlias = regexp.MustCompile(`\w+: pullRequest\(number: (\d+)\)`)

// liveBatchNode is one open pull request as the batch query answers it: number at head on branch,
// on base, GitHub's `mergeable` as GraphQL spells it (MERGEABLE or CONFLICTING), and its merge
// state in GraphQL's capitals, none where the REST answer carries none.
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

// liveBatchAnswer is the batch query's answer to asked: each number nodes holds under its alias
// (the daemon's pullAlias), and null for each other.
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
