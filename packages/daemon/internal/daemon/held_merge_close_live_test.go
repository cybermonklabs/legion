//go:build e2e

// The live proof's driver of the owning architect's done on a merged child held with its task
// stopped. A child held from admitted for its stopped task (holdReason task-stopped), whose own pull
// request merged in its current generation, stands in verifying at that merge in the move its
// owning architect's done makes, and its checks then close it or keep it waiting; nothing else
// changes. scripts/e2e/held-merge-close.sh builds this driver with `-tags e2e` and owns the
// nats-server it runs against, through the run lib/live-daemon-proof.sh makes around every
// whole-daemon live proof. The PostgreSQL is the one LEGION_TEST_PG_DSN names, and the script
// starts none.
//
// One booted daemon runs one tree: a root implementing in its slot, whose architect's relaunched
// claim registers over the daemon's own routes as the session that writes each done, and seven
// children under it, one for each scenario. Each scenario is a subtest of its own, in the order
// below, on its own child; it prints `== <subtest>`, what it drove and read back, and `ok
// <subtest>`, or `FAIL <subtest> at <assertion>` at the first of its named assertions that does
// not hold. Every wait in a subtest is bounded (heldMergeCloseWait) and fails that subtest alone,
// so a scenario that fails leaves the others running: the negative controls read which subtests
// failed, and at which assertion.
//
//   - a: the held child's pull request merges, and the root's architect writes done on it: in the
//     move the done makes GET /legion/v1/state shows it in verifying at status testing and
//     generation 1, with its stored wait (`closeWait`) waiting since the merge.
//   - b: the same, on a child whose one check has a pass at its merge: its checks close it, and it
//     reaches done with the status done, which the daemon writes; after Dispatch's echoes it is
//     still done at generation 1.
//   - c: the same, on a child whose one check has no result: it stays in verifying with no done
//     written, and the close-wait.md the daemon uploads names that check.
//   - e: the same, on a child whose one check has no result, read after Dispatch's echo of each
//     status write the daemon posted for it: it still stands in verifying at status testing and
//     generation 1, Dispatch shows testing, and so it stays over liveSettle.
//   - g: the same, on a child whose one check has no result and whose first status write after
//     its architect's done Dispatch refuses once, 409 ISSUE_CHANGED, as Dispatch does where an event
//     that changes no status, the close-wait.md upload the move queues or a comment, lands between
//     the outbox's read of the issue and its write: after the daemon's retry and Dispatch's echo of
//     each status write the board took, Dispatch shows the child at testing, not done, and it
//     stands in verifying at generation 1; the board must have made the refusal.
//   - d: the held child's pull request merges and nobody writes done: over liveSettle it stays held
//     from admitted for its stopped task, at the status todo and generation 1, and the daemon posts
//     no status for it.
//   - f: a child implementing, its task running at step 1 and holding a slot, whose own pull request
//     opens and merges before it reached merging, and on which the root's architect writes done:
//     the daemon writes the child's earlier status, in_progress, back over the done, and the child
//     stays implementing at generation 1, never in verifying, after Dispatch's echoes too.
//
// Dispatch is the board the package's whole-daemon proofs share (liveDispatch), which echoes none
// of the daemon's writes. So once the daemon's status writes of a child have run after its
// architect's done, the driver feeds Dispatch's echo of each one the board took, in the order the
// board took them, under the daemon's own session, each the next event of the child's own
// sequence, as production's Dispatch would publish them (echo); a write an echo makes is echoed in
// turn. The board answers the results read of a, b, c, e and g with their one check, an
// after_merge check of the child's Verification document compared with the base branch at the
// child's merge commit, which has a pass for b and no result for the others (verify), keeps the
// close-wait.md the daemon uploads, and refuses g's first status write after its architect's done
// (refuseNextStatusWrite).
//
// The proof's own setting is the project's production_check, off: a merged child's close then waits
// for the checks of its Verification document alone, as the workflow's own tests of these
// scenarios set it, so b closes on its read and no production check, which no agent here would
// look at, holds the close. Every other setting is the package's test configuration.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// whole-daemon harness (startDaemonLogging, by way of liveIssueProof's boot), so the proof exercises
// the real configuration, the real store and its migrations, the real HTTP API, the real claim
// supervision, the real openWorkflow, the real JetStream consumers, the real admission pass and the
// real outbox lanes, which make each status write, each read of a child's checks and each upload of
// its close-wait.md. Facts enter only as production's do: Dispatch's issue envelopes on the
// ENVOY_NOTIFICATIONS stream for each done and each echo, GitHub's pull-request envelopes on the
// same stream for the opening and the merge of each child's pull request, and the daemon's own HTTP
// routes for the architect's registration and readiness. Every scenario is read back from GET
// /legion/v1/state and from what the daemon wrote to the Dispatch stand-in; the driver reads the
// store for the processed_events row of each event it waits on and for the outbox's status rows of
// a child, which no route shows. It names no function of the change, so it builds and runs against
// the daemon code of the change's merge base too.
//
// What the proof stands in for lies outside the change. The broker is a native nats-server the
// script starts and names in LEGION_E2E_NATS_URL. Envoy's listener is the package's
// noticeListener. GitHub is the harness's REST stand-in for the root's pull request (liveGitHub),
// grown by the default branch's ref and the create of an issue branch, which a child that runs
// again asks for. The two Apps' tokens are workflowTokenRecorder's placeholders. No agent runs:
// every claim is launched by the package's fake runtime, which provisions each workspace in the
// claim's own pod. The root, its pull request, its slot, its approved design gate and its
// implementer's and architect's claims, and each child's record, plan, hold, slot and claims, are
// seeded through the store, as every daemon test seeds its fixture.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
	planwords "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldMergeCloseBase is the root's base branch, the repository's default, which every child's pull
