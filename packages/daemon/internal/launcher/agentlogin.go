package launcher

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type roleCommand struct {
	Argv           []string
	Env            []string
	Stdout, Stderr io.Writer
}

type roleCommands interface {
	Run(ctx context.Context, command roleCommand) error
	Beside(ctx context.Context, command roleCommand) error
}

type noRoleCommands struct{}

var errNoRoleCommands = errors.New("this launcher cannot yet run a command of its own for a role")

func (noRoleCommands) Run(context.Context, roleCommand) error { return errNoRoleCommands }

func (noRoleCommands) Beside(context.Context, roleCommand) error { return errNoRoleCommands }

func roleCommandsFor(m *manager) roleCommands {
	if commands, ok := any(m).(roleCommands); ok {
		return commands
	}
	return noRoleCommands{}
}

const (
	agentSecretsKeyDirVariable = "AGENT_SECRETS_KEY_DIR"
	agentSecretsTokenDirName   = "agent-secrets-token"
	agentSecretsBinary         = "agent-secrets"
	agentSecretsEnrollmentFile = "enrollment"
	agentSecretsKeygenBound    = 30 * time.Second
	agentSecretsRenewDelay     = 5 * time.Second
	agentSecretsRefusedExit    = 76
)

// AgentLogin is the Dispatch login and the model provider's keys of one run of an agent whose
// program the launcher speaks to itself; a shim gives its worker both today. One value serves one
// run and knows that run's generation. A run of today's way has none, and every method of a login
// that is nil answers as the run that gives none.
//
// Open comes before the program starts. It runs agent-secrets keygen as the role, reads the pod's
// projected token, and answers the environment that the program is started with.
//
// Identity is what the launcher tells the daemon in the child's state, with the pod's token read
// anew. It is nil before Open and in a pod that is not enrolled.
//
// Enroll and Token answer the daemon's two requests while the run goes on. A request that names
// another generation than this run's is refused and changes nothing, so a late answer for an old
// agent never reaches a new one. Enroll writes the enrolment file whole or not at all and keeps
// agent-secrets renew running beside the program.
//
// Close ends what the login started. It comes at the end of the run, on every path, and may come
// again.
type AgentLogin struct {
	generation uint64
	binary     string
	roleKeyDir string
	keyDir     string
	tokenFile  string
	providers  string
	env        []string
	commands   roleCommands
	logf       func(string, ...any)
	after      func(time.Duration) <-chan time.Time

	run   context.Context
	end   context.CancelFunc
	ended sync.WaitGroup

	mu         sync.Mutex
	thumbprint string
	podToken   string
	renewing   bool
}

// NewAgentLogin makes the login of the run that command orders. A start of today's way, which has a
// shim of its own, gets none.
func NewAgentLogin(m *manager, command shimwire.LauncherStart) *AgentLogin {
	if command.Agent == nil {
		return nil
	}
	path := cmp.Or(shimwire.EnvValue(command.Env, "PATH"), os.Getenv("PATH"))
	return &AgentLogin{
		generation: command.Generation,
		binary:     agentSecretsOn(path),
		roleKeyDir: shimwire.EnvValue(command.Env, agentSecretsKeyDirVariable),
		keyDir:     roleKeyDirOf(m.cfg, m.role),
		tokenFile:  podTokenFileOf(m.cfg),
		providers:  command.Agent.ProviderEnvDir,
		env:        command.Env,
		commands:   roleCommandsFor(m),
		logf:       m.logf,
		after:      time.After,
	}
}

func agentSecretsOn(searchPath string) string {
	path, _ := lookpath.On(searchPath, agentSecretsBinary)
	return path
}

func roleKeyDirOf(cfg Config, role string) string {
	if cfg.RolesDir == "" {
		return filepath.Join(cfg.fixedRoot(), RoleAgentSecretsDir)
	}
	return brokerKeysForSlot(cfg.RolesDir, role)
}

func podTokenFileOf(cfg Config) string {
	return filepath.Join(cfg.fixedRoot(), agentSecretsTokenDirName, AgentSecretsTokenFile)
}

