// The live proof's driver for dispatch://INFRA-980's acceptance line A8: the admission cap counts
// the issues the daemon has started rather than the trees, and a parent's own phases come after
// its children's.
// It boots the whole daemon on a real Postgres, drives one root with two children and one second
// tree through the daemon's own intake and routes, and reads GET /legion/v1/state at each step.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// own whole-daemon harness (startDaemonLogging), so the proof exercises the real configuration
// load, the real store and its migrations, the real HTTP API, the real claim supervision, the real
// openWorkflow, the real JetStream consumers and the real outbox lanes. Facts enter only by the
// transports production has — the GitHub envelopes of the ENVOY_NOTIFICATIONS stream and the
// daemon's own HTTP routes, called as the tree's architect with a capability grant its session
// bought — and every step is judged by what GET /legion/v1/state answers, with the Dispatch
// stand-in's record of what the daemon wrote to it and the architect's own notices beside it.
// Nothing reads the store to judge a step, and nothing calls into the workflow package.
//
// Unlike this package's other live proofs it carries no `e2e` build tag and has no script of its
// own: it runs in the ordinary `go test ./internal/daemon/`, over the broker that package's other
// tests take (newLiveProofOn over workflowNATS), which is where the plan this work follows puts
// A8. Everything else is the shared harness: Dispatch is liveProof's board (liveDispatch), Envoy's
// listener its noticeListener, GitHub the stand-in below, and no agent runs — every claim is
// launched by the package's fake runtime and reached over the daemon's own routes. The records
// that put the two trees at the first step are seeded through the store, as every daemon test
// seeds its fixture; what is driven is the change.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	// Both children and the accepting issue fill the ceiling; their waiting parent reserves none.
	admissionIssuesCap = 3
	// admissionIssuesCheck is the one required check of the second tree's pull request, which goes
	// red under it.
	admissionIssuesCheck = "ci"
	// admissionIssuesHead is that pull request's head, the commit the red settles on.
	admissionIssuesHead = "head-accepting"
)

// admissionIssuesLive is one run of the proof: the booted daemon, the keys of the two trees it
// drives, the architect session of the tree whose children it releases and moves to backlog, and
// the stand-ins the steps read the daemon's own writes back from.
type admissionIssuesLive struct {
	liveProof
	rt    *fake.Runtime
	built *built
	// root is the parent whose phases wait for its children; childOne and childTwo are the two
	// children Dispatch shows beneath it, filed and not yet released.
	root, childOne, childTwo string
	// accepting is the second tree's already permitted root, which keeps its row from acceptance
	// through the backward move to implementing.
	accepting   string
	acceptingPR int
	// architect is the root's architect session, registered once over the daemon's own routes.
	architect *admissionIssuesArchitect
	// seq is the Dispatch sequence of the newest issue event this run published (publishStatus).
	// It starts at 1, the last_seq the Dispatch stand-in answers for every issue
	// (liveDispatch.issueBody), so every event lies past the reading a route's status write was
	// fenced on, as Dispatch's fence puts the event of that write: an event of the issue at or
	// below that reading is none of the write's, and leaves its row to hold the issue's later
	// events (intake's PendingOwnWrite).
	seq     int
	workers *stepRecordsRig
	slots   map[string]api.SlotView
	// deliveries is each taken prompt's logical delivery, and attempts the exact request id an
	// open claimant turn records for that same delivered prompt.
	deliveries   map[string]string
	attempts     map[string]string
	returnedTask string
}

// admissionIssuesArchitect is the root's architect session as its agent holds it: the session its
// registration named and the capability secret that registration returned, which buys its grants.
type admissionIssuesArchitect struct {
	session string
	secret  string
}

// The cap counts both children's runs and the second tree's acceptance, not just trees.
// A backward move continues on the same row at the full ceiling. Only after both children
// leave can their parent's first phase start.
func TestTheCapCountsIssuesAndAParentWaitsForItsChildrenLive(t *testing.T) {
	t.Parallel()
	r := newAdmissionIssuesLive(t)
	r.step("step1-acceptance-counts-and-the-parent-waits", r.acceptanceCountsWhileParentWaits)
	r.step("step2-both-children-and-acceptance-fill-the-ceiling", r.childrenFillTheCeiling)
	r.step("step3-the-backward-move-keeps-its-row-and-runs", r.backwardMoveContinues)
	r.step("step4-the-parent-starts-only-after-both-children-leave", r.childrenLeaveBeforeParentStarts)
}