// request merges into; heldMergeCloseHead is the head of the root's own pull request, and
// heldMergeCloseBaseHead the commit the default branch stands at, where the issue branch of a child
// that runs again is made. heldMergeCloseArchitect is the session the root's architect registers
// as, which writes each done, and heldMergeCloseRank the rank of every child, on the board and in
// each envelope of it. heldMergeCloseWait bounds each wait for what a scenario's daemon must do,
// asked every heldMergeClosePoll, and heldMergeCloseEchoRounds is how many rounds of status writes
// the echoes of one child follow before the driver takes them for writes that never settle.
const (
	heldMergeCloseBase       = "main"
	heldMergeCloseHead       = "hmc-root"
	heldMergeCloseBaseHead   = "base-main"
	heldMergeCloseArchitect  = "ses_architect"
	heldMergeCloseRank       = "U"
	heldMergeCloseWait       = time.Minute
	heldMergeClosePoll       = 50 * time.Millisecond
	heldMergeCloseEchoRounds = 10
)

// heldMergeCloseLive is one run of the proof: the booted daemon and the root it runs, the root's
// architect as its agent reaches the daemon, the seven children, and the named assertion the
// running scenario failed at, "" while it has failed at none.
type heldMergeCloseLive struct {
	liveIssueProof
	architect *liveSession
	// entry, closes, waits, echoes, refused and alone are the children held with their task stopped
	// of scenarios a, b, c, e, g and d, and running the child of scenario f, whose task runs.
	entry, closes, waits, echoes, refused, alone, running *heldMergeChild
	at                                                    string
}

// heldMergeChild is one scenario's child: its key, the number of its own pull request, the head that
// pull request merges at and its merge commit, the id of the one check of its Verification document
// ("" for a child the board gives none), and the sequence of its newest Dispatch event, which each
// envelope of it raises.
type heldMergeChild struct {
	key         string
	number      int
	head, merge string
	check       string
	seq         int64
}

// verification is the id of c's Verification document on the board.
func (c *heldMergeChild) verification() string {
	return "verification-" + c.key
}

// TestHeldMergeCloseLive drives the seven scenarios against one booted daemon, each on its own
// child and each a subtest of its own, in the order of the checks they serve: a, b, c, e and g,
// then d and f.
func TestHeldMergeCloseLive(t *testing.T) {
	// Not parallel: a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream
	// ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it
	// would share, and its subtests watch liveSettle's 3 s for what must not happen.
	r := newHeldMergeCloseLive(t)
	r.run("a-the-done-stands-the-held-merged-child-in-verifying", r.doneStandsItInVerifying)
	r.run("b-a-child-whose-check-passes-closes-on-its-checks", r.passingCheckClosesIt)
	r.run("c-a-check-with-no-pass-keeps-it-in-verifying-and-close-wait-md-names-it", r.checkWithNoPassKeepsItWaiting)
	r.run("e-the-echoes-of-the-daemons-status-writes-leave-it-in-verifying", r.echoesLeaveItInVerifying)
	r.run("g-a-refused-first-status-write-still-leaves-dispatch-at-testing", r.refusedWriteStillLeavesItAtTesting)
	r.run("d-a-merge-with-no-done-leaves-the-held-child-held", r.mergeAloneLeavesItHeld)
	r.run("f-the-done-on-a-merged-running-child-is-set-back", r.doneOnARunningChildIsSetBack)
}

// newHeldMergeCloseLive boots the daemon over the script's broker with the tree seeded (seed), under
// the project's production_check off (the driver's header says why), then registers the root's
// relaunched architect claim and reports it ready, and waits for the daemon's boot fact: until that
// fact is applied a merge's move waits for the boot's read of the running issues' links, and the
// done on a held child would move nothing for that reason alone.
func newHeldMergeCloseLive(t *testing.T) *heldMergeCloseLive {
	t.Helper()
	r := &heldMergeCloseLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/held-merge-close.sh", heldMergeCloseBase,
		"the root whose children merge before their architect's done")}
	child := func(n int, scenario, check string) *heldMergeChild {
		return &heldMergeChild{key: fmt.Sprintf("%s-%d", r.cfg.Project, n), number: r.number + n - 1,
			head: "hmc-" + scenario + "-head", merge: "hmc-" + scenario + "-merge", check: check, seq: 1}
	}
	r.entry, r.closes, r.waits, r.echoes = child(2, "a", "c-entry"), child(3, "b", "c-passes"), child(4, "c", "c-no-pass"), child(5, "e", "c-echoes")
	r.alone, r.running, r.refused = child(6, "d", ""), child(7, "f", ""), child(8, "g", "c-refused")
	project := r.cfg.Projects[r.cfg.Project]
	project.ProductionCheck = ""
	r.cfg.Projects[r.cfg.Project] = project
	r.serveHeldMergeCloseGitHub()
	r.seed()
	r.boot(nil)
	r.architect = r.register(claim.RoleArchitect, heldMergeCloseArchitect)
	r.architect.ready()
	r.note("the root's architect is registered and ready as session %s on the launch this boot made for the claim the fixture left mid-launch",
		r.architect.session)
	r.awaitBootFact()
	return r
}

