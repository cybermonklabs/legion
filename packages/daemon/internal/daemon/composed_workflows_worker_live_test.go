//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type composedWorkerInput struct {
	Stream, Daemon, Dispatch, Broker string
	Boot, Session, SessionFile       string
	Claim                            claim.Token
	Generation                       uint64
}

type composedWorkerStart struct {
	PID        int         `json:"pid"`
	StartTicks uint64      `json:"start_ticks"`
	Claim      claim.Token `json:"claim"`
	Issue      string      `json:"issue"`
	Task       string      `json:"task"`
	Attempt    string      `json:"attempt"`
	Launch     uint64      `json:"launch"`
	Session    string      `json:"session"`
	Delivery   string      `json:"delivery"`
	ChangedArchiveScope bool `json:"changed_archive_scope,omitempty"`
}

type composedWorker struct {
	start  composedWorkerStart
	input  *json.Encoder
	output *json.Decoder
}

type composedWorkerReportInput struct {
	Facts                                   report.Facts
	Replay                                  bool
	OtherSession, OtherSubject, OtherKeyDir string
}

type composedWorkerRefusal struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Session string `json:"session"`
}

type composedWorkerMessage struct {
	Start         *composedWorkerStart   `json:"start,omitempty"`
	Receipt       *report.Receipt        `json:"receipt,omitempty"`
	ReplayReceipt *report.Receipt        `json:"replay_receipt,omitempty"`
	Refusal       *composedWorkerRefusal `json:"refusal,omitempty"`
	Error         string                 `json:"error,omitempty"`
}

func (f *composedOutside) worker(r *personHandoverRig, issue string, role claim.Role, excluding ...claim.Token) composedWorker {
	f.t.Helper()
	var launch runtime.SpawnSpec
	testwait.WithinPolling(f.t, 30*time.Second, testwait.Poll, "the daemon's "+string(role)+" process start for "+issue, func() bool {
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue &&
				call.Spec.Role == role && !slices.Contains(excluding, call.Spec.Claim) {
				launch = call.Spec
				return true
			}
		}
		return false
	})
	if launch.Claim == "" || launch.BootToken == "" {
		f.t.Fatalf("UNKNOWN: no observed %s process launch for %s", role, issue)
	}
	return f.connectWorker(r, launch)
}

func (f *composedOutside) registerRole(r *personHandoverRig, session string, generation uint64) *rigRole {
	f.t.Helper()
	fixture := &dispatchBrokerRig{t: f.t, dir: f.t.TempDir()}
	role := fixture.newRole("worker", session, uuid.NewString())
	account, registrar := ciphertest.DelegationAccount, ciphertest.DelegationDaemonAccount
	if r == f.other {
		account, registrar = ciphertest.DelegationOtherAccount, ciphertest.DelegationOtherDaemonAccount
	}
	status, answer := f.broker.RegisterDelegationSubject(f.t, ciphertest.DelegationSubject{
		Session: session, Account: account, Registrar: registrar, PodUID: role.pod, Key: role.key, Generation: int64(generation),
	})
	if status != http.StatusOK {
		f.t.Fatalf("register worker at its real broker: HTTP %d %s", status, answer)
	}
	role.writeSubject(f.t, f.broker.MintSubjectToken(f.t, account, role.pod))
	return role
}

