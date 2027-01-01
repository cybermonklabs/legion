//go:build e2e && linux

package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	killWorldSummary  = "KILLTEST-SUMMARY: the task is to write one line of work."
	killWorldGoOn     = "Go on with your task."
	killWorldCompacts = "Respond with plain text only"
)

// startsAController starts the project's controller as legion controller start does, and gives the
// file with its secret.
func (w *killWorld) startsAController() string {
	t := w.t
	t.Helper()
	status, body := w.d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	var start api.ControllerSecretResponse
	if err := json.Unmarshal(body, &start); err != nil || status != http.StatusOK || start.Secret == "" {
		t.Fatalf("the controller's start = %d (%v), want 200 and a secret", status, err)
	}
	file := filepath.Join(t.TempDir(), "controller-secret")
	if err := os.WriteFile(file, []byte(start.Secret), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// order runs legion controller with the secret in file, and gives its exit code and what it printed.
func (w *killWorld) order(file, name string, args ...string) (int, string) {
	t := w.t
	t.Helper()
	command := exec.Command(w.legion, append([]string{"controller", name}, args...)...)
	command.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "LEGION_DAEMON_URL=" + w.cfg.DaemonURL, "LEGION_CONTROLLER_SECRET_FILE=" + file}
	said, err := command.CombinedOutput()
	code := command.ProcessState.ExitCode()
	t.Logf("%s legion controller %s %q: exit %d (%v): %s", time.Now().UTC().Format(time.TimeOnly), name, args, code, err, said)
	return code, string(said)
}

func (w *killWorld) wantOrder(file string, code int, says []string, name string, args ...string) {
	w.t.Helper()
	got, said := w.order(file, name, args...)
	for _, part := range says {
		if got != code || !strings.Contains(said, part) {
			w.t.Errorf("legion controller %s %q = exit %d, %q; want exit %d with %q", name, args, got, said, code, part)
		}
	}
}

func (w *killWorld) agent() string {
	held, _ := w.taskClaim()
	return "--claim=" + string(held.Token)
}

// cancelsTheTurn cancels the turn that runs and shows that nothing begins by itself after it.
func (w *killWorld) cancelsTheTurn(secret string) {
	t := w.t
	t.Helper()
	read, _ := w.readJournal()
	if read.Open == nil {
		t.Fatal("no turn runs")
	}
	turn := read.Open.ID
	w.wantOrder(secret, 1, []string{"CLAIM_IN_A_TURN", turn, "legion controller cancel-turn"}, "compact", w.agent())
	w.wantOrder(secret, 1, []string{"CLAIM_IN_A_TURN", turn, "legion controller cancel-turn"}, "new-conversation", w.agent())
	w.wantOrder(secret, 1, []string{"TURN_REQUIRED", turn}, "cancel-turn", w.agent())
	w.wantOrder(secret, 0, []string{"turn another-turn does not run; nothing changed"}, "cancel-turn", w.agent(), "--turn=another-turn")
	if read, _ := w.readJournal(); read.Open == nil || read.Open.ID != turn {
		t.Fatalf("after the refused orders the open turn is %+v, want %s", read.Open, turn)
	}
	asked := time.Now()
	w.wantOrder(secret, 0, []string{"cancelled turn " + turn}, "cancel-turn", w.agent(), "--turn="+turn)
	w.comes("the end of the cancelled turn at the daemon", func() bool {
		read, _ := w.readJournal()
		return read.Open == nil && slices.ContainsFunc(w.turnEnds(), func(end killWorldEnd) bool { return end.Turn == turn && end.Reason == "stopped" })
	})
	t.Logf("the cancelled turn was over at the daemon after %s", time.Since(asked))
	for until := time.Now().Add(12 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		if read, _ := w.readJournal(); read.Open != nil {
			t.Fatalf("the turn %s began by itself after the cancel", read.Open.ID)
		}
	}
	if ends := w.turnEnds(); len(ends) != 1 {
		t.Errorf("the turns ended as %+v, want the cancelled one alone", ends)
	}
}

func TestTheControllersOrdersCancelAndCompact(t *testing.T) {
	t.Parallel()
	w := newRealProgram(t, 1)
	w.logsTheTrace()
	before := w.seeTask()
	secret := w.startsAController()
	w.cancelsTheTurn(secret)

	w.wantOrder(secret, 0, []string{"compacted the conversation"}, "compact", w.agent())
	w.comes("the end of the compaction at the daemon", func() bool { return len(w.turnEnds()) == 2 })
	if ends := w.turnEnds(); ends[1].Reason != "completed" || ends[1].Session != before.Session {
		t.Errorf("the compaction ended as %+v, want completed in the conversation %s", ends[1], before.Session)
	}
	status, answer := w.listener.send(map[string]any{"target_session": before.Session, "message": killWorldGoOn,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "kill-world-orders-" + strconv.FormatInt(time.Now().UnixNano(), 10)})
	if status/100 != 2 {
		t.Fatalf("send the next message = %d: %s", status, answer)
	}
	w.finish(1, 2)
	after := w.seeTask()
	if after.Session != before.Session || after.Generation != before.Generation || after.Program != before.Program {
		t.Errorf("the agent went on as %+v, before the orders it was %+v; want one program and one conversation", after, before)
	}
	at := slices.IndexFunc(w.way.model.Requests(), func(asked modelfake.Request) bool {
		return len(asked.Tools) > 0 && strings.Contains(sinceTheAnswer(asked), killWorldGoOn)
	})
	if at < 0 || !strings.Contains(w.way.model.Requests()[at].Text, killWorldSummary) {
		t.Errorf("the model's request %d after the compaction holds no summary of it", at)
	}
}

func TestTheControllersOrderOfANewConversation(t *testing.T) {
	t.Parallel()
	w := newRealProgram(t, 1)
	w.logsTheTrace()
	before := w.seeTask()
	secret := w.startsAController()
	w.cancelsTheTurn(secret)
	w.wantOrder(secret, 0, []string{"started the agent in a new conversation"}, "new-conversation", w.agent())
	w.finish(2, 2)
	w.sameConversation(false)
	w.nothingOldLived(before)
	w.wantOrder(secret, 1, []string{"TURN_REQUIRED", "no turn runs now"}, "cancel-turn", w.agent())
}

func (w *killWorld) podNow() (uid string, gone bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running.uid, w.running.gone
}

// keepsThePodAndAsksNobody watches longer than one sweep of the daemon (a minute).
func (w *killWorld) keepsThePodAndAsksNobody(why, pod string) {
	t := w.t
	t.Helper()
	asked := func() (int, int) {
		architect := len(w.agents.prompts(w.key, string(claim.RoleArchitect)))
		return architect, len(w.way.model.Requests())
	}
	architect, model := asked()
	for until := time.Now().Add(80 * time.Second); time.Now().Before(until); time.Sleep(200 * time.Millisecond) {
		if uid, gone := w.podNow(); uid != pod || gone {
			t.Fatalf("%s: the pod %s went (now %s, gone %t) although %s", time.Now().UTC().Format(time.TimeOnly), pod, uid, gone, why)
		}
	}
	nowArchitect, nowModel := asked()
	t.Logf("80 s with the round open, %s: the pod %s stays; prompts of the architect %d, then %d; requests of the agent's model %d, then %d", why, pod, architect, nowArchitect, model, nowModel)
	if nowArchitect != architect || nowModel != model {
		t.Errorf("the round asked an agent something: prompts of the architect %d, then %d; requests of the model %d, then %d", architect, nowArchitect, model, nowModel)
	}
}

func TestTheControllersOrderToReplaceThePod(t *testing.T) {
	t.Parallel()
	w := newRealProgram(t, 1)
	w.logsTheTrace()
	before := w.seeTask()
	replaced := w.startsAController()
	secret := w.startsAController()
	w.wantOrder(replaced, 1, []string{"INVALID_CONTROLLER_CAPABILITY", "a later start of the controller replaced it"}, "replace-pod", "--issue="+w.key)
	for _, name := range []string{"cancel-turn", "compact", "new-conversation"} {
		w.wantOrder(replaced, 1, []string{"INVALID_CONTROLLER_CAPABILITY"}, name, w.agent())
	}
	w.wantOrder(secret, 0, []string{"opened round", "Legion replaces the pod once no agent in it is in a turn or has an unfinished task", "Work that is not pushed by then is lost"}, "replace-pod", "--issue="+w.key)
	w.wantOrder(secret, 0, []string{"was open already"}, "replace-pod", "--issue="+w.key)
	w.keepsThePodAndAsksNobody("a turn runs", before.Pod)

	w.cancelsTheTurn(secret)
	w.keepsThePodAndAsksNobody("no turn runs and the begun task is unfinished", before.Pod)
	w.wantOrder(secret, 0, []string{"was open already"}, "replace-pod", "--issue="+w.key)

	w.wantOrder(secret, 0, []string{"compacted the conversation"}, "compact", w.agent())
	w.comes("the end of the compaction at the daemon", func() bool { return len(w.turnEnds()) == 2 })
	status, answer := w.listener.send(map[string]any{"target_session": before.Session, "message": killWorldGoOn,
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "kill-world-orders-" + strconv.FormatInt(time.Now().UnixNano(), 10)})
	if status/100 != 2 {
		t.Fatalf("send the next message = %d: %s", status, answer)
	}
	if !testwait.Holds(5*time.Minute, 50*time.Millisecond, func() bool { return len(w.countedReports()) == 1 }) {
		t.Fatal("the task was not reported")
	}
	if uid, gone := w.podNow(); uid != before.Pod || gone {
		t.Errorf("when the task was reported the pod is %s, gone %t; want %s", uid, gone, before.Pod)
	}
	reported := time.Now()
	if !testwait.Holds(5*time.Minute, 50*time.Millisecond, func() bool { uid, gone := w.podNow(); return gone || uid != before.Pod }) {
		t.Fatalf("5 minutes after the task's end the pod %s still runs; want it replaced", before.Pod)
	}
	t.Logf("the pod %s went %s after the report of the task", before.Pod, time.Since(reported))
}

// A real daemon that launches its controller, and the built program with that launch's boot token.
func TestTheControllersOrdersOfAControllerThatTheDaemonLaunched(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	legion := buildProofLegion(t, root, t.TempDir())
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	d := startDaemon(t, cfg, fakeRuntime(rt, &record))
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	launch := controllerLaunched(t, rt, claim.ControllerToken(project))
	file := filepath.Join(t.TempDir(), "LEGION_BOOT_TOKEN")
	if err := os.WriteFile(file, []byte(launch.BootToken), 0o600); err != nil {
		t.Fatal(err)
	}
	order := func(code int, says string, controller string, args ...string) {
		t.Helper()
		command := exec.Command(legion, append([]string{"controller"}, args...)...)
		command.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "LEGION_DAEMON_URL=" + d.base, "LEGION_CONTROLLER=" + controller, "LEGION_BOOT_TOKEN_FILE=" + file}
		said, _ := command.CombinedOutput()
		t.Logf("legion controller %q: exit %d: %s", args, command.ProcessState.ExitCode(), said)
		if command.ProcessState.ExitCode() != code || !strings.Contains(string(said), says) {
			t.Errorf("legion controller %q = exit %d, %q; want exit %d with %q", args, command.ProcessState.ExitCode(), said, code, says)
		}
		if strings.Contains(string(said), launch.BootToken) {
			t.Error("the command printed the boot token")
		}
	}
	order(1, "INVALID_CONTROLLER_CAPABILITY", "1", "replace-pod", "--issue=LEGION-208")
	registeredLaunch(t, d, &record, launch, "ses_controller")
	order(1, "only the project's controller gives this order", "", "replace-pod", "--issue=LEGION-208")
	order(1, "NO_CLAIM", "1", "replace-pod", "--issue=LEGION-208")
	order(1, "NO_CLAIM", "1", "cancel-turn", "--claim=legion-legion-legion-208-implementer", "--turn=t")
	order(1, "NO_CLAIM", "1", "compact", "--claim=legion-legion-legion-208-implementer")
	order(1, "NO_CLAIM", "1", "new-conversation", "--claim=legion-legion-legion-208-implementer")
}

