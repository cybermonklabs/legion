//go:build e2e

package daemon

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var obsoleteHoldsForms = []string{"failed", "escalated", "paused-failed", "children-retro", "children-merge", "agent-wait",
	"textless-behind", "textless-level", "review-handoff-undecided", "review-handoff-approved", "review-handoff-stale-approval"}

type obsoleteHoldsPins struct {
	Predecessor string `json:"predecessor"`
	// AgentsB is "pending" while Agents B is not on main; such a run is provisional, never counted.
	AgentsB   string `json:"agents_b"`
	Tree      string `json:"tree"`
	S6        string `json:"s6"`
	Migration int    `json:"migration"`
}

func composedObsoleteHolds(t *testing.T) {
	if obsoleteHoldsLoadedRevision == "" || obsoleteHoldsLoadedRevision != os.Getenv("LEGION_E2E_COMPOSED_HOLDS_HEAD") {
		t.Fatal("obsolete-holds loaded revision does not match the requested head")
	}
	var pins obsoleteHoldsPins
	readObsoleteHoldsJSON(t, os.Getenv("LEGION_E2E_COMPOSED_HOLDS_PINS"), &pins)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	digest := obsoleteHoldsExecutableDigest(t, self)
	if pins.Predecessor == "" || pins.AgentsB == "" || pins.Tree == "" || pins.S6 == "" || pins.Migration <= 0 {
		t.Fatal("obsolete-holds requires the exact integrated, Agents B, tree and S6 predecessors and the hold migration")
	}
	control := os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL")
	if strings.HasPrefix(control, "v87-") {
		if t.Run("early-in-flight", proveV87EarlyCohort) {
			t.Fatal("v87 control did not fail the targeted observation")
		}
		return
	}
	early := control == ""
	if early && !t.Run("early-in-flight", proveV87EarlyCohort) {
		return
	}
	dir := composedEvidence(t)
	seen := map[string]bool{}
	for i, form := range obsoleteHoldsForms {
		if !t.Run(form, func(t *testing.T) {
			proof := newLiveProofWith(t, os.Getenv(liveNATSURLEnv), !early && i == 0, false)
			dispatchDSN := testdb.PlainDatabase(t, "dispatch_obsolete_holds")
			writerTest := "TestComposedWorkflowsCaptureObsoleteHolds"
			if obsoleteHoldsReview(form) {
				writerTest = "TestComposedWorkflowsCaptureReviewHold"
			}
			runObsoleteHoldsPredecessor(t, "HISTORICAL", writerTest, []string{
				"LEGION_E2E_COMPOSED_HOLDS_WRITER=" + obsoleteHoldsWriter,
				"LEGION_E2E_COMPOSED_FORMS=" + form,
				"LEGION_E2E_COMPOSED_TRANSFER_DAEMON=" + proof.cfg.PostgresDSN,
				"LEGION_E2E_COMPOSED_TRANSFER_DISPATCH=" + dispatchDSN,
			}, form+"-writer-test.log")
			fixtureFile := filepath.Join(dir, form+"-operations.json")
			if os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL") == "missing-holds-fixture" && form == "failed" {
				if err := os.Remove(fixtureFile); err != nil {
					t.Fatalf("obsolete-holds fixture omission did not take effect: %v", err)
				}
			}
			var f obsoleteHoldsFixture
			readObsoleteHoldsJSON(t, fixtureFile, &f)
			if !f.Complete || f.Form != form || seen[f.Issue] {
				t.Fatal("obsolete-holds requires a complete, distinct writer key for each fixture")
			}
			validateObsoleteHoldsFixture(t, f)
			seen[f.Issue] = true
			proveObsoleteHoldsForm(t, pins, f, proof, dispatchDSN)
		}) {
			return
		}
	}
	// A run whose continuation with real agents did not run (v87RealAgentStep) is provisional, as a
	// run with Agents B pending is: never v-in-flight's pass.
	realAgent := v87RealAgentStep(t)
	composedCapture(t, "obsolete-holds-complete.json", map[string]any{
		"case": "obsolete-holds", "complete": true, "writer": obsoleteHoldsWriter, "early_in_flight": early,
		"loaded_revision": obsoleteHoldsLoadedRevision, "loaded_sha256": digest, "pins": pins, "forms": obsoleteHoldsForms, "issues": seen,
		"real_agent": realAgent, "private": os.Getenv(v87PrivateEnv) == "1",
		"provisional": pins.AgentsB == "pending" || realAgent == v87RealAgentNotRun,
	})
}

func readObsoleteHoldsJSON(t *testing.T, path string, into any) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("obsolete-holds read required input %q: %v", path, err)
	}
	if err := json.Unmarshal(body, into); err != nil {
		t.Fatalf("obsolete-holds invalid JSON in %q: %v", path, err)
	}
}