// serveHeldMergeCloseGitHub starts the harness's GitHub stand-in for the root's pull request at its
// head, answering besides the default branch's ref and the create of an issue branch, the two calls
// a child that runs again makes before its first phase starts (outbox's issueBranch). Every child's
// pull request is answered 404, as a read the proof did not foresee: its opening and its merge reach
// the daemon as GitHub's envelopes.
func (r *heldMergeCloseLive) serveHeldMergeCloseGitHub() {
	r.t.Helper()
	g := &liveGitHub{t: r.t, key: r.key, number: r.number, base: r.base, sha: heldMergeCloseHead, also: map[string]any{
		"/git/ref/heads/" + r.base: map[string]any{"ref": "refs/heads/" + r.base, "object": map[string]string{"sha": heldMergeCloseBaseHead}},
	}}
	g.url = githubtest.Server(r.t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/repos/"+liveRepo+"/git/refs" {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		g.ServeHTTP(w, req)
	}})
	r.github = g
}

// seed records the tree as the daemon would hold it mid-run. The root is seeded as seedImplementing
// records an issue, on an open pull request at heldMergeCloseHead, holding its slot, its implementer
// mid-launch; its design gate is approved, since its children run; and its architect's claim is a
// launch a previous daemon began and never recorded, which the boot relaunches. Each child is
// recorded under the root, handed to Legion, at generation 1 with a plan of one task, a, whose steps
// are the implementer's and the reviewer's, on the child's own issue branch (record.Store's
// AssignTaskBranch), so the child's pull request is that task's own. The six held children stand
// held from admitted for their stopped task at the status todo, holding no slot, task a stopped
// before its first step, as the workflow's own tests of these scenarios seed one. The running child
// stands implementing at the status in_progress, holding a slot of its own, task a running at its
// implementer's step, and its implementer's claim mid-launch, serving run 1, as the package's proofs
// seed a running issue. Each child is on the board under the root at its status, and the board
// answers the results read of a, b, c, e and g with their one check (verify). No child has a pull
// request yet: each one's opens and merges as GitHub's envelopes say.
func (r *heldMergeCloseLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.seedImplementing(heldMergeCloseHead)
	approved := 1
	r.write("the root's approved design gate", func(tx pgx.Tx) error {
		return r.records.PutGate(ctx, tx, record.DesignGate{
			Issue: r.key, ArtifactID: "spec-" + r.key, LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		})
	})
	r.board.approve("spec-"+r.key, approved, 1)
	architect := r.token(claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: architect, Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch: %v", err)
	}
	writePrompt(t, r.cfg, architect)
	for _, c := range []*heldMergeChild{r.entry, r.closes, r.waits, r.echoes, r.refused, r.alone} {
		r.board.place(c.key, "todo", r.key, true)
		r.write("the held child "+c.key+" and its plan", func(tx pgx.Tx) error {
			if err := r.records.PutIssue(ctx, tx, r.child(c, phase.Held, "todo")); err != nil {
				return err
			}
			return r.seedPlan(ctx, tx, c, record.TaskStopped, record.TaskPlace{})
		})
	}
	running := r.running
	r.board.place(running.key, "in_progress", r.key, true)
	r.write("the running child "+running.key+", its plan and its slot", func(tx pgx.Tx) error {
		if err := r.records.PutIssue(ctx, tx, r.child(running, phase.Implementing, "in_progress")); err != nil {
			return err
		}
		if err := r.seedPlan(ctx, tx, running, record.TaskRunning, record.TaskPlace{Kind: record.PlaceStep, Position: 1}); err != nil {
			return err
		}
		return r.admit(ctx, tx, running.key)
	})
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: r.childToken(running, claim.RoleImplementer), Project: r.project, Tree: r.key, Issue: running.key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the unfinished launch of %s's implementer: %v", running.key, err)
	}
	// A child that runs again under the daemon code of a negative control launches roles the seed
	// never launched, each of which needs its prompt on disk, as the daemon's own launch writes it.
	for _, c := range r.children() {
		for _, role := range claim.Roles {
			writePrompt(t, r.cfg, r.childToken(c, role))
		}
	}
	r.board.verify(r.entry.key, r.entry.verification(), r.afterMerge(r.entry, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.board.verify(r.closes.key, r.closes.verification(), r.afterMerge(r.closes, dispatch.PassStandsYes, ""))
	r.board.verify(r.waits.key, r.waits.verification(), r.afterMerge(r.waits, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.board.verify(r.echoes.key, r.echoes.verification(), r.afterMerge(r.echoes, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.board.verify(r.refused.key, r.refused.verification(), r.afterMerge(r.refused, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult))
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, holding its slot, its design gate approved, its implementer and its architect mid-launch",
		r.key, r.number, heldMergeCloseHead, r.base)
	r.note("seeded: %s, %s, %s, %s, %s and %s held from admitted for their stopped task at todo under %s, and %s implementing under it with a slot, task a running at step 1",
		r.entry.key, r.closes.key, r.waits.key, r.echoes.key, r.refused.key, r.alone.key, r.key, running.key)
	r.note("seeded: the board answers the results read of %s, %s, %s and %s with one check of no result, and of %s with one check that passes",
		r.entry.key, r.waits.key, r.echoes.key, r.refused.key, r.closes.key)
}

// children is every child of the tree, in the order of the scenarios.
func (r *heldMergeCloseLive) children() []*heldMergeChild {
	return []*heldMergeChild{r.entry, r.closes, r.waits, r.echoes, r.refused, r.alone, r.running}
}

// child is c's record at ph with status, under the root, handed to Legion, at generation 1 and
// sequence 1; a held child holds from admitted for its stopped task.
func (r *heldMergeCloseLive) child(c *heldMergeChild, ph phase.Phase, status string) record.Issue {
	parent := r.key
	issue := record.Issue{
		Key: c.key, Repo: liveRepo, DefaultBranch: r.base, GitHubRepo: liveRepo, Tree: r.key, Parent: &parent, Project: r.cfg.Project,
		Title: c.key, Phase: ph, Generation: 1, Status: status, DispatchStatus: status, Rank: heldMergeCloseRank, LastDispatchSeq: c.seq,
		HandedOver: true,
	}
	if ph == phase.Held {
		issue.Hold = &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}
	}
	return issue
}

// seedPlan records version 1 of c's plan at generation 1, given by the root's architect: task a,
// standing in state at place, whose steps are the implementer's and the reviewer's, on c's own issue
// branch.
func (r *heldMergeCloseLive) seedPlan(ctx context.Context, tx pgx.Tx, c *heldMergeChild, state record.TaskState, place record.TaskPlace) error {
	version := record.PlanVersion{Issue: c.key, Generation: 1, Version: 1, ArtifactID: "plan-" + c.key, Source: record.PlanSourceOwner,
		GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now()}
	task := record.PlanTask{Issue: c.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: state, Place: place}
	steps := []record.PlanStep{
		{Issue: c.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: planwords.TypeImplementation,
			Agent: claim.RoleAgentName(claim.RoleImplementer)},
		{Issue: c.key, Generation: 1, Task: "a", Position: 2, Role: string(claim.RoleReviewer), Type: planwords.TypeReview,
			Agent: claim.RoleAgentName(claim.RoleReviewer)},
	}
	if err := r.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
		return err
	}
	_, err := r.records.AssignTaskBranch(ctx, tx, c.key, 1, "a")
	return err
}

// childToken is the claim token of role on c, as the daemon spells it.
func (r *heldMergeCloseLive) childToken(c *heldMergeChild, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, c.key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// afterMerge is c's one check as Dispatch's results read answers it: an after_merge check of c's
// Verification document compared with the base branch at c's merge commit, Dispatch's merge of c's
// work on that branch, with Dispatch's answer and reason, as the workflow's tests of these scenarios
// build theirs (passing and noResult).
func (r *heldMergeCloseLive) afterMerge(c *heldMergeChild, answer, reason string) dispatch.CheckBlock {
	return dispatch.CheckBlock{BlockID: c.check, ArtifactID: c.verification(), When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: r.base, MergeCommit: c.merge}},
		PassStands:   dispatch.PassStands{Answer: answer, Reason: reason}}
}

// awaitBootFact waits for the processed_events row of this boot's own fact (source daemon, event id
// boot:<project>:<boot>), which commits with the fact's take of the running issues' links: from then
// on a merge's move no longer waits for the boot.
func (r *heldMergeCloseLive) awaitBootFact() {
	r.t.Helper()
	testwait.Eventually(r.t, "the daemon's boot fact applied", func() bool {
		var applied bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = 'daemon' and event_id like $1)", "boot:"+r.cfg.Project+":%").Scan(&applied); err != nil {
			r.t.Fatalf("read the processed event of the boot's fact: %v", err)
		}
		return applied
	})
	r.note("read back: the daemon applied its boot fact")
}

