//go:build e2e && linux

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const joinedCheckerWorkerFlag = "LEGION_JOINED_CHECKER_WORKER"
const joinedCheckerPluginContract = "LEGION_JOINED_CHECKER_PLUGIN_CONTRACT"
const joinedCheckerWorkerDir = "LEGION_JOINED_CHECKER_WORKER_DIR"

const joinedCheckerRequestBound = 20 * time.Second

type joinedCheckerWorker struct {
	Path    string
	prompts chan *joinedCheckerPrompt
	ctx     context.Context
	pending []*joinedCheckerPrompt
}

type joinedCheckerPrompt struct {
	joinedCheckerObservation
	conn      net.Conn
	input     *json.Decoder
	authority joinedCheckerPodAuthority
}

type joinedCheckerObservation struct {
	PID             int
	StartTime       uint64
	ClaimID         claim.Token
	Role            claim.Role
	SessionID       string
	Generation      uint64
	PluginContract  int
	EnrollmentID    string
	EnrollmentKey   string
	Workspace       string
	WorkspaceDevice uint64
	WorkspaceInode  uint64
	Head            string
	FrameID         string
	DeliveryID      string
	Text            string
	BindingID       string
	claim.TaskLaunch
}

type joinedCheckerObservationFrame struct {
	Observation joinedCheckerObservation
	joinedCheckerPodAuthority
}

type joinedCheckerPodAuthority struct {
	BrokerURL   string
	KeyDir      string
	SubjectFile string
}

type joinedCheckerCommand struct {
	EndTurn     bool
	Checkout    string
	DispatchCLI string
	DispatchURL string
	Args        []string
}

type joinedCheckerCommandAnswer struct {
	Head   string
	Output string
	Error  string
}

func newJoinedCheckerWorker(t *testing.T) *joinedCheckerWorker {
	t.Helper()
	dir := shortTempDir(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, "prompt.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	worker := &joinedCheckerWorker{
		Path: filepath.Join(dir, "omp"), prompts: make(chan *joinedCheckerPrompt, 32), ctx: t.Context(),
	}
	script := "#!/bin/sh\nexec env " + joinedCheckerWorkerFlag + "=" + shellprefix.Word(listener.Addr().String()) +
		" " + joinedCheckerWorkerDir + "=" + shellprefix.Word(filepath.Dir(worker.Path)) +
		" " + shellprefix.Word(self) + ` -test.run '^TestInstalledJoinedCheckerUpgrade$' -- "$@"` + "\n"
	if err := os.WriteFile(worker.Path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	go worker.receive(t.Context(), listener)
	return worker
}

func (w *joinedCheckerWorker) receive(ctx context.Context, listener *net.UnixListener) {
	defer close(w.prompts)
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		input := json.NewDecoder(conn)
		var frame joinedCheckerObservationFrame
		_ = conn.SetReadDeadline(time.Now().Add(joinedCheckerRequestBound))
		if err := input.Decode(&frame); err != nil {
			_ = conn.Close()
			continue
		}
		pid, err := joinedCheckerPeerPID(conn)
		if err != nil {
			_ = conn.Close()
			continue
		}
		frame.Observation.PID = pid
		_ = conn.SetReadDeadline(time.Time{})
		prompt := &joinedCheckerPrompt{
			joinedCheckerObservation: frame.Observation, conn: conn, input: input, authority: frame.joinedCheckerPodAuthority,
		}
		context.AfterFunc(ctx, func() { _ = conn.Close() })
		select {
		case w.prompts <- prompt:
		case <-ctx.Done():
			_ = conn.Close()
			return
		}
	}
}

