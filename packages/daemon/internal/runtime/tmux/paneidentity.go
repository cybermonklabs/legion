package tmux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	paneIdentityKind = "pane"
	paneRegistrarVar = "AGENT_SECRETS_PANE_REGISTRAR"
)

var paneBrokerOwned = []string{
	cipherclient.BrokerURLVar, cipherclient.IdentityVar, paneRegistrarVar, cipherclient.KeyDirVar, shimwire.DispatchTokenBrokerVariable,
	cipherclient.MachineTokenFileVar, cipherclient.MachineAudienceVar, cipherclient.PoolAudienceVar, cipherclient.PoolAccountVar,
}

// CheckBrokerPaneEnv refuses an operator's pane variables (runtime.tmux.pane_env) under
// dispatch_token_broker when they name one of paneBrokerOwned: the runtime tells every Oh My Pi
// pane how it trades at the secrets broker itself, and tells no pane the box's machine identity.
// Boot's tmux read runs it, and so `legion config check` does, and New runs it again.
func CheckBrokerPaneEnv(paneEnv map[string]string) error {
	for _, name := range paneBrokerOwned {
		if _, ok := paneEnv[name]; ok {
			return fmt.Errorf("tmux runtime: runtime.tmux.pane_env names %s, which the runtime tells every Oh My Pi pane itself under dispatch_token_broker", name)
		}
	}
	return nil
}

const (
	paneCallBound    = 30 * time.Second
	paneRetryInitial = 15 * time.Second
	paneRetryMax     = 5 * time.Minute
)

const paneRegistrationFile = "registration.json"

type paneBroker struct {
	client *cipher.Client
	url    string
}

func newPaneBroker(environ []string, log *slog.Logger) (*paneBroker, error) {
	getenv := environValue(environ)
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, fmt.Errorf("tmux runtime: dispatch_token_broker registers each Oh My Pi pane at the secrets broker under the box's machine identity: %w", err)
	}
	if identity == nil {
		return nil, fmt.Errorf("tmux runtime: dispatch_token_broker registers each Oh My Pi pane at the secrets broker under the box's machine identity, and %s names none", cipherclient.IdentityVar)
	}
	url := strings.TrimSuffix(strings.TrimSpace(getenv(cipherclient.BrokerURLVar)), "/")
	if url == "" {
		return nil, fmt.Errorf("tmux runtime: dispatch_token_broker registers each Oh My Pi pane at the secrets broker, and %s names none", cipherclient.BrokerURLVar)
	}
	return &paneBroker{client: &cipher.Client{URL: url, HTTP: cipherclient.HTTPClient(), Machine: identity, Log: log}, url: url}, nil
}

func (b *paneBroker) pairs(registrar, keyDir string) []string {
	return []string{
		cipherclient.BrokerURLVar + "=" + b.url, cipherclient.IdentityVar + "=" + paneIdentityKind, paneRegistrarVar + "=" + registrar,
		cipherclient.KeyDirVar + "=" + keyDir, shimwire.DispatchTokenBrokerVariable + "=1",
	}
}

func environValue(environ []string) func(string) string {
	return func(name string) string {
		for _, entry := range environ {
			if key, value, ok := strings.Cut(entry, "="); ok && key == name {
				return value
			}
		}
		return ""
	}
}

type paneRegistration struct {
	Session    string `json:"session"`
	Thumbprint string `json:"thumbprint"`
	Generation int64  `json:"generation"`
}

type paneIdentity struct {
	registration paneRegistration
	key          []byte
	fresh        bool
}

func newPaneIdentity(spec runtime.SpawnSpec, byID string) (paneIdentity, error) {
	key, thumbprint, err := cipher.NewPaneKey()
	if err != nil {
		return paneIdentity{}, err
	}
	identity := paneIdentity{key: key, registration: paneRegistration{Thumbprint: thumbprint, Generation: int64(spec.Generation)}}
	switch {
	case spec.ResumeSessionFile == "" && spec.Session.SessionID != "":
		identity.registration.Session, identity.fresh = spec.Session.SessionID, true
	case spec.ResumeSessionFile == "":
		id, err := uuid.NewV7()
		if err != nil {
			return paneIdentity{}, fmt.Errorf("choose the pane's Oh My Pi session id: %w", err)
		}
		identity.registration.Session, identity.fresh = id.String(), true
	case byID != "":
		identity.registration.Session = byID
	case spec.ResumeSessionID != "":
		identity.registration.Session = spec.ResumeSessionID
	default:
		if stem, ok := strings.CutSuffix(filepath.Base(spec.ResumeSessionFile), ".jsonl"); ok {
			if _, id, ok := strings.Cut(stem, "_"); ok && id != "" {
				identity.registration.Session = id
			}
		}
		if identity.registration.Session == "" {
			return paneIdentity{}, fmt.Errorf("the resumed session %s gives no Oh My Pi session id to register at the secrets broker: its name is not an Oh My Pi session file's, <timestamp>_<id>.jsonl",
				spec.ResumeSessionFile)
		}
	}
	return identity, nil
}

