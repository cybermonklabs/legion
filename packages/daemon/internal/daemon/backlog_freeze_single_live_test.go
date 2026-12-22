//go:build e2e

// The single-node proof of the backlog freeze (v-backlog-freeze of INFRA-3570's Verification),
// driven by scripts/e2e/backlog-freeze-single.sh, which runs it twice: on the candidate with the
// freeze taken out (scripts/e2e/testdata/backlog-freeze-kind-no-freeze.patch), which must fail at
// the background writer, and then on the candidate itself, which must pass. It is the kind proof
// (backlog_freeze_kind_live_test.go) on one machine: the same scripted agents, the same merge
// queue stand-in, the same person's move through the real `dispatch` CLI, the same reads 30
// seconds after the move and the same judge (backlog_freeze_judge_test.go), with the production
// tmux runtime in place of the Sandbox runtime.
//
// The world is the first-message rig's (startFirstMessageRig): the whole daemon over the rig's
// NATS with production's grants, this checkout's Envoy listener, a real scratch Dispatch the
// daemon reads and every pane is told, and PostgreSQL. The runtime is the one a shared-box
// deployment runs: tmux.New on the configuration's own options (tmuxOptions) and launchers
// (resolveLaunchers), as role_profile_live_test.go builds it, every role a pane of the daemon's
// private tmux server, `tmux -L legion-<project token>`, its socket under the run's own
// TMUX_TMPDIR. The daemon provisions the issue's working copy itself, from a git server of the
// run's own over TLS (serveUpgradeOrigin) that holds the repository's master and the issue's
// branch, as `git_base_url` names a deployment's git origin.
//
// Two agents of one issue run as two panes: the task's implementer, seeded mid-launch with its
// task, and the task's tester, started by a role message. Each is a real Oh My Pi with this
// checkout's plugins; the model each reaches is the driver's scripted stand-in (freezeModel). The
// implementer's turn runs, as its own foreground `bash` call, a command that appends the time to a
// file of the issue's working copy each second; the tester's runs the same loop as an Oh My Pi
// background job (`async: true`) and its turn is held open. Both panes run in the issue's one
// working copy (workspace.Location), so the two writers write two files in it.
//
// The backlog stop under this runtime is runtime.WriterStopper on the tmux runtime:
// supervise/end.go's end of a claim in its turn calls StopWriters (supervise/writefirst.go),
// which kills the claim's pane at once with no shutdown frame and no stop grace (tmux.go's stop
// with fast set). The files show what that kill reaches; the driver also keeps every process still
// running a writer's command at the read (writer-processes.txt) and the server's panes at the move
// and at the read (tmux-panes.txt).
package daemon

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The variables scripts/e2e/backlog-freeze-single.sh hands the driver beyond the rig's own.
const (
	// freezeTmuxDirEnv is the TMUX_TMPDIR the daemon's private tmux server makes its socket under,
	// a directory of the run's state; unset, the driver takes a short one of its own (testtmp.Dir).
	freezeTmuxDirEnv = "BACKLOG_FREEZE_TMUX_TMPDIR"
	// freezeTmuxPathEnv is the compiled tmux the daemon runs (resolveTmux): a machine's PATH may
	// lead with a script of it. LEGION_JJ_PATH, LEGION_GIT_PATH and LEGION_GH_PATH are passed on the
	// same way (freezeSingleEnviron).
	freezeTmuxPathEnv = "LEGION_TMUX_PATH"
)

