package tmux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipheraddr"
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

var paneBrokerNames = []string{
	cipherclient.BrokerURLVar, cipherclient.IdentityVar, paneRegistrarVar, cipherclient.KeyDirVar, shimwire.DispatchTokenBrokerVariable,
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

	registrarMu sync.Mutex
	registrar   string
}

func newPaneBroker(environ []string, log *slog.Logger) (*paneBroker, error) {
	getenv := environValue(environ)
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, err
	}
	url := strings.TrimSuffix(strings.TrimSpace(getenv(cipherclient.BrokerURLVar)), "/")
	if err := cipheraddr.New(url).RefuseProxiedLocalhost(cipherclient.BrokerURLVar); err != nil {
		return nil, err
	}
	return &paneBroker{client: &cipher.Client{URL: url, HTTP: cipherclient.HTTPClient(), Machine: identity, Log: log}, url: url}, nil
}

func (b *paneBroker) pairs(registrar, keyDir string) []string {
	pairs := []string{
		cipherclient.BrokerURLVar + "=" + b.url, cipherclient.IdentityVar + "=" + paneIdentityKind,
	}
	if registrar != "" {
		pairs = append(pairs, paneRegistrarVar+"="+registrar)
	}
	return append(pairs, cipherclient.KeyDirVar+"="+keyDir, shimwire.DispatchTokenBrokerVariable+"=1")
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
	Session     string `json:"session"`
	Thumbprint  string `json:"thumbprint"`
	Generation  int64  `json:"generation"`
	Incarnation string `json:"incarnation,omitempty"`
	Registrar   string `json:"registrar,omitempty"`
}

func (r *Runtime) writePaneRecord(dir string, reg paneRegistration) error {
	record, err := json.Marshal(reg)
	if err != nil {
		return err
	}
	modes := r.pane.Modes()
	if err := modes.WriteFile(filepath.Join(dir, paneRegistrationFile), modes.File(), string(record)); err != nil {
		return fmt.Errorf("write the record of the pane's registration: %w", err)
	}
	return nil
}

func (r *Runtime) paneRegistrar(ctx context.Context, token claim.Token) (string, error) {
	b := r.paneBroker
	b.registrarMu.Lock()
	defer b.registrarMu.Unlock()
	if b.registrar != "" {
		return b.registrar, nil
	}
	_, thumbprint, err := cipher.NewPaneKey()
	if err != nil {
		return "", err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("choose a session to learn the registrar of the panes: %w", err)
	}
	reg := paneRegistration{Session: id.String(), Thumbprint: thumbprint, Generation: 1}
	row, err := r.writePaneRegistration(ctx, reg)
	if err != nil {
		return "", fmt.Errorf("learn the registrar of this daemon's panes at the secrets broker: %w", err)
	}
	r.releasePane(token, reg)
	b.registrar = row.Machine
	return row.Machine, nil
}

func launchKeyDir(dir string, generation uint64) string {
	return filepath.Join(dir, "launch-"+strconv.FormatUint(generation, 10))
}

func (r *Runtime) writeLaunchKey(token claim.Token, generation uint64) (string, error) {
	if generation == 0 || generation > math.MaxInt64 {
		return "", errors.New("a launcher pane under dispatch_token_broker requires a positive broker registration generation")
	}
	key, _, err := cipher.NewPaneKey()
	if err != nil {
		return "", err
	}
	dir := runtime.AgentSecretsDir(r.stateDir, token)
	modes := r.pane.Modes()
	if err := modes.MakeDir(dir, modes.Dir()); err != nil {
		return "", fmt.Errorf("the pane's agent-secrets directory: %w", err)
	}
	earlier, _ := filepath.Glob(filepath.Join(dir, "launch-*"))
	for _, each := range earlier {
		if err := os.RemoveAll(each); err != nil {
			return "", fmt.Errorf("remove the key of an earlier launch: %w", err)
		}
	}
	keyDir := launchKeyDir(dir, generation)
	if err := modes.MakeDir(keyDir, modes.Dir()); err != nil {
		return "", fmt.Errorf("the launch's key directory: %w", err)
	}
	if err := modes.WriteFile(filepath.Join(keyDir, cipherclient.RoleKeyFile), modes.File(), string(key)); err != nil {
		return "", fmt.Errorf("write the launch's agent-secrets key: %w", err)
	}
	return keyDir, nil
}

