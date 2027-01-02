//go:build e2e

package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type startReplacesProcess struct {
	t      *testing.T
	input  io.WriteCloser
	mu     sync.Mutex
	frames []map[string]any
	stop   func()
}

func (p *startReplacesProcess) send(frame map[string]any) {
	p.t.Helper()
	body, err := json.Marshal(frame)
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.input.Write(append(body, '\n')); err != nil {
		p.t.Fatal(err)
	}
}

func (p *startReplacesProcess) framesOf(kind string) []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return startReplacesWhere(p.frames, func(frame map[string]any) bool { return frame["type"] == kind })
}

type startReplacesFakeDaemon struct {
	mu         sync.Mutex
	generation uint64
	registered []claim.RegisterRequest
	answered   []claim.ReadyForUpdateRequest
	activity   []claim.ActivityRequest
}

func (d *startReplacesFakeDaemon) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch req.URL.Path {
	case "/legion/v1/claims/register":
		var registration claim.RegisterRequest
		if json.NewDecoder(req.Body).Decode(&registration) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		d.generation++
		d.registered = append(d.registered, registration)
		_ = json.NewEncoder(w).Encode(claim.RegisterResponse{ClaimToken: "legion-sr-sr-1-implementer", Tree: "SR-1", Issue: "SR-1", Role: claim.RoleImplementer, Generation: d.generation, Secret: "a-secret"})
	case "/legion/v1/claims/ready-for-update":
		var answer claim.ReadyForUpdateRequest
		_ = json.NewDecoder(req.Body).Decode(&answer)
		d.answered = append(d.answered, answer)
		w.WriteHeader(http.StatusNoContent)
	case "/legion/v1/claims/activity":
		var activity claim.ActivityRequest
		_ = json.NewDecoder(req.Body).Decode(&activity)
		d.activity = append(d.activity, activity)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func TestStartReplacesAgentKeepsItsSessionAndReportsItsTurns(t *testing.T) {
	t.Parallel()
	database := testdb.PlainDatabase(t, "legion_sr")
	sessions, err := startReplacesSessions(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, done := testwait.TeardownContext(t)
		defer done()
		if err := dropStartReplacesSessions(ctx, database, sessions); err != nil {
			t.Errorf("drop the test's session store: %v", err)
		}
	})
	fake := &startReplacesFakeDaemon{}
	daemonServer := httptest.NewServer(fake)
	defer daemonServer.Close()
	control := newStartReplacesControl(func(string) int { return 7 }, nil)
	controlServer := httptest.NewServer(control)
	defer controlServer.Close()
	work := t.TempDir()
	script := startReplacesAgentScript(t, work, controlServer.URL, sessions)
	token := filepath.Join(work, "boot-token")
	if err := os.WriteFile(token, []byte("a-boot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	launch := func(args ...string) *startReplacesProcess {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		cmd := exec.CommandContext(ctx, script, append([]string{"--extension", "/plugins/one", "--model", "a-model"}, args...)...)
		cmd.Env = append(os.Environ(), "HOME="+filepath.Join(work, "home"), "LEGION_DAEMON_URL="+daemonServer.URL, "LEGION_BOOT_TOKEN_FILE="+token, "LEGION_ISSUE=SR-1", "LEGION_ROLE=implementer")
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		output, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		var stderr syncBuffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		p := &startReplacesProcess{t: t, input: input}
		read := make(chan struct{})
		go func() {
			defer close(read)
			lines := bufio.NewScanner(output)
			for lines.Scan() {
				var frame map[string]any
				if json.Unmarshal(lines.Bytes(), &frame) == nil {
					p.mu.Lock()
					p.frames = append(p.frames, frame)
					p.mu.Unlock()
				}
			}
		}()
		p.stop = sync.OnceFunc(func() {
			cancel()
			<-read
			_ = cmd.Wait()
			if t.Failed() {
				t.Logf("the agent's standard error: %s", stderr.String())
			}
		})
		t.Cleanup(p.stop)
		return p
	}
	const worker = claim.Token("legion-sr-sr-1-implementer")
	const session = "0199aa00-0000-7000-8000-000000000001"
	eventually := func(what string, holds func() bool) {
		t.Helper()
		testwait.Eventually(t, what, holds)
	}
	agentAt := func(generation uint64) startReplacesLaunch {
		t.Helper()
		var agent startReplacesLaunch
		eventually("the agent's registration", func() bool {
			var ok bool
			agent, ok = control.agent(worker)
			return ok && agent.Generation == generation
		})
		return agent
	}

	first := launch("--session-id", session, "--mode", "rpc")
	registered := agentAt(1)
	if registered.Session != session || registered.Resumed || registered.Contract != 7 || !strings.HasSuffix(registered.File, "_"+session+".jsonl") {
		t.Fatalf("a new launch registered %+v, want the session %s of its --session-id, not resumed, and a session file named for it", registered, session)
	}
	conn, err := ompsessions.ConnectURL(t.Context(), sessions)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, found, err := ompsessions.Written(t.Context(), conn, registered.File); err != nil || !found {
		t.Fatalf("the launcher's lookup of the session file %s answers found=%t, %v; want the row that the agent wrote", registered.File, found, err)
	}
	if file, found, _, err := ompsessions.FindByID(t.Context(), conn, session); err != nil || !found || file != registered.File {
		t.Fatalf("the launcher's lookup of the session %s answers %q found=%t, %v; want %s", session, file, found, err, registered.File)
	}

	first.send(map[string]any{"type": "prompt", "id": "p1", "deliveryId": "d1", "message": "Do the work of task a."})
	eventually("the report of the prompt and the end of its turn", func() bool {
		_, open := control.openTurn(worker)
		return !open && len(control.promptsOf(worker, 1, "Do the work of task a.")) == 1 && len(first.framesOf("agent_end")) == 1 && len(first.framesOf("prompt_result")) == 1
	})
	if starts := first.framesOf("agent_start"); len(starts) != 1 || starts[0]["deliveryId"] != "d1" {
		t.Fatalf("the agent began the turns %v, want one for the delivery d1", starts)
	}
	turns := control.turnsOf(worker, 1)
	if len(turns) != 1 || turns[0].End == nil || turns[0].End.Sub(turns[0].Start) < time.Second {
		t.Fatalf("the agent reported the turns %+v, want one that ended a second or more after its start", turns)
	}
	eventually("the report of the agent's work after its turn", func() bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return len(fake.activity) == 2 && !fake.activity[1].Activity.At.Before(*turns[0].End) && !fake.activity[1].Activity.BackgroundWork.Running
	})
	control.answer(registered, "pod:one")
	eventually("the taken answer", func() bool {
		answers := control.answersOf(worker, "pod:one")
		return len(answers) == 1 && answers[0].Status == http.StatusNoContent
	})
	first.stop()

	for generation, resume := range [][]string{{"--resume", session, "--resume-in-cwd"}, {"--resume=" + session, "--resume-in-cwd"}, {"--resume=" + registered.File}} {
		p := launch(append(resume, "--mode", "rpc")...)
		agent := agentAt(uint64(generation) + 2)
		if agent.Session != session || agent.File != registered.File || !agent.Resumed {
			t.Fatalf("a launch with %v registered %+v, want the session %s and the file %s, resumed", resume, agent, session, registered.File)
		}
		time.Sleep(1500 * time.Millisecond)
		if answers := control.answersOf(worker, "pod:one"); len(answers) != 1 {
			t.Fatalf("a launch with %v answered the round of the earlier process: %+v", resume, answers)
		}
		p.stop()
	}
	missing := launch("--resume", "0199aa00-0000-7000-8000-000000000002")
	eventually("the report of a session that the store does not hold", func() bool {
		control.mu.Lock()
		defer control.mu.Unlock()
		return len(control.failures) == 1 && strings.Contains(control.failures[0].Why, "holds no file")
	})
	missing.stop()
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.registered) != 4 {
		t.Fatalf("the daemon took %d registrations, want four: a launch of a session that the store does not hold registers none", len(fake.registered))
	}
}