// TestBacklogFreezeSingleNode is the proof. It fails unless the judge answers PASS; the script's
// control run expects the failure and reads the verdict line for the clause it failed at.
func TestBacklogFreezeSingleNode(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does
	// (fixtureenv.Live, which startRig calls first).
	run := cmp.Or(os.Getenv(freezeRunEnv), "unnamed")
	queueFault := os.Getenv(freezeQueueFaultEnv)
	if queueFault != "" && queueFault != freezeQueueFaultMerge && queueFault != freezeQueueFaultHead {
		t.Fatalf("%s is %q: it takes %q, %q or nothing", freezeQueueFaultEnv, queueFault, freezeQueueFaultMerge, freezeQueueFaultHead)
	}
	// The model the run took (LEGION_E2E_RIG_MODEL): the gateway's real agents for the check of
	// record, the scripted stand-in for a debug run.
	r := startFirstMessageRig(t, "scripts/e2e/backlog-freeze-single.sh", "Backlog freeze single-node proof", func(o *rigOptions) { o.model = rigModelEither })
	realAgents := r.choice == rigModelGateway
	gitHubMode := freezeModeGitHub(t)
	if gitHubMode && queueFault != "" {
		t.Fatalf("%s is a fault of the queue stand-in, and this run uses GitHub's queue (%s)", freezeQueueFaultEnv, freezeGitHubRepoEnv)
	}
	repoName := burstableLiveRepository
	var gh *freezeGitHub
	if gitHubMode {
		gh = newFreezeGitHub(t, r.evidence)
		gh.preflight(r.note)
		repoName = gh.repo
	}
	r.note("run %s: model %s, queue %s", run, r.choice, map[bool]string{true: "GitHub's merge queue of the test repository", false: "the GraphQL stand-in"}[gitHubMode])
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": repoName.String()}, nil)
	issue := firstMessageIssue(t, r, "Backlog freeze proof", false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	// The tree the move stops is this one issue, a root, as in the kind proof.
	var root struct {
		Parent *string `json:"parent"`
	}
	dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v1/issues/"+issue, nil, &root)
	if root.Parent != nil && *root.Parent != "" {
		t.Fatalf("issue %s has parent %s; the proof's backlog tree must be a single root issue", issue, *root.Parent)
	}
	marker := "FREEZE-" + strings.ToUpper(randomSuffix(t))
	r.note("run %s: issue %s of project %s (token %s) on scratch Dispatch %s, marker %s", run, issue, r.cfg.Project, r.project, r.scratch.base, marker)

	// The repository the daemon provisions the issue's working copy from: a git server of the
	// run's own over TLS, holding the default branch and the issue's branch, whose head is the
	// pull request's. In the GitHub mode both are the test repository's, fetched from it, and the
	// pull request is the test repository's own.
	work := t.TempDir()
	origin := serveUpgradeOrigin(t, work, r.evidence, "127.0.0.1", "127.0.0.1", repoName)
	seedTree := filepath.Join(work, "origin-seed")
	branch := "legion/" + issue
	var repo firstMessageRepository
	if gitHubMode {
		repo = gh.openPullRequest(origin, seedTree, run, issue, r.note)
		t.Cleanup(func() { gh.cleanUpIssueBranches(issue) })
	} else {
		origin.setBranch("master", origin.head(origin.branch))
		origin.must(seedTree, "checkout", "--quiet", "-b", branch)
		writeProofFile(t, filepath.Join(seedTree, "backlog-freeze.md"), "The backlog freeze proof's change on "+issue+".\n")
		origin.must(seedTree, "add", "backlog-freeze.md")
		origin.must(seedTree, "commit", "--quiet", "-m", "The backlog freeze proof's change")
		origin.must(seedTree, "push", "--quiet", origin.bare, branch)
		repo = firstMessageRepository{name: repoName.String(), branch: "master", base: origin.head("master"), head: origin.head(branch)}
	}
	if repo.base == "" || repo.head == "" || repo.base == repo.head {
		t.Fatalf("the run's git server holds %s at %q and %s at %q; the proof needs both, apart", repo.branch, repo.base, branch, repo.head)
	}
	r.cfg.GitOrigin = workspace.GitOrigin{Base: origin.base, CAFile: origin.caFile}
	r.note("the git server %s holds %s %s at %s and %s at %s", origin.base, repoName, repo.branch, repo.base, branch, repo.head)

	// The daemon reads the scratch Dispatch the panes are told, and every model role's turns go to
	// the one model the run took, named in an overlay every pane names.
	r.cfg.DispatchURL, r.cfg.DispatchTokenFile = r.scratch.base, r.rt.dispatchTokenFile
	overlay := filepath.Join(work, "freeze-model.yml")
	writeRoleOverlay(t, overlay, r.model)
	r.cfg.Runtime = config.Runtime{Name: "tmux", Tmux: &config.Tmux{PiConfigFiles: []string{overlay}}}

	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	var (
		model                         *freezeModel
		inTurnTask, backgroundMessage string
	)
	if realAgents {
		inTurnTask, backgroundMessage = freezeInTurnTask(marker), freezeBackgroundMessage(marker)
		writeProofFile(t, filepath.Join(r.evidence, "agent-briefs.txt"), "the implementer's task:\n"+inTurnTask+"\n\nthe tester's task:\n"+backgroundMessage+"\n")
	} else {
		inTurnTask = "Backlog freeze proof " + marker + "-IN-TURN: run the in-turn writer."
		backgroundMessage = "Backlog freeze proof " + marker + "-BACKGROUND: start the background writer."
		model = serveFreezeModel(t, "127.0.0.1", filepath.Join(r.evidence, "model"), []*freezeAgent{
			{name: "in-turn", token: string(implementer), marker: marker + "-IN-TURN", command: freezeWriterCommand(freezeInTurnFile, "in-turn", "implementer"), gated: true},
			{name: "background", token: string(tester), marker: marker + "-BACKGROUND", command: freezeWriterCommand(freezeBackgroundFile, "background", "tester"), async: true},
		})
		t.Cleanup(model.releaseAll)
		pointFreezeProfileAt(t, r, model.url)
	}

	seedFreezeSingle(t, r, issue, inTurnTask, repo)
	if realAgents {
		// Two tasks with no need between them: the implementer's and a tester's alone, each with
		// its work as its block, so the daemon starts both at once and each real agent takes its
		// work from its own task. The tester's claim is seeded mid-launch beside the implementer's,
		// with no delivery of its own: the boot launches it, and its phase task is q's block.
		writePrompt(t, r.cfg, r.admitLaunching(issue, claim.RoleTester))
		seedFreezePlan(t, r, issue, implementer, inTurnTask, backgroundMessage)
	} else {
		seedFirstMessagePlan(t, r, issue, implementer)
	}
	var (
		queue   freezeQueue
		standin *freezeQueueStandin
	)
	pull := firstMessagePullRequest
	if gitHubMode {
		pull = gh.number
		recordFreezePullRequest(t, r, issue, repo, pull, gh.branch)
		r.githubAPI = freezeGitHubAPI
		queue = gh
	} else {
		recordFirstMessagePullRequest(t, r, issue, repo)
		standin = serveFreezeGitHub(t, r, issue, repo)
		queue = standin
	}
	installFreezeLedger(t, r)

	located, err := workspace.Location(r.cfg.StateDir, repoName, issue)
	if err != nil {
		t.Fatalf("the issue's working copy: %v", err)
	}
	copyDir := located.Dir
	server := freezeTmuxServer(t, r)
	// Registered before the daemon starts, so it runs once the daemon has stopped: the private
	// server and every pane on it end, and so does any writer the stop left running.
	t.Cleanup(func() { server.end(t, copyDir) })
	o := r.overrides()
	if gitHubMode {
		o.workflowTokens, o.githubAPI = freezeGitHubTokens{workflowTokenRecorder: &workflowTokenRecorder{}, g: gh}, freezeGitHubAPI
	} else {
		o.workflowTokens = &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	}
	environ := freezeSingleEnviron(t, r, server.dir)
	lookup := environLookup(environ)
	getenv := func(name string) string { value, _ := lookup(name); return value }
	o.runtime, o.environ, o.getenv = freezeTmuxRuntime(r, environ, lookup, getenv, slog.New(r.daemon)), environ, getenv
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon))
	r.note("the daemon runs the tmux runtime on its private server %s (TMUX_TMPDIR %s); the issue's working copy is %s", server.socket, server.dir, copyDir)
	// Registered after the daemon, so it runs first at the end, while the panes and their
	// transcripts still stand: whatever the run's outcome, the evidence keeps both agents'
	// transcripts and what each pane last showed.
	t.Cleanup(func() { keepFreezeAgentEvidence(t, r, server, implementer, tester) })

	// The two agents, each in its turn, and each writer writing.
	r.awaitReady(implementer)
	impl := freezeSingleClaim(t, r, implementer)
	r.note("the implementer's pane %s; the issue's working copy is %s", impl.Locator.Label(), copyDir)
	var inTurnRead, backgroundRead *freezeFileStream
	if !realAgents {
		// The scripted agents' commands run in the pane's own directory, the issue's copy.
		inTurnRead = streamFreezeLocalFile(t, filepath.Join(copyDir, freezeInTurnFile), filepath.Join(r.evidence, "in-turn-stream.log"))
		backgroundRead = streamFreezeLocalFile(t, filepath.Join(copyDir, freezeBackgroundFile), filepath.Join(r.evidence, "background-stream.log"))
	}

	if !realAgents {
		// The scripted tester is started by its role message, as in the kind proof; a real tester is
		// seeded with its task, which the boot launches beside the implementer's.
		ctx := testwait.Context(t)
		if err := rigPublishKept(ctx, r.front.url, r.listenerToken, "notifications.role."+string(tester), backgroundMessage, nil, "backlog-freeze-"+issue, rigLaunchSession); err != nil {
			t.Fatalf("send the tester its message: %v", err)
		}
	}
	if realAgents {
		// A real agent writes in its own working copy (workspace.CopyName, <KEY>.agent.<agent>
		// beside the issue's), which its prompt names: each file is read where it appears, from its
		// first line.
		var inTurnPath, backgroundPath string
		r.await("the tester's background writer's file", freezeAgentsBound, func() bool {
			backgroundPath = freezeFindFile(copyDir, freezeBackgroundFile)
			return backgroundPath != ""
		})
		backgroundRead = streamFreezeLocalFile(t, backgroundPath, filepath.Join(r.evidence, "background-stream.log"))
		r.await("the tester's background writer to write three lines", freezeAgentsBound, func() bool { return backgroundRead.count() >= freezeLinesBefore })
		r.note("the tester's background job writes %s", backgroundPath)
		r.await("the implementer's in-turn writer's file", freezeAgentsBound, func() bool {
			inTurnPath = freezeFindFile(copyDir, freezeInTurnFile)
			return inTurnPath != ""
		})
		inTurnRead = streamFreezeLocalFile(t, inTurnPath, filepath.Join(r.evidence, "in-turn-stream.log"))
		r.await("the implementer's in-turn writer to write three lines", freezeAgentsBound, func() bool { return inTurnRead.count() >= freezeLinesBefore })
		r.note("the implementer's turn runs its command, which writes %s", inTurnPath)
	} else {
		r.await("the tester's background writer to write three lines while its turn stays open", freezeAgentsBound, func() bool {
			return backgroundRead.count() >= freezeLinesBefore && model.agent("background").heldSince() != (time.Time{})
		})
		r.note("the tester's background job writes %s; its turn is held open since %s", freezeBackgroundFile, clockAt(model.agent("background").heldSince()))
		r.await("the implementer's turn to reach the stand-in", freezeAgentsBound, func() bool { return model.agent("in-turn").waiting() })
	}
	testerClaim := freezeSingleClaim(t, r, tester)
	r.note("the tester's pane %s", testerClaim.Locator.Label())

	// The task's pull request in the merge queue. The stand-in's queues it behind another, before
	// the scripted in-turn writer starts; GitHub's queue holds it alone, for the rule's wait, so the
	// move follows at once.
	queue.controlRead(t)
	if realAgents {
		// The move comes while the in-turn writer's command is its turn's own call, early in that
		// call, so the enqueue, the queue's read and the person's CLI all fall inside it.
		turn := awaitFreezeInTurnWindow(t, r, freezeSingleClaim(t, r, implementer).SessionFile, 15*time.Second)
		r.note("the in-turn writer's call %s, issued %s, is open: the queue and the move go now", turn.CallID, clockAt(turn.Issued))
	}
	queued := []int{pull}
	if !gitHubMode {
		queued = []int{freezeQueuedAhead, pull}
	}
	for _, number := range queued {
		if err := queue.enqueue(number); err != nil {
			t.Fatalf("put #%d in the merge queue through %s: %v", number, queue.describe(), err)
		}
	}
	readings := freezeReadings{Queue: freezeQueueReading{Seam: queue.describe(), Number: pull}}
	if entry, err := queue.entry(pull); err != nil {
		readings.Queue.BeforeErr = err.Error()
	} else {
		readings.Queue.Before = entry
	}
	r.note("the merge queue before the move (%s): #%d %+v", queue.describe(), pull, readings.Queue.Before)
	queueMark := time.Now()

	if !realAgents {
		model.let("in-turn")
		r.await("the implementer's in-turn writer to write three lines", freezeAgentsBound, func() bool { return inTurnRead.count() >= freezeLinesBefore })
		r.note("the implementer's turn runs its command, which writes %s", freezeInTurnFile)
	}

	// The move, by a person, through the real CLI.
	claims := []*freezeClaimPoll{{token: implementer, role: claim.RoleImplementer}, {token: tester, role: claim.RoleTester}}
	slot := &freezeSlotPoll{issue: issue}
	for _, c := range claims {
		c.read(t, r)
		c.reading = freezeClaimReading{Token: string(c.token), Role: string(c.role), RunningAtMove: c.last.Locator != nil && !c.last.RunsNothing()}
	}
	sessionFiles := map[string]string{"in-turn": claims[0].last.SessionFile, "background": claims[1].last.SessionFile}
	slot.read(t, r)
	slot.reading.HeldAtMove = slot.held
	slot.reading.Index = slot.index
	server.panes(t, r.evidence, "before the move")
	move := moveFreezeIssueToBacklog(t, r, issue)
	readings.Move = move
	r.note("the person moved %s to backlog through the CLI; Dispatch's event time %s", issue, freezeStamp(move))
	if queueFault != "" {
		standin.fault(queueFault, pull)
		r.note("the queue stand-in's fault %q (%s): #%d %+v; the run must answer INCONCLUSIVE", queueFault, freezeQueueFaultEnv,
			pull, standin.entryOf(pull))
	}

	// Every poll until 30 s after the move, then the reads. Each poll takes one moment, before its
	// reads, and records every observation of that poll under it.
	until := move.Add(freezeReadAfter)
	testwait.Holds(time.Until(until), freezePoll, func() bool {
		now := time.Now()
		if now.Before(move) {
			return false
		}
		slot.poll(t, r, now)
		for _, c := range claims {
			c.poll(t, r, now)
		}
		return false
	})
	readings.Read = time.Now()
	// The queue first: GitHub's queue builds a group of a lone entry once the rule's wait ends.
	if entry, err := queue.entry(pull); err != nil {
		readings.Queue.AfterErr = err.Error()
	} else {
		readings.Queue.After = entry
	}
	readings.Queue.Writes, readings.Queue.WritesSeen = queue.writesAfter(queueMark)
	if gitHubMode {
		// Out of the queue as soon as it is read, so the test repository merges nothing.
		if err := gh.dequeue(); err != nil {
			r.note("taking #%d out of the queue after the read failed: %v (cleanup tries again)", pull, err)
		}
	}
	// Each file is read whole from the working copy at the read: the copy is on this machine,
	// and no pod ends under it.
	turns := map[string]freezeTurn{}
	for _, w := range []struct {
		clause freezeClause
		agent  string
		file   string
		async  bool
		read   *freezeFileStream
	}{{freezeInTurnWriter, "in-turn", freezeInTurnFile, false, inTurnRead}, {freezeBackgroundWriter, "background", freezeBackgroundFile, true, backgroundRead}} {
		reading := w.read.reading(w.clause)
		if lines, err := readFreezeLocalFile(w.read.path); err == nil {
			reading.Lines, reading.Direct = lines, true
		} else {
			r.note("the direct read of %s at the read time failed (%v); the streamed read is the reading", w.read.path, err)
		}
		if realAgents {
			turn, err := freezeTranscriptTurn(sessionFiles[w.agent], w.file, w.async, move)
			if err != nil {
				r.note("the %s writer's transcript %s could not be read: %v", w.agent, sessionFiles[w.agent], err)
			}
			turns[w.agent] = turn
			reading.TurnOpen = turn.Open
			if w.async {
				reading.TurnOpen = turn.AnyOpen
			}
			copyFreezeTranscript(t, r.evidence, w.agent, sessionFiles[w.agent])
		} else {
			reading.TurnOpen = model.agent(w.agent).openAt(move)
		}
		readings.Writers = append(readings.Writers, reading)
	}
	for _, c := range claims {
		c.read(t, r)
		c.reading.Found, c.reading.State = c.found, string(c.last.State)
		readings.Claims = append(readings.Claims, c.reading)
	}
	readings.Slot = slot.reading
	readings.Saved = readFreezeSaved(t, r, issue, move, readings.Read)
	server.panes(t, r.evidence, "at the read")
	writeFreezeWriterProcesses(t, r, copyDir)

	// The judge answers every clause it knows; the check at Verification v115 has no slot clause,
	// so the verdict leaves the slot's answer out, and it stays a note and a reading only.
	all := judgeBacklogFreeze(readings)
	slotAnswer := all.of(freezeSlotReturns)
	r.note("the slot, read as evidence and judged by no clause of the check at Verification v115: %s %s", slotAnswer.Outcome, slotAnswer.Why)
	verdict := freezeVerdictV115(all)
	line := freezeLineV115(verdict, run, string(r.choice), map[bool]string{true: "github", false: "standin"}[gitHubMode])
	if model != nil {
		writeFreezeEvidence(t, r.evidence, readings, verdict, line, model)
	} else {
		writeProofFile(t, filepath.Join(r.evidence, "backlog-freeze-readings.json"), freezeJSON(t, readings))
		writeProofFile(t, filepath.Join(r.evidence, "backlog-freeze-verdict.json"), freezeJSON(t, verdict))
		writeProofFile(t, filepath.Join(r.evidence, "backlog-freeze-verdict.txt"), line+"\n")
		writeProofFile(t, filepath.Join(r.evidence, "backlog-freeze-agents.json"), freezeJSON(t, turns))
	}
	for _, result := range verdict.Results {
		r.note("%s %s: %s", result.Clause, result.Outcome, result.Why)
	}
	fmt.Println(line)
	if verdict.Outcome != freezePass {
		var failed []string
		for _, result := range verdict.Results {
			if result.Outcome != freezePass {
				failed = append(failed, string(result.Clause)+"="+string(result.Outcome))
			}
		}
		t.Fatalf("the backlog freeze check answers %s: %s", verdict.Outcome, strings.Join(failed, ", "))
	}
}