func (f *composedOutside) connectWorker(r *personHandoverRig, launch runtime.SpawnSpec) composedWorker {
	f.t.Helper()
	session := "composed-" + uuid.NewString()
	role := f.registerRole(r, session, launch.Generation)
	binary, err := os.Executable()
	if err != nil {
		f.t.Fatal(err)
	}
	command := exec.Command(binary, "-test.run=^TestComposedWorkflowWorkerProcess$")
	command.Dir = role.home
	command.Env = append(os.Environ(), "LEGION_E2E_COMPOSED_WORKER=1", "HOME="+role.home,
		cipherclient.BrokerURLVar+"="+f.broker.URL, cipherclient.IdentityVar+"="+cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar+"="+role.subject, cipherclient.KeyDirVar+"="+role.keyDir)
	command.Stderr = evidenceFile(f.t, filepath.Join(composedEvidence(f.t), f.name+"-worker-"+session+".log"))
	stdin, err := command.StdinPipe()
	if err != nil {
		f.t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		f.t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		_ = stdin.Close()
		done := make(chan error, 1)
		go func() { done <- command.Wait() }()
		select {
		case err := <-done:
			if err != nil && !f.t.Failed() {
				f.t.Errorf("worker %s (%d) failed: %v", session, command.Process.Pid, err)
			}
		case <-time.After(10 * time.Second):
			_ = command.Process.Kill()
			<-done
			f.t.Errorf("worker %s (%d) did not exit after its input closed", session, command.Process.Pid)
		}
	})
	f.streams[r].mu.Lock()
	stream := f.streams[r].address
	f.streams[r].mu.Unlock()
	worker := composedWorker{input: json.NewEncoder(stdin), output: json.NewDecoder(stdout)}
	if err := worker.input.Encode(composedWorkerInput{
		Stream: stream, Daemon: r.d.base, Dispatch: f.origin, Broker: f.broker.URL, Boot: launch.BootToken,
		Session: session, SessionFile: filepath.Join(role.home, "session.jsonl"), Claim: launch.Claim, Generation: launch.Generation,
	}); err != nil {
		f.t.Fatal(err)
	}
	message := worker.read(f.t)
	if message.Start == nil || message.Start.PID != command.Process.Pid || message.Start.Session != session || message.Start.Issue != launch.Issue ||
		message.Start.Attempt == "" || message.Start.Launch == 0 || message.Start.Delivery == "" {
		f.t.Fatalf("UNKNOWN: process did not receive canonical work for %s under its session: %+v", launch.Issue, message.Start)
	}
	worker.start = *message.Start
	ticks, _, err := startTicks(command.Process.Pid)
	if err != nil || ticks == 0 {
		f.t.Fatalf("UNKNOWN: worker PID %d disappeared before its process observation: %v", command.Process.Pid, err)
	}
	worker.start.StartTicks = ticks
	worker.start.Claim = launch.Claim
	composedCapture(f.t, f.name+"-start-"+session+".json", worker.start)
	return worker
}

func (w composedWorker) read(t *testing.T) composedWorkerMessage {
	t.Helper()
	read := make(chan struct {
		message composedWorkerMessage
		err     error
	}, 1)
	go func() {
		var msg composedWorkerMessage
		err := w.output.Decode(&msg)
		read <- struct {
			message composedWorkerMessage
			err     error
		}{msg, err}
	}()
	select {
	case result := <-read:
		if result.err != nil || result.message.Error != "" {
			t.Fatalf("UNKNOWN: worker observation: %s (%v)", result.message.Error, result.err)
		}
		return result.message
	case <-time.After(time.Minute):
		t.Fatal("UNKNOWN: timed out reading the worker process's observation")
	}
	return composedWorkerMessage{}
}

func (f *composedOutside) report(w composedWorker, facts report.Facts, other ...*rigRole) report.Receipt {
	f.t.Helper()
	input := composedWorkerReportInput{Facts: facts}
	if len(other) > 0 {
		input.OtherSession, input.OtherSubject, input.OtherKeyDir = other[0].session, other[0].subject, other[0].keyDir
	}
	return f.submitWorkerReport(w, input)
}