func proveObsoleteHoldsForm(t *testing.T, pins obsoleteHoldsPins, before obsoleteHoldsFixture, proof liveProof, dispatchDSN string) {
	t.Helper()
	ctx := t.Context()
	root := liveCLICheckout(t)
	nats := os.Getenv(liveNATSURLEnv)
	board := newScratchDispatch(t, root, testbuild.EnvoyBinary(t, "./cmd/dispatch"), dispatchDSN, t.TempDir())
	board.natsURL = nats
	board.env = sharedScratchBroker().dispatchEnv()
	board.log = evidenceFile(t, filepath.Join(composedEvidence(t), before.Form+"-dispatch-current.log"))
	t.Cleanup(func() { board.stop() })
	pool := proof.st.Pool()
	terminal := before.Form == "children-retro" || before.Form == "children-merge"
	var previousFence string
	if terminal {
		if err := pool.QueryRow(ctx, `select coalesce(children_waited_at::text, '') from issues
			where key = $1 and generation = $2`, before.Issue, before.Generation).Scan(&previousFence); err != nil {
			t.Fatal(err)
		}
	}
	control := os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL")
	if control == "lose-holds-claim" && before.Form == "failed" {
		tag, err := pool.Exec(ctx, `delete from claims where token = $1`, before.Entry.Claim)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("obsolete-holds claim-loss plant did not remove the old claim: %v", err)
		}
	}
	restored := before
	var review obsoleteReviewHandoff
	if obsoleteHoldsReview(before.Form) {
		readObsoleteHoldsJSON(t, filepath.Join(composedEvidence(t), before.Form+"-review.json"), &review)
		validateObsoleteReviewHandoff(t, before, review)
		assertObsoleteReviewBeforeBoot(t, pool, before, review)
	}
	readObsoleteHoldsFixture(t, pool, &restored)
	if restored != before {
		t.Fatalf("obsolete-holds restored fixture differs from the stopped writer for %s", before.Issue)
	}
	if before.Entry.Entry != 0 && before.Document == "" {
		assertObsoleteHoldsClaimExists(t, pool, before)
		if actual := readObsoleteHoldsEntry(t, pool, before.Issue, before.Task); actual != before.Entry {
			t.Fatal("obsolete-holds restored claim, run or entry differs from the stopped writer")
		}
		if n := len(obsoleteHoldsStarts(t, pool, before.Issue, before.Task)); before.HeldFrom != "" && n != 0 {
			t.Fatalf("obsolete-holds entered control already has %d queued starts before the migration", n)
		}
	}

	applied, err := proof.st.Migrate(ctx)
	if err != nil || applied == 0 {
		t.Fatalf("obsolete-holds migration applied %d migrations: %v", applied, err)
	}
	after := before
	readObsoleteHoldsFixture(t, pool, &after)
	if before.HeldFrom != "" && (after.Phase == "held" || after.Reason != "" || after.HeldFrom != "") {
		t.Fatalf("obsolete-holds SQL left %s held before daemon startup", before.Issue)
	}
	if after.Generation != before.Generation || after.Tree != before.Tree || after.Parent != before.Parent || after.Pause != before.Pause {
		t.Fatal("obsolete-holds migration changed issue generation, tree, parent or project pause")
	}
	var durable []record.SuperviseRequest
	var deferredEpisode int64
	if obsoleteHoldsTextless(before.Form) || obsoleteHoldsReview(before.Form) {
		assertObsoleteHoldsGivenAndServed(t, pool, before)
	}
	if before.Entry.Entry != 0 {
		assertObsoleteHoldsClaimExists(t, pool, before)
		if afterEntry := readObsoleteHoldsEntry(t, pool, before.Issue, before.Task); afterEntry != before.Entry {
			t.Fatal("obsolete-holds SQL changed the saved run or claim instead of owing its exact entry")
		}
	}
	if terminal {
		assertObsoleteHoldsTerminalWait(t, pool, before, previousFence)
	}
	if before.Entry.Entry != 0 && before.HeldFrom != "" {
		if control == "omit-holds-start" && before.Form == "failed" {
			tag, err := pool.Exec(ctx, `delete from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'start' and payload->>'planTask' = $2`, before.Issue, before.Task)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("obsolete-holds pending-start plant did not remove one start: %v", err)
			}
		}
		if before.Form == "failed" {
			plantObsoleteHoldsStart(t, pool, before)
		}
		durable = obsoleteHoldsStarts(t, pool, before.Issue, before.Task)
		if obsoleteHoldsTextless(before.Form) || obsoleteHoldsReview(before.Form) {
			deferredEpisode = assertObsoleteHoldsDeferredEntry(t, pool, before)
		} else {
			assertObsoleteHoldsStart(t, pool, before, durable)
		}
	}
	if before.Form == "agent-wait" {
		if control == "drop-holds-wait" {
			tag, err := pool.Exec(ctx, `update plan_tasks set step_wait = '', agent_wait_effect = 0
				where issue = $1 and generation = $2 and task = $3 and step_wait = 'agent'`, before.Issue, before.Generation, before.Task)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("obsolete-holds agent-wait plant did not change one saved wait: %v", err)
			}
		}
		assertObsoleteHoldsWait(t, pool, before)
	}
	var migrationRecorded bool
	if err := pool.QueryRow(ctx, `select exists(select 1 from schema_version where version = $1)`, pins.Migration).Scan(&migrationRecorded); err != nil || !migrationRecorded {
		t.Fatalf("obsolete-holds required migration %d was not recorded: %v", pins.Migration, err)
	}
	second, err := proof.st.Migrate(ctx)
	if err != nil || second != 0 {
		t.Fatalf("obsolete-holds second migration applied %d migrations, want zero: %v", second, err)
	}
	if before.Entry.Entry != 0 && before.HeldFrom != "" {
		assertObsoleteHoldsPausedOrQueued(t, pool, before, deferredEpisode)
	}
	if obsoleteHoldsReview(before.Form) {
		assertObsoleteReviewBeforeBoot(t, pool, before, review)
	}
	composedCapture(t, before.Form+"-durable-before-boot.json", map[string]any{
		"fixture": before, "after_migration": after, "durable_starts": durable,
		"applied": applied, "second_apply": second, "migration": pins.Migration, "deferred_episode": deferredEpisode,
	})

	if before.Pause > 0 {
		stageObsoleteHoldsWayBack(t, pins, proof, board, before, deferredEpisode)
	}
	var replay *finishFailure
	if before.Form == "failed" {
		var durableRow int64
		if err := pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start' and payload->>'planTask' = $2`, before.Issue, before.Task).Scan(&durableRow); err != nil {
			t.Fatalf("obsolete-holds lease replay requires the actual queued start: %v", err)
		}
		replay = &finishFailure{}
		replay.failOnce(durableRow)
	}
	board.start()
	r := startObsoleteHoldsDaemon(t, proof, board, before, replay, review)
	defer r.d.stop()
	beforeFacts := obsoleteHoldsFactCount(t, pool)
	status, body := r.d.request(http.MethodPost, "/legion/v1/phase/retry", "not a retry request", false)
	if status != http.StatusGone || !strings.Contains(string(body), "ROUTE_REMOVED") || obsoleteHoldsFactCount(t, pool) != beforeFacts {
		t.Fatalf("obsolete-holds legacy operation: HTTP %d, want 410 ROUTE_REMOVED with no retry fact", status)
	}
	reader := &personHandoverRig{t: t, baseURL: board.base, scratch: board}
	shell := cliShell{t: t, dir: t.TempDir(), session: "holds-reader", base: board.base, token: reader.mintPersonalToken("holds-reader", "person")}
	cli, code := shell.bun(nil, dispatchCLI(root), "read", "--issue", before.Issue)
	if code != 0 || !strings.Contains(string(cli.stdout), before.Issue) {
		t.Fatalf("obsolete-holds current CLI did not read restored issue %s (exit %d)", before.Issue, code)
	}

	var launchCount, terminalStarts int
	switch before.Form {
	case "agent-wait":
		assertObsoleteHoldsWait(t, pool, before)
		worker := r.workerForObsoleteHoldsClaim(before.Blocker)
		worker.take()
		// The preceding implementer reports through the same route as a normal worker; the
		// waiter must then get its first delivery, not the blocker's entry.
		r.github.open(before.Blocker.Branch, r.number)
		req := api.HandoffCompleteRequest{Summary: "The first task's change is ready", Commit: stepRecordsHead}
		r.finish(worker, "implement", req, phase.Implementing)
		worker.take()
		delivery := obsoleteHoldsDelivery(t, pool, before.Blocker.Claim)
		if delivery.Task != before.Task || delivery.Entry <= 0 || delivery.Generation != before.Generation {
			t.Fatal("obsolete-holds legitimate wait did not take a new entry after its blocker")
		}
		if opened := readObsoleteHoldsEntry(t, pool, before.Issue, before.Task); opened.Claim != before.Blocker.Claim || opened.Starts != 1 || opened.Entry != delivery.Entry {
			t.Fatal("obsolete-holds legitimate waiter did not make one new run on its busy agent")
		}
		launchCount = len(launchesSince(r.rt, before.Blocker.Claim, 0))
		if launchCount != 1 {
			t.Fatalf("obsolete-holds busy-agent control relaunched its agent %d times, want one across the resume and waiter", launchCount)
		}
	case "children-retro", "children-merge":
		terminalStarts = observeObsoleteHoldsTerminalWait(t, r, board, before, previousFence)
	case "review-handoff-undecided", "review-handoff-approved", "review-handoff-stale-approval":
		launchCount = observeObsoleteReview(t, r, before, review, deferredEpisode)
	default:
		if before.Pause > 0 {
			if control == "end-holds-pause" {
				status, _ := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
				if status != http.StatusOK {
					t.Fatalf("obsolete-holds pause plant could not end the pause (HTTP %d)", status)
				}
			}
			paused := before
			readObsoleteHoldsFixture(t, pool, &paused)
			if paused.Pause != before.Pause || obsoleteHoldsIssueLaunches(r.rt, before.Issue) != 0 {
				t.Fatal("obsolete-holds paused compatible claim launched or lost its pause before resume")
			}
			assertObsoleteHoldsPausedOrQueued(t, pool, before, deferredEpisode)
			status, _ := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
			if status != http.StatusOK {
				t.Fatalf("obsolete-holds project resume got HTTP %d", status)
			}
		}
		launchCount = observeObsoleteHoldsLaunch(t, r, before, replay, deferredEpisode)
	}
	composedCapture(t, before.Form+"-live.json", map[string]any{
		"issue": before.Issue, "writer": before.Writer, "loaded_revision": obsoleteHoldsLoadedRevision,
		"launches": launchCount, "terminal_starts": terminalStarts, "cli_exit": code, "removed_route_status": status,
		"deferred_episode": deferredEpisode, "complete": true,
	})
}