// newAdmissionIssuesLive boots the daemon over the package's broker with the two trees already
// recorded, and registers the root's architect.
func newAdmissionIssuesLive(t *testing.T) *admissionIssuesLive {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.AdmissionCap = admissionIssuesCap
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	rt := fake.NewRuntime()
	// The runtime provisions each claim's workspace itself (fake.Runtime's InPod), so a launch
	// reaches the fake without the daemon cloning acme/widgets from github.com, which the tmux
	// answer would have it try and which no machine can do: that repository does not exist.
	rt.InPod = true
	r := &admissionIssuesLive{
		liveProof: proof, rt: rt, built: &built{},
		root: proof.cfg.Project + "-1", childOne: proof.cfg.Project + "-2", childTwo: proof.cfg.Project + "-3",
		accepting: proof.cfg.Project + "-4", acceptingPR: int(number) + 1, seq: 1,
	}
	r.seedTrees()
	r.slots, r.deliveries, r.attempts = map[string]api.SlotView{}, map[string]string{}, map[string]string{}
	r.workers = &stepRecordsRig{liveProof: r.liveProof, rt: r.rt, built: r.built, logs: &syncBuffer{},
		walkIssue: walkIssue{key: r.root}, claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(t)
	o.taskConfirmedApplied = r.workers.confirmations.add
	logger := slog.New(slog.NewMultiHandler(r.log().Handler(), slog.NewJSONHandler(r.workers.logs, nil)))
	r.d = startDaemonLogging(t, r.cfg, o, logger)
	r.workers.d = r.d
	r.architect = r.registerArchitect()
	return r
}

// admissionIssuesGitHub is GitHub as this proof's daemon reads it: every repository has default
// branch main at one commit, each issue branch the workflow creates there is taken, and its
// GraphQL root knows no pull request, so each disarm the workflow queues finishes with nothing
// armed to take back. Nothing else is answered, and nothing reaches github.com.
func admissionIssuesGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		case r.Method == http.MethodGet && isRepository && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && isRepository && strings.HasSuffix(rest, "/git/ref/heads/main"):
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"base-main"}}`)
		case r.Method == http.MethodPost && isRepository && strings.HasSuffix(rest, "/git/refs"):
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}

// seedTrees records the two trees as the daemon would hold them at the moment this proof begins,
// and this fixture writes no admission row for either: the root at admitted with its design
// gate approved, so its architect's spec is written and its own first phase is the next thing
// due, and two children filed beneath it in Dispatch that no release has run yet; and the
// second tree's root in accepting on its reviewed, open pull request, whose base requires one
// check. Each tree's lifecycle is open under the workflow, and each architect's claim is a
// launch a previous daemon began and never recorded, which this boot relaunches — which is how
// the proof reaches a live architect session without the operator's spawn, which would take
// the tree's lifecycle from the workflow.
func (r *admissionIssuesLive) seedTrees() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.board.show(r.root, "in_progress")
	r.board.show(r.accepting, "needs_review")
	// Dispatch shows the root's spec approved at its latest version, as its gate row records it, for
	// the read before the root's first phase starts (the outbox's designGateStandsInDispatch).
	r.board.approve("spec-"+r.root, 1, 1)
	for _, child := range []string{r.childOne, r.childTwo} {
		r.board.place(child, "backlog", r.root, false)
	}
	approved := 1
	r.write("the two trees", func(tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, r.records, record.Issue{
			Key: r.root, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.root, Project: r.cfg.Project,
			Title: "the parent whose children go first", Phase: phase.Admitted, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "A1", LastDispatchSeq: 1, HandedOver: true,
		}); err != nil {
			return err
		}
		// EverOpened is what tells a root whose architect is still writing its spec from one
		// whose gate has opened and whose children now do the work.
		if err := r.records.PutGate(ctx, tx, record.DesignGate{
			Issue: r.root, ArtifactID: "spec-" + r.root, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		}); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: r.accepting, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.accepting, Project: r.cfg.Project,
			Title: "the second tree, accepting", Phase: phase.Accepting, Generation: 1, Status: "needs_review",
			DispatchStatus: "needs_review", Rank: "A2", LastDispatchSeq: 1, HandedOver: true,
		}, phase.Accepting); err != nil {
			return err
		}
		if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: r.accepting, Repo: liveRepo, Number: r.acceptingPR,
			Branch: "legion/" + r.accepting, HeadSHA: admissionIssuesHead, CheckedHead: admissionIssuesHead,
			CheckRuns: []record.AttemptRun{{Name: admissionIssuesCheck, ID: 1}}, Failing: []string{},
		}); err != nil {
			return err
		}
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{
			Issue: r.accepting, Role: claim.RoleImplementer, Claim: "seeded-implementer", HandoffCommit: "implement-1",
		}); err != nil {
			return err
		}
		return r.records.PutPhase(ctx, tx, record.PhaseRow{
			Issue: r.accepting, Role: claim.RoleReviewer, Claim: "seeded-reviewer", HandoffRecord: "review-1", HandoffVersion: 1,
			Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: admissionIssuesHead},
		})
	})
	// The mirror of Dispatch's board, as the boot listing of the project leaves it: the daemon
	// reads a parent's children from the mirror rather than from Dispatch, so the two filed
	// children have a row each naming the parent whose first phase they hold.
	r.write("the Dispatch mirror of the board", func(tx pgx.Tx) error {
		for _, reading := range []record.DispatchReading{
			{Key: r.root, Project: r.cfg.Project, Seq: 1,
				Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)},
			{Key: r.accepting, Project: r.cfg.Project, Seq: 1,
				Status: record.Carry("needs_review"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)},
			{Key: r.childOne, Project: r.cfg.Project, Seq: 1,
				Status: record.Carry("backlog"), Parent: record.Carry(r.root), Blockers: record.Carry[[]string](nil)},
			{Key: r.childTwo, Project: r.cfg.Project, Seq: 1,
				Status: record.Carry("backlog"), Parent: record.Carry(r.root), Blockers: record.Carry[[]string](nil)},
		} {
			if err := r.records.PutDispatchIssue(ctx, tx, reading); err != nil {
				return err
			}
		}
		return nil
	})
	for _, key := range []string{r.root, r.accepting} {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", key, err)
		}
		architect := r.token(key, claim.RoleArchitect)
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: architect, Project: r.project, Tree: key, Issue: key, Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		}); err != nil {
			t.Fatalf("record the architect's unfinished launch on %s: %v", key, err)
		}
		writePrompt(t, r.cfg, architect)
	}
	r.note("seeded: %s at admitted with its gate approved and %s and %s filed beneath it in backlog; %s accepting on pull request #%d at %s, requiring [%s]; cap %d, no slot taken",
		r.root, r.childOne, r.childTwo, r.accepting, r.acceptingPR, admissionIssuesHead, admissionIssuesCheck, admissionIssuesCap)
}

// write runs body in one transaction against the daemon's own database, failing the test with what
// it was seeding on an error.
func (r *admissionIssuesLive) write(what string, body func(tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return body(tx)
	}); err != nil {
		r.t.Fatalf("seed %s: %v", what, err)
	}
}

// token is the claim token of role on issue, as the daemon spells it.
func (r *admissionIssuesLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// registerArchitect brings the root's relaunched architect claim to ready, as its pane's shim and
// its agent do: it waits for the launch, dials the worker stream with the launch's boot token,
// registers the session and reports it ready.
func (r *admissionIssuesLive) registerArchitect() *admissionIssuesArchitect {
	return r.registerArchitectOf(r.root, "ses_architect")
}

// registerArchitectOf is registerArchitect for any tree root of the run, under the session name
// given: the second tree's architect registers the same way, and its grant is what sends its own
// issue back.
func (r *admissionIssuesLive) registerArchitectOf(root, session string) *admissionIssuesArchitect {
	t := r.t
	t.Helper()
	token := r.token(root, claim.RoleArchitect)
	testwait.Eventually(t, "the launch of "+string(token), func() bool {
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
		})
	})
	launch := lastLaunch(t, r.rt, token)
	dialShim(t, r.built.address, launch.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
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
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	return &admissionIssuesArchitect{session: session, secret: registered.Secret}
}

// grant is a capability grant minted for the root's architect now, as its `legion` tool mints one
// per operation.
func (r *admissionIssuesLive) grant() string {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: r.architect.session, Secret: r.architect.secret, Tree: r.root, Issue: r.root}, false)
	if status != http.StatusOK {
		t.Fatalf("the architect's grant = %d %s, want 200", status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		t.Fatalf("decode the architect's grant: %v", err)
	}
	return granted.GrantID
}

// quoted is GET /legion/v1/state now, with its `admission` member printed under the step as the
// route served it and one line per issue of the run naming the fields the step turns on. Every
// assertion of this proof reads the value it returns, so what the run prints is the answer the
// step was judged on.
func (r *admissionIssuesLive) quoted(what string) api.State {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d %s, want 200", status, body)
	}
	var served struct {
		Admission json.RawMessage `json:"admission"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	r.note("%s: admission %s", what, served.Admission)
	for _, key := range []string{r.root, r.childOne, r.childTwo, r.accepting} {
		issue, recorded := state.Issues[key]
		if !recorded {
			r.note("   issues.%s: the state records no such issue", key)
			continue
		}
		r.note("   issues.%s: phase %s, status %s, tree %s, slot %s", key, issue.Phase, issue.Status, issue.Tree, slotOf(issue))
	}
	return state
}