// ---- how a scenario runs and fails ---------------------------------------------------------------

// run runs one scenario as a subtest of its own, between its `== name` and `ok name (<s>s)` lines,
// with every read and wait failing that subtest rather than the whole run: r.t is the subtest's own
// testing.T while it runs. A scenario that fails prints `FAIL name at <assertion> (<s>s)`, naming
// the assertion it failed at (fails), and the next scenario runs.
func (r *heldMergeCloseLive) run(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.t, r.at = t, ""
		started := time.Now()
		defer func() {
			r.t = parent
			if t.Failed() {
				at := r.at
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
			}
		}()
		fmt.Printf("== %s\n", name)
		body()
		if !t.Failed() {
			fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
		}
	})
}

// fails ends the running scenario at its named assertion, which run prints and the negative
// controls read back.
func (r *heldMergeCloseLive) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.at = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

// ---- the scenarios -------------------------------------------------------------------------------

// Scenario a. The held child's own pull request opens and merges, which moves it nowhere, and the
// root's architect writes done on it. In the move that done makes the child stands in verifying at
// its merge, at status testing and generation 1, with its stored wait, waiting since the merge, as
// GET /legion/v1/state shows it once the daemon applied the done. Dispatch's echoes of the daemon's
// status writes then follow, as production's Dispatch publishes them.
func (r *heldMergeCloseLive) doneStandsItInVerifying() {
	c := r.entry
	r.opensAndMerges(c)
	r.stillHeld("a-held-before-the-done", c)
	r.architectsDone(c)
	got := r.issue(c.key)
	if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != 1 {
		r.fails("a-verifying", "after its architect's done %s, want verifying at status testing and generation 1", describeChild(c, got))
	}
	if got.CloseWait == nil || got.CloseWait.Since == nil {
		r.fails("a-close-wait", "after its architect's done %s stands in verifying with the stored wait %+v, want its wait, waiting since its merge",
			c.key, got.CloseWait)
	}
	r.note("read back: in the move the done made, %s and its stored wait waits since %s", describeChild(c, got),
		got.CloseWait.Since.UTC().Format(time.RFC3339))
	r.echo(c)
}