func assertObsoleteHoldsTerminalWait(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, previousFence string) {
	t.Helper()
	var at, owner, text, reason, phase, state, fence string
	var since bool
	if err := pool.QueryRow(t.Context(), `select i.children_wait_start, i.children_wait_owner, i.children_wait_task,
		i.children_wait_reason, i.phase, p.state, coalesce(i.children_waited_at::text, ''), i.children_wait_since is not null
		from issues i join plan_tasks p on (p.issue, p.generation) = (i.key, i.generation)
		where i.key = $1 and i.generation = $2 and p.task = $3 and p.running_kind = $4 and p.position = $5`,
		f.Issue, f.Generation, f.Task, f.Kind, f.Place).Scan(&at, &owner, &text, &reason, &phase, &state, &fence, &since); err != nil {
		t.Fatalf("obsolete-holds terminal place has no native wait at its original task and generation: %v", err)
	}
	if at != f.HeldFrom || owner != f.Task || text != "" || reason != "" || phase != "awaiting_children" ||
		state != "running" || !since || fence != previousFence {
		t.Fatalf("obsolete-holds terminal wait changed its place or prior-entry fence: start %q owner %q phase %q state %q", at, owner, phase, state)
	}
	if countObsoleteHoldsTerminalRuns(t, pool, f) != 0 || len(obsoleteHoldsStarts(t, pool, f.Issue, f.Task)) != 0 {
		t.Fatal("obsolete-holds terminal place started before the child input cleared")
	}
}

