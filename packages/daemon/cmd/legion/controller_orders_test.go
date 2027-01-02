package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type cliOrders struct{ done bool }

func (o cliOrders) OpenTurn(legionclaim.Token) string { return "turn-7" }

func (o cliOrders) CancelTurn(context.Context, legionclaim.Token, uint64, string) (bool, error) {
	return o.done, nil
}

func (o cliOrders) Compact(context.Context, legionclaim.Token, uint64, string) (bool, string, error) {
	if o.done {
		return true, "", nil
	}
	return false, "the summary failed", nil
}

// newControllersDaemon has one ready agent whose program the launcher runs, and gives this process
// the environment of the controller that legion controller start began.
func newControllersDaemon(t *testing.T, done bool) (*operatorDaemon, string) {
	t.Helper()
	d := newOperatorDaemon(t, func(opts *api.Options) {
		st := testpg.CloneStore(t, "legion_cmd_controller")
		pauses, err := pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: "LEGION", Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatalf("build the pause service: %v", err)
		}
		opts.Controller, opts.Grants, opts.Pause, opts.DispatchProject = st, credential.New(nil), pauses, "LEGION"
		opts.State, opts.StateTransactions = pauseState{store: st, now: time.Now}, st.Pool()
		opts.AgentRun = func(legionclaim.Token, uint64) bool { return true }
		opts.AgentOrders = cliOrders{done: done}
		opts.DeleteIssuePod = func(_ context.Context, issue, _ string) (string, error) { return "pod-of-" + issue, nil }
		opts.RequestPodUpdate = func(context.Context, string) (api.PodUpdateResponse, error) {
			return api.PodUpdateResponse{Round: "round-1", Reasons: "the controller asked for it", Opened: done}, nil
		}
	})
	if code, _, _ := d.claims(d.spawnArgs()...); code != 0 {
		t.Fatalf("spawn exited %d, want 0", code)
	}
	d.ready(architectClaim)
	started := d.startController()
	t.Setenv("LEGION_DAEMON_URL", d.url)
	t.Setenv("LEGION_PROJECT", claimsProject)
	t.Setenv("LEGION_CONTROLLER_SECRET_FILE", writeFile(t, "controller-secret", started+"\n"))
	return d, started
}

func (d *operatorDaemon) startController() string {
	d.t.Helper()
	operator := clicmd.Operator{Base: d.url, Bearer: claimsOperatorToken}
	status, answer, err := operator.Do(d.t.Context(), http.MethodPost, "/legion/v1/controller/secret",
		api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()})
	var minted api.ControllerSecretResponse
	if err == nil {
		err = json.Unmarshal(answer, &minted)
	}
	if err != nil || minted.Secret == "" {
		d.t.Fatalf("the controller's secret = %d %s: %v", status, answer, err)
	}
	return minted.Secret
}

