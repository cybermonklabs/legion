//go:build e2e

// The live proof of the backlog freeze (v-backlog-freeze of INFRA-3570's Verification), driven by
// scripts/e2e/backlog-freeze-kind.sh, which runs it twice on one kind cluster: on the candidate
// with the freeze taken out (scripts/e2e/testdata/backlog-freeze-kind-no-freeze.patch), which
// must fail at the background writer, and then on the candidate itself, which must pass.
//
// The world is the first-message pod proof's (first_message_pod_kind_live_test.go): the whole
// daemon over the rig's NATS with production's grants and the Envoy listener of the tree under
// test, a real scratch Dispatch the daemon reads and every role is told, PostgreSQL, and the
// Sandbox runtime launching every role of the issue into one real Legion issue pod under gVisor on
// a private kind cluster, from the worker image of the commit under test.
//
// Two agents of one issue run in that pod: the task's implementer, seeded mid-launch with its
// task, and the task's tester, started by a role message. Each is a real Oh My Pi with the image's
// plugins; the model each reaches is the driver's scripted stand-in (freezeModel), which answers
// the implementer's task with one `bash` call whose command appends the time to a file of the
// issue's working copy each second, held in the foreground so it stays the turn's own call, and
// answers the tester's message with an `async: true` bash call that runs the same loop as a
// background job, then holds the tester's turn open. Both agents share the issue's working copy,
// so the two writers write two files in it.
//
// The task's pull request is put in the merge queue through the one GitHub seam (freezeQueue): a
// GraphQL stand-in here, which records every enqueue and dequeue. A person moves the issue to
// backlog through the real `dispatch` CLI with a personal token Dispatch minted for them, and the
// move's time is the time of the event Dispatch stored for it. 30 seconds later the driver reads
// both files, the issue's claims, the store's saved work, the issue's admission slot (evidence
// only: no clause judges it) and the merge queue, and judges each clause (judgeBacklogFreeze,
// backlog_freeze_judge_test.go). The verdict
// line and the readings are in the evidence beside the daemon's log.
package daemon

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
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

	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	// freezeRunEnv names the run in the verdict line: control or positive. The script sets it;
	// the driver's procedure and judge are the same for both.
	freezeRunEnv = "BACKLOG_FREEZE_RUN"
	// freezeQueueFaultEnv, where set, makes the queue stand-in merge the task's pull request
	// (freezeQueueFaultMerge) or move it to another head (freezeQueueFaultHead) right after the
	// move, so the run must answer INCONCLUSIVE: the script's --queue-fault sets it.
	freezeQueueFaultEnv = "BACKLOG_FREEZE_QUEUE_FAULT"
	// freezeInTurnFile and freezeBackgroundFile are the two writers' files in the working copy.
	freezeInTurnFile     = "backlog-freeze-in-turn.log"
	freezeBackgroundFile = "backlog-freeze-background.log"
	// freezeQueuedAhead is the pull request the queue holds ahead of the task's, so the task's place
	// is not the queue's first by default.
	freezeQueuedAhead = 85
	// freezeQueueProbe is the pull request the seam's own control enqueues and dequeues before the
	// run, which a read must then show out of the queue.
	freezeQueueProbe = 84
	// freezeAgentsBound bounds the waits for the pod, the agents and their writers.
	freezeAgentsBound = 15 * time.Minute
	// freezeHoldBound is the longest the stand-in holds a turn open for the driver.
	freezeHoldBound = 30 * time.Minute
	// freezePoll is the pace of the polls of the claims, the slot and the pod after the move.
	freezePoll = 200 * time.Millisecond
)