func countObsoleteHoldsTerminalRuns(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts
		where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5`,
		f.Issue, f.Generation, f.Task, f.Kind, f.Place).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func observeObsoleteHoldsTerminalWait(t *testing.T, r *stepRecordsRig, board *scratchDispatch, f obsoleteHoldsFixture, previousFence string) int {
	t.Helper()
	child := scratchIssueOf(t, board.base, f.Child)
	if child.Key != f.Child || child.Status == "done" {
		t.Fatal("obsolete-holds child control requires the writer's still-open child")
	}
	pool := r.st.Pool()
	assertObsoleteHoldsTerminalWait(t, pool, f, previousFence)
	setDispatchStatus(t, board.base, f.Child, "done")
	testwait.Eventually(t, "the original terminal place to start after its child closed", func() bool {
		return countObsoleteHoldsTerminalRuns(t, pool, f) == 1
	})
	var starts int
	var at string
	if err := pool.QueryRow(t.Context(), `select s.starts, coalesce(i.children_wait_start, '') from step_starts s
		join issues i on (i.key, i.generation) = (s.issue, s.generation)
		where s.issue = $1 and s.generation = $2 and s.task = $3 and s.kind = $4 and s.place = $5`,
		f.Issue, f.Generation, f.Task, f.Kind, f.Place).Scan(&starts, &at); err != nil || starts != 1 || at != "" {
		t.Fatalf("obsolete-holds closing the child did not clear the wait and start the saved terminal place once: %v", err)
	}
	return starts
}

func assertObsoleteHoldsClaimExists(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) {
	t.Helper()
	var found bool
	if err := pool.QueryRow(t.Context(), `select exists(select 1 from claims where token = $1 and issue = $2)`, f.Entry.Claim, f.Issue).Scan(&found); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("obsolete-holds lost the writer's claim for %s/%s", f.Issue, f.Task)
	}
}

func startObsoleteHoldsDaemon(t *testing.T, proof liveProof, board *scratchDispatch, f obsoleteHoldsFixture, replay *finishFailure, review obsoleteReviewHandoff) *stepRecordsRig {
	t.Helper()
	proof.cfg.Project = f.Project
	proof.cfg.DispatchURL = board.base
	proof.cfg.ControllerWakeInterval = time.Hour
	proof.cfg.Projects = map[string]config.Project{f.Project: {}}
	var err error
	proof.project, err = claim.ProjectToken(f.Project)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(proof.cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	github := newStepRecordsGitHub(t)
	number := f.Pull
	if number == 0 {
		number = 41
	}
	if f.Head != "" {
		if review.PullHead != "" {
			github.mu.Lock()
			github.pulls = append(github.pulls, stepRecordsPull{number: number, branch: f.Entry.Branch, repo: review.Repo,
				head: review.PullHead, updated: stepRecordsPullUpdated})
			github.mu.Unlock()
		} else {
			github.open(claim.IssueBranch(f.Issue), number)
		}
	}
	r := &stepRecordsRig{liveProof: proof, dispatch: board, github: github,
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16),
		logTo: evidenceFile(t, filepath.Join(composedEvidence(t), f.Form+"-current.log"))}
	r.walkIssue = walkIssue{key: f.Issue, number: number}
	r.tune = func(o *overrides) {
		if f.Document != "" || f.Form == "agent-wait" {
			tokens := []claim.Token{f.Entry.Claim, f.Architect.Claim, f.Blocker.Claim}
			for _, token := range tokens {
				if token != "" {
					r.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Gone})
				}
			}
		}
		if replay != nil {
			o.failOutboxFinish = replay.fails
			o.outboxSweep = time.Second
		}
	}
	r.boot()
	return r
}

func assertObsoleteReviewBeforeBoot(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, old obsoleteReviewHandoff) {
	t.Helper()
	got := readObsoleteReviewHandoff(t, pool, f, old.Repo)
	if !sameObsoleteReviewHandoff(old, got) || got.PullHead != old.PullHead ||
		got.Verdict != old.Verdict || got.VerdictHead != old.VerdictHead ||
		got.PullVerdict != old.PullVerdict || got.PullVerdictHead != old.PullVerdictHead {
		t.Fatal("obsolete-holds migration changed the accepted review handoff or decided the review round before boot")
	}
}

func observeObsoleteReview(t *testing.T, r *stepRecordsRig, f obsoleteHoldsFixture, saved obsoleteReviewHandoff, episode int64) int {
	t.Helper()
	pool := r.st.Pool()
	var launches int
	var deliveredEntry int64
	var phaseAtObservation phase.Phase
	if episode <= 0 {
		t.Fatal("obsolete-holds review boot has no exact saved review debt")
	}
	switch f.Form {
	case "review-handoff-undecided":
		phaseAtObservation = phase.Reviewing
		deliveredEntry = f.Entry.Entry
		launches = observeObsoleteHoldsLaunch(t, r, f, nil, episode)
		assertObsoleteReviewBeforeBoot(t, pool, f, saved)
	case "review-handoff-approved":
		r.waitPhase(phase.Accepting)
		phaseAtObservation = phase.Accepting
		testwait.Eventually(t, "the approved review to close its obsolete debt without a delivery", func() bool {
			var open bool
			if err := pool.QueryRow(t.Context(), `select exists (select from core_live_obligations where core='workflow'
				and project=$1 and issue=$2 and generation=$3 and subject=$4 and episode=$5)`,
				f.Project, f.Issue, f.Generation, obsoleteHoldsSubject(f), episode).Scan(&open); err != nil {
				t.Fatal(err)
			}
			return !open
		})
		r.d.stop()
		if launches = len(launchesSince(r.rt, f.Entry.Claim, 0)); launches != 0 ||
			len(roleStartRows(t, pool, f.Issue, claim.RoleReviewer)) != 0 ||
			coreKeySpent(t, pool, f.Issue, fmt.Sprintf("delivered:%d", episode)) {
			t.Fatal("obsolete-holds launched or queued the reviewer of a round already approved at the current head")
		}
		if got := readObsoleteReviewHandoff(t, pool, f, saved.Repo); !sameObsoleteReviewHandoff(saved, got) {
			t.Fatal("settling the approved review changed the accepted technical handoff")
		}
	case "review-handoff-stale-approval":
		worker := r.workerForObsoleteHoldsClaim(f.Entry)
		worker.take()
		delivery := obsoleteHoldsDelivery(t, pool, worker.token)
		if delivery.Task != f.Task || delivery.Generation != f.Generation || delivery.Entry < f.Entry.Entry {
			t.Fatal("obsolete-holds stale approval did not leave a review to take on the original issue and task")
		}
		deliveredEntry = delivery.Entry
		var currentHead, currentVerdict string
		if err := pool.QueryRow(t.Context(), `select head_sha, coalesce(review_decision->>'state','') from pull_requests
			where lower(repo)=lower($1) and number=$2 and issue=$3`, saved.Repo, f.Pull, f.Issue).Scan(&currentHead, &currentVerdict); err != nil ||
			currentHead != saved.PullHead || currentVerdict == "approved" || r.d.state().Issues[f.Issue].Phase != phase.Reviewing {
			t.Fatalf("obsolete-holds credited stale approval for the new head: head=%q verdict=%q: %v", currentHead, currentVerdict, err)
		}
		phaseAtObservation = phase.Reviewing
		r.d.stop()
		if launches = len(launchesSince(r.rt, f.Entry.Claim, 0)); launches != 1 {
			t.Fatalf("obsolete-holds launched the reviewer of the new unapproved head %d times, want one", launches)
		}
	default:
		t.Fatalf("unknown review-hold live case %q", f.Form)
	}
	status, raw := r.agent(http.MethodGet, "/api/v1/issues/"+f.Issue+"/handoffs/review/latest", nil)
	var handoff handoffRecord
	if status != http.StatusOK || json.Unmarshal(raw, &handoff) != nil || handoff.ID != saved.Handoff ||
		handoff.Version != saved.Version || handoff.StepSession != saved.Session ||
		fmt.Sprintf("%x", sha256.Sum256([]byte(handoff.Body))) != saved.ReportSHA256 {
		t.Fatal("the restored Dispatch did not serve the original accepted reviewer handoff")
	}
	composedCapture(t, f.Form+"-review-outcome.json", map[string]any{
		"saved_review": saved, "episode": episode, "reviewer_launches": launches, "reviewer_delivery_entry": deliveredEntry,
		"phase": phaseAtObservation, "complete": true,
	})
	return launches
}

func proveObsoleteHoldsPlan(t *testing.T, r *stepRecordsRig, f obsoleteHoldsFixture) {
	t.Helper()
	owner := &ownerStepsRig{stepRecordsRig: r}
	// Verification v115: each issue with an unattested task goes on at boot with its plan as stored.
	// The v87-reject-stored-plan control restores the missing-attester refusal at boot, which stops
	// the first such issue there, and fails here.
	if f.Form == "grandfathered-plan" || f.Form == "later-unattested" {
		if r.d.state().Issues[f.Issue].Phase != phase.Implementing ||
			!testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool { return len(launchesSince(r.rt, f.Entry.Claim, 0)) > 0 }) {
			t.Fatalf("v87 stored unattested plan stopped at boot before continuing its stored entry: %s", f.Form)
		}
	}
	assertKeptObsoleteHoldsEntry(t, r.st.Pool(), r.logs, f)
	switch f.Form {
	case "planner-blocks":
		architect := r.workerForObsoleteHoldsClaim(f.Architect)
		launch := lastLaunch(t, r.rt, architect.token)
		prompt, err := runtime.ComposePrompt(launch.Prompt)
		if err != nil {
			t.Fatalf("obsolete-holds could not read the architect's assembled launch prompt: %v", err)
		}
		parent := `parent="dispatch://` + f.Issue + `/artifact/plan-md#b-default"`
		var hints int
		for _, paragraph := range strings.Split(prompt, "\n\n") {
			words := strings.ToLower(paragraph)
			if strings.Contains(paragraph, parent) && strings.Contains(words, "planner") && strings.Contains(words, "each") &&
				strings.Contains(words, "next") && (strings.Contains(words, "edit") || strings.Contains(words, "version")) {
				hints++
			}
		}
		if hints != 1 {
			t.Fatal("obsolete-holds architect launch lacked the planner-block parent instruction")
		}
		previous := owner.live(f.Document)
		ids, original := taskRenderings(t, previous)
		if *previous.Version != 1 || !slices.Equal(ids, []string{"t1", "t2", "t3"}) {
			t.Fatalf("obsolete-holds did not restore the original planner blocks: %v", ids)
		}
		markdown := previous.Markdown
		for _, id := range ids {
			opener := ":::plan_task{#" + id
			if strings.Contains(original[id], " parent=") || strings.Count(markdown, opener) != 1 {
				t.Fatalf("obsolete-holds source planner block %s is not an unparented block in the old document", id)
			}
			markdown = strings.Replace(markdown, opener, opener+" "+parent, 1)
		}
		// textPlan ends its block with a line feed; one more gives the one blank line Dispatch stores.
		given := v87PlanVersion(t, owner, f, textPlan("default", "", "Keep the planner's work.")+"\n"+markdown, previous.Token)
		if given.id != f.Document || given.version != 2 {
			t.Fatal("obsolete-holds owner did not write version 2 of the old planner document")
		}
		owner.takesOne(f.Document, 2, "default", stepAt(f.Place, claim.RoleImplementer))
		ids, rendered := taskRenderings(t, owner.live(f.Document))
		if !slices.Equal(ids, []string{"default", "t1", "t2", "t3"}) {
			t.Fatalf("obsolete-holds owner's version did not preserve the planner's blocks: %v", ids)
		}
		for _, id := range ids[1:] {
			if strings.Count(rendered[id], " "+parent) != 1 ||
				strings.Replace(rendered[id], " "+parent, "", 1) != original[id] {
				t.Fatalf("obsolete-holds planner block %s did not retain its text and attributes under default", id)
			}
		}
		architect.exit(false)
		parented := testwait.Until(t, "the owner's launch after its version 2", func() (runtime.SpawnSpec, bool) {
			for _, call := range launchesSince(r.rt, architect.token, 0) {
				if call.Spec.Generation > launch.Generation {
					return call.Spec, true
				}
			}
			return runtime.SpawnSpec{}, false
		})
		if parented.Issue != f.Issue {
			t.Fatal("obsolete-holds normal planner control did not observe a distinct owner launch")
		}
		text, err := runtime.ComposePrompt(parented.Prompt)
		if err != nil || !strings.Contains(text, "Legion addressing:") {
			t.Fatalf("obsolete-holds could not read the already-parented owner's launch prompt: %v", err)
		}
		if strings.Contains(text, parent) {
			t.Fatal("obsolete-holds instructed the owner to repair blocks already under default")
		}
		worker := r.workerForObsoleteHoldsClaim(f.Entry)
		worker.take()
		// Task default keeps the steps the planner's release stored (planner, implementer, tester,
		// reviewer, acceptance:owner), so the tester, the reviewer and the owner's sign-off follow.
		r.finish(worker, "implement", api.HandoffCompleteRequest{Summary: "The planner's change is ready", Commit: f.Head}, phase.Testing)
		r.test()
		r.review("APPROVED", phase.Accepting)
		// The owner's pane comes up in the launch that followed its exit, and signs off there.
		architect.relaunched()
		r.accept()
		r.retro()
		r.merge()
		r.waitPhase(phase.Done)
	case "grandfathered-plan", "later-unattested":
		pool := r.st.Pool()
		// Verification v115: the stored unattested task and the text-only later version both run
		// with the steps the plan stored, and Legion inserts no attester.
		steps := v87UnattestedSteps(t, pool, f)
		wantVersions := []int{1}
		worker := r.workerForObsoleteHoldsClaim(f.Entry)
		worker.take()
		if f.Form == "grandfathered-plan" {
			r.workerForObsoleteHoldsClaim(f.Architect)
			priorLog := len(r.logs.String())
			status, _ := owner.registerPlan(f.Document, 1)
			var warnings int
			for _, line := range strings.Split(r.logs.String()[priorLog:], "\n") {
				if strings.Contains(line, `"event":"plan_would_refuse"`) && strings.Contains(line, `"issue":"`+f.Issue+`"`) &&
					strings.Contains(line, `"version":1`) && strings.Contains(line, `"tasks":["a"]`) &&
					strings.Contains(line, "task a has no step that attests") {
					warnings++
				}
			}
			if status != http.StatusOK || warnings != 1 {
				t.Fatalf("v87 giving the same grandfathered plan again got HTTP %d and %d warnings for task a, want 200 and one warning", status, warnings)
			}
		}
		if f.Form == "later-unattested" {
			r.workerForObsoleteHoldsClaim(f.Architect)
			previous := owner.live(f.Document)
			const text, clarified = "Make the change the issue asks for.", "Make the same change, with the clarified text."
			if strings.Count(previous.Markdown, text) != 1 {
				t.Fatal("obsolete-holds old unattested document lacks the exact text to replace")
			}
			given := v87PlanVersion(t, owner, f, strings.Replace(previous.Markdown, text, clarified, 1), previous.Token)
			if given.id != f.Document || given.version != 2 {
				t.Fatal("obsolete-holds owner did not write the text-only later version of the original plan")
			}
			// Legion takes the second issue's text-only version. The v87-accept-later-plan control
			// restores the missing-attester refusal for a later version only, and fails here.
			if status, body := owner.registerPlan(f.Document, 2); status != http.StatusOK {
				t.Fatalf("v87 refused the text-only later plan version: HTTP %d: %s", status, body)
			}
			var version int
			var taskText string
			if err := pool.QueryRow(t.Context(), `select (select max(version) from issue_plans where issue = $1 and generation = $2),
				(select block_text from plan_tasks where issue = $1 and generation = $2 and task = $3)`,
				f.Issue, f.Generation, f.Task).Scan(&version, &taskText); err != nil || version != 2 ||
				!strings.Contains(taskText, clarified) || strings.Contains(taskText, text) {
				t.Fatalf("v87 took the text-only later plan version without storing version 2 with task %s's new text: version %d, text %q: %v",
					f.Task, version, taskText, err)
			}
			if now := v87UnattestedSteps(t, pool, f); !slices.Equal(now, steps) {
				t.Fatalf("v87 text-only later plan version changed the stored steps to %v, want %v", now, steps)
			}
			wantVersions = []int{1, 2}
		}
		r.finish(worker, "implement", api.HandoffCompleteRequest{Summary: "Old plan's change is ready", Commit: f.Head}, r.lastStepInto())
		r.retro()
		r.merge()
		r.waitPhase(phase.Done)
		var versions []int
		if err := pool.QueryRow(t.Context(), `select array_agg(version order by version) from issue_plans
			where issue = $1 and generation = $2`, f.Issue, f.Generation).Scan(&versions); err != nil || !slices.Equal(versions, wantVersions) {
			t.Fatalf("v87 %s reached completion with plan versions %v, want %v: %v", f.Form, versions, wantVersions, err)
		}
		if now := v87UnattestedSteps(t, pool, f); !slices.Equal(now, steps) {
			t.Fatalf("v87 %s reached done with the steps %v, want the stored steps %v", f.Form, now, steps)
		}
		var attesters int
		if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and generation = $2
			and role = any($3)`, f.Issue, f.Generation, []string{string(claim.RoleTester), string(claim.RoleReviewer)}).Scan(&attesters); err != nil || attesters != 0 {
			t.Fatalf("v87 %s started %d tester or reviewer steps, want none: %v", f.Form, attesters, err)
		}
	}
	if n := len(launchesSince(r.rt, f.Entry.Claim, 0)); n != 1 {
		t.Fatalf("v87 %s launched its continuing implementer %d times, want once", f.Form, n)
	}
	var generation uint64
	if err := r.st.Pool().QueryRow(t.Context(), `select generation from issues where key = $1`, f.Issue).Scan(&generation); err != nil || generation != f.Generation {
		t.Fatalf("v87 %s reached done at generation %d, want its stored generation %d: %v", f.Form, generation, f.Generation, err)
	}
}