func runController(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(context.Background(), append([]string{"legion", "controller"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func TestTheControllerGivesItsOrdersWithTheSecretItWasStartedWith(t *testing.T) {
	agent := []string{"--claim", string(architectClaim)}
	for _, tc := range []struct {
		name string
		done bool
		args []string
		path string
		body map[string]string
		says string
	}{
		{"a cancel", true, append([]string{"cancel-turn", "--turn", "turn-7"}, agent...), "/legion/v1/claims/cancel-turn",
			map[string]string{"claim": string(architectClaim), "turn": "turn-7"}, "cancelled turn turn-7\n"},
		{"a cancel of a turn that does not run", false, append([]string{"cancel-turn", "--turn", "turn-7"}, agent...), "/legion/v1/claims/cancel-turn",
			map[string]string{"claim": string(architectClaim), "turn": "turn-7"}, "turn turn-7 does not run; nothing changed\n"},
		{"a compaction", true, append([]string{"compact"}, agent...), "/legion/v1/claims/compact",
			map[string]string{"claim": string(architectClaim)}, "compacted the conversation\n"},
		{"a compaction that did nothing", false, append([]string{"compact"}, agent...), "/legion/v1/claims/compact",
			map[string]string{"claim": string(architectClaim)}, "not compacted: the summary failed\n"},
		{"a new conversation", true, append([]string{"new-conversation"}, agent...), "/legion/v1/claims/fresh-session",
			map[string]string{"claim": string(architectClaim)}, "started the agent in a new conversation\n"},
		{"a stop", true, append([]string{"stop"}, agent...), "/legion/v1/agents/stop",
			map[string]string{"claim": string(architectClaim)}, "stopped the agent; its state is queued\n"},
		{"a retry of an issue that is not stopped", true, []string{"retry", "--issue", "LEGION-208"}, "/legion/v1/issues/retry",
			map[string]string{"issue": "LEGION-208"}, "the daemon had stopped starting no such issue; nothing changed\n"},
		{"a delete of a pod", true, []string{"delete-pod", "--issue", "LEGION-208", "--reason", "its node is gone"}, "/legion/v1/issues/pod-delete",
			map[string]string{"issue": "LEGION-208", "reason": "its node is gone"}, "deleted the pod pod-of-LEGION-208. Work that was not pushed"},
		{"a pause", true, []string{"pause", "--reason", "an outage"}, "/legion/v1/project/pause",
			map[string]string{"reason": "an outage"}, "project paused: pause 1 since "},
		{"a replacement of a pod", true, []string{"replace-pod", "--issue", "LEGION-208"}, "/legion/v1/issues/pod-update",
			map[string]string{"issue": "LEGION-208"}, "opened round round-1: the controller asked for it. Legion replaces the pod once no agent in it is in a turn or has an unfinished task, and nothing else holds the round. Work that is not pushed by then is lost with the pod's disk, unless the new pod keeps the volume\n"},
		{"a replacement that was asked for before", false, []string{"replace-pod", "--issue", "LEGION-208"}, "/legion/v1/issues/pod-update",
			map[string]string{"issue": "LEGION-208"}, "round round-1 was open already: the controller asked for it\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, secret := newControllersDaemon(t, tc.done)

			code, out, errb := runController(t, tc.args...)

			if code != 0 || !strings.HasPrefix(out, tc.says) {
				t.Errorf("legion controller %v = %d, stdout %q, stderr %q; want 0 and %q", tc.args, code, out, errb, tc.says)
			}
			if strings.Contains(out+errb, secret) {
				t.Error("the command printed the controller's secret")
			}
			seen := d.requests()
			order := seen[len(seen)-1]
			var body map[string]string
			if err := json.Unmarshal(order.Body, &body); err != nil {
				t.Fatalf("the order's body is %q: %v", order.Body, err)
			}
			grant := body["grantId"]
			delete(body, "grantId")
			maps.DeleteFunc(body, func(_, value string) bool { return value == "" })
			if order.Method != http.MethodPost || order.Path != tc.path || grant == "" || !maps.Equal(body, tc.body) || order.Authorization != "" {
				t.Errorf("the order was %s %s with %v, a grant %t and the bearer %q; want %s with %v and a grant alone",
					order.Method, order.Path, body, grant != "", order.Authorization, tc.path, tc.body)
			}
		})
	}
}

func TestARetryNamesOneAgentOneIssueOrAll(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"--issue", ""},
		{"--issue", "LEGION-208", "--all"},
		{"--claim", string(architectClaim), "--issue", "LEGION-208"},
		{"--claim", string(architectClaim), "--all"},
	} {
		d, _ := newControllersDaemon(t, true)
		before := len(d.requests())
		if code, out, errb := runController(t, append([]string{"retry"}, args...)...); code == 0 || out != "" || errb == "" {
			t.Errorf("legion controller retry %q = %d, stdout %q, stderr %q; want a refusal", args, code, out, errb)
		}
		if sent := len(d.requests()) - before; sent != 0 {
			t.Errorf("legion controller retry %q sent %d requests, want none", args, sent)
		}
	}
}

func TestTheControllerStartsTheAgentThatItStoppedAgain(t *testing.T) {
	d, _ := newControllersDaemon(t, true)
	if code, _, errb := runController(t, "retry", "--claim", string(architectClaim)); code != 1 || !strings.Contains(errb, "the claim is ready") {
		t.Errorf("a retry of an agent that runs = %d, stderr %q; want 1 and the daemon's reason", code, errb)
	}
	if code, _, errb := runController(t, "stop", "--claim", string(architectClaim)); code != 0 {
		t.Fatalf("legion controller stop = %d, stderr %q; want 0", code, errb)
	}
	launches := len(d.runtime.CallsOf("Spawn")) + len(d.runtime.CallsOf("Resume"))

	code, out, errb := runController(t, "retry", "--claim", string(architectClaim))

	if code != 0 || out != "asked for a start of the agent; its state is starting\n" {
		t.Errorf("legion controller retry = %d, stdout %q, stderr %q; want 0 and an agent that starts", code, out, errb)
	}
	if got := len(d.runtime.CallsOf("Spawn")) + len(d.runtime.CallsOf("Resume")); got != launches+1 {
		t.Errorf("the retry made %d launches, want one", got-launches)
	}
}

func TestTheControllerReadsTheStateAndEndsItsOwnPause(t *testing.T) {
	d, secret := newControllersDaemon(t, true)
	if code, _, errb := runController(t, "pause", "--reason", "an outage"); code != 0 {
		t.Fatalf("legion controller pause = %d, stderr %q; want 0", code, errb)
	}

	code, out, errb := runController(t, "state")
	if code != 0 || len(stateLines(out, "paused: pause 1 ")) != 1 || !strings.Contains(out, "by the controller") {
		t.Errorf("legion controller state = %d, stdout %q, stderr %q; want 0 and the controller's pause", code, out, errb)
	}
	code, asJSON, errb := runController(t, "state", "--json")
	var served api.State
	if err := json.Unmarshal([]byte(asJSON), &served); err != nil || code != 0 || served.Paused == nil {
		t.Errorf("legion controller state --json = %d, stdout %q, stderr %q (%v); want the state as the daemon serves it", code, asJSON, errb, err)
	}
	if strings.Contains(out+asJSON, secret) {
		t.Error("the state's output holds the controller's secret")
	}

	if code, out, errb := runController(t, "resume"); code != 0 || !strings.HasPrefix(out, "project resumed: pause 1 ") {
		t.Errorf("legion controller resume = %d, stdout %q, stderr %q; want 0 and the pause that ended", code, out, errb)
	}
	if code, out, errb := runController(t, "state"); code != 0 || out == "" || len(stateLines(out, "paused: ")) != 0 {
		t.Errorf("the state after the resume = %d, stdout %q, stderr %q; want 0 and no pause", code, out, errb)
	}
	d.startController()
	if code, out, errb := runController(t, "state"); code != 1 || out != "" || !strings.Contains(errb, "403") || !strings.Contains(errb, "Stop its work") {
		t.Errorf("the state for a controller that a later start replaced = %d, stdout %q, stderr %q; want 1, the daemon's 403 and what to do", code, out, errb)
	}
}

// The daemon refuses the state also when it cannot read the controller's record.
func TestAStateThatTheDaemonCannotGiveEndsNoControllersWork(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/legion/v1/grants" {
			_ = json.NewEncoder(w).Encode(api.GrantResponse{GrantID: "grant-1"})
			return
		}
		http.Error(w, "the state needs a credential", http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	t.Setenv("LEGION_DAEMON_URL", server.URL)
	t.Setenv("LEGION_PROJECT", claimsProject)
	t.Setenv("LEGION_CONTROLLER_SECRET_FILE", writeFile(t, "controller-secret", "started"))

	if code, out, errb := runController(t, "state"); code != 1 || out != "" || !strings.Contains(errb, "403") || strings.Contains(errb, "Stop its work") {
		t.Errorf("legion controller state = %d, stdout %q, stderr %q; want 1 and the daemon's refusal alone", code, out, errb)
	}
}

// newAnsweringDaemon gives each order the answer that order makes.
func newAnsweringDaemon(t *testing.T, order func() any) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/legion/v1/grants" {
			_ = json.NewEncoder(w).Encode(api.GrantResponse{GrantID: "grant-1"})
			return
		}
		_ = json.NewEncoder(w).Encode(order())
	}))
	t.Cleanup(server.Close)
	t.Setenv("LEGION_DAEMON_URL", server.URL)
	t.Setenv("LEGION_CONTROLLER_SECRET_FILE", writeFile(t, "controller-secret", "started"))
}