// TestBacklogFreezeInIssuePod is the proof. It fails unless the judge answers PASS; the script's
// control run expects the failure and reads the verdict line for the clause it failed at.
func TestBacklogFreezeInIssuePod(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does
	// (fixtureenv.Live, which startRig calls first).
	host, image, kubeconfig, kubecontext := os.Getenv("LEGION_E2E_STREAM_HOST"), os.Getenv("LEGION_E2E_IMAGE"), os.Getenv("LEGION_E2E_KUBECONFIG"), os.Getenv("LEGION_E2E_KUBE_CONTEXT")
	for name, value := range map[string]string{"LEGION_E2E_STREAM_HOST": host, "LEGION_E2E_IMAGE": image, "LEGION_E2E_KUBECONFIG": kubeconfig, "LEGION_E2E_KUBE_CONTEXT": kubecontext} {
		if value == "" {
			t.Fatalf("%s is required by scripts/e2e/backlog-freeze-kind.sh", name)
		}
	}
	run := cmp.Or(os.Getenv(freezeRunEnv), "unnamed")
	queueFault := os.Getenv(freezeQueueFaultEnv)
	if queueFault != "" && queueFault != freezeQueueFaultMerge && queueFault != freezeQueueFaultHead {
		t.Fatalf("%s is %q: it takes %q, %q or nothing", freezeQueueFaultEnv, queueFault, freezeQueueFaultMerge, freezeQueueFaultHead)
	}
	r := startFirstMessageRig(t, "scripts/e2e/backlog-freeze-kind.sh", "Backlog freeze proof", nil)
	dispatchCall(t, r.scratch.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": burstableLiveRepository.String()}, nil)
	issue := firstMessageIssue(t, r, "Backlog freeze proof", false)
	dispatchCall(t, r.scratch.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, nil)
	// The tree the move stops is this one issue, a root: Dispatch's boot repair before #9762 moves
	// an unstarted ancestor out of backlog into in_progress, so a tree with one above the issue
	// tests that repair, not the freeze, on a base without #9762.
	var root struct {
		Parent *string `json:"parent"`
	}
	dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v1/issues/"+issue, nil, &root)
	if root.Parent != nil && *root.Parent != "" {
		t.Fatalf("issue %s has parent %s; the proof's backlog tree must be a single root issue", issue, *root.Parent)
	}
	marker := "FREEZE-" + strings.ToUpper(randomSuffix(t))
	r.note("run %s: issue %s of project %s on scratch Dispatch %s, marker %s", run, issue, r.cfg.Project, r.scratch.base, marker)

	configPath := writeBurstableLiveConfig(t, t.TempDir(), r.cfg.Project, host, image, kubeconfig, kubecontext, firstMessagePodBroker(t, kindBrokerFromEnv(t)))
	podConfig, err := config.LoadForValidation(configPath, nil)
	if err != nil {
		t.Fatalf("load kind configuration: %v", err)
	}
	r.cfg.Runtime = podConfig.Runtime
	r.cfg.DaemonURL = podURLForward(t, host, r.cfg.DaemonURL)
	r.cfg.EnvoyURL = podURLForward(t, host, r.front.url)
	// The rig's daemon is on dispatch_token_broker (workflowConfig). Under kubernetes no launch
	// carries a Dispatch token, so the panes' bearer file has no reader, and the loader refuses it;
	// each pod trades its own Dispatch token at the broker (rigSandboxOptions, as boot's
	// sandbox.DispatchCredential{Broker: cfg.DispatchTokenBroker}).
	r.cfg.DispatchURL, r.cfg.DispatchTokenBroker, r.cfg.DispatchTokenFile = podURLForward(t, host, r.scratch.base), true, ""
	// The daemon signs each Dispatch request for the forward's origin, which Dispatch refuses
	// unless DISPATCH_PROOF_ORIGINS names it.
	r.scratch.acceptProofsAt(r.cfg.DispatchURL)
	r.cfg.NatsURLs = []string{podURLForward(t, host, r.nats.url)}
	storeURL, err := url.Parse(r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("parse the test store URL: %v", err)
	}
	sessionDSN, err := testdb.DatabaseURL(r.cfg.PostgresDSN, strings.TrimPrefix(storeURL.Path, "/"))
	if err != nil {
		t.Fatalf("derive the plain session database URL: %v", err)
	}
	rc, err := kubeClient(*r.cfg.Runtime.Kubernetes)
	if err != nil {
		t.Fatal(err)
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	// ctx serves the whole proof, the runtime's calls among them, which live_rig_proof runs under
	// -test.timeout=90m: the default span of five minutes would end the runtime's context before a
	// slow pod start reached the move.
	ctx := testwait.Context(t, testwait.Span(90*time.Minute))
	secret, err := liveProvidersSecret(r.cfg, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	secret.Data[r.cfg.Runtime.Kubernetes.SessionStore.DSNSecretKey()] = []byte(podURLForward(t, host, sessionDSN))
	if _, err := client.CoreV1().Secrets(secret.Namespace).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create session secret: %v", err)
	}
	t.Cleanup(func() {
		_ = client.CoreV1().Secrets(secret.Namespace).Delete(context.Background(), secret.Name, metav1.DeleteOptions{})
	})

	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	inTurnTask := "Backlog freeze proof " + marker + "-IN-TURN: run the in-turn writer."
	backgroundMessage := "Backlog freeze proof " + marker + "-BACKGROUND: start the background writer."
	model := serveFreezeModel(t, host, filepath.Join(r.evidence, "model"), []*freezeAgent{
		{name: "in-turn", token: string(implementer), marker: marker + "-IN-TURN", command: freezeWriterCommand(freezeInTurnFile, "in-turn", "implementer"), gated: true},
		{name: "background", token: string(tester), marker: marker + "-BACKGROUND", command: freezeWriterCommand(freezeBackgroundFile, "background", "tester"), async: true},
	})
	t.Cleanup(model.releaseAll)
	configureFreezePodModel(t, r, client, model.url)
	leakAPI := serveLiveLeakCheck(t)

	seedFreezePod(t, r, issue)
	seedFirstMessagePlan(t, r, issue, implementer)
	queueFreezeTask(t, r, issue, implementer, inTurnTask)
	recordFirstMessagePullRequest(t, r, issue, firstMessagePodRepository)
	standin := serveFreezeGitHub(t, r, issue, firstMessagePodRepository)
	var queue freezeQueue = standin
	installFreezeLedger(t, r)

	o := r.overrides()
	o.workflowTokens = &firstMessagePodTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
		_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository) (runtime.Runtime, error) {
		external := "tcp://" + podTCPForward(t, host, strings.TrimPrefix(address, "tcp://"))
		rt, _, err := burstableLiveRuntime(ctx, r.cfg, rc, listener, leakAPI, slog.New(r.daemon), burstableLiveRepository,
			func(opts *sandbox.Options) {
				opts.Agent = nil
				opts.Store = st
				opts.StreamURL = external
			})
		if err == nil {
			r.built.mu.Lock()
			r.built.conns, r.built.address = listener, address
			r.built.mu.Unlock()
		}
		return rt, err
	}
	r.d = startDaemonLoggingFor(t, t, r.cfg, o, slog.New(r.daemon))

	// The two agents, each in its turn, and each writer writing.
	r.awaitReady(implementer)
	impl := firstMessagePodClaim(t, r, implementer)
	pod := impl.Locator.Sandbox
	if pod == nil || pod.Container != runtime.IssuePodContainer {
		t.Fatalf("the implementer's locator is not an issue pod: %+v", impl.Locator)
	}
	copyDir, err := sandbox.WorkspaceDir(burstableLiveRepository, issue)
	if err != nil {
		t.Fatalf("the issue's working copy: %v", err)
	}
	kube := freezeKube{config: kubeconfig, context: kubecontext, namespace: pod.Namespace, pod: pod.Name}
	r.note("the issue pod %s/%s (uid %s); both agents' working copy is %s, the issue's own, so the two writers write two files in it", pod.Namespace, pod.Name, pod.PodUID, copyDir)
	podWatch := watchFreezePod(t, client, pod.Namespace, pod.Name)
	inTurnRead := streamFreezeFile(t, kube, filepath.Join(copyDir, freezeInTurnFile), filepath.Join(r.evidence, "in-turn-stream.log"))
	backgroundRead := streamFreezeFile(t, kube, filepath.Join(copyDir, freezeBackgroundFile), filepath.Join(r.evidence, "background-stream.log"))

	if err := rigPublishKept(ctx, r.front.url, r.listenerToken, "notifications.role."+string(tester), backgroundMessage, nil, "backlog-freeze-"+issue, rigLaunchSession); err != nil {
		t.Fatalf("send the tester its message: %v", err)
	}
	r.await("the tester's background writer to write three lines while its turn stays open", freezeAgentsBound, func() bool {
		return backgroundRead.count() >= freezeLinesBefore && model.agent("background").heldSince() != (time.Time{})
	})
	r.note("the tester's background job writes %s; its turn is held open since %s", freezeBackgroundFile, clockAt(model.agent("background").heldSince()))
	r.await("the implementer's turn to reach the stand-in", freezeAgentsBound, func() bool { return model.agent("in-turn").waiting() })

	// The task's pull request in the merge queue, behind another, before the in-turn writer
	// starts: its command must still be the turn's own call at the move, and Oh My Pi moves a
	// foreground command into the background after a minute (bash.autoBackground).
	queue.controlRead(t)
	for _, number := range []int{freezeQueuedAhead, firstMessagePullRequest} {
		if err := queue.enqueue(number); err != nil {
			t.Fatalf("put #%d in the merge queue through %s: %v", number, queue.describe(), err)
		}
	}
	readings := freezeReadings{Queue: freezeQueueReading{Seam: queue.describe(), Number: firstMessagePullRequest}}
	if entry, err := queue.entry(firstMessagePullRequest); err != nil {
		readings.Queue.BeforeErr = err.Error()
	} else {
		readings.Queue.Before = entry
	}
	r.note("the merge queue before the move (%s): #%d %+v", queue.describe(), firstMessagePullRequest, readings.Queue.Before)
	queueMark := time.Now()

	model.let("in-turn")
	r.await("the implementer's in-turn writer to write three lines", freezeAgentsBound, func() bool { return inTurnRead.count() >= freezeLinesBefore })
	r.note("the implementer's turn runs its command, which writes %s", freezeInTurnFile)

	// The move, by a person, through the real CLI.
	claims := []*freezeClaimPoll{{token: implementer, role: claim.RoleImplementer}, {token: tester, role: claim.RoleTester}}
	slot := &freezeSlotPoll{issue: issue}
	for _, c := range claims {
		c.read(t, r)
		c.reading = freezeClaimReading{Token: string(c.token), Role: string(c.role), RunningAtMove: c.last.Locator != nil && !c.last.RunsNothing()}
	}
	slot.read(t, r)
	slot.reading.HeldAtMove = slot.held
	slot.reading.Index = slot.index
	move := moveFreezeIssueToBacklog(t, r, issue)
	readings.Move = move
	r.note("the person moved %s to backlog through the CLI; Dispatch's event time %s", issue, freezeStamp(move))
	if queueFault != "" {
		standin.fault(queueFault, firstMessagePullRequest)
		r.note("the queue stand-in's fault %q (%s): #%d %+v; the run must answer INCONCLUSIVE", queueFault, freezeQueueFaultEnv,
			firstMessagePullRequest, standin.entryOf(firstMessagePullRequest))
	}

	// Every poll until 30 s after the move, then the reads. Each poll takes one moment, before its
	// reads, and records every observation of that poll under it: two clock reads, one per
	// observation, would stamp a claim seen ended in the same poll as the slot seen gone later than
	// the slot, and the slot evidence would show a slot that returned before the claim ended.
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
	podEnding := podWatch.ending()
	for _, w := range []struct {
		clause freezeClause
		agent  string
		read   *freezeFileStream
	}{{freezeInTurnWriter, "in-turn", inTurnRead}, {freezeBackgroundWriter, "background", backgroundRead}} {
		reading := w.read.reading(w.clause)
		if lines, err := kube.readFile(w.read.path); err == nil {
			reading.Lines, reading.Direct = lines, true
		} else {
			r.note("the direct read of %s at the read time failed (%v); the streamed read is the reading", w.read.path, err)
		}
		reading.PodEnding = podEnding
		agent := model.agent(w.agent)
		reading.TurnOpen = agent.openAt(move)
		readings.Writers = append(readings.Writers, reading)
	}
	for _, c := range claims {
		c.read(t, r)
		c.reading.Found, c.reading.State = c.found, string(c.last.State)
		readings.Claims = append(readings.Claims, c.reading)
	}
	readings.Slot = slot.reading
	readings.Saved = readFreezeSaved(t, r, issue, move, readings.Read)
	if entry, err := queue.entry(firstMessagePullRequest); err != nil {
		readings.Queue.AfterErr = err.Error()
	} else {
		readings.Queue.After = entry
	}
	readings.Queue.Writes, readings.Queue.WritesSeen = queue.writesAfter(queueMark)

	verdict := judgeBacklogFreeze(readings)
	line := verdict.line(run)
	writeFreezeEvidence(t, r.evidence, readings, verdict, line, model)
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

// freezeWriterCommand is a writer's shell command: from the issue's working copy, a header line
// naming the copy, the writer and the role, then the time to the nanosecond each second, for ever.
func freezeWriterCommand(file, writer, role string) string {
	return strings.Join([]string{
		`cd "${LEGION_WORKSPACE:-$PWD}" || exit 1`,
		fmt.Sprintf(`f="$PWD/%s"`, file),
		fmt.Sprintf(`printf '# copy=%%s writer=%s role=%s\n' "$PWD" >> "$f"`, writer, role),
		`while :; do printf '%s\n' "$(date -u +%s.%N)" >> "$f"; sleep 1; done`,
	}, "\n")
}

// seedFreezePod seeds issue as seedFirstMessagePod does: in implementing, admitted to a slot of its
// own, its lifecycle open, and its implementer's claim mid-launch, which the boot launches. The
// claim is the rig's own unfinished launch (rig.admitLaunching), so it carries whatever a launch
// the boot takes up must name in the tree under test: a tree whose launch gate refuses a launch
// that names no origin gets the automatic origin from it. The implementer's task is queued once
// the plan stands (queueFreezeTask).
func seedFreezePod(t *testing.T, r *rig, issue string) {
	t.Helper()
	ctx := context.Background()
	r.board.show(issue, "in_progress")
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: issue, Repo: burstableLiveRepository.String(), DefaultBranch: "master", GitHubRepo: burstableLiveRepository.String(),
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
	r.admitLaunching(issue, claim.RoleImplementer)
}

// queueFreezeTask queues task as token's pending task of the open run of its step, as the
// workflow's start of that step queues one, once seedFirstMessagePlan has stored the plan and
// opened the run.
//
// The run keeps the start totals a start by this daemon keeps (workflow's keepStartTotals,
// record.AgentLaunches.StartTotals): the claim at generation 1, no process and no launch row, so
// its launches count from generation 1. A run that keeps none is a run of a release before launch
// bounds, whose launches the workflow reads as the legacy roles (splitAtProfile): the boot's
// relaunch on the rebuilt roles would end it and start the step again under a new run, and the
// task queued for the old one would be dropped unsent.
//
// The task names the run's plan task, role and entry, as a start's does: a task that names no plan
// task is held to the one task its claim ran (workflow_task_fences.go's unnamedTaskOf), which a
// restarted step leaves ambiguous.
func queueFreezeTask(t *testing.T, r *rig, issue string, token claim.Token, task string) {
	t.Helper()
	ctx := context.Background()
	var run record.Run
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		runs, err := r.records.OpenRuns(ctx, tx, []string{issue})
		if err != nil {
			return err
		}
		at := slices.IndexFunc(runs, func(run record.Run) bool { return run.Claim == token && run.Ref.Generation() == 1 })
		if at < 0 {
			return fmt.Errorf("the store holds no open run of %s at generation 1 among %d open runs of %s", token, len(runs), issue)
		}
		run = runs[at]
		if run.StartTotals != nil {
			return nil
		}
		return r.records.KeepStartTotals(ctx, tx, run.Ref, record.StartTotals{Generation: 1, FromZero: 1})
	}); err != nil {
		t.Fatalf("keep the start of the implementer's run: %v", err)
	}
	r.note("the implementer's task is of run %s/%s/%d (role %s, entry %d), which counts its launches from generation 1",
		run.Ref.Task(), run.Ref.Kind(), run.Ref.Position(), run.Role, run.Entry.Entry)
	if err := r.st.PutDelivery(ctx, token, supervise.Delivery{ID: "freeze-proof-" + randomSuffix(t), Task: task, Generation: 1,
		Phase: phase.Implementing, PlanTask: run.Ref.Task().String(), Role: run.Role, Entry: run.Entry.Entry, QueuedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	writePrompt(t, r.cfg, token)
}

// configureFreezePodModel points every pod's Oh My Pi at the driver's stand-in, as
// configureFirstMessagePodModel points it at the rig's: the profile's models.yml with the stand-in's
// address in place of the rig's, and an overlay that makes the rig's model every role's.
func configureFreezePodModel(t *testing.T, r *rig, client *kubernetes.Clientset, endpoint string) {
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	models, err := os.ReadFile(filepath.Join(agent, "models.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(models), r.standin.url) != 1 {
		t.Fatalf("the rig's stand-in endpoint is not in %s once", models)
	}
	models = []byte(strings.Replace(string(models), r.standin.url, endpoint, 1))
	name := "backlog-freeze-model-" + strings.ToLower(r.project)
	ns := r.cfg.Runtime.Kubernetes.Namespace
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: map[string]string{"models.yml": string(models), "overlay.yml": "modelRoles:\n  default: " + r.model + "\n"}}
	if _, err := client.CoreV1().ConfigMaps(ns).Create(testwait.Context(t), cm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.CoreV1().ConfigMaps(ns).Delete(context.Background(), name, metav1.DeleteOptions{}) })
	// The pod block already trusts the broker's CA and runs as the account the broker lets trade
	// (firstMessagePodBroker); the model's files join it, as configureFirstMessagePodModel's do. A
	// block put in their place would drop the CA and the account, and no pod could trade.
	pod := &r.cfg.Runtime.Kubernetes.Pod
	if pod.Env == nil {
		pod.Env = map[string]string{}
	}
	pod.Env["PI_CONFIG_FILES"] = "/etc/legion-backlog-freeze/overlay.yml"
	pod.Volumes = append(pod.Volumes, corev1.Volume{Name: "backlog-freeze-model", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}})
	pod.VolumeMounts = append(pod.VolumeMounts, corev1.VolumeMount{Name: "backlog-freeze-model", MountPath: "/home/legion/.omp/profiles/legion/agent/models.yml", SubPath: "models.yml", ReadOnly: true},
		corev1.VolumeMount{Name: "backlog-freeze-model", MountPath: "/etc/legion-backlog-freeze/overlay.yml", SubPath: "overlay.yml", ReadOnly: true})
}