// slotOf is an issue's slot as a line of a step's output: its index and the moment it took it, or
// that it holds none.
func slotOf(issue api.Issue) string {
	if issue.Slot == nil {
		return "none"
	}
	return fmt.Sprintf("index %d taken %s", issue.Slot.Index, issue.Slot.AdmittedAt.UTC().Format(time.RFC3339))
}

// waitForState polls GET /legion/v1/state until want holds of it, then prints and returns that
// answer under the step's heading. A wait that gives up prints the answer it last had, since that
// is what the step was judged on either way.
func (r *admissionIssuesLive) waitForState(what string, want func(api.State) bool) api.State {
	r.t.Helper()
	held := false
	defer func() {
		if !held {
			r.quoted("the last answer before the wait for " + what + " gave up")
		}
	}()
	testwait.Eventually(r.t, what, func() bool { return want(r.d.state()) })
	held = true
	return r.quoted(what)
}

// holders is the issues `admission.active` names, sorted, which is the set the cap counts.
func holders(state api.State) []string {
	return slices.Sorted(slices.Values(state.Admission.Active))
}

// blockedBy is what `admission.blocked` says key waits on, nil when it names key at all.
func blockedBy(state api.State, key string) []string {
	for _, row := range state.Admission.Blocked {
		if row.Issue == key {
			return row.BlockedBy
		}
	}
	return nil
}