// Open answers the environment that the program is started with.
func (l *AgentLogin) Open(ctx context.Context, env []string) ([]string, error) {
	if l == nil {
		return env, nil
	}
	l.run, l.end = context.WithCancel(ctx)
	env, err := l.providerEnv(env)
	if err != nil {
		return nil, err
	}
	if l.roleKeyDir == "" {
		return env, nil
	}
	if err := l.keygen(ctx); err != nil {
		return nil, err
	}
	if _, err := l.readPodToken(); err != nil {
		return nil, err
	}
	return env, nil
}

func (l *AgentLogin) keygen(ctx context.Context) error {
	if l.binary == "" {
		return fmt.Errorf("this pod enrols its agent, and no %s executable is on the role's PATH", agentSecretsBinary)
	}
	bounded, cancel := context.WithTimeout(ctx, agentSecretsKeygenBound)
	defer cancel()
	var printed, said bytes.Buffer
	err := l.commands.Run(bounded, roleCommand{
		Argv:   []string{l.binary, shimwire.AgentSecretsKeygen, "--out", l.roleKeyDir},
		Env:    l.env,
		Stdout: &printed,
		Stderr: &said,
	})
	if err != nil {
		return fmt.Errorf("agent-secrets keygen --out %s: %w: %s", l.roleKeyDir, err, strings.TrimSpace(said.String()))
	}
	thumbprint := strings.TrimSpace(printed.String())
	if thumbprint == "" {
		return fmt.Errorf("agent-secrets keygen --out %s printed no thumbprint", l.roleKeyDir)
	}
	l.mu.Lock()
	l.thumbprint = thumbprint
	l.mu.Unlock()
	l.say("launcher: agent-secrets: key %s generated in %s", thumbprint, l.roleKeyDir)
	return nil
}

func (l *AgentLogin) readPodToken() (string, error) {
	token, err := os.ReadFile(l.tokenFile)
	if err != nil {
		return "", fmt.Errorf("agent-secrets: read the projected token %s: %w", l.tokenFile, err)
	}
	l.mu.Lock()
	l.podToken = strings.TrimSpace(string(token))
	held := l.podToken
	l.mu.Unlock()
	return held, nil
}

// Identity is the login that the child's state carries.
func (l *AgentLogin) Identity() *shimwire.AgentSecretsHello {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	thumbprint := l.thumbprint
	l.mu.Unlock()
	if thumbprint == "" {
		return nil
	}
	token, err := l.readPodToken()
	if err != nil {
		l.say("launcher: agent-secrets: %v; the state carries the token last read", err)
		l.mu.Lock()
		token = l.podToken
		l.mu.Unlock()
	}
	return &shimwire.AgentSecretsHello{Thumbprint: thumbprint, PodToken: token}
}

// Enroll writes the enrolment the daemon made and keeps its lease alive.
func (l *AgentLogin) Enroll(request shimwire.AgentSecretsEnrollment) shimwire.AgentSecretsEnrollmentResult {
	refuse := func(err error) shimwire.AgentSecretsEnrollmentResult {
		l.say("launcher: agent-secrets: enrollment %s refused: %v", request.EnrollmentID, err)
		return shimwire.AgentSecretsEnrollmentResult{ID: request.ID, Error: err.Error()}
	}
	if err := l.refusal(request.Generation); err != nil {
		return refuse(err)
	}
	if err := writeAgentSecretsEnrollment(l.keyDir, request.EnrollmentID); err != nil {
		return refuse(err)
	}
	l.say("launcher: agent-secrets: enrolled as %s", request.EnrollmentID)
	l.startRenewer(request.EnrollmentID)
	return shimwire.AgentSecretsEnrollmentResult{ID: request.ID, OK: true}
}

// Token answers the pod's projected token, read anew.
func (l *AgentLogin) Token(request shimwire.AgentSecretsToken) shimwire.AgentSecretsTokenResult {
	refuse := func(err error) shimwire.AgentSecretsTokenResult {
		l.say("launcher: agent-secrets: token request refused: %v", err)
		return shimwire.AgentSecretsTokenResult{ID: request.ID, Error: err.Error()}
	}
	if err := l.refusal(request.Generation); err != nil {
		return refuse(err)
	}
	token, err := l.readPodToken()
	if err != nil {
		return refuse(err)
	}
	return shimwire.AgentSecretsTokenResult{ID: request.ID, OK: true, PodToken: token}
}

