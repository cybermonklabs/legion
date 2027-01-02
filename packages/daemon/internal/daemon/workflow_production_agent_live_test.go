//go:build e2e

package daemon

import (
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
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

const workflowProductionModelWait = 90 * time.Second

var setWorkflowProductionParentDeathSignal func(*exec.Cmd)
var workflowProductionPeerPID func(net.Conn) int

type workflowProductionAgent struct {
	pid        int
	startTicks uint64
	command    *exec.Cmd
	input      io.WriteCloser
	server     *http.Server
	exited     chan struct{}
	waitErr    error
	stopOnce   sync.Once

	start         composedWorkerStart
	ready         chan int
	factsReady    chan struct{}
	authored      chan report.Facts
	mu            sync.Mutex
	participant   int
	facts         report.Facts
	holdAfter     bool
	reportWritten bool
}

func workflowProductionBrokerEnvironment() []string {
	var result []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "HOME", "PATH", "TMPDIR", "LANG", "TERM", "USER", "POD_UID", "OMP_SESSION_ID", "ENVOY_SESSION_ID",
			"GOOGLE_APPLICATION_CREDENTIALS", "WORKFLOW_PRODUCTION_GATEWAY_SECRET",
			liveOmpPathEnv, rigModelBaseEnv, rigModelIDEnv,
			"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy",
			"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS":
			result = append(result, entry)
		default:
			if strings.HasPrefix(name, "AGENT_SECRETS_") || strings.HasPrefix(name, "XDG_") || strings.HasPrefix(name, "CIPHER_") {
				result = append(result, entry)
			}
		}
	}
	return result
}

func productionAgentAlive(start composedWorkerStart) bool {
	if start.AgentPID <= 1 || start.AgentStartTicks == 0 {
		return false
	}
	ticks, running, err := startTicks(start.AgentPID)
	return err == nil && running && ticks == start.AgentStartTicks
}