func (r *Runtime) registerPane(ctx context.Context, token claim.Token, identity paneIdentity) (keyDir, registrar string, err error) {
	dir := runtime.AgentSecretsDir(r.stateDir, token)
	modes := r.pane.Modes()
	if err := modes.MakeDir(dir, modes.Dir()); err != nil {
		return "", "", fmt.Errorf("the pane's agent-secrets directory: %w", err)
	}
	if err := modes.WriteFile(filepath.Join(dir, cipherclient.RoleKeyFile), modes.File(), string(identity.key)); err != nil {
		return "", "", fmt.Errorf("write the pane's agent-secrets key: %w", err)
	}
	record, err := json.Marshal(identity.registration)
	if err != nil {
		return "", "", err
	}
	if err := modes.WriteFile(filepath.Join(dir, paneRegistrationFile), modes.File(), string(record)); err != nil {
		return "", "", fmt.Errorf("write the record of the pane's registration: %w", err)
	}
	row, err := r.writePaneRegistration(ctx, identity.registration)
	if err != nil {
		return "", "", fmt.Errorf("register the pane's session %s at the secrets broker: %w", identity.registration.Session, err)
	}
	r.log.Info("tmux runtime: registered the pane's session at the secrets broker",
		"claim", token, "session", identity.registration.Session, "generation", identity.registration.Generation, "registrar", row.Machine)
	return dir, row.Machine, nil
}

func (r *Runtime) writePaneRegistration(ctx context.Context, reg paneRegistration) (cipher.PaneSessionRow, error) {
	ctx, cancel := context.WithTimeout(ctx, paneCallBound)
	defer cancel()
	return r.paneBroker.client.RegisterPaneSession(ctx, reg.Session, reg.Thumbprint, reg.Generation)
}

type paneSession struct {
	incarnation  string
	registration paneRegistration
	stop         func()
}

func (r *Runtime) keepPaneSession(token claim.Token, incarnation string, reg paneRegistration, now bool) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.paneMu.Lock()
	earlier := r.paneSessions[token]
	r.paneSessions[token] = &paneSession{incarnation: incarnation, registration: reg, stop: func() { cancel(); <-done }}
	r.paneMu.Unlock()
	if earlier != nil {
		earlier.stop()
	}
	log := r.log.With("claim", token, "session", reg.Session, "generation", reg.Generation)
	go func() {
		defer close(done)
		wait, failed := cipher.RegistrationRenewal, 0
		if now {
			wait = 0
		}
		for {
			if wait > 0 && r.clock.Sleep(ctx, wait) != nil {
				return
			}
			row, err := r.writePaneRegistration(ctx, reg)
			switch {
			case ctx.Err() != nil:
				return
			case err == nil:
				failed, wait = 0, cipher.RegistrationRenewal
				log.Info("tmux runtime: wrote the pane's session registration at the secrets broker",
					"expires_at", row.ExpiresAt.UTC().Format(time.RFC3339), "next_write_in", wait.String())
			case cipher.IsPermanent(err):
				log.Error("tmux runtime: the secrets broker refused the pane's session registration for good; not writing it again", "error", err)
				return
			default:
				failed++
				wait = min(paneRetryInitial<<min(failed-1, 8), paneRetryMax)
				log.Warn("tmux runtime: the pane's session registration was not written; writing it again", "retry_in", wait.String(), "error", err)
			}
		}
	}()
	r.trackedMu.Lock()
	_, watched := r.tracked[incarnation]
	r.trackedMu.Unlock()
	if !watched {
		r.endPaneSession(token, incarnation)
	}
}

func (r *Runtime) endPaneSession(token claim.Token, incarnation string) {
	r.paneMu.Lock()
	session := r.paneSessions[token]
	if session == nil || (incarnation != "" && session.incarnation != incarnation) {
		r.paneMu.Unlock()
		return
	}
	delete(r.paneSessions, token)
	r.paneMu.Unlock()
	session.stop()
	r.releasePane(token, session.registration)
}

func (r *Runtime) releasePane(token claim.Token, reg paneRegistration) {
	ctx, cancel := context.WithTimeout(context.Background(), paneCallBound)
	defer cancel()
	if err := r.paneBroker.client.ReleasePaneSession(ctx, reg.Session, reg.Generation); err != nil {
		r.log.Warn("tmux runtime: the secrets broker did not release the pane's session registration; it lapses a day after its last write",
			"claim", token, "session", reg.Session, "generation", reg.Generation, "error", err)
		return
	}
	r.log.Info("tmux runtime: released the pane's session registration at the secrets broker", "claim", token, "session", reg.Session, "generation", reg.Generation)
}

func (r *Runtime) releaseUnopened(token claim.Token, identity *paneIdentity) {
	if identity != nil {
		r.releasePane(token, identity.registration)
	}
}

func (r *Runtime) keepAdoptedPaneSessions(located []runtime.Locator) {
	for _, loc := range located {
		r.paneMu.Lock()
		_, kept := r.paneSessions[loc.Claim]
		r.paneMu.Unlock()
		if kept {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(runtime.AgentSecretsDir(r.stateDir, loc.Claim), paneRegistrationFile))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var reg paneRegistration
		if err == nil {
			err = json.Unmarshal(raw, &reg)
		}
		if err != nil || reg.Session == "" || reg.Thumbprint == "" {
			r.log.Warn("tmux runtime: the record of an adopted pane's registration at the secrets broker cannot be read, so the registration is not written again and lapses a day after its last write",
				"claim", loc.Claim, "error", err)
			continue
		}
		r.keepPaneSession(loc.Claim, loc.Incarnation, reg, true)
	}
}