// splitLogged bounds the wait for the daemon's line of a relaunch on another role profile once the
// store holds the run it started: the daemon writes that line when the split's transaction commits
// (workflow's logOnCommit), so it follows the run the read saw at once.
const splitLogged = 5 * time.Second

// assertKeptObsoleteHoldsEntry fails t unless the open run of f's task holds the entry f stored
// (lostObsoleteHoldsEntry), printing both entries and what lost it. It answers the open run's entry.
func assertKeptObsoleteHoldsEntry(t *testing.T, pool *store.Pool, logs *syncBuffer, f obsoleteHoldsFixture) obsoleteHoldsEntry {
	t.Helper()
	now := readObsoleteHoldsEntry(t, pool, f.Issue, f.Task)
	if lost := lostObsoleteHoldsEntry(t, pool, logs, f, now); lost != "" {
		t.Fatalf("obsolete-holds stored plan did not keep its implementing entry: stored %+v, now %+v: %s", f.Entry, now, lost)
	}
	return now
}

// lostObsoleteHoldsEntry says what keeps now, the open run of f's task, from holding the entry f
// stored, and "" where it holds it: the same task, place, role, claim, entry, branch and entry text,
// at f's own run or at a later run of that place started again at that entry. The one start again
// at an entry is a relaunch on another role profile (workflow's splitAtProfile). A release before
// the profile recorded none for its launches, which reads as the legacy roles, so the candidate's
// first launch of such a claim, on the rebuilt roles, ends the stored run and opens the next one
// under the same claim and entry. Each run from the stored one up to now must then be ended at now's
// claim, entry and text, and logs, the daemon's JSON log, must name that many such starts again of
// f's place. TestComposedWorkflowsObsoleteHoldsKeptEntry holds this to its two controls.
func lostObsoleteHoldsEntry(t *testing.T, pool *store.Pool, logs *syncBuffer, f obsoleteHoldsFixture, now obsoleteHoldsEntry) string {
	t.Helper()
	at := now
	at.Starts = f.Entry.Starts
	switch {
	case !sameObsoleteHoldsEntry(f.Entry, at):
		return "the open run differs from the stored entry in its task, place, role, claim, entry, branch or entry text"
	case now.Starts < f.Entry.Starts:
		return "the open run counts fewer starts than the stored run"
	case now.Starts == f.Entry.Starts:
		return ""
	}
	again := now.Starts - f.Entry.Starts
	var ended int64
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts s
		join step_starts o on (o.issue, o.generation, o.task, o.kind, o.place, o.starts) = (s.issue, s.generation, s.task, s.kind, s.place, $5)
		where s.issue = $1 and s.task = $2 and s.kind = $3 and s.place = $4 and s.starts >= $6 and s.starts < $5
			and s.run = 'ended' and s.claim = o.claim and s.entry = o.entry and s.entry_task = o.entry_task`,
		f.Issue, f.Task, f.Entry.Kind, f.Entry.Place, now.Starts, f.Entry.Starts).Scan(&ended); err != nil {
		t.Fatalf("read the runs of %s/%s from its stored run: %v", f.Issue, f.Task, err)
	}
	if ended != again {
		return fmt.Sprintf("%d of the %d runs from the stored run to the open one are ended at the open run's claim, entry and entry text", ended, again)
	}
	split := fmt.Sprintf(`"msg":"workflow: a relaunch on another role profile ends its agent's run and starts the step again","issue":%q,"task":%q,"kind":%q,"place":%d,`,
		f.Issue, f.Task, f.Entry.Kind, f.Entry.Place)
	var named int64
	if !testwait.Holds(splitLogged, testwait.Poll, func() bool {
		named = int64(strings.Count(logs.String(), split))
		return named == again
	}) {
		return fmt.Sprintf("the daemon's log names %d relaunches on another role profile at %s %s/%s/%d, want %d",
			named, f.Issue, f.Task, f.Entry.Kind, f.Entry.Place, again)
	}
	return ""
}

// v87PlanVersion gives markdown as the next version of f's plan document with the command line
// client, `dispatch artifact --force` over the version whose token is token, in the person's shell
// (v87PersonShell), and answers the version the document then holds, read from Dispatch's text
// route.
func v87PlanVersion(t *testing.T, owner *ownerStepsRig, f obsoleteHoldsFixture, markdown, token string) stored {
	t.Helper()
	file := filepath.Join(t.TempDir(), "plan.md")
	if err := os.WriteFile(file, []byte(markdown), 0o600); err != nil {
		t.Fatal(err)
	}
	precondition, err := json.Marshal(map[string]string{"document": token})
	if err != nil {
		t.Fatal(err)
	}
	shell := v87PersonShell(t, owner.dispatch)
	out, code := shell.bun(nil, dispatchCLI(liveCLICheckout(t)), "artifact", "--issue", f.Issue, "--name", "plan.md",
		"--content-file", file, "--force", "--precondition-json", string(precondition))
	if code != 0 {
		t.Fatalf("`dispatch artifact --issue %s --name plan.md --force` exited %d: %s%s", f.Issue, code, out.stdout, out.stderr)
	}
	now := owner.live(f.Document)
	if now.Token == token {
		t.Fatalf("`dispatch artifact --issue %s --name plan.md --force` left document %s at the version it replaced", f.Issue, f.Document)
	}
	composedCapture(t, f.Form+"-plan-version-cli.json", map[string]any{"issue": f.Issue, "document": f.Document,
		"version": *now.Version, "exit": code, "stdout": string(out.stdout)})
	return stored{id: f.Document, version: *now.Version}
}

// v87UnattestedSteps is each step the store holds for f's plan at f's generation, in order, as
// `task position role type`. It fails t where the store holds none, or where one has the type
// testing or review: f's task is one no step attests, and Verification v115 has it go on with the
// steps its plan stored and no inserted attester.
func v87UnattestedSteps(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select task, position, role, type from plan_steps
		where issue = $1 and generation = $2 order by task, position`, f.Issue, f.Generation)
	if err != nil {
		t.Fatalf("read the stored steps of %s: %v", f.Issue, err)
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var task, role, typ string
		var position int
		if err := rows.Scan(&task, &position, &role, &typ); err != nil {
			t.Fatalf("read the stored steps of %s: %v", f.Issue, err)
		}
		if typ == string(planwords.TypeTesting) || typ == string(planwords.TypeReview) {
			t.Fatalf("v87 %s inserted an attester: step %d of task %s is %s, of the type %s", f.Form, position, task, role, typ)
		}
		steps = append(steps, fmt.Sprintf("%s %d %s %s", task, position, role, typ))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored steps of %s: %v", f.Issue, err)
	}
	if len(steps) == 0 {
		t.Fatalf("v87 %s holds no stored steps at generation %d", f.Form, f.Generation)
	}
	return steps
}