// The parent's open children hold its first phase, but the second tree's runnable acceptance
// counts as one row, including when this boot restores a legacy run's missing row.
func (r *admissionIssuesLive) acceptanceCountsWhileParentWaits() {
	t := r.t
	state := r.waitForState("acceptance counted while the parent waits", func(state api.State) bool {
		return len(state.Admission.Trees) == 2 && slices.Equal(holders(state), []string{r.accepting}) &&
			blockedBy(state, r.root) != nil
	})
	if trees := state.Admission.Trees; !slices.Equal(trees, []string{r.root, r.accepting}) {
		t.Fatalf("admission.trees = %v, want %s and %s", trees, r.root, r.accepting)
	}
	if want := []string{r.childOne, r.childTwo}; !slices.Equal(blockedBy(state, r.root), want) {
		t.Fatalf("parent blocked by %v, want %v", blockedBy(state, r.root), want)
	}
	if got := state.Issues[r.root]; got.Phase != phase.Admitted || got.Tree != r.root || got.Slot != nil {
		t.Fatalf("the waiting parent = %+v, want admitted in its own tree without a row", got)
	}
	acceptance := state.Issues[r.accepting]
	if acceptance.Phase != phase.Accepting || acceptance.Slot == nil {
		t.Fatalf("the accepting run = %+v, want its one counted row", acceptance)
	}
	r.slots[r.accepting] = *acceptance.Slot
	told := r.waitArchitectNotices(r.root, "children-first", 1)
	r.note("read back: one children-first notice on %s's architect topic — %s", r.root, told[0].Payload)
}