func startWorkflowProductionAgent(t *testing.T, setup composedWorkerInput, start composedWorkerStart, assignment ...string) (*workflowProductionAgent, error) {
	t.Helper()
	if setup.ProductionRoot == "" {
		return nil, nil
	}
	if setWorkflowProductionParentDeathSignal == nil || workflowProductionPeerPID == nil {
		return nil, errors.New("production gateway workers require Linux process lifetime tracking")
	}
	if !filepath.IsAbs(setup.ProductionRoot) || len(assignment) != 1 || assignment[0] == "" || start.BindingID == "" || start.Task == "" {
		return nil, errors.New("the production agent needs an absolute checkout and the original bound task delivery")
	}
	setting := func(name string) string {
		value, _ := envValue(setup.ProductionEnv, name)
		return value
	}
	secret := setting("WORKFLOW_PRODUCTION_GATEWAY_SECRET")
	if secret == "" || strings.HasPrefix(secret, "-") || strings.ContainsAny(secret, "= \t\r\n") {
		return nil, errors.New("WORKFLOW_PRODUCTION_GATEWAY_SECRET must name one broker secret")
	}
	base, err := url.Parse(setting(rigModelBaseEnv))
	if err != nil || base.User != nil || base.Host == "" || base.Scheme != "https" || base.RawQuery != "" || base.Fragment != "" {
		return nil, fmt.Errorf("%s must name the model gateway URL", rigModelBaseEnv)
	}
	omp := setting(liveOmpPathEnv)
	if !filepath.IsAbs(omp) {
		return nil, fmt.Errorf("%s must name the absolute path to Oh My Pi", liveOmpPathEnv)
	}
	model := strings.TrimPrefix(setting(rigModelIDEnv), "anthropic/")
	if model == "" {
		model = rigModelDefault
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		return nil, errors.New("the production agent needs bun on PATH")
	}
	broker, err := exec.LookPath("agent-secrets")
	if err != nil {
		return nil, errors.New("the production agent needs agent-secrets on PATH")
	}
	home := testtmp.Dir(t, "agent.sock")
	agentConfig := filepath.Join(home, ".omp", "agent")
	if err := os.MkdirAll(agentConfig, 0o700); err != nil {
		return nil, err
	}
	profile := fmt.Sprintf(`providers:
  workflow-gateway:
    baseUrl: %q
    api: anthropic-messages
    apiKey: ANTHROPIC_API_KEY
    models:
      - id: %q
        name: %q
        input: [text]
        contextWindow: 200000
        maxTokens: 8192
`, strings.TrimRight(base.String(), "/"), model, model)
	if err := os.WriteFile(filepath.Join(agentConfig, "models.yml"), []byte(profile), 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(agentConfig, "config.yml"), []byte("startup:\n  setupWizard: false\n"), 0o600); err != nil {
		return nil, err
	}
	socket := filepath.Join(home, "agent.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	defer func() {
		if listener != nil {
			_ = listener.Close()
		}
	}()
	extension := filepath.Join(setup.ProductionRoot, "scripts", "e2e", "lib", "workflow-production-agent.ts")
	command := exec.Command(broker, secret+"=ANTHROPIC_API_KEY", "--reason",
		"INFRA-3570: run the composed workflow's real agent through the model gateway", "--wait", "30s", "--",
		bun, extension, omp, home, socket, "workflow-gateway/"+model)
	command.Dir, command.Env = setup.ProductionRoot, setup.ProductionEnv
	setWorkflowProductionParentDeathSignal(command)
	input, err := command.StdinPipe()
	if err != nil {
		return nil, err
	}
	a := &workflowProductionAgent{
		command: command, input: input, start: start, exited: make(chan struct{}), ready: make(chan int, 1),
		factsReady: make(chan struct{}), authored: make(chan report.Facts, 1),
	}
	began := make(chan error, 1)
	go func() {
		goruntime.LockOSThread()
		defer goruntime.UnlockOSThread()
		err := command.Start()
		began <- err
		if err == nil {
			a.waitErr = command.Wait()
		}
		close(a.exited)
	}()
	if err := <-began; err != nil {
		_ = input.Close()
		return nil, errors.New("could not start the production agent through agent-secrets")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /receive", a.receiveWork)
	mux.HandleFunc("POST /report", a.receiveReport)
	a.server = &http.Server{
		Handler: mux, ReadHeaderTimeout: 5 * time.Second,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, workflowAgentPIDKey{}, workflowProductionPeerPID(conn))
		},
	}
	go func(open net.Listener) { _ = a.server.Serve(open) }(listener)
	listener = nil
	t.Cleanup(a.stop)
	message := fmt.Sprintf("You hold task %q of %s under binding %s on attempt %s, launch %d. "+
		"The canonical task assignment follows. Use only the tools of this workflow fixture. "+
		"First call workflow_receive with that task and binding. Its response supplies the facts for a controlled report. "+
		"Then call workflow_report on the same binding, passing those facts as JSON text.\n\n%s",
		start.Task, start.Issue, start.BindingID, start.Attempt, start.Launch, assignment[0])
	ctx, cancel := context.WithTimeout(t.Context(), workflowProductionModelWait)
	defer cancel()
	sent := make(chan error, 1)
	go func() {
		sent <- json.NewEncoder(input).Encode(map[string]string{"type": "prompt", "id": "workflow-assignment", "message": message})
	}()
	select {
	case err := <-sent:
		if err != nil {
			a.stop()
			return nil, errors.New("could not give the production agent its bound assignment")
		}
	case <-a.exited:
		return nil, a.earlyExit("receiving")
	case <-ctx.Done():
		a.stop()
		return nil, errors.New("the production agent did not take the assignment input within the wait")
	}
	select {
	case pid := <-a.ready:
		ticks, running, err := startTicks(pid)
		if err != nil || !running || ticks == 0 {
			a.stop()
			return nil, errors.New("the agent process which received the bound assignment is not running")
		}
		a.pid, a.startTicks = pid, ticks
		return a, nil
	case <-a.exited:
		return nil, a.earlyExit("receiving")
	case <-ctx.Done():
		a.stop()
		return nil, errors.New("the production agent did not acknowledge its bound assignment within the wait")
	}
}