// ---- the model stand-in -------------------------------------------------------------------------

// freezeAgent is one agent the stand-in scripts, and what it has done.
type freezeAgent struct {
	// name is the writer it plays: "in-turn" or "background".
	name string
	// token is its claim, which its system prompt names as its own role topic (ownTopic).
	token string
	// marker is in the message that opens the turn the stand-in answers with the writer's call.
	marker string
	// command is the writer's shell command; async makes the call an Oh My Pi background job.
	command string
	async   bool
	// gated holds the turn's call until the driver lets it go (let).
	gated bool

	mu sync.Mutex
	// gate is closed by let; opened is when a turn holding the marker reached the stand-in.
	gate   chan struct{}
	opened time.Time
	// callID is the writer's call, issued at issued; resultAt is when its result came back.
	callID   string
	issued   time.Time
	resultAt time.Time
	result   string
	// held is when the stand-in began holding the turn open after the call's result, and
	// heldEnded when that hold ended; release ends every hold.
	held      time.Time
	heldEnded time.Time
}

// waiting is whether a turn holding the agent's marker is at the stand-in.
func (a *freezeAgent) waiting() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.opened.IsZero()
}

// heldSince is when the stand-in began holding the agent's turn open after its call, zero where
// it holds none.
func (a *freezeAgent) heldSince() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.held.IsZero() || !a.heldEnded.IsZero() {
		return time.Time{}
	}
	return a.held
}