// Scenario b. The held child's one check has a pass at its merge. Once the root's architect writes
// done on it, it stands in verifying, its checks close it, and it reaches done with the status done:
// the board's last status write of it is the daemon's done, and no person writes one. After
// Dispatch's echo of each status write the daemon posted for it, it is still done at generation 1,
// and so it stays over liveSettle.
func (r *heldMergeCloseLive) passingCheckClosesIt() {
	c := r.closes
	r.opensAndMerges(c)
	r.stillHeld("b-held-before-the-done", c)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying && got.Phase != phase.Done {
		r.fails("b-moved", "after its architect's done %s, want verifying, or done once its checks closed it", describeChild(c, got))
	}
	var got api.Issue
	var written []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		got, written = r.issue(c.key), r.statusWrites(c.key)
		return got.Phase == phase.Done && got.Status == record.DoneStatus && len(written) > 0 && written[len(written)-1] == record.DoneStatus
	}) {
		r.fails("b-closed-on-its-checks", "%s within %s of its architect's done, and the board took the status writes %v of it; want done at the status done, the daemon's done the last write",
			describeChild(c, got), heldMergeCloseWait, written)
	}
	r.note("read back: its checks closed it: %s, and the board took the daemon's status writes %v of it", describeChild(c, got), written)
	r.echo(c)
	r.staysFor("b-done-after-the-echoes", c, func(got api.Issue) string {
		if got.Phase == phase.Done && got.Status == record.DoneStatus && got.Generation == 1 {
			return ""
		}
		return describeChild(c, got) + ", want done at the status done and generation 1"
	})
	r.note("read back over %s after the echoes: %s", liveSettle, describeChild(c, r.issue(c.key)))
}

// Scenario c. The held child's one check has no result at its merge. Once the root's architect
// writes done on it, it stands in verifying; the read of its checks finds that check without a pass,
// and the close-wait.md the daemon uploads names it. The child stays in verifying at status testing
// and generation 1, with no done written, over liveSettle. Dispatch's echoes then follow.
func (r *heldMergeCloseLive) checkWithNoPassKeepsItWaiting() {
	c := r.waits
	r.opensAndMerges(c)
	r.stillHeld("c-held-before-the-done", c)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("c-verifying", "after its architect's done %s, want verifying", describeChild(c, got))
	}
	named := "`" + c.check + "`"
	var uploads []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		uploads = r.board.closeWaitsOf(c.key)
		return len(uploads) > 0 && strings.Contains(uploads[len(uploads)-1], named)
	}) {
		r.fails("c-close-wait-md-names-the-check", "within %s of its architect's done the daemon uploaded %d close-wait.md of %s, the last %q; want one that names %s",
			heldMergeCloseWait, len(uploads), c.key, lastOf(uploads), named)
	}
	r.note("read back: the close-wait.md the daemon uploaded names %s:\n%s", named, uploads[len(uploads)-1])
	waiting := func(got api.Issue) string {
		if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != 1 {
			return describeChild(c, got) + ", want verifying at status testing and generation 1"
		}
		if r.board.wrote(c.key, record.DoneStatus) {
			return fmt.Sprintf("the board took the status writes %v of %s, want no done while its check has no pass", r.statusWrites(c.key), c.key)
		}
		return ""
	}
	if why := waiting(r.issue(c.key)); why != "" {
		r.fails("c-stays-in-verifying", "%s", why)
	}
	r.staysFor("c-stays-in-verifying", c, waiting)
	r.note("read back over %s: %s, no done written", liveSettle, describeChild(c, r.issue(c.key)))
	r.echo(c)
}

// Scenario e. The held child's one check has no result at its merge, and the root's architect writes
// done on it, which stands it in verifying. Dispatch then echoes each status write the daemon posted
// for it, in order, under the daemon's own session. After the echoes it still stands in verifying at
// status testing and generation 1, with no re-entry and no new generation, and Dispatch shows
// testing, the move's status; so it stays over liveSettle.
func (r *heldMergeCloseLive) echoesLeaveItInVerifying() {
	c := r.echoes
	r.opensAndMerges(c)
	r.stillHeld("e-held-before-the-done", c)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("e-verifying", "after its architect's done %s, want verifying", describeChild(c, got))
	}
	if echoed := r.echo(c); len(echoed) == 0 {
		r.fails("e-status-written", "the daemon posted no status for %s after its architect's done, want the move's testing", c.key)
	}
	verifying := func(got api.Issue) string {
		if got.Phase != phase.Verifying || got.Status != "testing" || got.Generation != 1 {
			return describeChild(c, got) + ", want verifying at status testing and generation 1"
		}
		if shown := r.boardStatus(c.key); shown != "testing" {
			return fmt.Sprintf("Dispatch shows %s at %s, want testing", c.key, shown)
		}
		return ""
	}
	if why := verifying(r.issue(c.key)); why != "" {
		r.fails("e-verifying-after-the-echoes", "after Dispatch's echoes of the daemon's status writes %v, %s", r.statusWrites(c.key), why)
	}
	r.staysFor("e-verifying-after-the-echoes", c, verifying)
	r.note("read back over %s after the echoes: %s, Dispatch shows %s", liveSettle, describeChild(c, r.issue(c.key)), r.boardStatus(c.key))
}