// recordFreezePullRequest records issue's pull request as the test repository holds it: number on
// branch at the repository's head.
func recordFreezePullRequest(t *testing.T, r *rig, issue string, repo firstMessageRepository, number int, branch string) {
	t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: repo.name,
			Number: number, Branch: branch, HeadSHA: repo.head, State: record.PullRequestOpen, Failing: []string{}})
	}); err != nil {
		t.Fatalf("record %s's pull request: %v", issue, err)
	}
}

// copyFreezeTranscript keeps a copy of a writer's Oh My Pi transcript in the evidence.
func copyFreezeTranscript(t *testing.T, evidence, agent, path string) {
	t.Helper()
	if path == "" {
		return
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return
	}
	dir := filepath.Join(evidence, "transcripts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(dir, agent+".jsonl"), string(content))
}

// freezeClausesV115 is each clause of v-backlog-freeze at Verification v115, in the verdict line's
// order: the writers, the sessions, the store and the queue. v115 took the slot clause out.
var freezeClausesV115 = []freezeClause{freezeInTurnWriter, freezeBackgroundWriter, freezeSessionsEnd, freezeNoSave, freezeQueuePlace}

// freezeVerdictV115 is v with only the clauses of v115, and its outcome ranked again over them as
// judgeBacklogFreeze ranks it: INCONCLUSIVE, then FAIL, then UNKNOWN, then PASS.
func freezeVerdictV115(v freezeVerdict) freezeVerdict {
	rank := map[freezeOutcome]int{freezePass: 0, freezeUnknown: 1, freezeFail: 2, freezeInconclusive: 3}
	out := freezeVerdict{Move: v.Move, Read: v.Read, Outcome: freezePass}
	for _, clause := range freezeClausesV115 {
		result := v.of(clause)
		out.Results = append(out.Results, result)
		if rank[result.Outcome] > rank[out.Outcome] {
			out.Outcome = result.Outcome
		}
	}
	return out
}

// freezeLineV115 is v's verdict line, as freezeVerdict.line prints it, naming the check's version,
// the model the agents took (gateway for the check of record, standin for a debug run), the queue
// the run read (github or standin), and only the check's clauses.
func freezeLineV115(v freezeVerdict, run, model, queue string) string {
	fields := []string{"BACKLOG-FREEZE-VERDICT", "check=v-backlog-freeze@v115", "run=" + run, "model=" + model, "queue=" + queue,
		"verdict=" + string(v.Outcome), "move=" + freezeStamp(v.Move), "read=" + freezeStamp(v.Read)}
	for _, clause := range freezeClausesV115 {
		fields = append(fields, string(clause)+"="+string(v.of(clause).Outcome))
	}
	return strings.Join(fields, " ")
}

// seedFreezeSingle seeds issue as seedFreezePod does, in the repository and on the branch the
// run's git server holds: in implementing, admitted to a slot of its own, its lifecycle open, and
// its implementer's claim mid-launch with task pending, which the boot launches.
func seedFreezeSingle(t *testing.T, r *rig, issue, task string, repo firstMessageRepository) {
	t.Helper()
	ctx := context.Background()
	r.board.show(issue, "in_progress")
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: issue, Repo: repo.name, DefaultBranch: repo.branch, GitHubRepo: repo.name,
			Tree: issue, Project: r.cfg.Project, Title: "Backlog freeze proof", Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true}, phase.Implementing); err != nil {
			return err
		}
		return r.admit(ctx, tx, issue)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	token := r.admitLaunching(issue, claim.RoleImplementer)
	if err := r.st.PutDelivery(ctx, token, supervise.Delivery{ID: "freeze-proof-" + randomSuffix(t), Task: task, Generation: 1,
		Phase: phase.Implementing, QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	writePrompt(t, r.cfg, token)
}

// pointFreezeProfileAt points the rig's profile, which every pane runs, at endpoint: the
// profile's models.yml with the stand-in's address in place of the rig's own stand-in's.
func pointFreezeProfileAt(t *testing.T, r *rig, endpoint string) {
	t.Helper()
	path := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent", "models.yml")
	models, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(models), r.standin.url) != 1 {
		t.Fatalf("the rig's stand-in endpoint is not in %s once", path)
	}
	writeProofFile(t, path, strings.Replace(string(models), r.standin.url, endpoint, 1))
}

