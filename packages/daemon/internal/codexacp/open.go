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

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const claimFileEnv = "LEGION_CODEX_CLAIM_FILE"

// Launch is a registered Codex agent that waits for its adapter. The adapter runs with Env in Dir, inherits Lock, and
// resumes SessionID.
type Launch struct {
	Env       []string
	Dir       string
	SessionID string

	prepared *Prepared
	private  string
	commands string
}

// Open readies the launch that env describes, as runtime.CodexInstall's start script leaves it. It keeps the claim's
// secret in a private directory that the agent's shell cannot read, prepares the thread, and registers the role.
func Open(ctx context.Context, env []string, dir string) (*Launch, error) {
	return open(ctx, env, dir, nil, prepareTimeout)
}

func open(ctx context.Context, env []string, dir string, start func(context.Context) (io.ReadWriteCloser, error), registerLimit time.Duration) (launch *Launch, err error) {
	bun, entry := shimwire.EnvValue(env, runtime.CodexBunVariable), shimwire.EnvValue(env, runtime.CodexRoleEntryVariable)
	marketplace := shimwire.EnvValue(env, runtime.CodexMarketplaceVariable)
	for _, path := range []string{bun, entry, marketplace} {
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("a Codex launch needs absolute paths in %s, %s and %s",
				runtime.CodexBunVariable, runtime.CodexRoleEntryVariable, runtime.CodexMarketplaceVariable)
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
	if _, err := runtime.CodexShellPolicy(shimwire.EnvValue(env, runtime.CodexHomeVariable), private,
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
		Env: AdapterEnv(env, cfg.Codex), Dir: prepared.Dir, SessionID: prepared.ThreadID,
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

// Lock is the claim's launch lock, for the adapter to inherit. Codex does not get it: Node closes inherited files for
// its children.
func (l *Launch) Lock() *os.File { return l.prepared.Lock() }

// Turns runs the turns of this launch's session. adapter is the process ID of the adapter that resumed it.
func (l *Launch) Turns(log *slog.Logger, adapter int) (*Turns, error) {
	uptake, err := OpenUptake(l.prepared.Transcript, l.commands)
	if err != nil {
		return nil, err
	}
	wakes := New(log, filepath.Join(shimwire.EnvValue(l.Env, runtime.CodexHomeVariable), "sessions"))
	wakes.Watch(adapter)
	return &Turns{Wakes: wakes, uptake: uptake}, nil
}

// Close removes the claim's secret and lets another launch take the claim. Codex itself must have ended, not only
// the adapter.
func (l *Launch) Close() error {
	return errors.Join(os.RemoveAll(l.private), l.prepared.Close())
}