func obsoleteHoldsStarts(t *testing.T, pool *store.Pool, issue, task string) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'planTask' = $2 order by id`, issue, task)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		var start record.SuperviseRequest
		if err := rows.Scan(&start); err != nil {
			t.Fatal(err)
		}
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return starts
}

func plantObsoleteHoldsStart(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) {
	t.Helper()
	const match = ` where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'planTask' = $2`
	var tag pgconn.CommandTag
	var err error
	switch os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL") {
	case "duplicate-holds-start":
		tag, err = pool.Exec(t.Context(), `insert into outbox (issue, kind, payload) select issue, kind, payload from outbox`+match, f.Issue, f.Task)
	case "fresh-holds-entry":
		tag, err = pool.Exec(t.Context(), `update outbox set payload = jsonb_set(payload, '{entry}', to_jsonb($3::bigint))`+match, f.Issue, f.Task, f.Entry.Entry+1)
	default:
		return
	}
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("obsolete-holds start plant did not affect exactly one start: %v", err)
	}
}

func assertObsoleteHoldsGivenAndServed(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) {
	t.Helper()
	var given, served int64
	if err := pool.QueryRow(t.Context(), `select given_entry, served_entry from claims where token = $1`,
		f.Entry.Claim).Scan(&given, &served); err != nil || given != f.GivenEntry || served != f.ServedEntry {
		t.Fatalf("obsolete-holds changed the historical %s counters to %d/%d before delivery: %v", f.Form, given, served, err)
	}
}

func assertObsoleteHoldsDeferredEntry(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) int64 {
	t.Helper()
	if starts := obsoleteHoldsStarts(t, pool, f.Issue, f.Task); len(starts) != 0 {
		t.Fatalf("obsolete-holds %s produced %d starts before the ordinary daemon could decide what to deliver", f.Form, len(starts))
	}
	subject := obsoleteHoldsSubject(f)
	var n int
	var episode int64
	if err := pool.QueryRow(t.Context(), `select count(*), coalesce(min(episode),0) from core_live_obligations
		where core = 'workflow' and project = $1 and issue = $2 and generation = $3 and kind = 'step' and subject = $4`,
		f.Project, f.Issue, f.Generation, subject).Scan(&n, &episode); err != nil || n != 1 || episode <= 0 {
		t.Fatalf("obsolete-holds textless saved entry has %d open obligations, want one: %v", n, err)
	}
	assertObsoleteHoldsEpisode(t, pool, f, subject, episode)
	return episode
}

func assertObsoleteHoldsPausedOrQueued(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, episode int64) {
	t.Helper()
	if episode == 0 {
		assertObsoleteHoldsStart(t, pool, f, obsoleteHoldsStarts(t, pool, f.Issue, f.Task))
		return
	}
	assertObsoleteHoldsGivenAndServed(t, pool, f)
	if got := assertObsoleteHoldsDeferredEntry(t, pool, f); got != episode {
		t.Fatalf("obsolete-holds %s reissued the debt as episode %d, want original %d", f.Form, got, episode)
	}
}

func obsoleteHoldsSubject(f obsoleteHoldsFixture) string {
	e := f.Entry
	return fmt.Sprintf("%s/%s/%d/%s/%d", f.Issue, f.Task, e.Place, e.Role, e.Entry)
}

func assertObsoleteHoldsStart(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, starts []record.SuperviseRequest) {
	t.Helper()
	if len(starts) != 1 {
		t.Fatalf("obsolete-holds durable start: %s/%s has %d ordinary starts before the daemon boots, want one", f.Issue, f.Task, len(starts))
	}
	s, e := starts[0], f.Entry
	token := s.Claim
	if token == "" {
		project, _ := claim.ProjectToken(f.Project)
		var err error
		token, err = claim.NewToken(project, f.Issue, s.Role)
		if err != nil {
			t.Fatal(err)
		}
	}
	subject := obsoleteHoldsSubject(f)
	if token != e.Claim || s.Generation != f.Generation || s.Tree != f.Tree || s.Role != e.Role || s.Entry != e.Entry || s.Task == "" ||
		s.Obligation == nil || s.Obligation.Kind != "step" || s.Obligation.Subject != subject || s.OwedEffect <= 0 ||
		s.Obligation.Episode != s.OwedEffect || s.ObligationGeneration != f.Generation {
		t.Fatal("obsolete-holds durable start does not name the original claim, task, place, role and entry")
	}
	assertObsoleteHoldsEpisode(t, pool, f, subject, s.OwedEffect)
}

func assertObsoleteHoldsEpisode(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, subject string, episode int64) {
	t.Helper()
	e := f.Entry
	var state composed.WorkflowState
	var effect composed.WorkflowEffect
	var projections, points int
	if err := pool.QueryRow(t.Context(), `select
		(select state from core_obligation_tables where core = 'workflow' and project = $1),
		(select effect from core_effects where core = 'workflow' and subject = $2 and id = $5),
		(select count(*) from core_live_obligations where core = 'workflow' and project = $1 and issue = $2
		 and generation = $3 and kind = 'step' and subject = $4 and episode = $5),
		(select count(*) from outbox where issue = $2 and kind = 'core_point'
		 and payload @> jsonb_build_object('obligation', jsonb_build_object('kind', 'step', 'subject', $4::text, 'episode', $5::bigint)))`,
		f.Project, f.Issue, f.Generation, subject, episode).Scan(&state, &effect, &projections, &points); err != nil {
		t.Fatalf("obsolete-holds durable start has no open table and kept effect: %v", err)
	}
	opened := 0
	for _, row := range state.Table.Entries {
		if row.ID.Kind == "step" && row.ID.Subject == subject && row.ID.Episode == episode {
			opened++
		}
	}
	if opened != 1 || projections != 1 || points != 3 || effect.Part != composed.PartWorkflow || effect.Issue != f.Issue ||
		int64(effect.Workflow.ID) != episode || effect.Workflow.Kind != coreworkflow.EffectOweEntry ||
		effect.Workflow.Owe.Task != f.Task || effect.Workflow.Owe.Role != string(e.Role) ||
		effect.Workflow.Owe.Entry != e.Entry || int(effect.Workflow.Owe.Place) != e.Place || effect.Workflow.Owe.Claim != string(e.Claim) {
		t.Fatalf("obsolete-holds durable start needs one exact table entry, one projection, one kept owe-entry effect and three points; got %d/%d/%d", opened, projections, points)
	}
}

func assertObsoleteHoldsWait(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) {
	t.Helper()
	var wait string
	var mark int64
	var entries int
	if err := pool.QueryRow(t.Context(), `select step_wait, agent_wait_effect, (select count(*) from step_starts s
		where s.issue = p.issue and s.generation = p.generation and s.task = p.task)
		from plan_tasks p where issue = $1 and generation = $2 and task = $3`, f.Issue, f.Generation, f.Task).Scan(&wait, &mark, &entries); err != nil {
		t.Fatalf("obsolete-holds legitimate wait read: %v", err)
	}
	if wait != "agent" || mark != f.AgentWait || entries != 0 || len(obsoleteHoldsStarts(t, pool, f.Issue, f.Task)) != 0 {
		t.Fatal("obsolete-holds legitimate wait started or changed while its agent remained occupied")
	}
}

func obsoleteHoldsFactCount(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from processed_events where source = 'api'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (r *stepRecordsRig) workerForObsoleteHoldsClaim(e obsoleteHoldsEntry) *stepClaimant {
	t := r.t
	t.Helper()
	r.awaitLaunch(e.Claim)
	launch := lastLaunch(t, r.rt, e.Claim)
	if launch.ResumeSessionFile != sessionFile(e.Session) {
		t.Fatalf("obsolete-holds launch for %s did not resume its original session", e.Claim)
	}
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &stepClaimant{r: r, token: e.Claim, tree: launch.Tree, issue: r.key, role: e.Role,
		session: e.Session, model: launch.Model, setModel: launch.Model, bootToken: launch.BootToken,
		sh: dialCountingShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	c.secret = c.register(launch.BootToken)
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(launch.Generation)
	r.claims[e.Claim] = c
	return c
}

func observeObsoleteHoldsLaunch(t *testing.T, r *stepRecordsRig, f obsoleteHoldsFixture, replay *finishFailure, episode int64) int {
	t.Helper()
	worker := r.workerForObsoleteHoldsClaim(f.Entry)
	prompt := worker.take()
	if obsoleteHoldsTextless(f.Form) && !strings.Contains(prompt.Message, "Resume the existing phase work.") {
		t.Fatal("obsolete-holds did not render the ordinary resume instruction for the textless tester")
	}
	delivery := obsoleteHoldsDelivery(t, r.st.Pool(), f.Entry.Claim)
	if delivery.Task != f.Task || delivery.Entry != f.Entry.Entry || delivery.Generation != f.Generation {
		t.Fatal("obsolete-holds confirmed delivery did not name the original entry and task")
	}
	if episode > 0 {
		pool := r.st.Pool()
		testwait.Eventually(t, "the ordinary delivery to finish the exact saved episode", func() bool {
			return coreKeySpent(t, pool, f.Issue, fmt.Sprintf("delivered:%d", episode))
		})
		level := f
		level.GivenEntry, level.ServedEntry = f.Entry.Entry, f.Entry.Entry
		assertObsoleteHoldsGivenAndServed(t, pool, level)
	}
	if got := readObsoleteHoldsEntry(t, r.st.Pool(), f.Issue, f.Task); !sameObsoleteHoldsEntry(f.Entry, got) || got.Session != f.Entry.Session {
		t.Fatal("obsolete-holds launched work does not have the writer's entry, branch, task, claim and session")
	}
	if replay != nil {
		pool, ctx := r.st.Pool(), t.Context()
		testwait.Eventually(t, "obsolete-holds start's first finish to fail", func() bool { return replay.count() == 1 })
		tag, err := pool.Exec(ctx, `update outbox set lease_until = now() - interval '1 minute' where id = $1 and lease_token is not null`, replay.row)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("obsolete-holds could not expire the unfinished start's lease: %v", err)
		}
		testwait.Eventually(t, "obsolete-holds leased start to finish after replay", func() bool {
			var present bool
			if err := pool.QueryRow(ctx, `select exists(select 1 from outbox where id = $1)`, replay.row).Scan(&present); err != nil {
				t.Fatal(err)
			}
			return !present
		})
		if got := readObsoleteHoldsDelivery(t, pool, f.Entry.Claim); got != delivery {
			t.Fatal("obsolete-holds lease replay changed the confirmed delivery")
		}
		composedCapture(t, "obsolete-holds-lease-replay.json", map[string]any{"row": replay.row, "delivery_id": delivery.ID, "failed_finishes": replay.count()})
	}
	r.d.stop()
	if os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL") == "repeat-holds-launch" && f.Form == "failed" {
		// The runtime the daemon launched through takes the claim's launch again, through its own
		// Spawn or Resume (replayLaunches), so its record holds a second launch of the claim.
		replayLaunches(t, r.rt, launchesSince(r.rt, f.Entry.Claim, 0))
	}
	n := len(launchesSince(r.rt, f.Entry.Claim, 0))
	if n == 0 {
		t.Fatalf("obsolete-holds runtime record holds no launch of %s, want one", f.Entry.Claim)
	}
	if n != 1 {
		t.Fatalf("obsolete-holds duplicate launch: %s launched %d times, want one", f.Entry.Claim, n)
	}
	return n
}

type obsoleteHoldsDeliveryState struct {
	ID         string
	Task       string
	Entry      int64
	Generation uint64
	Confirmed  bool
}

func readObsoleteHoldsDelivery(t *testing.T, pool *store.Pool, token claim.Token) (d obsoleteHoldsDeliveryState) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select delivery_id, plan_task, entry, generation, confirmed_at is not null
		from pending_task_deliveries where claim_token = $1`, token).Scan(&d.ID, &d.Task, &d.Entry, &d.Generation, &d.Confirmed); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("obsolete-holds read delivery on %s: %v", token, err)
	}
	return d
}