func (f *composedOutside) submitWorkerReport(w composedWorker, input composedWorkerReportInput) report.Receipt {
	f.t.Helper()
	if err := w.input.Encode(input); err != nil {
		f.t.Fatal(err)
	}
	message := w.read(f.t)
	if input.OtherSession != "" {
		if message.Refusal == nil || message.Refusal.Status != http.StatusForbidden || message.Refusal.Session != input.OtherSession {
			f.t.Fatal("the wrong-claim report did not receive a refusal under its distinct session")
		}
		composedCapture(f.t, f.name+"-stale-completion.json", message.Refusal)
	}
	reply := message.Receipt
	if reply == nil || !reply.ForLaunch(w.start.Issue, w.start.Attempt, w.start.Launch, w.start.Session) || reply.Commit != input.Facts.Commit || reply.Status == report.Historical {
		f.t.Fatalf("worker's report did not keep the observed attempt, launch, session and head: %+v", reply)
	}
	if input.Replay {
		replayed := message.ReplayReceipt
		if replayed == nil || !replayed.ForLaunch(w.start.Issue, w.start.Attempt, w.start.Launch, w.start.Session) ||
			replayed.ID != reply.ID || !replayed.Facts.SameAs(reply.Facts) || replayed.Status == report.Historical {
			f.t.Fatalf("report replay did not return the original active-worker receipt: %+v", replayed)
		}
		composedCapture(f.t, f.name+"-report-replay-"+w.start.Session+".json", replayed)
	}
	composedCapture(f.t, f.name+"-report-"+w.start.Session+".json", reply)
	return *reply
}

func TestComposedWorkflowWorkerProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv("LEGION_E2E_COMPOSED_WORKER") == "" {
		t.Skip("the composed driver starts this worker only after a daemon launch")
	}
	if err := composedWorkerProcess(t); err != nil {
		_ = json.NewEncoder(os.Stdout).Encode(composedWorkerMessage{Error: err.Error()})
		t.Fail()
	}
}