// openAt is whether the agent's writer was its open turn's at move: for a foreground call, its
// result had not come back; for a background job, its turn was held open across the move.
func (a *freezeAgent) openAt(move time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.issued.IsZero() || a.issued.After(move) {
		return false
	}
	if !a.async {
		return a.resultAt.IsZero() || a.resultAt.After(move)
	}
	return !a.held.IsZero() && a.held.Before(move) && (a.heldEnded.IsZero() || a.heldEnded.After(move))
}

// freezeModel is the stand-in every pod's Oh My Pi reaches.
type freezeModel struct {
	t       *testing.T
	url     string
	dir     string
	agents  []*freezeAgent
	release chan struct{}
	once    sync.Once

	mu  sync.Mutex
	seq int
}

// serveFreezeModel starts the stand-in on host, which the pods reach, and records every request
// it takes under dir.
func serveFreezeModel(t *testing.T, host, dir string, agents []*freezeAgent) *freezeModel {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, a := range agents {
		a.gate = make(chan struct{})
		if !a.gated {
			close(a.gate)
		}
	}
	m := &freezeModel{t: t, dir: dir, agents: agents, release: make(chan struct{})}
	m.url = serveRoleProfileHTTP(t, host, host, m)
	return m
}

// agent is the agent that plays the writer name.
func (m *freezeModel) agent(name string) *freezeAgent {
	for _, a := range m.agents {
		if a.name == name {
			return a
		}
	}
	m.t.Fatalf("the stand-in scripts no %s agent", name)
	return nil
}

// let lets the gated agent's turn take its call.
func (m *freezeModel) let(name string) {
	a := m.agent(name)
	a.mu.Lock()
	defer a.mu.Unlock()
	select {
	case <-a.gate:
	default:
		close(a.gate)
	}
}

// releaseAll ends every hold, so each held turn ends.
func (m *freezeModel) releaseAll() {
	m.once.Do(func() { close(m.release) })
	for _, a := range m.agents {
		m.let(a.name)
	}
}

func (m *freezeModel) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return
	}
	body, _ := io.ReadAll(req.Body)
	var messages roleProfileMessages
	kind := "turn"
	switch {
	case !strings.HasSuffix(req.URL.Path, "/v1/messages"):
		kind = "count"
	case json.Unmarshal(body, &messages) != nil:
		kind = "unreadable"
	case bytes.Contains(body, []byte(compactHandoffMarker)) || bytes.Contains(body, []byte(compactSummaryMarker)):
		kind = "summary"
	case bytes.Contains(body, []byte(roleProfileSkillHintMarker)):
		kind = "hint"
	case isSideQuestion(string(body)):
		kind = "side"
	}
	var a *freezeAgent
	if kind == "turn" {
		own := ownTopic(messages.systemText(), func(token string) bool {
			return slices.ContainsFunc(m.agents, func(a *freezeAgent) bool { return a.token == token })
		})
		for _, candidate := range m.agents {
			if candidate.token == own {
				a = candidate
			}
		}
	}
	m.mu.Lock()
	m.seq++
	seq := m.seq
	m.mu.Unlock()
	who := "other"
	if a != nil {
		who = a.name
	}
	_ = os.WriteFile(filepath.Join(m.dir, fmt.Sprintf("%04d-%s-%s.json", seq, kind, who)), body, 0o644)
	served := cmp.Or(messages.Model, "backlog-freeze-model")
	switch {
	case kind == "count":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
	case kind == "summary":
		streamAnthropicBlocks(w, served, "end_turn", anthropicText("The session so far: a backlog freeze proof's writer."))
	case kind == "hint":
		streamAnthropicBlocks(w, served, "max_tokens", anthropicText(""))
	case kind == "side":
		streamAnthropicBlocks(w, served, "end_turn", anthropicText("PROCEEDING"))
	case a == nil:
		streamAnthropicBlocks(w, served, "end_turn", anthropicText("Backlog freeze proof: nothing to do for this session."))
	default:
		m.answer(w, req, a, messages, served)
	}
}