// A compaction takes minutes, longer than the other orders wait for the daemon.
func TestACompactionIsAwaitedLongerThanTheOtherOrders(t *testing.T) {
	product := defaultWait
	t.Cleanup(func() { defaultWait = product })
	defaultWait = time.Second
	ended := make(chan struct{})
	newAnsweringDaemon(t, func() any {
		<-ended
		return api.CompactResponse{Compacted: true}
	})

	code, _, errb := runController(t, "cancel-turn", "--claim", string(architectClaim), "--turn", "turn-7")
	if code != 1 || !strings.Contains(errb, "not answered within the --wait bound of 1s") || !strings.Contains(errb, "Read `legion controller state --json`") {
		t.Errorf("a cancel that got no answer = %d, stderr %q; want 1 after the wait, and the controller's own command for the state", code, errb)
	}
	time.AfterFunc(2*time.Second, func() { close(ended) })
	if code, out, errb := runController(t, "compact", "--claim", string(architectClaim)); code != 0 || out != "compacted the conversation\n" {
		t.Errorf("a compaction that took longer = %d, stdout %q, stderr %q; want its answer", code, out, errb)
	}
}

func TestAnOrderWhoseAnswerIsLostSaysThatItMayBeDone(t *testing.T) {
	const mayBeDone = "the daemon may have done it all the same. Read `legion controller state --json` before you send it again"
	for name, tc := range map[string]struct {
		answer func(http.ResponseWriter)
		said   bool
	}{
		"the connection breaks": {func(http.ResponseWriter) { panic(http.ErrAbortHandler) }, true},
		"half an answer": {func(w http.ResponseWriter) {
			w.Header().Set("Content-Length", "400")
			_, _ = w.Write([]byte(`{"state":`))
		}, true},
		"a proxy's timeout":                       {func(w http.ResponseWriter) { http.Error(w, "upstream timed out", http.StatusGatewayTimeout) }, true},
		"a field that this command does not know": {func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"later":1}`)) }, true},
		"the daemon's own refusal": {func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(api.Failure{Code: "NOT_READY", Error: "the daemon starts"})
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/legion/v1/grants" {
					_ = json.NewEncoder(w).Encode(api.GrantResponse{GrantID: "grant-1"})
					return
				}
				tc.answer(w)
			}))
			t.Cleanup(server.Close)
			t.Setenv("LEGION_DAEMON_URL", server.URL)
			t.Setenv("LEGION_CONTROLLER_SECRET_FILE", writeFile(t, "controller-secret", "started"))

			for _, order := range [][]string{{"pause", "--reason", "an outage"}, {"resume"}, {"stop", "--claim", string(architectClaim)}} {
				code, out, errb := runController(t, order...)
				if code != 1 || out != "" || errb == "" || strings.Contains(errb, mayBeDone) != tc.said {
					t.Errorf("legion controller %s = %d, stdout %q, stderr %q; want 1, and that the daemon may have done it: %t", order[0], code, out, errb, tc.said)
				}
			}
			server.Close()
			if code, _, errb := runController(t, "resume"); code != 1 || strings.Contains(errb, "may have done it") {
				t.Errorf("an order to a daemon that is gone = %d, stderr %q; want 1 and no word that it may be done", code, errb)
			}
		})
	}
}

// The daemon answers 200 also when it stopped the agent and the new start was refused.
func TestANewConversationThatDidNotStartIsNotCalledStarted(t *testing.T) {
	const refused = "the agent was stopped for a fresh session, and the start of it in a new session was refused: no pod"
	newAnsweringDaemon(t, func() any { return api.FreshSessionResponse{PhaseNotRestarted: refused} })

	if code, out, errb := runController(t, "new-conversation", "--claim", string(architectClaim)); code != 0 || out != refused+"\n" {
		t.Errorf("the order = %d, stdout %q, stderr %q; want 0 and the daemon's sentence alone, %q", code, out, errb, refused)
	}
}

// A retry during a pause sets the work of the agent ready and starts nothing.
func TestARetryThatStartedNothingSaysSo(t *testing.T) {
	const notStarted = "the project is paused, so the agent was not started again"
	newAnsweringDaemon(t, func() any { return api.AgentActionResponse{State: "stopped", PhaseNotRestarted: notStarted} })

	if code, out, errb := runController(t, "retry", "--claim", string(architectClaim)); code != 0 || out != notStarted+"\n" {
		t.Errorf("the retry = %d, stdout %q, stderr %q; want 0 and the daemon's sentence alone, %q", code, out, errb, notStarted)
	}
}

// Only the refusal of its secret tells a controller that another one took its place.
func TestALoginThatTheDaemonCannotServeEndsNoControllersWork(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(api.Failure{Code: "GRANT_MINT_FAILED", Error: "the store does not answer"})
	}))
	t.Cleanup(server.Close)
	t.Setenv("LEGION_DAEMON_URL", server.URL)
	t.Setenv("LEGION_CONTROLLER_SECRET_FILE", writeFile(t, "controller-secret", "started"))

	code, out, errb := runController(t, "stop", "--claim", string(architectClaim))

	if code != 1 || out != "" || !strings.Contains(errb, "GRANT_MINT_FAILED") || strings.Contains(errb, "Stop its work") {
		t.Errorf("the order = %d, stdout %q, stderr %q; want 1 and the daemon's refusal alone", code, out, errb)
	}
}

func TestACommandWithoutTheTurnToCancelNamesTheOneThatRuns(t *testing.T) {
	newControllersDaemon(t, true)

	code, _, errb := runController(t, "cancel-turn", "--claim", string(architectClaim))

	if code != 1 || !strings.Contains(errb, "turn turn-7 runs now") {
		t.Errorf("a cancel without a turn = %d, stderr %q; want 1 and the turn that runs", code, errb)
	}
}

func TestAControllerThatWasReplacedGivesNoOrder(t *testing.T) {
	d, _ := newControllersDaemon(t, true)
	d.startController()

	code, _, errb := runController(t, "compact", "--claim", string(architectClaim))

	if code != 1 || !strings.Contains(errb, "INVALID_CONTROLLER_CAPABILITY") || !strings.Contains(errb, "Stop its work") || strings.Contains(errb, "may have done it") {
		t.Errorf("the replaced controller's order = %d, stderr %q; want 1 with INVALID_CONTROLLER_CAPABILITY and what to do", code, errb)
	}
	if slices.ContainsFunc(d.requests(), func(seen legiontest.SeenRequest) bool { return seen.Path == "/legion/v1/claims/compact" }) {
		t.Error("the order reached the daemon")
	}
}

func TestAControllerThatTheDaemonStartedLogsInWithItsBootToken(t *testing.T) {
	_, secret := newControllersDaemon(t, true)
	t.Setenv("LEGION_CONTROLLER_SECRET_FILE", "")
	t.Setenv("LEGION_CONTROLLER", "1")
	t.Setenv("LEGION_BOOT_TOKEN_FILE", writeFile(t, "boot-token", secret))

	if code, _, errb := runController(t, "compact", "--claim", string(architectClaim)); code != 0 {
		t.Errorf("the order = %d, stderr %q; want 0", code, errb)
	}
}

func TestAnAgentThatIsNotTheControllerHasNoLoginForItsOrders(t *testing.T) {
	d, secret := newControllersDaemon(t, true)
	t.Setenv("LEGION_CONTROLLER_SECRET_FILE", "")
	t.Setenv("LEGION_BOOT_TOKEN_FILE", writeFile(t, "boot-token", secret))
	before := len(d.requests())

	code, _, errb := runController(t, "compact", "--claim", string(architectClaim))

	if code != 1 || !strings.Contains(errb, "only the project's controller") {
		t.Errorf("another agent's order = %d, stderr %q; want 1 saying that it is the controller's", code, errb)
	}
	if got := len(d.requests()); got != before {
		t.Errorf("%d requests reached the daemon, want none", got-before)
	}
}

// The notice, the controller's text and the program have to agree, or a failed architect of a root stays failed.
func TestTheNoticeOfAFailedRootArchitectHasTheOrderThatStartsItAgain(t *testing.T) {
	text := controllersText(t)
	for name, tc := range map[string]struct {
		tooLong bool
		order   string
		says    string
	}{
		"a conversation that is too long": {tooLong: true, order: "new-conversation", says: "started the agent in a new conversation\n"},
		"another error":                   {order: "retry", says: "asked for a start of the agent; its state is starting\n"},
	} {
		t.Run(name, func(t *testing.T) {
			d, _ := newControllersDaemon(t, true)
			m, _ := d.claimSupervisor.Machine(architectClaim)
			before := m.Claim()
			if err := m.Handle(t.Context(), supervise.NewTriesSpent{Claim: architectClaim, Generation: before.Generation, Turn: "turn-7",
				Detail: "400 the model takes no such message", CannotClear: true, TooLong: tc.tooLong}); err != nil {
				t.Fatalf("fail the architect: %v", err)
			}
			failed := m.Claim()
			if failed.State != supervise.StateFailed || failed.Session != before.Session {
				t.Fatalf("the architect is %s in the session %q, want it failed in %q", failed.State, failed.Session, before.Session)
			}
			launches := len(d.runtime.CallsOf("Spawn")) + len(d.runtime.CallsOf("Resume"))

			notice := workflow.FailedRootArchitect(intake.ClaimFailedOf(failed, supervise.Limits{}), architectClaim)
			named := regexp.MustCompile("`legion controller ([^`]+)`").FindAllStringSubmatch(notice, -1)
			if len(named) != 1 || !strings.Contains(notice, "400 the model takes no such message") {
				t.Fatalf("the notice is %q, want the error and one order", notice)
			}
			order := strings.Fields(named[0][1])
			if order[0] != tc.order {
				t.Errorf("the notice has the order %q, want %s", order, tc.order)
			}
			code, out, errb := runController(t, order...)

			if code != 0 || out != tc.says {
				t.Errorf("legion controller %q = %d, stdout %q, stderr %q; want 0 and %q", order, code, out, errb, tc.says)
			}
			if got := len(d.runtime.CallsOf("Spawn")) + len(d.runtime.CallsOf("Resume")); got != launches+1 {
				t.Errorf("the order made %d launches, want one", got-launches)
			}
			if after := m.Claim(); after.State == supervise.StateFailed || (after.Session == before.Session) == tc.tooLong {
				t.Errorf("the architect is %s in the session %q after the order, and it was in %q; want it started, in a new session: %t",
					after.State, after.Session, before.Session, tc.tooLong)
			}
			if !strings.Contains(text, "`legion controller "+tc.order+"`") || !strings.Contains(text, "a failed root architect whose notice gives you the command") {
				t.Errorf("the controller's text does not name `legion controller %s`, or does not let it act on the notice", tc.order)
			}
		})
	}
}