func TestStartReplacesReadsThePodsLifeFromTheAPIServer(t *testing.T) {
	t.Parallel()
	pod := func(uid string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: "legion", UID: types.UID(uid),
			Labels: map[string]string{"legion.dev/project": "sr", "legion.dev/issue": "SR-1"}}, Spec: corev1.PodSpec{ServiceAccountName: "one"}}
	}
	kube := kubefake.NewSimpleClientset(pod("first"), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "legion", UID: "cache",
		Labels: map[string]string{"legion.dev/project": "sr"}}})
	r := &startReplacesRig{t: t, ctx: t.Context(), project: "sr", namespace: "legion", kube: kube}
	read := func() {
		t.Helper()
		if err := r.readPods(); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if live := r.livePod("SR-1"); live.UID != "first" || live.Account != "one" {
		t.Fatalf("the live pod reads as %+v", live)
	}
	until := time.Now()
	time.Sleep(10 * time.Millisecond)
	read()
	if !r.staysUntil("SR-1", "first", until) {
		t.Fatalf("a pod that is still there does not stay: %s", r.podsShown("SR-1"))
	}
	grace := int64(30)
	asked := metav1.NewTime(time.Now().Truncate(time.Second))
	ending := pod("first")
	ending.DeletionTimestamp, ending.DeletionGracePeriodSeconds = &metav1.Time{Time: asked.Add(30 * time.Second)}, &grace
	if err := kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("pods"), ending, "legion"); err != nil {
		t.Fatal(err)
	}
	read()
	if end, ended := r.pod("SR-1", "first").ended(); !ended || !end.Equal(asked.Time) {
		t.Fatalf("the pod's end reads as %s, %t; want %s, when the API server was asked", end, ended, asked)
	}
	if r.staysUntil("SR-1", "first", time.Now()) {
		t.Fatal("a pod that is being deleted stays")
	}
	if err := kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("pods"), "legion", "sandbox"); err != nil {
		t.Fatal(err)
	}
	if err := kube.Tracker().Create(corev1.SchemeGroupVersion.WithResource("pods"), pod("second"), "legion"); err != nil {
		t.Fatal(err)
	}
	read()
	end, next, replaced := r.replacedBy("SR-1", "first", time.Now())
	if !replaced || next.UID != "second" || !end.Equal(asked.Time) || len(r.podsOf("SR-1")) != 2 {
		t.Fatalf("the replacement reads as end %s, next %+v, %t: %s", end, next, replaced, r.podsShown("SR-1"))
	}
}