// PrepareSessionAdoption returns the broker write of the conversation that the agent of a pane names, under the key of
// its launch. A pane without such a key, as where no secrets broker serves the panes, has nothing to write.
func (r *Runtime) PrepareSessionAdoption(_ context.Context, adoption runtime.SessionAdoption) (func(context.Context) error, error) {
	loc := adoption.Locator
	if loc.Runtime != runtime.RuntimeTmux || loc.Tmux == nil || loc.Tmux.Generation == 0 {
		return nil, nil
	}
	generation := loc.Tmux.Generation
	if adoption.Generation != generation || adoption.Session == "" {
		return nil, fmt.Errorf("the pane's agent registers the conversation %q of generation %d, and the pane runs generation %d",
			adoption.Session, adoption.Generation, generation)
	}
	if r.paneBroker == nil {
		return nil, nil
	}
	r.paneMu.Lock()
	held := r.paneSessions[loc.Claim]
	r.paneMu.Unlock()
	if held != nil && held.incarnation == loc.Incarnation && held.registration.Session == adoption.Session &&
		held.registration.Generation == int64(generation) {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(launchKeyDir(runtime.AgentSecretsDir(r.stateDir, loc.Claim), generation), cipherclient.RoleKeyFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the key of the pane's launch: %w", err)
	}
	thumbprint, err := cipher.PaneKeyThumbprint(raw)
	if err != nil {
		return nil, fmt.Errorf("the key of the pane's launch: %w", err)
	}
	reg := paneRegistration{Session: adoption.Session, Thumbprint: thumbprint, Generation: int64(generation), Incarnation: loc.Incarnation}
	return func(ctx context.Context) error { return r.registerLauncherPane(ctx, loc, reg) }, nil
}

func (r *Runtime) registerLauncherPane(ctx context.Context, loc runtime.Locator, reg paneRegistration) error {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	if !r.tracksPane(loc) {
		return errors.New("the registering launcher pane is no longer tracked")
	}
	r.paneMu.Lock()
	held := r.paneSessions[loc.Claim]
	r.paneMu.Unlock()
	if held != nil && held.incarnation == loc.Incarnation && held.registration.Session == reg.Session &&
		held.registration.Generation == reg.Generation && held.registration.Thumbprint == reg.Thumbprint {
		return nil
	}
	r.endPaneSession(loc.Claim, "")
	row, err := r.writePaneRegistration(ctx, reg)
	if err != nil {
		return fmt.Errorf("register the conversation %s of the pane's agent at the secrets broker: %w", reg.Session, err)
	}
	reg.Registrar = row.Machine
	if err := r.writePaneRecord(runtime.AgentSecretsDir(r.stateDir, loc.Claim), reg); err != nil {
		r.releasePane(loc.Claim, reg)
		return err
	}
	if !r.keepPaneSession(loc.Claim, loc.Incarnation, reg, false) {
		return errors.New("the launcher pane stopped during its registration")
	}
	r.log.Info("tmux runtime: registered the conversation of the pane's agent at the secrets broker",
		"claim", loc.Claim, "session", reg.Session, "generation", reg.Generation, "registrar", row.Machine)
	return nil
}

func (r *Runtime) tracksPane(loc runtime.Locator) bool {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	p := r.tracked[loc.Incarnation]
	return p != nil && p.locator.Claim == loc.Claim && p.locator.Tmux != nil && *p.locator.Tmux == *loc.Tmux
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

func (r *Runtime) keepPaneSession(token claim.Token, incarnation string, reg paneRegistration, now bool) bool {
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
		return false
	}
	return true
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
		if loc.Tmux == nil || loc.Tmux.Generation == 0 || reg.Incarnation != loc.Incarnation || reg.Registrar == "" || reg.Generation <= 0 ||
			uint64(reg.Generation) != loc.Tmux.Generation {
			continue
		}
		r.keepPaneSession(loc.Claim, loc.Incarnation, reg, true)
	}
}