// freezeSingleClaim waits for token's claim to record a pane of the tmux runtime, and answers it.
func freezeSingleClaim(t *testing.T, r *rig, token claim.Token) supervise.Claim {
	t.Helper()
	var got supervise.Claim
	r.await("a registered pane for "+string(token), freezeAgentsBound, func() bool {
		var found bool
		got, found = firstMessageRecordedClaim(t, r, token)
		return found && got.Locator != nil && got.Locator.Tmux != nil
	})
	if got.Locator.Runtime != runtime.RuntimeTmux {
		t.Fatalf("%s's locator is %q, not a pane of the tmux runtime: %+v", token, got.Locator.Runtime, got.Locator)
	}
	return got
}

// freezeSingleEnviron is the daemon's own environment, which every pane inherits less the names
// Legion owns (tmux.PaneEnvironment): the rig's Oh My Pi home and profile, the run's TMUX_TMPDIR,
// what boot resolves Oh My Pi from, and the compiled tools the script names. Its PATH leads with
// this daemon's launcher directory, as every tmux deployment's must.
func freezeSingleEnviron(t *testing.T, r *rig, tmuxDir string) []string {
	t.Helper()
	paneTmp := filepath.Join(t.TempDir(), "pane-tmp")
	if err := os.MkdirAll(paneTmp, 0o700); err != nil {
		t.Fatal(err)
	}
	environ := []string{
		"PATH=" + workerbin.Path(os.Getenv("PATH"), r.cfg.StateDir), "HOME=" + r.home, "OMP_PROFILE=" + r.profile,
		"TMUX_TMPDIR=" + tmuxDir, "TMPDIR=" + paneTmp, "XDG_STATE_HOME=" + filepath.Join(r.home, "xdg-state"),
		"TERM=xterm-256color", liveOmpPathEnv + "=" + r.omp,
	}
	for _, name := range []string{"LANG", freezeTmuxPathEnv, "LEGION_GH_PATH", "LEGION_JJ_PATH", "LEGION_GIT_PATH", "LEGION_BUN_PATH", rigRunEnv} {
		if value, ok := os.LookupEnv(name); ok {
			environ = append(environ, name+"="+value)
		}
	}
	return environ
}