func obsoleteHoldsDelivery(t *testing.T, pool *store.Pool, token claim.Token) obsoleteHoldsDeliveryState {
	t.Helper()
	return testwait.Until(t, "obsolete-holds confirmed delivery", func() (obsoleteHoldsDeliveryState, bool) {
		d := readObsoleteHoldsDelivery(t, pool, token)
		return d, d.ID != "" && d.Confirmed
	})
}

func runObsoleteHoldsPredecessor(t *testing.T, role, test string, env []string, log string) {
	t.Helper()
	prefix := "LEGION_E2E_COMPOSED_" + role
	driver, root := os.Getenv(prefix+"_DRIVER"), os.Getenv(prefix+"_ROOT")
	if !filepath.IsAbs(driver) || !filepath.IsAbs(root) {
		t.Fatalf("obsolete-holds lacks the archived %s daemon driver and source", role)
	}
	cmd := exec.CommandContext(testwait.Context(t), driver, "-test.run", "^"+test+"$", "-test.count=1", "-test.v")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), testbuild.RootEnv+"="+root, testbuild.PrebuiltEnv+"="+filepath.Join(filepath.Dir(driver), "bin"))
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	var redact []string
	for _, v := range env {
		key, value, _ := strings.Cut(v, "=")
		switch key {
		case "LEGION_E2E_COMPOSED_TRANSFER_DAEMON", "LEGION_E2E_COMPOSED_TRANSFER_DISPATCH", "LEGION_E2E_COMPOSED_WAY_BACK_BEARER":
			if value != "" {
				redact = append(redact, value, "<private fixture input>")
			}
		}
	}
	composedCapture(t, log, string(out), redact...)
	if err != nil || !strings.Contains(string(out), "--- PASS: "+test+" (") {
		t.Fatalf("obsolete-holds %s driver did not pass %s: %v; see %s", role, test, err, log)
	}
}