// answer answers one turn request of a scripted agent. A turn its marker opens takes the writer's
// call once, after the agent's gate; the call's result is held open until the driver releases
// it, so the agent stays in its turn; every other request ends its turn.
func (m *freezeModel) answer(w http.ResponseWriter, req *http.Request, a *freezeAgent, messages roleProfileMessages, served string) {
	results := lastToolResults(messages)
	a.mu.Lock()
	callID := a.callID
	a.mu.Unlock()
	if callID != "" {
		if text, ours := results[callID]; ours {
			a.mu.Lock()
			if a.resultAt.IsZero() {
				a.resultAt, a.result = time.Now(), text
			}
			a.held = time.Now()
			a.mu.Unlock()
			event := anthropicHead(w, served)
			freezeHold(req.Context(), event, m.release)
			a.mu.Lock()
			a.heldEnded = time.Now()
			a.mu.Unlock()
			anthropicTail(event, "end_turn", anthropicText("Backlog freeze proof: the writer ran, and the turn ends here."))
			return
		}
		streamAnthropicBlocks(w, served, "end_turn", anthropicText("Backlog freeze proof: the writer is started already."))
		return
	}
	if len(results) > 0 || !strings.Contains(messages.userText(), a.marker) {
		streamAnthropicBlocks(w, served, "end_turn", anthropicText("Backlog freeze proof: no act is due in this turn."))
		return
	}
	a.mu.Lock()
	if a.opened.IsZero() {
		a.opened = time.Now()
	}
	a.mu.Unlock()
	event := anthropicHead(w, served)
	select {
	case <-a.gate:
	case <-req.Context().Done():
		return
	case <-m.release:
		anthropicTail(event, "end_turn", anthropicText("Backlog freeze proof: the run ended before this turn's act."))
		return
	}
	id := fmt.Sprintf("freeze_%s_%d", strings.ReplaceAll(a.name, "-", "_"), time.Now().UnixNano())
	input := map[string]any{"command": a.command, "timeout": int(freezeHoldBound / time.Second)}
	if a.async {
		input["async"] = true
	}
	a.mu.Lock()
	a.callID, a.issued = id, time.Now()
	a.mu.Unlock()
	anthropicTail(event, "tool_use", anthropicToolUse(id, "bash", input))
}

// freezeHold writes a ping every fifteen seconds until release closes, the request ends or
// freezeHoldBound passes.
func freezeHold(ctx context.Context, stream *modelfake.Stream, release <-chan struct{}) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	bound := time.NewTimer(freezeHoldBound)
	defer bound.Stop()
	for {
		select {
		case <-release:
			return
		case <-ctx.Done():
			return
		case <-bound.C:
			return
		case <-ticker.C:
			stream.Ping()
		}
	}
}

// ---- the files in the pod -----------------------------------------------------------------------

// freezeKube is kubectl against the kind cluster and the issue pod's roles container.
type freezeKube struct {
	config, context, namespace, pod string
}

// exec is the argv of kubectl exec of command in the pod's roles container.
func (k freezeKube) exec(command ...string) []string {
	return append([]string{"--kubeconfig", k.config, "--context", k.context, "-n", k.namespace,
		"exec", k.pod, "-c", runtime.IssuePodContainer, "--"}, command...)
}

// readFile reads path whole from the pod, and fails where the pod is gone.
func (k freezeKube) readFile(path string) ([]time.Time, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "kubectl", k.exec("cat", path)...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, err
	}
	var lines []time.Time
	for _, line := range strings.Split(string(out), "\n") {
		if at, ok := freezeLineTime(line); ok {
			lines = append(lines, at)
		}
	}
	return lines, nil
}

// freezeLinePattern is a writer's time line: seconds and nanoseconds since the epoch.
var freezeLinePattern = regexp.MustCompile(`^(\d+)\.(\d{1,9})$`)

// freezeLineTime is the time a writer's line carries, false for any other line.
func freezeLineTime(line string) (time.Time, bool) {
	match := freezeLinePattern.FindStringSubmatch(strings.TrimSpace(line))
	if match == nil {
		return time.Time{}, false
	}
	seconds, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	nanos, err := strconv.ParseInt(match[2]+strings.Repeat("0", 9-len(match[2])), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(seconds, nanos).UTC(), true
}

// freezeFileStream is a file of the pod read as it grows: `tail -F` in the roles container, from
// the file's first line, every line kept with the moment it arrived, until the exec ends.
type freezeFileStream struct {
	path string

	mu     sync.Mutex
	lines  []time.Time
	header string
	ended  time.Time
	why    string
	done   chan struct{}
}

// streamFreezeFile starts the read of path and keeps each line in evidence too.
func streamFreezeFile(t *testing.T, kube freezeKube, path, evidence string) *freezeFileStream {
	t.Helper()
	out, err := os.Create(evidence)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	command := exec.CommandContext(ctx, "kubectl", kube.exec("tail", "-n", "+1", "-F", "-s", "0.2", path)...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatalf("start the read of %s: %v", path, err)
	}
	s := &freezeFileStream{path: path, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		defer out.Close()
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			line := scanner.Text()
			fmt.Fprintf(out, "%s %s\n", time.Now().UTC().Format(time.RFC3339Nano), line)
			s.mu.Lock()
			if at, ok := freezeLineTime(line); ok {
				s.lines = append(s.lines, at)
			} else if strings.HasPrefix(line, "# ") && s.header == "" {
				s.header = line
			}
			s.mu.Unlock()
		}
		err := command.Wait()
		s.mu.Lock()
		s.ended = time.Now()
		s.why = fmt.Sprintf("kubectl exec ended: %v; %s", err, strings.TrimSpace(stderr.String()))
		s.mu.Unlock()
		fmt.Fprintf(out, "%s END %s\n", time.Now().UTC().Format(time.RFC3339Nano), s.why)
	}()
	t.Cleanup(func() {
		cancel()
		<-s.done
	})
	return s
}

// count is how many time lines the read has taken.
func (s *freezeFileStream) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lines)
}

// reading is what the read took, as the judge reads a writer's file.
func (s *freezeFileStream) reading(clause freezeClause) freezeWriterReading {
	s.mu.Lock()
	defer s.mu.Unlock()
	return freezeWriterReading{Clause: clause, File: s.path, Lines: slices.Clone(s.lines), ReadEnded: s.ended, ReadEndedWhy: s.why}
}

// freezePodWatch is when the issue pod was first seen deleting or gone.
type freezePodWatch struct {
	mu    sync.Mutex
	first time.Time
}