// Each released child takes its own row. Together with acceptance the three fill the ceiling.
func (r *admissionIssuesLive) childrenFillTheCeiling() {
	t := r.t
	status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release",
		api.WaveReleaseRequest{GrantID: r.grant(), Issues: []string{r.childOne, r.childTwo}}, false)
	if status != http.StatusOK {
		t.Fatalf("release both children: %d %s", status, body)
	}
	for _, child := range []string{r.childOne, r.childTwo} {
		r.publishStatus(child, "todo", r.root, dispatch.DaemonSession(child))
	}
	state := r.waitForState("acceptance and both children fill the ceiling", func(state api.State) bool {
		return slices.Equal(holders(state), []string{r.childOne, r.childTwo, r.accepting})
	})
	if state.Admission.Cap != 3 || len(state.Admission.Active) != state.Admission.Cap {
		t.Fatalf("active %v at cap %d, want all three rows filling the ceiling", state.Admission.Active, state.Admission.Cap)
	}
	indices := map[int]string{r.slots[r.accepting].Index: r.accepting}
	for _, child := range []string{r.childOne, r.childTwo} {
		got := state.Issues[child]
		if got.Phase != phase.Planning || got.Slot == nil || got.Tree != r.root {
			t.Fatalf("%s = %+v, want planning in its parent's tree on its own row", child, got)
		}
		if other, duplicate := indices[got.Slot.Index]; duplicate {
			t.Fatalf("%s and %s share slot index %d", child, other, got.Slot.Index)
		}
		indices[got.Slot.Index] = child
		r.slots[child] = *got.Slot
		// Consume each actual queued start over the existing claimant protocol before
		// measuring the backward move, so an unchanged field alone cannot prove delivery.
		prompt := r.workers.workerOf(child, claim.RolePlanner).take()
		if !strings.Contains(prompt.Message, "Issue: "+child+".") || !strings.Contains(prompt.Message, "Phase: planning.") {
			t.Fatalf("%s's delivered task = %q, want its planning task", child, prompt.Message)
		}
		r.deliveries[child], r.attempts[child] = prompt.DeliveryID, prompt.ID
	}
	if got := state.Issues[r.root]; got.Slot != nil || got.Phase != phase.Admitted {
		t.Fatalf("parent = %+v, want admitted without a reserved row", got)
	}
	if want := []string{r.childOne, r.childTwo}; !slices.Equal(blockedBy(state, r.root), want) {
		t.Fatalf("parent blocked by %v, want both children %v", blockedBy(state, r.root), want)
	}
	r.keepsCountedRows(state)
}

// The backward move retains capacity and delivers its actual implementing task at the full
// ceiling. It neither queues for readmission nor changes either child's row or delivered start.
func (r *admissionIssuesLive) backwardMoveContinues() {
	t := r.t
	r.sendBackFromAccepting()
	state := r.waitForState("the backward move continues at the full ceiling", func(state api.State) bool {
		return state.Issues[r.accepting].Phase == phase.Implementing &&
			slices.Equal(holders(state), []string{r.childOne, r.childTwo, r.accepting}) &&
			!slices.Contains(state.Admission.Waiting, r.accepting)
	})
	r.keepsCountedRows(state)
	r.workers.walkIssue = walkIssue{key: r.accepting}
	prompt := r.workers.workerOf(r.accepting, claim.RoleImplementer).take()
	for _, want := range []string{"Issue: " + r.accepting + ".", "Phase: implementing.", "the acceptance round asks for one more change"} {
		if !strings.Contains(prompt.Message, want) {
			t.Fatalf("the backward move delivered %q, want %q", prompt.Message, want)
		}
	}
	r.deliveries[r.accepting], r.attempts[r.accepting], r.returnedTask = prompt.DeliveryID, prompt.ID, prompt.Message
	testwait.Eventually(t, "Dispatch receives the backward move's in_progress write", func() bool {
		return r.board.wrote(r.accepting, "in_progress")
	})
	for _, stranded := range state.StrandedClaims {
		if stranded.Issue == r.accepting {
			t.Fatalf("the continuing issue's %s is stranded despite its delivered implementing task", stranded.Role)
		}
	}
	r.keepsDeliveredStart(r.childOne, claim.RolePlanner)
	r.keepsDeliveredStart(r.childTwo, claim.RolePlanner)
}

// Slot state can change from accepting to working; the admission identity and time cannot.
func (r *admissionIssuesLive) keepsCountedRows(state api.State) {
	r.t.Helper()
	for key, before := range r.slots {
		got := state.Issues[key].Slot
		if got == nil || got.Index != before.Index || !got.AdmittedAt.Equal(before.AdmittedAt) {
			r.t.Fatalf("%s's row = %+v, want original index %d and admission time %s", key, got, before.Index, before.AdmittedAt)
		}
	}
}

// The existing claimant records the request id of each delivered prompt whose turn remains open.
// Comparing that exact attempt catches replacing, resending or adding work, not merely a nonempty
// task field. The prompt's logical delivery is kept beside it and named in failures.
func (r *admissionIssuesLive) keepsDeliveredStart(issue string, role claim.Role) {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	worker := r.workers.claims[token]
	if worker == nil {
		r.t.Fatalf("%s has no attached %s claimant", issue, role)
	}
	worker.mu.Lock()
	open := slices.Clone(worker.open)
	worker.mu.Unlock()
	if want := []string{r.attempts[issue]}; !slices.Equal(open, want) || want[0] == "" || r.deliveries[issue] == "" {
		r.t.Fatalf("%s's open task attempts = %v, want the original %v of delivery %q", issue, open, want, r.deliveries[issue])
	}
}