// freezeTmuxRuntime is the tmux runtime boot's factory (tmuxRuntime, daemon_tmux.go) builds, from
// the same options (tmuxOptions) and launchers (resolveLaunchers), with the pane's `legion` this
// checkout's rather than this test binary, as role_profile_live_test.go's tmuxRuntime builds it.
// It hands no gh bundle source: the panes of this proof push nothing. It records the worker
// stream the daemon handed it, which the rig's reads of a claim's connection take (r.conn).
func freezeTmuxRuntime(r *rig, environ []string, lookup func(string) (string, bool), getenv func(string) string, log *slog.Logger) runtimeFactory {
	return func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), _ *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
		reads, err := resolveLaunchers(r.cfg, lookup, getenv, true)
		if err != nil {
			return nil, err
		}
		launchers := map[runtime.Backend]tmux.Launcher{}
		for backend, read := range reads {
			launchers[backend] = read.launcher
			read.log(log)
		}
		token, err := os.ReadFile(r.cfg.DispatchTokenFile)
		if err != nil {
			return nil, err
		}
		dispatchFile, err := runtime.WriteDispatchTokenFile(r.cfg.StateDir, strings.TrimSpace(string(token)), paneuser.Modes{})
		if err != nil {
			return nil, err
		}
		tmuxPath, err := resolveTmux(lookup, r.cfg.StateDir)
		if err != nil {
			return nil, err
		}
		opts := tmuxOptions(r.cfg, string(r.project), launchers, "", dispatchFile, tmuxReads{environ: environ, tmuxPath: tmuxPath}, log)
		opts.StreamAddress, opts.Conns = address, listener
		opts.Executable = func() (string, error) { return r.legion, nil }
		rt, err := tmux.New(opts)
		if err != nil {
			return nil, err
		}
		if _, err := rt.ScrubServerEnvironment(ctx); err != nil {
			return nil, err
		}
		r.built.mu.Lock()
		r.built.conns, r.built.address = listener, address
		r.built.mu.Unlock()
		return rt, nil
	}
}