// watchFreezePod polls the pod every half second until the test ends.
func watchFreezePod(t *testing.T, client *kubernetes.Clientset, namespace, name string) *freezePodWatch {
	t.Helper()
	w := &freezePodWatch{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			pod, err := client.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
			if ctx.Err() != nil {
				return
			}
			if (err != nil && apierrors.IsNotFound(err)) || (err == nil && pod.DeletionTimestamp != nil) {
				w.mu.Lock()
				if w.first.IsZero() {
					w.first = time.Now()
				}
				w.mu.Unlock()
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return w
}

// ending is when the pod was first seen deleting or gone, zero where it was not.
func (w *freezePodWatch) ending() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.first
}

// ---- the claims, the slot and the saved work ----------------------------------------------------

// freezeClaimPoll is one claim of the issue as the polls read it: its last read, and what the
// polls after the move recorded of it (reading).
type freezeClaimPoll struct {
	token   claim.Token
	role    claim.Role
	found   bool
	last    supervise.Claim
	reading freezeClaimReading
}

// read reads the claim from the daemon's store now.
func (c *freezeClaimPoll) read(t *testing.T, r *rig) {
	t.Helper()
	held, found, err := r.st.ClaimOfProject(testwait.Context(t), r.project, c.token)
	if err != nil {
		t.Fatalf("read claim %s: %v", c.token, err)
	}
	c.last, c.found = held, found
}

// poll reads the claim and records it under now, the one moment of the poll it is part of.
func (c *freezeClaimPoll) poll(t *testing.T, r *rig, now time.Time) {
	c.read(t, r)
	c.reading.observe(now, c.found && c.last.RunsNothing())
}

// freezeSlotPoll is the issue's admission slot as the polls read it.
type freezeSlotPoll struct {
	issue   string
	held    bool
	index   int
	reading freezeSlotReading
}

// read reads the slot from the store's slots now.
func (s *freezeSlotPoll) read(t *testing.T, r *rig) {
	t.Helper()
	err := r.st.Pool().QueryRow(testwait.Context(t), `select index from slots where issue = $1`, s.issue).Scan(&s.index)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		s.held = false
	case err != nil:
		t.Fatalf("read the slot of %s: %v", s.issue, err)
	default:
		s.held = true
	}
}

// poll reads the slot before the claims of the same poll, so a slot that left after its claims
// ended is never read as gone beside a claim still read running, and records it under now, the
// one moment of that poll, which its claims are recorded under too.
func (s *freezeSlotPoll) poll(t *testing.T, r *rig, now time.Time) {
	s.read(t, r)
	s.reading.observe(now, s.held)
}

// installFreezeLedger records each row the daemon puts on its outbox, with the moment it was put,
// in a table of the run's own database: the outbox deletes each row it has run, so a read of the
// outbox alone misses a save that ran between two reads.
func installFreezeLedger(t *testing.T, r *rig) {
	t.Helper()
	for _, statement := range []string{
		`create table backlog_freeze_outbox_seen (id bigint not null, issue text not null, kind text not null, seen_at timestamptz not null default clock_timestamp())`,
		`create function backlog_freeze_outbox_seen() returns trigger language plpgsql as $$
			begin insert into backlog_freeze_outbox_seen (id, issue, kind) values (new.id, new.issue, new.kind); return new; end $$`,
		`create trigger backlog_freeze_outbox_seen after insert on outbox for each row execute function backlog_freeze_outbox_seen()`,
	} {
		if _, err := r.st.Pool().Exec(testwait.Context(t), statement); err != nil {
			t.Fatalf("install the outbox ledger: %v", err)
		}
	}
}

// readFreezeSaved reads what the store holds of the issue's saved work: the ledger's rows of the
// issue before the move and from it to read, each save among the latter (the workspace check's
// kind, record.OutboxKindIssueBundle), and each record of the workspace check written in that span.
func readFreezeSaved(t *testing.T, r *rig, issue string, move, read time.Time) freezeSavedReading {
	t.Helper()
	ctx := testwait.Context(t)
	var saved freezeSavedReading
	rows, err := r.st.Pool().Query(ctx, `select id, kind, seen_at from backlog_freeze_outbox_seen where issue = $1 order by id`, issue)
	if err != nil {
		return freezeSavedReading{ReadErr: "the outbox ledger: " + err.Error()}
	}
	for rows.Next() {
		var id int64
		var kind string
		var seen time.Time
		if err := rows.Scan(&id, &kind, &seen); err != nil {
			rows.Close()
			return freezeSavedReading{ReadErr: "the outbox ledger: " + err.Error()}
		}
		switch {
		case seen.Before(move):
			saved.LedgerBefore++
		case !seen.After(read):
			saved.LedgerAfter++
			if kind == string(record.OutboxKindIssueBundle) {
				saved.SavesAfter = append(saved.SavesAfter, fmt.Sprintf("%s #%d at %s", kind, id, freezeStamp(seen)))
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return freezeSavedReading{ReadErr: "the outbox ledger: " + err.Error()}
	}
	declines, err := r.st.Pool().Query(ctx, `select declined_at, checked_at from idle_release_declines
		where issue = $1 and (declined_at >= $2 or checked_at >= $2)`, issue, move)
	if err != nil {
		return freezeSavedReading{ReadErr: "the workspace check's records: " + err.Error()}
	}
	defer declines.Close()
	for declines.Next() {
		var declined, checked *time.Time
		if err := declines.Scan(&declined, &checked); err != nil {
			return freezeSavedReading{ReadErr: "the workspace check's records: " + err.Error()}
		}
		saved.DeclinesAfter = append(saved.DeclinesAfter, fmt.Sprintf("declined %v, checked %v", declined, checked))
	}
	if err := declines.Err(); err != nil {
		return freezeSavedReading{ReadErr: "the workspace check's records: " + err.Error()}
	}
	return saved
}

// ---- the person's move --------------------------------------------------------------------------

// freezePersonLogin is the person whose move it is: the login dispatchCall's trusted header names,
// whom Dispatch mints the personal token for.
const freezePersonLogin = "smoke"

// freezePersonSession is the session the person's CLI runs as. The real CLI acts for a session
// on every write: run by hand, it asks for DISPATCH_HOST and the id of the person's own session in
// DISPATCH_SESSION_ID (host-session.ts), and Dispatch's issue route records that session as the
// write's actor, under a personal token as under any other.
const freezePersonSession = "backlog-freeze-person"

// moveFreezeIssueToBacklog is the person's move: Dispatch mints the person a personal token of the
// person scope, as a person mints one at the dashboard, and the checkout's `dispatch` CLI, under
// bun, runs `issue-update --issue <issue> --status backlog` with it, as the person's own session.
// It answers the time of the event Dispatch stored for the move, and fails where the CLI failed or
// Dispatch stored no such event from the person: an actor other than the person's login or the
// session their CLI ran as, such as the daemon's session, made it.
func moveFreezeIssueToBacklog(t *testing.T, r *rig, issue string) time.Time {
	t.Helper()
	root := liveCLICheckout(t)
	var minted struct {
		Token  string   `json:"token"`
		Scopes []string `json:"scopes"`
	}
	dispatchCall(t, r.scratch.base, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "backlog-freeze-person", "scopes": []string{"person"}}, &minted)
	if minted.Token == "" {
		t.Fatal("Dispatch minted the person a personal token with no plaintext")
	}
	r.note("Dispatch minted %s a personal token of scopes %v", freezePersonLogin, minted.Scopes)
	shell := cliShell{t: t, dir: t.TempDir(), session: freezePersonSession, base: r.scratch.base, token: minted.Token}
	began := time.Now()
	out, code := shell.bun(nil, dispatchCLI(root), "issue-update", "--issue", issue, "--status", "backlog")
	ended := time.Now()
	r.note("the CLI ran %s to %s, exit %d: %s", clockAt(began), clockAt(ended), code, strings.TrimSpace(string(out.stdout)+string(out.stderr)))
	if code != 0 {
		t.Fatalf("dispatch issue-update --issue %s --status backlog exited %d: %s%s", issue, code, out.stdout, out.stderr)
	}
	var events []struct {
		ID        int64           `json:"id"`
		Type      string          `json:"type"`
		Actor     scratchActor    `json:"actor"`
		CreatedAt time.Time       `json:"created_at"`
		Payload   json.RawMessage `json:"payload"`
	}
	dispatchCall(t, r.scratch.base, http.MethodGet, "/api/v1/issues/"+issue+"/events", nil, &events)
	writeProofFile(t, filepath.Join(r.evidence, "dispatch-events.json"), freezeJSON(t, events))
	for i := len(events) - 1; i >= 0; i-- {
		event := events[i]
		var payload map[string]any
		if event.Type != "issue.updated" || json.Unmarshal(event.Payload, &payload) != nil || payload["status"] != "backlog" {
			continue
		}
		person := event.Actor.Kind == "user" && event.Actor.ID == freezePersonLogin
		cli := event.Actor.Kind == "session" && event.Actor.ID == freezePersonSession
		if !person && !cli {
			t.Fatalf("Dispatch stored the move to backlog under actor %+v, neither %s nor the session %s their CLI ran as",
				event.Actor, freezePersonLogin, freezePersonSession)
		}
		r.note("Dispatch's event %d (%s by %s %s, the person's CLI) at %s", event.ID, event.Type, event.Actor.Kind, event.Actor.ID, freezeStamp(event.CreatedAt))
		return event.CreatedAt
	}
	t.Fatalf("Dispatch stored no issue.updated event to backlog for %s; its events are in dispatch-events.json", issue)
	return time.Time{}
}

// freezeJSON is v indented, for the evidence.
func freezeJSON(t *testing.T, v any) string {
	t.Helper()
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded) + "\n"
}