func (a *workflowProductionAgent) earlyExit(stage string) error {
	var exit *exec.ExitError
	if errors.As(a.waitErr, &exit) {
		return fmt.Errorf("the production agent exited while %s work (exit %d)", stage, exit.ExitCode())
	}
	return fmt.Errorf("the production agent exited while %s work", stage)
}

func (a *workflowProductionAgent) stop() {
	if a == nil {
		return
	}
	a.stopOnce.Do(func() {
		_ = a.input.Close()
		_ = a.server.Close()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-a.exited:
		case <-timer.C:
			_ = a.command.Process.Kill()
			<-a.exited
		}
	})
}

func (a *workflowProductionAgent) author(t *testing.T, input composedWorkerReportInput) (report.Facts, error) {
	t.Helper()
	if a == nil {
		return input.Facts, nil
	}
	a.mu.Lock()
	select {
	case <-a.factsReady:
		a.mu.Unlock()
		return report.Facts{}, errors.New("the production agent already received a report request for this assignment")
	default:
	}
	a.facts, a.holdAfter = input.Facts, input.WaitForStop
	close(a.factsReady)
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), workflowProductionModelWait)
	defer cancel()
	select {
	case facts := <-a.authored:
		return facts, nil
	case <-a.exited:
		return report.Facts{}, a.earlyExit("reporting")
	case <-ctx.Done():
		return report.Facts{}, errors.New("the production agent did not submit a report for the bound assignment within the wait")
	}
}

type workflowProductionAgentCall struct {
	Task      string `json:"task"`
	BindingID string `json:"binding_id"`
	FactsJSON string `json:"facts_json"`
}

type workflowAgentPIDKey struct{}

func workflowAgentPID(r *http.Request) int {
	pid, _ := r.Context().Value(workflowAgentPIDKey{}).(int)
	return pid
}

func readWorkflowAgentJSON(reader io.Reader, dest any) bool {
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	var trailing json.RawMessage
	return decoder.Decode(dest) == nil && errors.Is(decoder.Decode(&trailing), io.EOF)
}

func (a *workflowProductionAgent) receiveWork(w http.ResponseWriter, r *http.Request) {
	var call workflowProductionAgentCall
	pid := workflowAgentPID(r)
	if !readWorkflowAgentJSON(http.MaxBytesReader(w, r.Body, 64<<10), &call) ||
		pid <= 1 || call.Task != a.start.Task || call.BindingID != a.start.BindingID {
		http.Error(w, "This is not the launch's task and binding.", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	if a.participant == 0 {
		a.participant = pid
		a.ready <- pid
	}
	participant := a.participant
	a.mu.Unlock()
	if pid != participant {
		http.Error(w, "The bound task already belongs to another process.", http.StatusConflict)
		return
	}
	select {
	case <-a.factsReady:
		_ = json.NewEncoder(w).Encode(a.facts)
	case <-r.Context().Done():
	}
}

func (a *workflowProductionAgent) receiveReport(w http.ResponseWriter, r *http.Request) {
	var call workflowProductionAgentCall
	var facts report.Facts
	pid := workflowAgentPID(r)
	if !readWorkflowAgentJSON(http.MaxBytesReader(w, r.Body, 64<<10), &call) ||
		call.BindingID != a.start.BindingID || !readWorkflowAgentJSON(strings.NewReader(call.FactsJSON), &facts) {
		http.Error(w, "Use this launch's binding and submit only the report facts as JSON text.", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	select {
	case <-a.factsReady:
	default:
		a.mu.Unlock()
		http.Error(w, "Receive the assignment before reporting it.", http.StatusConflict)
		return
	}
	if pid <= 1 || pid != a.participant || !facts.SameAs(a.facts) || a.reportWritten {
		a.mu.Unlock()
		http.Error(w, "The report must preserve the facts returned for this assignment and can be submitted once.", http.StatusConflict)
		return
	}
	a.reportWritten = true
	hold := a.holdAfter
	a.mu.Unlock()
	a.authored <- facts
	if hold {
		<-r.Context().Done()
		return
	}
	_, _ = io.WriteString(w, "The report was saved for this launch. End the turn.")
}
