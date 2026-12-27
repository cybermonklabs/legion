package codexacp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/acpbridge"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const claimFileEnv = "LEGION_CODEX_CLAIM_FILE"

// AdapterVariable names codex-acp's entry, which Node runs. No launch of today sets it.
const AdapterVariable = "LEGION_CODEX_ACP_ADAPTER"

// Program is Codex, for the bridge that runs an agent program through ACP.
type Program struct{}

// Open readies the launch that env describes, as runtime.CodexInstall's start script leaves it. It keeps the claim's
// secret in a private directory that the agent's shell cannot read, prepares the thread, and registers the role. dir is
// where a new conversation opens. One that goes on opens where its last turn ran.
func (Program) Open(ctx context.Context, env []string, dir string) (acpbridge.Launch, error) {
	launch, err := open(ctx, env, dir, nil, prepareTimeout)
	if err != nil {
		return nil, err
	}
	return launch, nil
}

// Launch is a registered Codex agent that waits for its adapter.
type Launch struct {
	env     []string
	dir     string
	session acp.SessionId
	adapter string
	conn    *acpclient.Conn

	prepared *Prepared
	private  string
	commands string
}

func open(ctx context.Context, env []string, dir string, start func(context.Context) (io.ReadWriteCloser, error), registerLimit time.Duration) (launch *Launch, err error) {
	bun, entry := shimwire.EnvValue(env, runtime.CodexBunVariable), shimwire.EnvValue(env, runtime.CodexRoleEntryVariable)
	marketplace, adapter := shimwire.EnvValue(env, runtime.CodexMarketplaceVariable), shimwire.EnvValue(env, AdapterVariable)
	for name, path := range map[string]string{
		runtime.CodexBunVariable: bun, runtime.CodexRoleEntryVariable: entry,
		runtime.CodexMarketplaceVariable: marketplace, AdapterVariable: adapter,
	} {
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("a Codex launch needs an absolute path in %s", name)
		}
	}
	private, err := os.MkdirTemp(shimwire.EnvValue(env, "TMPDIR"), "legion-codex-")
	if err != nil {
		return nil, fmt.Errorf("create the launch's private directory: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(private))
		}
	}()
	env = append(shimwire.WithoutEnv(env, claimFileEnv, "LEGION_CODEX_QUEUE_REMOTE", "AGENT_SESSION_OMP_ID"),
		claimFileEnv+"="+filepath.Join(private, "claim.json"))
	if _, err := runtime.CodexShellPolicy(shimwire.EnvValue(env, runtime.CodexHomeVariable), dir, private,
		shimwire.EnvValue(env, "LEGION_BOOT_TOKEN_FILE"), shimwire.EnvValue(env, runtime.CodexShellGatewayVariable)); err != nil {
		return nil, fmt.Errorf("protect the Codex worker's shell: %w", err)
	}
	cfg := Config{
		Codex: shimwire.EnvValue(env, runtime.CodexBinaryVariable), Env: env, Dir: dir,
		ThreadFile:       shimwire.EnvValue(env, runtime.CodexThreadFileVariable),
		ResumeMarker:     shimwire.EnvValue(env, runtime.CodexResumeMarkerVariable),
		ResumeThreadID:   shimwire.EnvValue(env, runtime.CodexResumeIDVariable),
		ResumeTranscript: shimwire.EnvValue(env, runtime.CodexResumeFileVariable),
		Marketplace:      marketplace, Title: title(env), start: start,
	}
	prepared, err := Prepare(ctx, cfg)
	if err != nil {
		return nil, err
	}
	env = shimwire.WithoutEnv(env, launchLockFDEnv)
	registering, cancel := context.WithTimeout(ctx, registerLimit)
	defer cancel()
	register := exec.CommandContext(registering, bun, runtime.CodexRoleArgs(entry, "register")...)
	register.WaitDelay = nativeStopGrace
	register.Env, register.Dir, register.Stderr = env, prepared.Dir, os.Stderr
	if err := register.Run(); err != nil {
		return nil, errors.Join(fmt.Errorf("register the Codex role: %w", err), context.Cause(registering), prepared.Close())
	}
	return &Launch{
		env: AdapterEnv(env, cfg.Codex), dir: prepared.Dir, session: acp.SessionId(prepared.ThreadID), adapter: adapter,
		prepared: prepared, private: private, commands: cfg.ThreadFile + ".given-commands",
	}, nil
}

func title(env []string) string {
	role := shimwire.EnvValue(env, "LEGION_ROLE")
	if role == "" {
		return "Legion"
	}
	return strings.ToUpper(role[:1]) + role[1:] + " of " +
		cmp.Or(shimwire.EnvValue(env, "LEGION_ISSUE"), shimwire.EnvValue(env, "LEGION_PROJECT"))
}

// Adapter is codex-acp, which starts Codex itself. It inherits the claim's launch lock. Codex does not get the lock:
// Node closes inherited files for its children.
func (l *Launch) Adapter() acpbridge.Adapter {
	adapter := acpbridge.Adapter{Argv: []string{"node", l.adapter}, Env: l.env, Dir: l.dir}
	if lock := l.prepared.Lock(); lock != nil {
		adapter.Files = []*os.File{lock}
	}
	return adapter
}

// Capabilities is what the bridge tells the adapter that it can take.
func (l *Launch) Capabilities() acp.ClientCapabilities { return Capabilities() }

// Session resumes the thread that Open prepared. It opens no other one, because a session that the adapter opens by
// itself trusts the checkout, whose own settings can then replace Legion's.
func (l *Launch) Session(ctx context.Context, c *acpclient.Conn) (*acpclient.Session, error) {
	l.conn = c
	return c.Resume(ctx, l.session, acpclient.ReopenRequest{Cwd: l.dir})
}

type reopener struct{ launch *Launch }

func (r reopener) Resume(ctx context.Context, id acp.SessionId, request acpclient.ReopenRequest) (*acpclient.Session, error) {
	return r.launch.conn.Resume(ctx, id, request)
}

// Turns runs the turns of that thread. host hears only of messages that were taken: Codex starts no turn by itself, and
// its transcript names the model that a turn asked for, not the one that answered.
func (l *Launch) Turns(log *slog.Logger, adapter int, host acpbridge.Host) (acpbridge.Turns, error) {
	turns, err := l.turns(log, adapter)
	if err != nil {
		return nil, err
	}
	turns.took = host.Took
	return turns, nil
}

func (l *Launch) turns(log *slog.Logger, adapter int) (*Turns, error) {
	uptake, err := OpenUptake(l.prepared.Transcript, l.commands)
	if err != nil {
		return nil, err
	}
	home := shimwire.EnvValue(l.env, runtime.CodexHomeVariable)
	wakes := New(log, filepath.Join(home, "sessions"))
	wakes.Watch(adapter)
	return &Turns{Wakes: wakes, log: log, session: l.session, uptake: uptake, agent: reopener{l}, home: home, dir: l.dir}, nil
}

// Close removes the claim's secret and lets another launch take the claim. Codex itself must have ended, not only
// the adapter.
func (l *Launch) Close() error {
	return errors.Join(os.RemoveAll(l.private), l.prepared.Close())
}