// Close ends what the login started.
func (l *AgentLogin) Close() {
	if l == nil {
		return
	}
	if l.end != nil {
		l.end()
	}
	l.ended.Wait()
}

var errNoAgentLogin = errors.New("this run has no login of the launcher's own")

var errNoPodEnrollment = errors.New("this pod holds no agent-secrets key directory, so its launcher enrols nothing")

func (l *AgentLogin) say(format string, args ...any) {
	if l == nil || l.logf == nil {
		return
	}
	l.logf(format, args...)
}

func (l *AgentLogin) refusal(generation uint64) error {
	switch {
	case l == nil:
		return errNoAgentLogin
	case generation != l.generation:
		return fmt.Errorf("this launcher runs generation %d, and the request names generation %d", l.generation, generation)
	case l.roleKeyDir == "":
		return errNoPodEnrollment
	}
	return nil
}

func writeAgentSecretsEnrollment(dir, id string) error {
	written := filepath.Join(dir, agentSecretsEnrollmentFile)
	temporary, err := os.CreateTemp(dir, agentSecretsEnrollmentFile+".*.tmp")
	if err != nil {
		return fmt.Errorf("write %s: %w", written, err)
	}
	name := temporary.Name()
	_, writeErr := temporary.WriteString(id + "\n")
	closeErr := temporary.Close()
	if err := errors.Join(writeErr, closeErr, os.Chmod(name, 0o600)); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("write %s: %w", written, err)
	}
	if err := os.Rename(name, written); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("write %s: %w", written, err)
	}
	return nil
}

func (l *AgentLogin) startRenewer(enrollmentID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.renewing || l.run == nil {
		return
	}
	l.renewing = true
	l.ended.Add(1)
	go func() {
		defer l.ended.Done()
		for l.run.Err() == nil {
			err := l.commands.Beside(l.run, roleCommand{
				Argv: []string{l.binary, shimwire.AgentSecretsRenew, "--pod-token-file", l.tokenFile},
				Env:  l.env,
			})
			switch {
			case l.run.Err() != nil:
				return
			case procgroup.Ended(err).ExitedWith(agentSecretsRefusedExit):
				l.say("launcher: agent-secrets: the renewer of enrollment %s was permanently refused (exit %d); its own lines above say why, and it is not started again",
					enrollmentID, agentSecretsRefusedExit)
				return
			}
			l.say("launcher: agent-secrets: the renewer of enrollment %s ended (%v); starting it again in %s", enrollmentID, err, agentSecretsRenewDelay)
			select {
			case <-l.after(agentSecretsRenewDelay):
			case <-l.run.Done():
				return
			}
		}
	}()
}

func (l *AgentLogin) providerEnv(env []string) ([]string, error) {
	if l.providers == "" {
		return env, nil
	}
	keys, err := shim.ReadProviderEnv(l.providers, func(name string) (string, bool) {
		for _, set := range env {
			if value, ok := strings.CutPrefix(set, name+"="); ok {
				return value, true
			}
		}
		return "", false
	})
	if err != nil {
		return nil, err
	}
	return append(slices.Clone(env), keys...), nil
}

func (m *manager) agentSecretsEnrollment(request shimwire.AgentSecretsEnrollment) shimwire.AgentSecretsEnrollmentResult {
	if err := request.Validate(); err != nil {
		return shimwire.AgentSecretsEnrollmentResult{ID: request.ID, Error: err.Error()}
	}
	return m.runLogin().Enroll(request)
}

func (m *manager) agentSecretsToken(request shimwire.AgentSecretsToken) shimwire.AgentSecretsTokenResult {
	if err := request.Validate(); err != nil {
		return shimwire.AgentSecretsTokenResult{ID: request.ID, Error: err.Error()}
	}
	return m.runLogin().Token(request)
}

func (m *manager) runLogin() *AgentLogin {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.child == nil {
		return nil
	}
	return m.child.login
}