// The first child leaving cannot start its parent. Once both have left, the parent may use
// their released capacity, while the unrelated continuation keeps the row and task it had.
func (r *admissionIssuesLive) childrenLeaveBeforeParentStarts() {
	t := r.t
	r.publishStatus(r.childOne, "backlog", r.root, r.architect.session)
	r.waitForState("the first child's leave does not start its parent", func(state api.State) bool {
		return state.Issues[r.childOne].Slot == nil && state.Issues[r.childOne].Status == "backlog" &&
			state.Issues[r.root].Slot == nil && state.Issues[r.root].Phase == phase.Admitted &&
			slices.Equal(blockedBy(state, r.root), []string{r.childTwo})
	})
	r.publishStatus(r.childTwo, "backlog", r.root, r.architect.session)
	state := r.waitForState("the parent starts after both children leave", func(state api.State) bool {
		return slices.Equal(holders(state), []string{r.root, r.accepting}) &&
			state.Issues[r.root].Phase == phase.Planning
	})
	if blocked := blockedBy(state, r.root); blocked != nil {
		t.Fatalf("parent still blocked by %v after both children left", blocked)
	}
	for _, child := range []string{r.childOne, r.childTwo} {
		if got := state.Issues[child]; got.Slot != nil || got.Status != "backlog" {
			t.Fatalf("child %s = %+v, want backlog without a row", child, got)
		}
	}
	before := r.slots[r.accepting]
	got := state.Issues[r.accepting]
	if got.Slot == nil || got.Slot.Index != before.Index || !got.Slot.AdmittedAt.Equal(before.AdmittedAt) ||
		got.Phase != phase.Implementing || slices.Contains(state.Admission.Waiting, r.accepting) {
		t.Fatalf("the continuing issue = %+v, want its original row, implementing without readmission", got)
	}
	r.keepsDeliveredStart(r.accepting, claim.RoleImplementer)
	r.note("the parent's planning starts after both children leave; %s keeps delivery %s and task %q",
		r.accepting, r.deliveries[r.accepting], r.returnedTask)
}

// publishStatus publishes Dispatch's own event of key's move to status under parent, written by
// session, which the daemon's consumer reads as it reads any issue event. session is the daemon's
// own (dispatch.DaemonSession) for the event Dispatch relays for a write the architect's route made,
// or the architect's registered session for the architect's own write in Dispatch. The board is
// moved with it, as Dispatch's board moves, and stores the event (publishDispatch).
func (r *admissionIssuesLive) publishStatus(key, status, parent, session string) {
	r.t.Helper()
	r.board.place(key, status, parent, false)
	r.seq++
	actor := map[string]string{"kind": "session", "id": session}
	r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "project": r.cfg.Project, "seq": r.seq, "type": "issue.updated",
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": key, "status": status, "title": key, "parent": parent, "rank": "M",
			"labels": liveDispatchLabels(false), "last_seq": r.seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
		},
	})
	r.note("drove Dispatch's own event of that write: %s is %s under %s, actor %s", key, status, parent, session)
}

// sendBackFromAccepting is the architect's request_backward_move of the accepting issue to
// implementing, through the daemon's own route, with the grant its architect holds.
func (r *admissionIssuesLive) sendBackFromAccepting() {
	r.t.Helper()
	architect := r.registerArchitectOf(r.accepting, "ses_accepting_architect")
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: architect.session, Secret: architect.secret, Tree: r.accepting, Issue: r.accepting}, false)
	if status != http.StatusOK {
		r.t.Fatalf("the grant of %s's architect = %d %s, want 200", r.accepting, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		r.t.Fatalf("decode the grant of %s's architect: %v", r.accepting, err)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/phase/backward",
		api.PhaseBackwardRequest{GrantID: granted.GrantID, Issue: r.accepting, To: phase.Implementing, Reason: "the acceptance round asks for one more change"}, false)
	if status != http.StatusOK {
		r.t.Fatalf("request_backward_move of %s = %d %s, want 200", r.accepting, status, body)
	}
	r.note("drove %s's own architect's backward move of it from accepting to implementing", r.accepting)
}