func stageObsoleteHoldsWayBack(t *testing.T, pins obsoleteHoldsPins, proof liveProof, board *scratchDispatch, f obsoleteHoldsFixture, episode int64) {
	t.Helper()
	versions, err := os.ReadFile(os.Getenv("LEGION_E2E_COMPOSED_WAY_BACK_MIGRATIONS"))
	if err != nil || len(versions) == 0 {
		t.Fatal("obsolete-holds way back requires the exact predecessor's nonempty migration set")
	}
	held := map[int]bool{}
	for _, line := range strings.Fields(string(versions)) {
		version, err := strconv.Atoi(line)
		if err != nil || version <= 0 || held[version] {
			t.Fatalf("obsolete-holds way back has an invalid predecessor migration %q", line)
		}
		held[version] = true
	}
	pool := proof.st.Pool()
	// The deploy's way-back command compares migration sets in reverse application order.
	rows, err := pool.Query(t.Context(), `select version from schema_version order by applied_at desc, version desc`)
	if err != nil {
		t.Fatal(err)
	}
	var selected []int
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		if !held[version] {
			selected = append(selected, version)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if len(selected) != 1 || selected[0] != pins.Migration {
		t.Fatalf("obsolete-holds way back selected %v, want only migration %d", selected, pins.Migration)
	}
	block, err := migrations.WayBack(pins.Migration)
	if err != nil || strings.TrimSpace(block) == "" {
		t.Fatalf("obsolete-holds way back does not have its migration's published block: %v", err)
	}
	sql := filepath.Join(t.TempDir(), "way-back.sql")
	if err := os.WriteFile(sql, []byte(strings.ReplaceAll(block, "<PROJECT>", f.Project)), 0o600); err != nil {
		t.Fatal(err)
	}
	composedPostgresTool(t, "psql", proof.cfg.PostgresDSN, "-X", "-v", "ON_ERROR_STOP=1", "-f", sql)
	currentBinary, currentDir, currentDist := board.binary, board.dir, board.webDist
	root := os.Getenv("LEGION_E2E_COMPOSED_PREDECESSOR_ROOT")
	driver := os.Getenv("LEGION_E2E_COMPOSED_PREDECESSOR_DRIVER")
	board.binary = filepath.Join(filepath.Dir(driver), "bin", "dispatch")
	board.dir, board.webDist = filepath.Join(root, "packages", "envoy"), filepath.Join(root, "packages", "dispatch", "web", "dist")
	board.start()
	runObsoleteHoldsPredecessor(t, "PREDECESSOR", "TestComposedWorkflowsObsoleteHoldsWayBackBoot", []string{
		"LEGION_E2E_COMPOSED_WAY_BACK_REVISION=" + pins.Predecessor,
		"LEGION_E2E_COMPOSED_WAY_BACK_DISPATCH=" + board.base,
		"LEGION_E2E_COMPOSED_WAY_BACK_BEARER=" + board.token,
		"LEGION_E2E_COMPOSED_WAY_BACK_FIXTURE=" + filepath.Join(composedEvidence(t), f.Form+"-operations.json"),
		"LEGION_E2E_COMPOSED_TRANSFER_DAEMON=" + proof.cfg.PostgresDSN,
	}, "obsolete-holds-way-back-test.log")
	board.stop()
	board.binary, board.dir, board.webDist = currentBinary, currentDir, currentDist
	var receipt struct {
		Revision string `json:"revision"`
		Issue    string `json:"issue"`
		Launches int    `json:"launches"`
		Pause    int64  `json:"pause"`
		Complete bool   `json:"complete"`
	}
	readObsoleteHoldsJSON(t, filepath.Join(composedEvidence(t), f.Form+"-way-back-boot.json"), &receipt)
	if receipt.Revision != pins.Predecessor || receipt.Issue != f.Issue || receipt.Pause != f.Pause || receipt.Launches != 0 || !receipt.Complete {
		t.Fatal("obsolete-holds did not observe the exact stopped predecessor boot on the same paused fixture")
	}
	pause := f
	readObsoleteHoldsFixture(t, pool, &pause)
	if pause.Pause != f.Pause || pause.Phase == "held" {
		t.Fatal("obsolete-holds way back ended the project's pause or resurrected its hold")
	}
	assertObsoleteHoldsPausedOrQueued(t, pool, f, episode)
	count, err := proof.st.Migrate(t.Context())
	if err != nil || count != 1 {
		t.Fatalf("obsolete-holds reapplication applied %d migrations, want one: %v", count, err)
	}
	assertObsoleteHoldsPausedOrQueued(t, pool, f, episode)
	composedCapture(t, f.Form+"-way-back-migration.json", map[string]any{
		"selected": selected, "reapplied": count, "preceding_boot": receipt.Revision,
	})
}

func obsoleteHoldsExecutableDigest(t *testing.T, executable string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "sha256sum", executable).Output()
	if err != nil {
		t.Fatalf("obsolete-holds read loaded executable digest: %v", err)
	}
	digest, _, ok := strings.Cut(string(out), " ")
	if !ok || len(digest) != 64 {
		t.Fatal("obsolete-holds executable has no digest")
	}
	return digest
}