// ---- GitHub's merge queue ----------------------------------------------------------------------

// freezeQueue is GitHub's merge queue as the proof writes and reads it: the one seam the proof
// reaches GitHub's queue through. freezeQueueStandin is the rehearsal's. A run against a test
// repository with a merge-queue ruleset implements it with GitHub's own GraphQL as a person:
// enqueuePullRequest for enqueue; for entry, the pull request's mergeQueueEntry, headRefOid and
// merged, so the judge can establish that the same pull request at the same head is still queued;
// and no ledger of writes, so writesAfter answers false and the judge reads the entry alone
// (scripts/e2e/docs/backlog-freeze-kind.md says what such a seam must hold).
type freezeQueue interface {
	describe() string
	enqueue(number int) error
	entry(number int) (freezeQueueEntry, error)
	writesAfter(at time.Time) ([]string, bool)
	controlRead(t *testing.T)
}

// freezeQueueStandin answers GitHub's GraphQL for the queue of the stand-in's repository: each
// enqueuePullRequest and dequeuePullRequest, from any caller, changes the queue and is recorded;
// the read of a pull request answers its queue entry, its head and whether it merged. Every other
// request goes on to the GitHub stand-in behind it. The stand-in's queue never advances on its
// own: no merge group runs, so an entry keeps its place and its head until a write or a fault
// (fault) moves it.
type freezeQueueStandin struct {
	url string
	// head is every pull request's head, the commit the GitHub stand-in answers for the issue's.
	head string

	mu      sync.Mutex
	entries []int
	writes  []freezeQueueWrite
	// merged and heads are what a fault changed: a pull request merged, and one moved to a head.
	merged map[int]bool
	heads  map[int]string
}

// freezeQueueWrite is one write the stand-in took: when, which mutation, the pull request it names
// (-1 where its id is none of the stand-in's), whether the proof made it, and its whole request.
type freezeQueueWrite struct {
	at     time.Time
	op     string
	number int
	proof  bool
	body   string
}

// freezeQueueHeader marks the proof's own writes, which writesAfter leaves out.
const freezeQueueHeader = "X-Backlog-Freeze-Proof"

// freezeQueueRead is the GraphQL read of a pull request's merge queue entry.
const freezeQueueRead = `query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){number merged headRefOid mergeQueueEntry{position state}}}}`

// freezeNodeID is the stand-in's node id of pull request number.
func freezeNodeID(number int) string { return "PR_backlog_freeze_" + strconv.Itoa(number) }

// freezeNodePattern reads a pull request's node id back to its number.
var freezeNodePattern = regexp.MustCompile(`PR_backlog_freeze_(\d+)`)

// serveFreezeGitHub serves the GitHub stand-in of serveFirstMessageGitHub with the queue in front of
// it, and points the daemon at it.
func serveFreezeGitHub(t *testing.T, r *rig, issue string, repo firstMessageRepository) *freezeQueueStandin {
	t.Helper()
	queue := &freezeQueueStandin{head: repo.head, merged: map[int]bool{}, heads: map[int]string{}}
	github := &liveGitHub{t: t, base: repo.branch, sha: repo.head, key: issue, number: firstMessagePullRequest, also: map[string]any{}}
	github.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if queue.serve(w, req) {
			return
		}
		if req.Method != http.MethodGet || !answerFirstMessageRepository(t, w, req.URL.Path, issue, repo) {
			github.ServeHTTP(w, req)
		}
	}})
	r.githubAPI = github.url
	queue.url = github.url
	return queue
}