func joinedCheckerPeerPID(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var identity *unix.Ucred
	var peerErr error
	if err := raw.Control(func(fd uintptr) {
		identity, peerErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if peerErr != nil {
		return 0, peerErr
	}
	if identity.Pid <= 0 {
		return 0, errors.New("the installed worker's PID is not visible to its test driver")
	}
	return int(identity.Pid), nil
}

func (w *joinedCheckerWorker) awaitPrompt(ctx context.Context, role claim.Role) (*joinedCheckerPrompt, error) {
	return w.awaitMatchingPrompt(ctx, func(p *joinedCheckerPrompt) bool { return p.Role == role })
}

func (w *joinedCheckerWorker) extraPromptFor(attempt string, launch uint64, window time.Duration) bool {
	ctx, cancel := context.WithTimeout(w.ctx, window)
	defer cancel()
	prompt, err := w.awaitMatchingPrompt(ctx, func(p *joinedCheckerPrompt) bool {
		return p.Attempt == attempt && (launch == 0 || p.Launch == launch)
	})
	if err != nil {
		return false
	}
	w.pending = append(w.pending, prompt)
	return true
}

func (w *joinedCheckerWorker) awaitMatchingPrompt(ctx context.Context, matches func(*joinedCheckerPrompt) bool) (*joinedCheckerPrompt, error) {
	for i, prompt := range w.pending {
		if matches(prompt) {
			w.pending = append(w.pending[:i], w.pending[i+1:]...)
			return prompt, nil
		}
	}
	for {
		select {
		case prompt, open := <-w.prompts:
			if !open {
				return nil, errors.New("the installed worker listener closed")
			}
			if matches(prompt) {
				return prompt, nil
			}
			w.pending = append(w.pending, prompt)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (w *joinedCheckerWorker) nextPrompt(t *testing.T, role claim.Role) *joinedCheckerPrompt {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	prompt, err := w.awaitPrompt(ctx, role)
	if err != nil {
		t.Fatalf("wait for an installed %s prompt: %v", role, err)
	}
	ticks, running, err := startTicks(prompt.PID)
	if err != nil || !running || ticks != prompt.StartTime {
		t.Fatalf("installed worker PID %d does not name the reported process start %d: ticks=%d running=%t error=%v",
			prompt.PID, prompt.StartTime, ticks, running, err)
	}
	t.Cleanup(func() { _ = prompt.conn.Close() })
	return prompt
}

func (p *joinedCheckerPrompt) call(t *testing.T, command joinedCheckerCommand) joinedCheckerCommandAnswer {
	t.Helper()
	if err := p.conn.SetDeadline(time.Now().Add(joinedCheckerRequestBound)); err != nil {
		t.Fatal(err)
	}
	defer p.conn.SetDeadline(time.Time{})
	if err := json.NewEncoder(p.conn).Encode(command); err != nil {
		t.Fatalf("send command to installed worker %d: %v", p.PID, err)
	}
	var answer joinedCheckerCommandAnswer
	if err := p.input.Decode(&answer); err != nil {
		t.Fatalf("read command answer from installed worker %d: %v", p.PID, err)
	}
	if answer.Error != "" {
		t.Fatalf("installed worker %d: %s", p.PID, answer.Error)
	}
	return answer
}

func (p *joinedCheckerPrompt) endTurn(t *testing.T) {
	t.Helper()
	p.call(t, joinedCheckerCommand{EndTurn: true})
	_ = p.conn.Close()
}

func (p *joinedCheckerPrompt) checkout(t *testing.T, sha string) string {
	t.Helper()
	return p.call(t, joinedCheckerCommand{Checkout: sha}).Head
}

func (p *joinedCheckerPrompt) runDispatchCLI(t *testing.T, cli, dispatchURL string, args ...string) string {
	t.Helper()
	return p.call(t, joinedCheckerCommand{DispatchCLI: cli, DispatchURL: dispatchURL, Args: args}).Output
}

func joinedCheckerWorkerMain() bool {
	address := os.Getenv(joinedCheckerWorkerFlag)
	if address == "" {
		return false
	}
	if err := runJoinedCheckerWorker(address); err != nil {
		fmt.Fprintln(os.Stderr, "installed checker worker:", err)
		os.Exit(1)
	}
	os.Exit(0)
	return true
}

type joinedCheckerRPC struct {
	shimwire.Frame
	err error
}

func runJoinedCheckerWorker(address string) error {
	identity, err := registerJoinedCheckerWorker()
	if err != nil {
		return err
	}
	writer := shimwire.NewWriter(os.Stdout)
	rpc := make(chan joinedCheckerRPC)
	go readJoinedCheckerRPC(rpc)
	var streaming atomic.Bool
	completed := make(chan error, 1)
	for {
		select {
		case err := <-completed:
			if err != nil {
				return err
			}
		case msg := <-rpc:
			if errors.Is(msg.err, io.EOF) {
				return nil
			}
			if msg.err != nil {
				return msg.err
			}
			switch frame := msg.Frame.(type) {
			case shimwire.NegotiateProtocol:
				err = writer.WriteFrame(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				data := fmt.Appendf(nil, `{"isStreaming":%t}`, streaming.Load())
				err = writer.WriteFrame(shimwire.Response{ID: frame.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
			case shimwire.Prompt:
				accepted := streaming.CompareAndSwap(false, true)
				response := shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: accepted}
				if !accepted {
					response.Error, response.Code = "another turn is open", shimwire.CodeSessionBusy
				}
				if err := writer.WriteFrame(response); err != nil {
					return err
				}
				if accepted {
					if err := writer.WriteFrame(shimwire.AgentStart{DeliveryID: frame.DeliveryID}); err != nil {
						return err
					}
				}
				go func() { completed <- holdJoinedCheckerPrompt(address, identity, frame, writer, &streaming, accepted) }()
			case shimwire.Shutdown:
				return nil
			default:
				return fmt.Errorf("unexpected installed worker RPC frame %s", frame.FrameType())
			}
			if err != nil {
				return err
			}
		}
	}
}

func readJoinedCheckerRPC(rpc chan<- joinedCheckerRPC) {
	input := shimwire.NewReader(os.Stdin)
	for {
		line, err := input.ReadLine()
		if err != nil {
			rpc <- joinedCheckerRPC{err: err}
			return
		}
		frame, err := shimwire.Decode(line)
		rpc <- joinedCheckerRPC{Frame: frame, err: err}
		if err != nil {
			return
		}
	}
}

func registerJoinedCheckerWorker() (joinedCheckerObservationFrame, error) {
	var identity joinedCheckerObservationFrame
	workspace, err := os.Getwd()
	if err != nil {
		return identity, err
	}
	session, err := joinedCheckerSession(workspace)
	if err != nil {
		return identity, err
	}
	boot, err := os.ReadFile(os.Getenv("LEGION_BOOT_TOKEN_FILE"))
	if err != nil {
		return identity, fmt.Errorf("read the installed worker boot token file: %w", err)
	}
	contract := api.DaemonAPIVersion()
	if value := os.Getenv(joinedCheckerPluginContract); value != "" {
		contract, err = strconv.Atoi(value)
		if err != nil || contract <= 0 {
			return identity, errors.New("the installed worker's plugin contract must be a positive integer")
		}
	}
	generation, err := strconv.ParseUint(os.Getenv("LEGION_GENERATION"), 10, 64)
	if err != nil || generation == 0 {
		return identity, errors.New("the installed launch has no positive generation")
	}
	identity.Observation = joinedCheckerObservation{
		PID: os.Getpid(), SessionID: session.id, Generation: generation, PluginContract: contract, Workspace: workspace,
	}
	var registered claim.RegisterResponse
	if err := joinedCheckerDaemonPost("/legion/v1/claims/register", contract, claim.RegisterRequest{
		BootToken: strings.TrimSpace(string(boot)), SessionID: session.id, OmpSessionFile: session.path,
		AgentID: session.id, PluginContract: contract,
	}, http.StatusOK, &registered); err != nil {
		return identity, err
	}
	if registered.ClaimToken == "" || registered.Generation != generation || registered.Secret == "" || registered.Role == "" {
		return identity, errors.New("the daemon returned an incomplete worker registration")
	}
	identity.Observation.ClaimID, identity.Observation.Role = registered.ClaimToken, registered.Role
	if err := joinedCheckerDaemonPost("/legion/v1/claims/ready", contract, claim.ReadyRequest{
		ClaimToken: registered.ClaimToken, SessionID: session.id, Secret: registered.Secret, Generation: registered.Generation,
	}, http.StatusNoContent, nil); err != nil {
		return identity, err
	}
	return identity, nil
}

type joinedCheckerSessionFile struct{ id, path string }

func joinedCheckerSession(workspace string) (joinedCheckerSessionFile, error) {
	var session joinedCheckerSessionFile
	for i, arg := range os.Args {
		for _, flag := range []string{"--session-id", "--session", "--resume"} {
			value, joined := strings.CutPrefix(arg, flag+"=")
			if !joined && arg == flag && i+1 < len(os.Args) {
				value = os.Args[i+1]
			}
			if value == "" {
				continue
			}
			if filepath.IsAbs(value) && flag != "--session-id" {
				id, hasSuffix := strings.CutSuffix(filepath.Base(value), ".jsonl")
				if !hasSuffix || uuid.Validate(id) != nil {
					return session, errors.New("the resumed fixture session file has no session ID in its name")
				}
				return joinedCheckerSessionFile{id: id, path: value}, nil
			}
			session.id = value
		}
	}
	if session.id == "" {
		session.id = os.Getenv("LEGION_SESSION_ID")
	}
	if uuid.Validate(session.id) != nil {
		return session, errors.New("the installed worker command did not name its broker-enrolled session")
	}
	dir, err := os.MkdirTemp(os.Getenv(joinedCheckerWorkerDir), "session-")
	if err != nil {
		return session, err
	}
	session.path = filepath.Join(dir, session.id+".jsonl")
	header, err := json.Marshal(map[string]any{"type": "session", "version": 3, "id": session.id, "cwd": workspace})
	if err != nil {
		return session, err
	}
	return session, os.WriteFile(session.path, append(header, '\n'), 0o600)
}

func joinedCheckerDaemonPost(path string, contract int, payload any, want int, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: joinedCheckerRequestBound}
	request, err := http.NewRequest(http.MethodPost, strings.TrimRight(os.Getenv("LEGION_DAEMON_URL"), "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(contract))
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		return fmt.Errorf("installed worker %s = HTTP %d, want %d", path, response.StatusCode, want)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(response.Body).Decode(out)
}

func holdJoinedCheckerPrompt(address string, identity joinedCheckerObservationFrame, frame shimwire.Prompt, writer *shimwire.Writer, streaming *atomic.Bool, accepted bool) error {
	if err := identity.observePodEnrollment(); err != nil {
		return err
	}
	p := &identity.Observation
	p.Text, p.FrameID, p.DeliveryID = frame.Message, frame.ID, frame.DeliveryID
	if frame.TaskLaunch != nil {
		p.TaskLaunch = *frame.TaskLaunch
		_, object, found := strings.Cut(frame.Message, "\n\nTask report identity: ")
		var bound reportTaskIdentity
		if !found || json.NewDecoder(strings.NewReader(object)).Decode(&bound) != nil ||
			bound.Run != p.Attempt || bound.Launch != p.Launch || (bound.Issue != "" && bound.Issue != p.Issue) ||
			bound.ReportWriteRoute != report.DurableWriteRoute || uuid.Validate(bound.BindingID) != nil {
			return errors.New("the installed task prompt has no report binding for its delivered launch")
		}
		p.BindingID = bound.BindingID
	}
	if err := p.observeWorkspace(); err != nil {
		return err
	}
	conn, err := net.DialTimeout("unix", address, joinedCheckerRequestBound)
	if err != nil {
		return err
	}
	defer conn.Close()
	output := json.NewEncoder(conn)
	if err := output.Encode(identity); err != nil || !accepted {
		return err
	}
	input := json.NewDecoder(conn)
	for {
		var command joinedCheckerCommand
		if err := input.Decode(&command); err != nil {
			return err
		}
		if command.EndTurn {
			streaming.Store(false)
			if err := writer.WriteFrame(shimwire.AgentEnd{}); err != nil {
				return err
			}
			if err := writer.WriteFrame(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: shimwire.PromptStatusCompleted}); err != nil {
				return err
			}
			return output.Encode(joinedCheckerCommandAnswer{})
		}
		if err := output.Encode(p.answer(command)); err != nil {
			return err
		}
	}
}

func (p *joinedCheckerObservation) observeWorkspace() error {
	ticks, running, err := startTicks(p.PID)
	if err != nil || !running || ticks == 0 {
		return fmt.Errorf("read installed worker process start for %d: %v", p.PID, err)
	}
	p.StartTime = ticks
	info, err := os.Stat(p.Workspace)
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	p.WorkspaceDevice, p.WorkspaceInode = uint64(stat.Dev), stat.Ino
	if p.TaskLaunch.Launch != 0 {
		p.Head, err = p.git("rev-parse", "--verify", "HEAD")
	}
	return err
}

func (p *joinedCheckerObservation) answer(command joinedCheckerCommand) joinedCheckerCommandAnswer {
	var answer joinedCheckerCommandAnswer
	var err error
	switch {
	case command.Checkout != "":
		answer.Head, err = p.checkoutFromBrief(command.Checkout)
	case filepath.IsAbs(command.DispatchCLI):
		ctx, cancel := context.WithTimeout(context.Background(), joinedCheckerRequestBound)
		defer cancel()
		cmd := exec.CommandContext(ctx, command.DispatchCLI, command.Args...)
		cmd.Dir = p.Workspace
		cmd.Env = append(os.Environ(), "DISPATCH_HOST=", "DISPATCH_SESSION_ID="+p.SessionID, "DISPATCH_URL="+command.DispatchURL)
		var output []byte
		output, err = cmd.Output()
		answer.Output = string(output)
	default:
		err = errors.New("unknown installed worker control command")
	}
	if err != nil {
		answer.Error = err.Error()
	}
	return answer
}

var joinedCheckerRevision = regexp.MustCompile(`(?m)^Use [^\s]+ at revision ([[:xdigit:]]{40})\. Check this joined revision even if your existing workspace is at another commit\. Keep its local work and report the revision you actually checked\.$`)

func (p *joinedCheckerObservation) checkoutFromBrief(want string) (string, error) {
	matches := joinedCheckerRevision.FindAllStringSubmatch(p.Text, -1)
	if len(matches) != 1 || matches[0][1] != want {
		return "", fmt.Errorf("the installed worker prompt does not give exactly one joined checkout instruction at %s", want)
	}
	sha := matches[0][1]
	if _, err := p.git("cat-file", "-e", sha+"^{commit}"); err != nil {
		if _, err := p.git("fetch", "--no-tags", "origin", sha); err != nil {
			return "", err
		}
	}
	if _, err := p.git("switch", "--detach", sha); err != nil {
		return "", err
	}
	return p.git("rev-parse", "--verify", "HEAD")
}

func (p *joinedCheckerObservation) git(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), joinedCheckerRequestBound)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = p.Workspace
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s in %s: %w: %s", args[0], p.Workspace, err, output)
	}
	return strings.TrimSpace(string(output)), nil
}

func (f *joinedCheckerObservationFrame) observePodEnrollment() error {
	f.BrokerURL = os.Getenv(cipherclient.BrokerURLVar)
	f.KeyDir = os.Getenv(cipherclient.KeyDirVar)
	f.SubjectFile = os.Getenv(cipherclient.MachineTokenFileVar)
	if os.Getenv(cipherclient.IdentityVar) != cipherclient.IdentityKubernetes || f.BrokerURL == "" ||
		!filepath.IsAbs(f.KeyDir) || !filepath.IsAbs(f.SubjectFile) {
		return errors.New("the installed worker has no projected broker enrollment")
	}
	key, err := cipherclient.MachineKey(os.Getenv)
	if err != nil {
		return err
	}
	thumbprint, err := ciphertest.Thumbprint(&key.PublicKey)
	if err != nil {
		return err
	}
	enrollment, err := os.ReadFile(filepath.Join(f.KeyDir, "enrollment"))
	if err != nil {
		return fmt.Errorf("read the installed worker's broker enrollment ID: %w", err)
	}
	f.Observation.EnrollmentID = strings.TrimSpace(string(enrollment))
	if f.Observation.EnrollmentID == "" {
		return errors.New("the installed worker's broker enrollment ID is empty")
	}
	f.Observation.EnrollmentKey = thumbprint
	return nil
}

func (p *joinedCheckerPrompt) reportClient(t *testing.T) *http.Client {
	t.Helper()
	root := fmt.Sprintf("/proc/%d/root", p.PID)
	key, err := cipherclient.MachineKey(func(name string) string {
		switch name {
		case cipherclient.IdentityVar:
			return cipherclient.IdentityKubernetes
		case cipherclient.KeyDirVar:
			return filepath.Join(root, p.authority.KeyDir)
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatalf("read the installed role's enrolled key: %v", err)
	}
	thumbprint, err := ciphertest.Thumbprint(&key.PublicKey)
	if err != nil || thumbprint != p.EnrollmentKey {
		t.Fatalf("installed role held broker key %q, want %q (%v)", thumbprint, p.EnrollmentKey, err)
	}
	broker, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(p.authority.BrokerURL), Key: key, Session: p.SessionID,
		Subject:              cipherclient.NewProjectedToken(filepath.Join(root, p.authority.SubjectFile)),
		NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Log: quietLogger(),
	})
	if err != nil {
		t.Fatalf("make the installed role's broker client: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), joinedCheckerRequestBound)
	defer cancel()
	token, err := broker.Token(ctx)
	if err != nil {
		t.Fatalf("trade the installed role's broker enrollment: %v", err)
	}
	if token.TokenType != "DPoP" {
		t.Fatal("the broker did not return an access token bound to the role's proof-of-possession key")
	}
	return &http.Client{
		Timeout: joinedCheckerRequestBound, Transport: cipherclient.NewTokenTransport(broker, http.DefaultTransport),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type joinedCheckerReport struct {
	Key  string
	Body []byte

	client  *http.Client
	runPath string
}

type joinedCheckerReportResponse struct {
	Status int
	Header http.Header
	Body   []byte
	Err    error
}

func (p *joinedCheckerPrompt) prepareReport(t *testing.T, dispatchURL, idempotencyKey string, facts report.Facts) *joinedCheckerReport {
	t.Helper()
	if p.Issue == "" || p.Attempt == "" || p.Launch == 0 || p.BindingID == "" || idempotencyKey == "" {
		t.Fatal("prepare a report for a delivered launch with a stable idempotency key")
	}
	payload, err := json.Marshal(report.Submission{Launch: p.Launch, BindingID: p.BindingID, Facts: facts})
	if err != nil {
		t.Fatal(err)
	}
	client := p.reportClient(t)
	return &joinedCheckerReport{Key: idempotencyKey, Body: payload, client: client,
		runPath: strings.TrimRight(dispatchURL, "/") + "/api/v2/issues/" + url.PathEscape(p.Issue) + "/runs/" + url.PathEscape(p.Attempt)}
}

func (r *joinedCheckerReport) submit(t *testing.T) joinedCheckerReportResponse {
	t.Helper()
	return r.request(t, http.MethodPut, r.runPath+"/reports", r.Body)
}

func (r *joinedCheckerReport) replay(t *testing.T) joinedCheckerReportResponse {
	t.Helper()
	return r.submit(t)
}

func (r *joinedCheckerReport) read(t *testing.T, receiptID string) joinedCheckerReportResponse {
	t.Helper()
	return r.request(t, http.MethodGet, r.runPath+"/reports/"+url.PathEscape(receiptID), nil)
}

func (r *joinedCheckerReport) request(t *testing.T, method, target string, body []byte) joinedCheckerReportResponse {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if method == http.MethodPut {
		request.GetBody = nil
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(dispatch.IdempotencyKeyHeader, r.Key)
	}
	response, err := r.client.Do(request)
	if err != nil {
		return joinedCheckerReportResponse{Err: err}
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return joinedCheckerReportResponse{Status: response.StatusCode, Header: response.Header, Body: answer, Err: err}
}
