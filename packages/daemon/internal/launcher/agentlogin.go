package launcher

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"golang.org/x/sys/unix"
)

type roleCommands interface {
	Run(ctx context.Context, command roleCommand) error
	Beside(ctx context.Context, command roleCommand) error
}

const (
	agentSecretsKeyDirVariable  = "AGENT_SECRETS_KEY_DIR"
	agentSecretsTokenDirName    = "agent-secrets-token"
	agentSecretsExchangeDirName = "agent-secrets-exchange"
	agentSecretsBinary          = "agent-secrets"
	agentSecretsEnrollmentFile  = "enrollment"
	dispatchURLVariable         = "DISPATCH_URL"
	besideKeyBytes              = 64 * 1024
	agentSecretsKeygenBound     = 30 * time.Second
	agentSecretsRenewDelay      = 5 * time.Second
	agentSecretsRefusedExit     = 76
)

type loginState int

const (
	loginNew loginState = iota
	loginOpen
	loginClosed
)

// AgentLogin is the Dispatch login and the model provider's keys of one run of an agent whose
// program the launcher speaks to itself; a shim gives its worker both today. One value serves one
// run and knows that run's generation. A run of today's way has none, and every method of a login
// that is nil answers as the run that gives none.
//
// In a tmux pane there is no pod to enrol. The launcher makes the key of the run itself, and the state
// carries its thumbprint alone (ProcessKey).
//
// Open comes before the program starts. It writes the addresses that the launcher sends the run's
// reports with (dispatchLogin), runs agent-secrets keygen as the role, reads the pod's projected token,
// and answers the environment that the program is started with.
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
// again. It returns when every command the login started has ended. Open is called once, before
// the program starts; the caller hands the login out only after Open answers, and Enroll, Token,
// Identity and Close may run at the same time from then on.
type AgentLogin struct {
	generation uint64
	binary     string
	roleKeyDir string
	ownKeyFile string
	keyDir     string
	tokenFile  string
	login      dispatchLogin
	providers  string
	env        []string
	commands   roleCommands
	logf       func(string, ...any)
	after      func(time.Duration) <-chan time.Time

	ended sync.WaitGroup

	mu         sync.Mutex
	state      loginState
	run        context.Context
	end        context.CancelFunc
	enrollment string
	endRenewal context.CancelFunc
	thumbprint string
	ownKey     string
	podToken   string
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
		ownKeyFile: shimwire.EnvValue(command.Env, shimwire.ProcessKeyFileVariable),
		keyDir:     roleKeyDirHere(m.cfg, m.role),
		tokenFile:  podTokenFileOf(m.cfg),
		login: dispatchLogin{
			Dispatch:     shimwire.EnvValue(command.Env, dispatchURLVariable),
			AgentSecrets: shimwire.EnvValue(command.Env, cipherclient.BrokerURLVar),
		},
		providers: command.Agent.ProviderEnvDir,
		commands:  m,
		logf:      m.logf,
		after:     time.After,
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

func roleKeyDirHere(cfg Config, role string) string {
	return onRealRoot(cmp.Or(cfg.RolesDir, cfg.fixedRoot()), roleKeyDirOf(cfg, role))
}

// podTokenFileOf is the file the login reads as the pod's projected token: a pod's projected token
// under the fixed root, and in an actor the actor token for Cipher's audience, which the actor's
// launcher keeps fresh under its roles directory (poolLink.startCipherToken).
func podTokenFileOf(cfg Config) string {
	if cfg.Actor && cfg.RolesDir != "" {
		return filepath.Join(cfg.RolesDir, CipherTokenDirName, AgentSecretsTokenFile)
	}
	return filepath.Join(cfg.fixedRoot(), agentSecretsTokenDirName, AgentSecretsTokenFile)
}

func exchangeTokenFileOf(cfg Config) string {
	exchange := filepath.Join(cfg.fixedRoot(), agentSecretsExchangeDirName, AgentSecretsExchangeFile)
	if _, err := os.Stat(exchange); errors.Is(err, os.ErrNotExist) {
		return podTokenFileOf(cfg)
	}
	return exchange
}

// Open answers the environment that the program is started with.
func (l *AgentLogin) Open(ctx context.Context, env []string) ([]string, error) {
	if l == nil {
		return env, nil
	}
	run, err := l.opening(ctx, env)
	if err != nil {
		return nil, err
	}
	defer l.ended.Done()
	program, err := l.providerEnv(env)
	if err != nil {
		return nil, err
	}
	if l.ownKeyFile != "" {
		if err := l.makeOwnKey(); err != nil {
			return nil, err
		}
	}
	if l.roleKeyDir != "" {
		if err := l.writeDispatchLogin(); err != nil {
			return nil, err
		}
		if err := l.keygen(run); err != nil {
			return nil, err
		}
		if _, err := l.readPodToken(); err != nil {
			return nil, err
		}
	}
	if err := run.Err(); err != nil {
		return nil, fmt.Errorf("the login of this run ended before its program started: %w", err)
	}
	return program, nil
}

func (l *AgentLogin) opening(ctx context.Context, env []string) (context.Context, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.state != loginNew {
		return nil, errLoginOpened
	}
	l.state = loginOpen
	l.run, l.end = context.WithCancel(ctx)
	l.env = env
	l.ended.Add(1)
	return l.run, nil
}

func (l *AgentLogin) writeDispatchLogin() error {
	l.login.Made = time.Now().UTC().Truncate(time.Millisecond) // As the saved_at of a report has it.
	login, err := json.Marshal(l.login)
	if err != nil {
		return err
	}
	return writeBesideKey(l.keyDir, dispatchLoginFile, string(login))
}

func (l *AgentLogin) makeOwnKey() error {
	key, thumbprint, err := cipher.NewPaneKey()
	if err != nil {
		return err
	}
	if err := writeBesideKey(filepath.Dir(l.ownKeyFile), filepath.Base(l.ownKeyFile), strings.TrimSpace(string(key))); err != nil {
		return err
	}
	l.mu.Lock()
	l.ownKey = thumbprint
	l.mu.Unlock()
	return nil
}

// ProcessKey is the thumbprint of the key that Open made for the run of a pane, or "".
func (l *AgentLogin) ProcessKey() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ownKey
}