// Scenario g. The held child's one check has no result at its merge, and Dispatch refuses the first
// status write the daemon posts for it after its architect's done once, 409 ISSUE_CHANGED, as
// Dispatch does where an event that changes no status lands between the outbox's read of the issue
// and its write: the close-wait.md upload the move queues, or a comment. The board is armed before
// the done (refuseNextStatusWrite), and it moves and records nothing of the write it refuses. After
// the daemon's retry and Dispatch's echo of each status write the board took for the child, in
// order, Dispatch shows it at testing, the status of its move into verifying, and not at the done,
// and GET /legion/v1/state holds it in verifying at generation 1. A run in which the board never
// made the refusal proves nothing of it, and fails.
func (r *heldMergeCloseLive) refusedWriteStillLeavesItAtTesting() {
	c := r.refused
	r.opensAndMerges(c)
	r.stillHeld("g-held-before-the-done", c)
	r.board.refuseNextStatusWrite(c.key)
	r.note("armed the board to refuse the next status write of %s once, 409 ISSUE_CHANGED", c.key)
	r.architectsDone(c)
	if got := r.issue(c.key); got.Phase != phase.Verifying {
		r.fails("g-verifying", "after its architect's done %s, want verifying", describeChild(c, got))
	}
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool { return r.board.statusWriteRefused(c.key) }) {
		r.fails("g-refusal-made", "within %s of its architect's done the daemon posted no status write of %s for the board to refuse", heldMergeCloseWait, c.key)
	}
	r.note("read back: the board refused the daemon's first status write of %s after the done, 409 ISSUE_CHANGED", c.key)
	r.echo(c)
	if shown := r.boardStatus(c.key); shown != "testing" {
		r.fails("g-dispatch-shows-testing", "after the daemon's retry and Dispatch's echoes of the status writes %v the board took, Dispatch shows %s at %s, want testing, the status of its move into verifying",
			r.statusWrites(c.key), c.key, shown)
	}
	if got := r.issue(c.key); got.Phase != phase.Verifying || got.Generation != 1 {
		r.fails("g-verifying-after-the-echoes", "after the daemon's retry and Dispatch's echoes %s, want verifying at generation 1", describeChild(c, got))
	}
	r.note("read back after the retry and the echoes: %s, and Dispatch shows %s at %s", describeChild(c, r.issue(c.key)), c.key, r.boardStatus(c.key))
}

// Scenario d. The held child's own pull request opens and merges, and nobody writes done on it: over
// liveSettle it stays held from admitted for its stopped task, at the status todo and generation 1,
// and the board takes no status write of it.
func (r *heldMergeCloseLive) mergeAloneLeavesItHeld() {
	c := r.alone
	r.opensAndMerges(c)
	held := func(got api.Issue) string {
		if why := heldAsSeeded(c, got); why != "" {
			return why
		}
		if written := r.statusWrites(c.key); len(written) > 0 {
			return fmt.Sprintf("the board took the status writes %v of %s, want none", written, c.key)
		}
		return ""
	}
	if why := held(r.issue(c.key)); why != "" {
		r.fails("d-stays-held", "after its merge %s", why)
	}
	r.staysFor("d-stays-held", c, held)
	r.note("read back over %s after its merge: %s, and the board took no status write of it", liveSettle, describeChild(c, r.issue(c.key)))
}

// Scenario f. The running child's own pull request opens and merges while it implements, so before
// it reached merging, and it stays implementing; then the root's architect writes done on it. The
// daemon sets the done back: the first status write the board takes of it after the done is its
// earlier status, in_progress, and it stays implementing at generation 1, never in verifying. After
// Dispatch's echoes the same holds, over liveSettle.
func (r *heldMergeCloseLive) doneOnARunningChildIsSetBack() {
	c := r.running
	implementing := func(got api.Issue) string {
		if got.Phase != phase.Implementing || got.Status != "in_progress" || got.Generation != 1 {
			return describeChild(c, got) + ", want implementing at status in_progress and generation 1"
		}
		return ""
	}
	r.opensAndMerges(c)
	if why := implementing(r.issue(c.key)); why != "" {
		r.fails("f-implementing-before-the-done", "after its merge %s", why)
	}
	before := len(r.statusWrites(c.key))
	r.architectsDone(c)
	var written []string
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		written = r.statusWrites(c.key)
		return len(written) > before
	}) || written[before] != "in_progress" {
		r.fails("f-set-back", "within %s of its architect's done the board took the status writes %v of %s, %d of them before the done; want in_progress written back first",
			heldMergeCloseWait, written, c.key, before)
	}
	r.note("read back: the daemon wrote %s's earlier status back over the done: the status writes %v", c.key, written[before:])
	if why := implementing(r.issue(c.key)); why != "" {
		r.fails("f-stays-in-its-phase", "after the set-back %s", why)
	}
	r.echo(c)
	r.staysFor("f-stays-in-its-phase-after-the-echoes", c, implementing)
	r.note("read back over %s after the echoes: %s", liveSettle, describeChild(c, r.issue(c.key)))
}