func TestTheNoticeOfASilentArchitectHasTheOrderThatStartsItInANewConversation(t *testing.T) {
	d, _ := newControllersDaemon(t, true)
	m, _ := d.claimSupervisor.Machine(architectClaim)
	before, launches := m.Claim(), len(d.runtime.CallsOf("Spawn"))+len(d.runtime.CallsOf("Resume"))

	notice := workflow.SilentArchitect(before.Issue, legionclaim.TaskLaunch{Issue: before.Issue, Task: "default/accept", Attempt: "attempt-1", Launch: 1}, architectClaim)
	named := regexp.MustCompile("`legion controller ([^`]+)`").FindAllStringSubmatch(notice, -1)
	if len(named) != 1 {
		t.Fatalf("the notice is %q, want one order", notice)
	}
	order := strings.Fields(named[0][1])
	code, out, errb := runController(t, order...)

	if code != 0 || out != "started the agent in a new conversation\n" {
		t.Errorf("legion controller %q = %d, stdout %q, stderr %q; want 0 and a new conversation", order, code, out, errb)
	}
	if got := len(d.runtime.CallsOf("Spawn")) + len(d.runtime.CallsOf("Resume")); got != launches+1 {
		t.Errorf("the order made %d launches, want one", got-launches)
	}
	if after := m.Claim(); after.Session == before.Session {
		t.Errorf("the architect is %s in the session %q after the order, want a new one", after.State, after.Session)
	}
	if text := controllersText(t); !strings.Contains(text, "`legion controller "+order[0]+"`") || !strings.Contains(text, "a silent architect whose notice gives you the command") {
		t.Errorf("the controller's text does not name `legion controller %s`, or does not let it act on the notice", order[0])
	}
}

func controllersText(t *testing.T) string {
	t.Helper()
	composer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	paths, err := composer.ControllerPromptPaths(true)
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestEachCommandThatTheTextOfAControllerNamesExists(t *testing.T) {
	t.Parallel()
	named := regexp.MustCompile("(?:`legion|\"\\$\\(which legion\\)\") controller ([a-z-]+)").FindAllStringSubmatch(controllersText(t), -1)
	if len(named) < 6 {
		t.Fatalf("the text names %q, want the read of the state, four orders and the shell of a repository", named)
	}
	root := newRoot(io.Discard, io.Discard, processWorkspace())
	for _, name := range named {
		if found, _, err := root.Find([]string{"controller", name[1]}); err != nil || found.Name() != name[1] {
			t.Errorf("the text names `legion controller %s`, which does not exist", name[1])
		}
	}
}