// ---- the private tmux server --------------------------------------------------------------------

// freezeTmux is the daemon's private tmux server: the socket the tmux runtime names
// (`legion-<project token>`) under the run's TMUX_TMPDIR, and the tmux that runs it.
type freezeTmux struct {
	dir, socket, tmux string
}

// freezeTmuxServer is the run's private server, as the tmux runtime will name it.
func freezeTmuxServer(t *testing.T, r *rig) *freezeTmux {
	t.Helper()
	socket := "legion-" + string(r.project)
	dir := os.Getenv(freezeTmuxDirEnv)
	if dir == "" {
		dir = testtmp.Dir(t, "tmux-"+strconv.Itoa(os.Getuid())+"/"+socket)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := cmp.Or(os.Getenv(freezeTmuxPathEnv), "tmux")
	return &freezeTmux{dir: dir, socket: socket, tmux: path}
}

// command runs tmux against the private server, and answers its output.
func (s *freezeTmux) command(args ...string) (string, error) {
	cmd := exec.Command(s.tmux, append([]string{"-L", s.socket}, args...)...)
	cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+s.dir)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// panes appends the server's panes, as tmux lists them, to tmux-panes.txt in the evidence.
func (s *freezeTmux) panes(t *testing.T, evidence, when string) {
	t.Helper()
	out, err := s.command("list-panes", "-a", "-F", "#{pane_id} #{window_name} pid=#{pane_pid} dead=#{pane_dead} #{pane_start_command}")
	f, ferr := os.OpenFile(filepath.Join(evidence, "tmux-panes.txt"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if ferr != nil {
		t.Fatal(ferr)
	}
	defer f.Close()
	fmt.Fprintf(f, "== %s (%s) on %s\n%s\n", when, time.Now().UTC().Format(time.RFC3339Nano), s.socket, out)
	if err != nil {
		fmt.Fprintf(f, "(tmux answered %v)\n", err)
	}
}

// end ends the server, by the pid it answers, and every process still running a writer's command
// in copyDir, by pid: a stop that left a writer running leaves it to the run's end, and the
// script's teardown holds that no process of the run is left.
func (s *freezeTmux) end(t *testing.T, copyDir string) {
	if out, err := s.command("display-message", "-p", "#{pid}"); err == nil {
		if pid, perr := strconv.Atoi(out); perr == nil && pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGTERM)
			testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool { return syscall.Kill(pid, 0) != nil })
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
	for _, p := range freezeWriterProcessesIn(copyDir) {
		_ = syscall.Kill(p.pid, syscall.SIGKILL)
	}
}

// ---- the files and the writers on this machine --------------------------------------------------

// streamFreezeLocalFile reads path as it grows, from its first line, every line kept with the
// moment it arrived, until the test ends.
func streamFreezeLocalFile(t *testing.T, path, evidence string) *freezeFileStream {
	t.Helper()
	out, err := os.Create(evidence)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &freezeFileStream{path: path, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		defer out.Close()
		var f *os.File
		for f == nil {
			opened, err := os.Open(path)
			if err == nil {
				f = opened
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
		defer f.Close()
		reader := bufio.NewReader(f)
		var partial string
		for {
			chunk, err := reader.ReadString('\n')
			partial += chunk
			if err == nil {
				line := strings.TrimSuffix(partial, "\n")
				partial = ""
				fmt.Fprintf(out, "%s %s\n", time.Now().UTC().Format(time.RFC3339Nano), line)
				s.mu.Lock()
				if at, ok := freezeLineTime(line); ok {
					s.lines = append(s.lines, at)
				} else if strings.HasPrefix(line, "# ") && s.header == "" {
					s.header = line
				}
				s.mu.Unlock()
				continue
			}
			if !errors.Is(err, io.EOF) {
				fmt.Fprintf(out, "%s END read: %v\n", time.Now().UTC().Format(time.RFC3339Nano), err)
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-s.done
	})
	return s
}

// readFreezeLocalFile is every time line of path, read whole now.
func readFreezeLocalFile(path string) ([]time.Time, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var lines []time.Time
	for _, line := range strings.Split(string(content), "\n") {
		if at, ok := freezeLineTime(line); ok {
			lines = append(lines, at)
		}
	}
	return lines, nil
}

// freezeWriterProcess is one process running a writer's command in the working copy.
type freezeWriterProcess struct {
	pid, ppid, pgid, sid int
	cmdline              string
}

// freezeWriterProcessesIn is every process of this machine whose working directory is copyDir and
// whose command names a writer's file: the writers still writing.
func freezeWriterProcessesIn(copyDir string) []freezeWriterProcess {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var out []freezeWriterProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join("/proc", entry.Name())
		cwd, err := os.Readlink(filepath.Join(dir, "cwd"))
		// The issue's copy, or an agent's own copy beside it (<KEY>.agent.<agent>).
		if err != nil || (filepath.Clean(cwd) != filepath.Clean(copyDir) && !strings.HasPrefix(filepath.Clean(cwd), filepath.Clean(copyDir)+".")) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			continue
		}
		cmdline := strings.ReplaceAll(strings.TrimRight(string(raw), "\x00"), "\x00", " ")
		if !strings.Contains(cmdline, freezeInTurnFile) && !strings.Contains(cmdline, freezeBackgroundFile) {
			continue
		}
		p := freezeWriterProcess{pid: pid, cmdline: cmdline}
		if stat, err := os.ReadFile(filepath.Join(dir, "stat")); err == nil {
			// The fields after the command's closing parenthesis: state, ppid, pgrp, session.
			if i := strings.LastIndexByte(string(stat), ')'); i > 0 {
				fields := strings.Fields(string(stat)[i+1:])
				if len(fields) >= 4 {
					p.ppid, _ = strconv.Atoi(fields[1])
					p.pgid, _ = strconv.Atoi(fields[2])
					p.sid, _ = strconv.Atoi(fields[3])
				}
			}
		}
		out = append(out, p)
	}
	return out
}

// writeFreezeWriterProcesses keeps, in writer-processes.txt, every process still running a
// writer's command in the working copy at the read, with its process group and session.
func writeFreezeWriterProcesses(t *testing.T, r *rig, copyDir string) {
	t.Helper()
	processes := freezeWriterProcessesIn(copyDir)
	var b strings.Builder
	fmt.Fprintf(&b, "# at the read (%s): processes whose working directory is %s and whose command names a writer's file\n", time.Now().UTC().Format(time.RFC3339Nano), copyDir)
	for _, p := range processes {
		fmt.Fprintf(&b, "pid=%d ppid=%d pgid=%d sid=%d %s\n", p.pid, p.ppid, p.pgid, p.sid, strings.ReplaceAll(p.cmdline, "\n", "\\n"))
	}
	writeProofFile(t, filepath.Join(r.evidence, "writer-processes.txt"), b.String())
	r.note("at the read, %d process(es) still run a writer's command in the working copy (writer-processes.txt)", len(processes))
}