// killWorldTrace notes when each line passes between Claude Code, its adapter and the launcher.
const killWorldTrace = `
const fs = require("node:fs"), cp = require("node:child_process")
const note = (way, chunk) => {
  for (const line of String(chunk).split("\n")) if (line) fs.appendFileSync(__dirname + "/trace.txt", new Date().toISOString().slice(11) + " " + process.env.LEGION_GENERATION + " " + way + " " + line.slice(0, 230) + "\n")
}
const on = (stream, name, way) => {
  const was = stream[name]
  stream[name] = function (chunk, ...rest) { if (chunk) note(way, chunk); return was.call(this, chunk, ...rest) }
}
on(process.stdout, "write", "adapter>launcher")
on(process.stdin, "push", "launcher>adapter")
const spawn = cp.spawn
cp.spawn = function (...args) {
  const child = spawn.apply(this, args)
  if (child.stdout) on(child.stdout, "push", "claude>adapter")
  if (child.stdin) on(child.stdin, "write", "adapter>claude")
  return child
}
require("node:module").syncBuiltinESMExports()
`

func (w *killWorld) logsTheTrace() {
	w.t.Cleanup(func() {
		read, err := os.ReadFile(filepath.Join(w.way.shared, "trace.txt"))
		w.t.Logf("TRACE %v\n%s", err, read)
	})
}