// ---- what the scenarios drive ------------------------------------------------------------------

// opensAndMerges opens and merges c's own pull request, from its issue branch into the base, as
// GitHub's envelopes say (publishPull), each read back from GET /legion/v1/state as the pull request
// so recorded before the next.
func (r *heldMergeCloseLive) opensAndMerges(c *heldMergeChild) {
	r.t.Helper()
	r.publishPull(c, "opened")
	r.awaitPullRequest(c, record.PullRequestOpen)
	r.publishPull(c, "closed")
	r.awaitPullRequest(c, record.PullRequestMerged)
}

// publishPull publishes GitHub's event of action on c's own pull request, from its issue branch into
// the base at c's head, as Envoy relays a GitHub pull-request event (intake's decodePullRequest reads
// it), and waits until the daemon applied it (processed): "opened" records the pull request for c,
// and "closed" carries c's merge commit and GitHub's merged_at, now, its merge in c's current
// generation. It is liveProof.publishPullRequest's envelope with merged_at beside the merge commit,
// which the merge snapshot keeps as the time the close waits since.
func (r *heldMergeCloseLive) publishPull(c *heldMergeChild, action string) {
	r.t.Helper()
	now := time.Now().UTC().Format(time.RFC3339)
	number := strconv.Itoa(c.number)
	fields := map[string]string{
		"action": action, "kind": "pr", "repo": liveRepo, "number": number, "head_sha": c.head, "base_ref": r.base,
		"head_ref": claim.IssueBranch(c.key), "head_repo": liveRepo, "title": c.key,
		"url": "https://github.com/" + liveRepo + "/pull/" + number, "updated_at": now,
	}
	if action == "closed" {
		fields["merged"], fields["merge_commit_sha"], fields["merged_at"] = "true", c.merge, now
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatalf("encode the %s payload of pull request #%d: %v", action, c.number, err)
	}
	eventID := r.publish(fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), c.number), "github", fmt.Sprintf("pr-%d-%s", c.number, action), string(payload))
	r.processed("github", eventID, fmt.Sprintf("GitHub's %s envelope of %s's pull request #%d", action, c.key, c.number))
	r.note("drove GitHub's %s envelope of %s's pull request #%d, %s into %s at %s", action, c.key, c.number,
		claim.IssueBranch(c.key), r.base, c.head)
}

// awaitPullRequest waits until GET /legion/v1/state shows c's own pull request recorded at state.
func (r *heldMergeCloseLive) awaitPullRequest(c *heldMergeChild, state record.PullRequestState) {
	r.t.Helper()
	var got api.Issue
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		got = r.issue(c.key)
		return got.PullRequest != nil && got.PullRequest.Number == c.number && got.PullRequest.State == string(state)
	}) {
		r.t.Fatalf("GET /legion/v1/state shows %s's pull request as %+v within %s, want #%d %s", c.key, got.PullRequest, heldMergeCloseWait, c.number, state)
	}
	r.note("read back: %s's pull request #%d recorded %s", c.key, c.number, state)
}

// stillHeld fails the scenario at assertion unless c, its pull request merged, stands as the fixture
// seeded it (heldAsSeeded): the merge alone moved it nowhere.
func (r *heldMergeCloseLive) stillHeld(assertion string, c *heldMergeChild) {
	r.t.Helper()
	if why := heldAsSeeded(c, r.issue(c.key)); why != "" {
		r.fails(assertion, "after its merge %s", why)
	}
	r.note("read back: its merge moved %s nowhere: %s", c.key, describeChild(c, r.issue(c.key)))
}

// architectsDone is the root's architect writing done on c: the board shows c at done, and
// Dispatch's event of that move, whose actor is the architect's registered session, the session of
// the claim that owns c, is the next event of c's sequence (publishIssue).
func (r *heldMergeCloseLive) architectsDone(c *heldMergeChild) {
	r.t.Helper()
	r.board.place(c.key, record.DoneStatus, r.key, true)
	r.publishIssue(c, record.DoneStatus, map[string]string{"kind": "session", "id": r.architect.session})
}

// echo feeds Dispatch's echo of each status write the daemon posted for c, as production's Dispatch
// publishes one for each write it takes: once no status row of c is left in the daemon's outbox
// (statusRowsRan), each write the board took of c that is not echoed yet, in the order the board
// took them, as Dispatch's event of that status under the daemon's own session, each applied before
// the next (publishIssue). The board took each write already, so it does not move. A write an echo
// makes is echoed in the next round, until a round finds none; it answers every status echoed.
func (r *heldMergeCloseLive) echo(c *heldMergeChild) []string {
	r.t.Helper()
	var echoed []string
	for range heldMergeCloseEchoRounds {
		r.statusRowsRan(c)
		written := r.statusWrites(c.key)
		if len(written) == len(echoed) {
			r.note("drove Dispatch's echoes of the daemon's status writes %v of %s, under its session %s", echoed, c.key, dispatch.DaemonSession(c.key))
			return echoed
		}
		for _, status := range written[len(echoed):] {
			r.publishIssue(c, status, map[string]string{"kind": "session", "id": dispatch.DaemonSession(c.key)})
			echoed = append(echoed, status)
		}
	}
	r.t.Fatalf("the daemon's status writes of %s did not settle in %d rounds of echoes: it wrote %v", c.key, heldMergeCloseEchoRounds, r.statusWrites(c.key))
	return echoed
}