func (l *AgentLogin) keygen(ctx context.Context) error {
	if l.binary == "" {
		return fmt.Errorf("this pod enrols its agent, and no %s executable is on the role's PATH", agentSecretsBinary)
	}
	bounded, cancel := context.WithTimeout(ctx, agentSecretsKeygenBound)
	defer cancel()
	var printed, said bytes.Buffer
	err := l.commands.Run(bounded, roleCommand{
		Argv:       []string{l.binary, shimwire.AgentSecretsKeygen, "--out", l.roleKeyDir},
		Env:        l.env,
		Generation: l.generation,
		Stdout:     &printed,
		Stderr:     &said,
	})
	if err != nil {
		l.say("launcher: agent-secrets: keygen --out %s failed: %v; it wrote %d bytes of its own, which the launcher does not repeat",
			l.roleKeyDir, err, said.Len())
		return fmt.Errorf("agent-secrets keygen --out %s: %w", l.roleKeyDir, err)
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
	if err := l.enrol(request.EnrollmentID, request.Generation); err != nil {
		l.say("launcher: agent-secrets: enrollment %s refused: %v", request.EnrollmentID, err)
		return shimwire.AgentSecretsEnrollmentResult{ID: request.ID, Error: err.Error()}
	}
	l.say("launcher: agent-secrets: enrolled as %s", request.EnrollmentID)
	return shimwire.AgentSecretsEnrollmentResult{ID: request.ID, OK: true}
}

func (l *AgentLogin) enrol(enrollmentID string, generation uint64) error {
	if l == nil {
		return errNoAgentLogin
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.held(generation); err != nil {
		return err
	}
	if err := writeBesideKey(l.keyDir, agentSecretsEnrollmentFile, enrollmentID); err != nil {
		return err
	}
	if l.enrollment == enrollmentID {
		return nil
	}
	if l.endRenewal != nil {
		l.endRenewal()
	}
	renewal, end := context.WithCancel(l.run)
	l.enrollment, l.endRenewal = enrollmentID, end
	l.ended.Add(1)
	go l.renew(renewal, enrollmentID)
	return nil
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
	l.mu.Lock()
	l.state = loginClosed
	end, endRenewal := l.end, l.endRenewal
	l.endRenewal = nil
	l.mu.Unlock()
	if endRenewal != nil {
		endRenewal()
	}
	if end != nil {
		end()
	}
	l.ended.Wait()
}

var errNoAgentLogin = errors.New("this run has no login of the launcher's own")

var errLoginOpened = errors.New("the login of this run is open already, or its run has ended")

var errLoginNotOpen = errors.New("the login of this run is not open yet: its program has not started")

var errLoginClosed = errors.New("the login of this run has ended")

var errNoPodEnrollment = errors.New("this pod holds no agent-secrets key directory, so its launcher enrols nothing")

func (l *AgentLogin) say(format string, args ...any) {
	if l == nil || l.logf == nil {
		return
	}
	l.logf(format, args...)
}

func (l *AgentLogin) refusal(generation uint64) error {
	if l == nil {
		return errNoAgentLogin
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held(generation)
}

func (l *AgentLogin) held(generation uint64) error {
	switch {
	case generation != l.generation:
		return fmt.Errorf("this launcher runs generation %d, and the request names generation %d", l.generation, generation)
	case l.state == loginNew:
		return errLoginNotOpen
	case l.state == loginClosed:
		return errLoginClosed
	case l.roleKeyDir == "":
		return errNoPodEnrollment
	}
	return nil
}

func readBesideKey(dir, file string) ([]byte, error) {
	directory, err := rolefile.OpenDir(dir)
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	opened, err := rolefile.OpenRegular(int(directory.Fd()), file, filepath.Join(dir, file), unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer opened.Close()
	return rolefile.ReadBounded(opened, opened.Name(), besideKeyBytes)
}

func writeBesideKey(dir, file, content string) error {
	written := filepath.Join(dir, file)
	directory, err := rolefile.OpenDir(dir)
	if err != nil {
		return fmt.Errorf("write %s: %w", written, err)
	}
	defer directory.Close()
	dirfd := int(directory.Fd())
	temporary, err := rolefile.CreateTemp(dirfd, dir, file+".tmp.")
	if err != nil {
		return fmt.Errorf("write %s: %w", written, err)
	}
	name := filepath.Base(temporary.Name())
	_, writeErr := temporary.WriteString(content + "\n")
	closeErr := temporary.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = rolefile.Unlinkat(dirfd, name, 0)
		return fmt.Errorf("write %s: %w", written, err)
	}
	if err := unix.Renameat(dirfd, name, dirfd, file); err != nil {
		_ = rolefile.Unlinkat(dirfd, name, 0)
		return fmt.Errorf("write %s: %w", written, &os.LinkError{Op: "rename", Old: temporary.Name(), New: written, Err: err})
	}
	return nil
}

func (l *AgentLogin) renew(ctx context.Context, enrollmentID string) {
	defer l.ended.Done()
	for ctx.Err() == nil {
		err := l.commands.Beside(ctx, roleCommand{
			Argv:       []string{l.binary, shimwire.AgentSecretsRenew, "--pod-token-file", l.tokenFile},
			Env:        l.env,
			Generation: l.generation,
		})
		if exit, ended := commandEnded(err); ended && exit.Code == agentSecretsRefusedExit {
			l.say("launcher: agent-secrets: the renewer of enrollment %s was permanently refused (exit %d); its own lines above say why, and the daemon sends that enrollment again only as the one this run holds, which has a renewer no more",
				enrollmentID, agentSecretsRefusedExit)
			return
		}
		if ctx.Err() != nil {
			return
		}
		l.say("launcher: agent-secrets: the renewer of enrollment %s ended (%v); starting it again in %s", enrollmentID, err, agentSecretsRenewDelay)
		select {
		case <-l.after(agentSecretsRenewDelay):
		case <-ctx.Done():
			return
		}
	}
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