func composedWorkerProcess(t *testing.T) error {
	input, output := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	var setup composedWorkerInput
	if err := input.Decode(&setup); err != nil {
		return err
	}
	stream := dialShim(t, setup.Stream, setup.Boot)
	client := &http.Client{Timeout: 20 * time.Second}
	daemon := func(path string, body any, out any, want int) error {
		status, answer := dispatchAnswerWithClient(t, client, setup.Daemon, http.MethodPost, path, body, func(*http.Request) {})
		if status != want {
			return fmt.Errorf("worker %s got HTTP %d on %s, want %d", setup.Session, status, path, want)
		}
		if out != nil {
			return json.Unmarshal(answer, out)
		}
		return nil
	}
	var registration claim.RegisterResponse
	if err := daemon("/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: setup.Boot, SessionID: setup.Session, AgentID: setup.Session, OmpSessionFile: setup.SessionFile,
		PluginContract: api.DaemonAPIVersion(),
	}, &registration, http.StatusOK); err != nil {
		return err
	}
	if registration.ClaimToken != setup.Claim || registration.Generation != setup.Generation || registration.Secret == "" {
		return errors.New("worker registration identified a different launch")
	}
	if err := daemon("/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: setup.Claim, SessionID: setup.Session, Secret: registration.Secret, Generation: setup.Generation,
	}, nil, http.StatusNoContent); err != nil {
		return err
	}
	var prompt shimwire.Prompt
	for prompt.ID == "" {
		switch frame := stream.next().(type) {
		case shimwire.NegotiateProtocol:
			stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			stream.answerState(frame.ID, false)
		case shimwire.Prompt:
			prompt = frame
		}
	}
	launch := prompt.TaskLaunch
	if launch == nil || launch.Issue == "" || launch.Task == "" || launch.Attempt == "" || launch.Launch == 0 || prompt.DeliveryID == "" {
		return errors.New("the daemon prompt did not carry the original task launch")
	}
	var authorized api.ClaimTaskResponse
	if err := daemon("/legion/v1/claims/task", claim.TaskDeliveryRequest{
		BootCaller: claim.BootCaller{BootToken: setup.Boot}, Generation: setup.Generation,
		DeliveryID: prompt.DeliveryID, TaskLaunch: *launch,
	}, &authorized, http.StatusOK); err != nil {
		return err
	}
	if authorized.DeliveryID != prompt.DeliveryID {
		return errors.New("the daemon did not confirm the observed delivery")
	}
	stream.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	stream.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	start := composedWorkerStart{
		PID: os.Getpid(), Session: setup.Session, Delivery: prompt.DeliveryID,
		Issue: launch.Issue, Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch,
		ChangedArchiveScope: strings.Contains(prompt.Message, frozenV3RecoveryInstructions),
	}
	if err := output.Encode(composedWorkerMessage{Start: &start}); err != nil {
		return err
	}
	var submission composedWorkerReportInput
	if err := input.Decode(&submission); errors.Is(err, io.EOF) {
		return nil
	} else if err != nil {
		return err
	}
	binding, err := composedReportBinding(prompt.Message, start)
	if err != nil {
		return err
	}
	path := "/api/v2/issues/" + start.Issue + "/runs/" + start.Attempt + "/report"
	facts := report.Submission{Launch: start.Launch, BindingID: binding, Facts: submission.Facts}
	var refusal *composedWorkerRefusal
	if submission.OtherSession != "" {
		wrong, err := composedRoleTransport(setup.Broker, submission.OtherSession, getenvOf(map[string]string{
			cipherclient.IdentityVar:         cipherclient.IdentityKubernetes,
			cipherclient.MachineTokenFileVar: submission.OtherSubject, cipherclient.KeyDirVar: submission.OtherKeyDir,
		}))
		if err != nil {
			return err
		}
		client.Transport = wrong
		status, answer := dispatchAnswerWithClient(t, client, setup.Dispatch, http.MethodPut, path, facts, func(*http.Request) {})
		refusal = &composedWorkerRefusal{Status: status, Session: submission.OtherSession}
		if status != http.StatusForbidden || json.Unmarshal(answer, refusal) != nil || refusal.Code != "RUN_REPORT_FORBIDDEN" {
			return fmt.Errorf("stale-completion: wrong worker session got HTTP %d instead of an exact worker refusal", status)
		}
	}
	transport, err := composedRoleTransport(setup.Broker, setup.Session, os.Getenv)
	if err != nil {
		return err
	}
	client.Transport = transport
	status, answer := dispatchAnswerWithClient(t, client, setup.Dispatch, http.MethodPut, path, facts, func(*http.Request) {})
	if status != http.StatusOK {
		return fmt.Errorf("worker's direct Dispatch report for %s/%s at %s got HTTP %d: %s", start.Issue, start.Task, strconv.FormatUint(start.Launch, 10), status, answer)
	}
	var receipt report.Receipt
	if err := json.Unmarshal(answer, &receipt); err != nil {
		return err
	}
	var replayed *report.Receipt
	if submission.Replay {
		status, answer := dispatchAnswerWithClient(t, client, setup.Dispatch, http.MethodPut, path, facts, func(*http.Request) {})
		if status != http.StatusOK {
			return fmt.Errorf("replay of worker %s's report for %s returned HTTP %d: %s", setup.Session, start.Attempt, status, answer)
		}
		var repeated report.Receipt
		if err := json.Unmarshal(answer, &repeated); err != nil {
			return err
		}
		replayed = &repeated
	}
	_ = stream.writer.WriteFrame(shimwire.AgentEnd{})
	return output.Encode(composedWorkerMessage{Receipt: &receipt, Refusal: refusal, ReplayReceipt: replayed})
}

func composedReportBinding(prompt string, start composedWorkerStart) (string, error) {
	_, object, found := strings.Cut(prompt, "Task report identity: ")
	if !found {
		return "", errors.New("worker brief did not supply Task report identity")
	}
	var proof struct {
		Run     string `json:"run"`
		Launch  uint64 `json:"launch"`
		Binding string `json:"binding_id"`
	}
	if err := json.NewDecoder(strings.NewReader(object)).Decode(&proof); err != nil ||
		proof.Run != start.Attempt || proof.Launch != start.Launch || uuid.Validate(proof.Binding) != nil {
		return "", errors.New("worker brief did not supply the binding for its actual launch")
	}
	return proof.Binding, nil
}

func composedRoleTransport(broker, session string, getenv func(string) string) (http.RoundTripper, error) {
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, err
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, err
	}
	worker, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker), Key: key, Subject: identity, Session: session,
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		return nil, err
	}
	return cipherclient.NewTokenTransport(worker, http.DefaultTransport), nil
}