// publishIssue publishes Dispatch's own event of c at status, written by actor, under the root, as
// Dispatch publishes one for a status move: issue.closed for done, issue.updated for any other
// status, naming the status among its changed fields, handed to Legion as the board holds c, and
// the next of c's own sequence. The board stores the event (publishDispatch), which the daemon reads
// back, and the driver waits until the daemon applied it (processed).
func (r *heldMergeCloseLive) publishIssue(c *heldMergeChild, status string, actor map[string]string) {
	r.t.Helper()
	c.seq++
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	eventID := r.publishDispatch("notifications.dispatch.issue."+c.key+"."+kind, map[string]any{
		"issue_key": c.key, "project": r.cfg.Project, "seq": c.seq, "type": kind,
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": c.key, "status": status, "title": c.key, "parent": r.key, "rank": heldMergeCloseRank,
			"labels": liveDispatchLabels(true), "last_seq": c.seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
			"changed": []string{"status"},
		},
	})
	r.processed("dispatch", eventID, fmt.Sprintf("Dispatch's %s event of %s at %s", kind, c.key, status))
	r.note("drove Dispatch's %s envelope of %s: %s under %s, actor %s %s, sequence %d", kind, c.key, status, r.key, actor["kind"], actor["id"], c.seq)
}

// ---- what the scenarios read -------------------------------------------------------------------

// processed waits for the daemon's processed_events row of the event eventID from source, which the
// intake writes in the transaction that applies the event, so what a scenario reads next follows
// that event; what names the event in the failure. It is liveProof.waitProcessed for either source,
// bounded by heldMergeCloseWait, so a scenario whose daemon never applies an event fails alone.
func (r *heldMergeCloseLive) processed(source, eventID, what string) {
	r.t.Helper()
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		var taken bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = $1 and event_id = $2)", source, eventID).Scan(&taken); err != nil {
			r.t.Fatalf("read the processed event %s: %v", eventID, err)
		}
		return taken
	}) {
		r.t.Fatalf("the daemon did not apply %s (%s event %s) within %s", what, source, eventID, heldMergeCloseWait)
	}
}

// statusRowsRan waits until the daemon's outbox holds no status row of c (record's
// OutboxKindDispatchStatus): each status write it queued for c has run, so the board took every one
// of them that lands. No route shows the outbox.
func (r *heldMergeCloseLive) statusRowsRan(c *heldMergeChild) {
	r.t.Helper()
	var waiting int
	if !testwait.Holds(heldMergeCloseWait, heldMergeClosePoll, func() bool {
		if err := r.st.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = $2",
			c.key, string(record.OutboxKindDispatchStatus)).Scan(&waiting); err != nil {
			r.t.Fatalf("read the status rows of %s: %v", c.key, err)
		}
		return waiting == 0
	}) {
		r.t.Fatalf("the daemon's outbox still holds %d status rows of %s after %s", waiting, c.key, heldMergeCloseWait)
	}
}

// statusWrites is each status the board took from the daemon for key, oldest first.
func (r *heldMergeCloseLive) statusWrites(key string) []string {
	var written []string
	for _, write := range r.board.writes() {
		if write.Issue == key && write.Status != "" {
			written = append(written, write.Status)
		}
	}
	return written
}

// boardStatus is key's status as Dispatch's board holds it, the daemon's writes applied.
func (r *heldMergeCloseLive) boardStatus(key string) string {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	return r.board.issues[key].status
}

// staysFor watches c over liveSettle, failing the scenario at assertion the first time stands
// answers why GET /legion/v1/state's view of c is not what it must stay; stands answers "" while it
// is.
func (r *heldMergeCloseLive) staysFor(assertion string, c *heldMergeChild, stands func(api.Issue) string) {
	r.t.Helper()
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		if why := stands(r.issue(c.key)); why != "" {
			r.fails(assertion, "within %s: %s", liveSettle, why)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// heldAsSeeded is "" where got, c as GET /legion/v1/state shows it, stands as the fixture seeded a
// held child: held from admitted for its stopped task, at the status todo and generation 1; and
// otherwise what it shows instead.
func heldAsSeeded(c *heldMergeChild, got api.Issue) string {
	if got.Phase == phase.Held && got.HeldFrom == string(phase.Admitted) && got.HoldReason == string(record.HoldTaskStopped) &&
		got.Status == "todo" && got.Generation == 1 {
		return ""
	}
	return describeChild(c, got) + ", want held from admitted for its stopped task at status todo and generation 1"
}

// describeChild is c as GET /legion/v1/state shows it, in the fields the scenarios turn on.
func describeChild(c *heldMergeChild, got api.Issue) string {
	held := ""
	if got.HeldFrom != "" || got.HoldReason != "" {
		held = fmt.Sprintf(" held from %s for %s,", got.HeldFrom, got.HoldReason)
	}
	return fmt.Sprintf("%s stands in %s,%s at status %s and generation %d", c.key, got.Phase, held, got.Status, got.Generation)
}

// lastOf is the last of texts, "" for none.
func lastOf(texts []string) string {
	if len(texts) == 0 {
		return ""
	}
	return texts[len(texts)-1]
}