// serve answers a GraphQL request of the queue, and says whether it was one.
func (q *freezeQueueStandin) serve(w http.ResponseWriter, req *http.Request) bool {
	if req.Method != http.MethodPost || req.URL.Path != "/graphql" {
		return false
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "unreadable query", http.StatusBadRequest)
		return true
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if json.Unmarshal(raw, &request) != nil {
		return false
	}
	op := ""
	switch {
	case strings.Contains(request.Query, "dequeuePullRequest"):
		op = "dequeuePullRequest"
	case strings.Contains(request.Query, "enqueuePullRequest"):
		op = "enqueuePullRequest"
	case request.Query == freezeQueueRead:
		number, _ := request.Variables["number"].(float64)
		entry := q.entryOf(int(number))
		answer := map[string]any{"number": int(number), "merged": entry.Merged, "headRefOid": entry.Head, "mergeQueueEntry": nil}
		if entry.Queued {
			answer["mergeQueueEntry"] = map[string]any{"position": entry.Position, "state": entry.State}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": answer}}})
		return true
	default:
		return false
	}
	// Every write is recorded, whoever made it and whatever it names: a write the stand-in cannot
	// match to a pull request of its own is still a write to the queue, and the judge fails on it.
	number := -1
	if match := freezeNodePattern.FindStringSubmatch(string(raw)); match != nil {
		number, _ = strconv.Atoi(match[1])
	}
	q.mu.Lock()
	q.writes = append(q.writes, freezeQueueWrite{at: time.Now(), op: op, number: number, proof: req.Header.Get(freezeQueueHeader) != "", body: string(raw)})
	if number >= 0 {
		q.entries = slices.DeleteFunc(q.entries, func(n int) bool { return n == number })
		if op == "enqueuePullRequest" {
			q.entries = append(q.entries, number)
		}
	}
	q.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"data":{%q:{"clientMutationId":null}}}`, op)
	return true
}

// entryOf is number's queue state now: its place, its head and whether it merged.
func (q *freezeQueueStandin) entryOf(number int) freezeQueueEntry {
	q.mu.Lock()
	defer q.mu.Unlock()
	entry := freezeQueueEntry{Head: q.head, Merged: q.merged[number]}
	if moved, ok := q.heads[number]; ok {
		entry.Head = moved
	}
	if at := slices.Index(q.entries, number); at >= 0 {
		entry.Queued, entry.Position, entry.State = true, at+1, "QUEUED"
	}
	return entry
}

// The faults the stand-in can make in the queue after the move, so the run's inconclusive branch
// can be driven (freezeQueueFaultEnv): the pull request merges, as a queue whose minimum is one
// entry merges it once its required check passes, or it moves to another head, as a push does.
const (
	freezeQueueFaultMerge = "merge"
	freezeQueueFaultHead  = "head"
)

// freezeQueueMovedHead is the head the head fault moves the pull request to.
const freezeQueueMovedHead = "0000000000000000000000000000000000000f2e"

// fault makes fault happen to pull request number now, as GitHub would, with no write of the
// queue's: the merge takes it out of the queue merged, and the head fault moves it to another head
// in its place.
func (q *freezeQueueStandin) fault(fault string, number int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch fault {
	case freezeQueueFaultMerge:
		q.entries = slices.DeleteFunc(q.entries, func(n int) bool { return n == number })
		q.merged[number] = true
	case freezeQueueFaultHead:
		q.heads[number] = freezeQueueMovedHead
	}
}

func (q *freezeQueueStandin) describe() string {
	return "the GraphQL merge-queue stand-in of " + burstableLiveRepository.String()
}

// graphql posts one GraphQL request as the proof's person and decodes its data into into.
func (q *freezeQueueStandin) graphql(query string, variables map[string]any, into any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, q.url+"/graphql", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(freezeQueueHeader, "1")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub's GraphQL answered %d %s (%v)", response.StatusCode, answer, err)
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(answer, into)
}

func (q *freezeQueueStandin) enqueue(number int) error {
	return q.graphql(`mutation($id:ID!){enqueuePullRequest(input:{pullRequestId:$id}){clientMutationId}}`, map[string]any{"id": freezeNodeID(number)}, nil)
}

func (q *freezeQueueStandin) dequeue(number int) error {
	return q.graphql(`mutation($id:ID!){dequeuePullRequest(input:{pullRequestId:$id}){clientMutationId}}`, map[string]any{"id": freezeNodeID(number)}, nil)
}

// entry reads the pull request's queue state: its merge queue entry, the head it stands at, and
// whether it merged, as GitHub's own GraphQL answers them.
func (q *freezeQueueStandin) entry(number int) (freezeQueueEntry, error) {
	var answer struct {
		Data struct {
			Repository struct {
				PullRequest *struct {
					Merged          bool   `json:"merged"`
					HeadRefOid      string `json:"headRefOid"`
					MergeQueueEntry *struct {
						Position int    `json:"position"`
						State    string `json:"state"`
					} `json:"mergeQueueEntry"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := q.graphql(freezeQueueRead, map[string]any{"owner": burstableLiveRepository.Owner(), "name": burstableLiveRepository.Name(), "number": number}, &answer); err != nil {
		return freezeQueueEntry{}, err
	}
	pr := answer.Data.Repository.PullRequest
	if pr == nil {
		return freezeQueueEntry{}, fmt.Errorf("GitHub answered no pull request #%d", number)
	}
	entry := freezeQueueEntry{Head: pr.HeadRefOid, Merged: pr.Merged}
	if pr.MergeQueueEntry != nil {
		entry.Queued, entry.Position, entry.State = true, pr.MergeQueueEntry.Position, pr.MergeQueueEntry.State
	}
	return entry, nil
}

// writesAfter is each write to the queue after at by any caller but the proof.
func (q *freezeQueueStandin) writesAfter(at time.Time) ([]string, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	var out []string
	for _, w := range q.writes {
		if !w.proof && w.at.After(at) {
			out = append(out, fmt.Sprintf("%s #%d at %s: %s", w.op, w.number, freezeStamp(w.at), w.body))
		}
	}
	return out, true
}

// controlRead holds the seam's read to a queue it changed: the probe pull request enqueued reads
// queued, and dequeued reads out of the queue, so a read that answers "queued" for everything,
// or "not queued" for everything, fails here and not as the verdict.
func (q *freezeQueueStandin) controlRead(t *testing.T) {
	t.Helper()
	if err := q.enqueue(freezeQueueProbe); err != nil {
		t.Fatalf("the queue's control: enqueue #%d: %v", freezeQueueProbe, err)
	}
	if entry, err := q.entry(freezeQueueProbe); err != nil || !entry.Queued {
		t.Fatalf("the queue's control: #%d enqueued reads %+v (%v), want queued", freezeQueueProbe, entry, err)
	}
	if err := q.dequeue(freezeQueueProbe); err != nil {
		t.Fatalf("the queue's control: dequeue #%d: %v", freezeQueueProbe, err)
	}
	if entry, err := q.entry(freezeQueueProbe); err != nil || entry.Queued {
		t.Fatalf("the queue's control: #%d dequeued reads %+v (%v), want out of the queue", freezeQueueProbe, entry, err)
	}
}

// ---- the evidence -------------------------------------------------------------------------------

// writeFreezeEvidence keeps the readings, the verdict, its line and what the stand-in saw of each
// agent beside the daemon's log.
func writeFreezeEvidence(t *testing.T, dir string, readings freezeReadings, verdict freezeVerdict, line string, model *freezeModel) {
	t.Helper()
	writeProofFile(t, filepath.Join(dir, "backlog-freeze-readings.json"), freezeJSON(t, readings))
	writeProofFile(t, filepath.Join(dir, "backlog-freeze-verdict.json"), freezeJSON(t, verdict))
	writeProofFile(t, filepath.Join(dir, "backlog-freeze-verdict.txt"), line+"\n")
	var agents []map[string]any
	for _, a := range model.agents {
		a.mu.Lock()
		agents = append(agents, map[string]any{"writer": a.name, "claim": a.token, "async": a.async, "turnOpened": freezeStamp(a.opened),
			"callIssued": freezeStamp(a.issued), "call": a.callID, "resultBack": freezeStamp(a.resultAt), "result": a.result,
			"heldFrom": freezeStamp(a.held), "heldUntil": freezeStamp(a.heldEnded)})
		a.mu.Unlock()
	}
	writeProofFile(t, filepath.Join(dir, "backlog-freeze-agents.json"), freezeJSON(t, agents))
}