func TestStartReplacesRowsJudgeARoundForAnAddedAgentAndADaemonThatOpensNone(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		opens bool
	}{{"a round opens for the start", true}, {"no round opens", false}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newStartReplacesModel(t, "added", false)
			issue := r.cfg.Project + "-1"
			r.seed(issue, phase.Admitted, claim.RoleArchitect)
			r.giveWork(issue)
			if !test.opens {
				r.hideDrift(true)
			}
			r.boot()
			a1 := r.row("A1", issue, "model")
			r.script([]*startReplacesRow{a1}, func() { r.addedAgent(a1, issue, startReplacesModelTimes) })
			waits := []string{"A1/start-waits-for-its-pod", "A1/no-session-lost"}
			round := []string{"A1/round-opens", "A1/added-agent-runs-in-the-new-pod", "A1/one-new-pod", "A1/one-round-after-the-plan-version"}
			if test.opens {
				r.wantJudged(append(waits, round...), nil)
			} else {
				r.wantJudged(waits, round)
			}
		})
	}
}

func TestStartReplacesRowsJudgeAnAddedAgentWhoseDaemonRestartsWhileItWaits(t *testing.T) {
	t.Parallel()
	r := newStartReplacesModel(t, "waits", false)
	issue := r.cfg.Project + "-1"
	r.seed(issue, phase.Admitted, claim.RoleArchitect)
	r.giveWork(issue)
	r.hideDrift(true)
	r.whileItWaits = func() time.Time {
		restarted := r.restartAs(r.account, false)
		r.hideDrift(false)
		return restarted
	}
	r.boot()
	a2 := r.row("A2", issue, "model")
	r.script([]*startReplacesRow{a2}, func() { r.addedAgent(a2, issue, startReplacesModelTimes) })
	r.wantJudged([]string{"A2/start-waits-for-its-pod", "A2/round-opens", "A2/added-agent-runs-in-the-new-pod", "A2/no-session-lost",
		"A2/one-new-pod", "A2/one-round-after-the-plan-version"}, nil)
}

func startReplacesAnyRound() bool { return os.Getenv("LEGION_E2E_ARM") == "any-round" }

func TestStartReplacesRowsJudgeADaemonThatOpensRoundsAndOneThatOpensNone(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		opens bool
	}{{"no drift is read", false}, {"the account's drift is read", true}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newStartReplacesModel(t, "drift", test.opens)
			issue := r.cfg.Project + "-1"
			r.seed(issue, phase.Implementing, claim.RoleArchitect, claim.RoleImplementer)
			r.boot()
			r1, r2 := r.row("R1", issue, "model"), r.row("R2", issue, "model")
			r.script([]*startReplacesRow{r1, r2}, func() { r.changedAccount(r1, r2, issue, r.nextAccount, startReplacesModelTimes) })
			quiet := []string{"R1/no-ask-row", "R1/no-role-is-asked", "R1/no-round"}
			works := []string{"R1/pod-stays", "R2/new-account", "R2/pod-replaced", "R2/round-opens", "R2/runs-again-architect", "R2/runs-again-implementer"}
			if test.opens && startReplacesAnyRound() {
				if _, failed := r.judged(); !slices.Contains(failed, "R1/no-round") || !slices.Contains(failed, "R1/pod-stays") {
					t.Errorf("a daemon that opens a round over another account fails %v, want R1/no-round and R1/pod-stays among them", failed)
				}
			} else {
				r.wantJudged(append(quiet, works...), nil)
			}
		})
	}
}

func TestStartReplacesRowsJudgeAPodBelowTheFloorThatIsKeptAndOneThatARoundOpensOver(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		opens bool
	}{{"the floor is not read", false}, {"the floor is read", true}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			r := newStartReplacesModel(t, "floor", test.opens)
			issue := r.cfg.Project + "-1"
			older := api.DaemonAPIFloor() - 1
			r.contracts[issue] = older
			r.seed(issue, phase.Implementing, claim.RoleArchitect, claim.RoleImplementer)
			r.boot()
			r8 := r.row("R8", issue, "model")
			r.script([]*startReplacesRow{r8}, func() { r.belowFloor(r8, issue, older, startReplacesModelTimes) })
			if test.opens && startReplacesAnyRound() {
				if _, failed := r.judged(); !slices.Contains(failed, "R8/no-round") || !slices.Contains(failed, "R8/pod-stays") {
					t.Errorf("a daemon that opens a round over the floor fails %v, want R8/no-round and R8/pod-stays among them", failed)
				}
				return
			}
			r.wantJudged([]string{"R8/no-ask-row", "R8/no-role-is-asked", "R8/no-round", "R8/pod-stays", "R8/same-pod-and-session", "R8/starts-again-on-the-daemons-plugin"}, nil)
		})
	}
}
