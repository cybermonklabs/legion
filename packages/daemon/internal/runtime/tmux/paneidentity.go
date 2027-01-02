package tmux

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	paneIdentityKind    = "pane"
	paneRegistrarVar    = "AGENT_SECRETS_PANE_REGISTRAR"
	codexPaneReceiptVar = "LEGION_CODEX_PANE_RECEIPT"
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
	if runtime.Of(spec.Backend) == runtime.BackendCodex {
		if byID == "" {
			return paneIdentity{}, errors.New("the pane's Codex thread has not registered")
		}
		identity.registration.Session = byID
		return identity, nil
	}
	if spec.ResumeSessionFile != "" {
		identity.registration.Session = cmp.Or(byID, spec.ResumeSessionID)
		return identity, nil
	}
	id, err := uuid.NewV7()
	if err != nil {
		return paneIdentity{}, fmt.Errorf("choose the pane's Oh My Pi session id: %w", err)
	}
	identity.registration.Session, identity.fresh = id.String(), true
	return identity, nil
}

func (r *Runtime) registerPane(ctx context.Context, token claim.Token, identity paneIdentity) (keyDir, registrar string, err error) {
	reg := identity.registration
	dir := runtime.AgentSecretsDir(r.stateDir, token)
	keyDir = dir
	if reg.Incarnation != "" {
		keyDir = codexPaneKeyDir(dir, uint64(reg.Generation))
	}
	modes := r.pane.Modes()
	if err := modes.MakeDir(dir, modes.Dir()); err != nil {
		return "", "", fmt.Errorf("the pane's agent-secrets directory: %w", err)
	}
	if keyDir != dir {
		if err := modes.MakeDir(keyDir, modes.Dir()); err != nil {
			return "", "", fmt.Errorf("the Codex pane's generation key directory: %w", err)
		}
	}
	if err := modes.WriteFile(filepath.Join(keyDir, cipherclient.RoleKeyFile), modes.File(), string(identity.key)); err != nil {
		return "", "", fmt.Errorf("write the pane's agent-secrets key: %w", err)
	}
	if reg.Incarnation == "" {
		if err := r.writePaneRecord(dir, reg); err != nil {
			return "", "", err
		}
	}
	row, err := r.writePaneRegistration(ctx, reg)
	if err != nil {
		return "", "", fmt.Errorf("register the pane's session %s at the secrets broker: %w", identity.registration.Session, err)
	}
	if reg.Incarnation != "" {
		reg.Registrar = row.Machine
		if err := r.writePaneRecord(dir, reg); err != nil {
			r.releasePane(token, reg)
			return "", "", err
		}
	}
	r.log.Info("tmux runtime: registered the pane's session at the secrets broker",
		"claim", token, "session", reg.Session, "generation", reg.Generation, "registrar", row.Machine)
	return keyDir, row.Machine, nil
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

func codexPaneKeyDir(dir string, generation uint64) string {
	return filepath.Join(dir, "codex-"+strconv.FormatUint(generation, 10))
}

func (r *Runtime) codexPaneBrokerPairs(token claim.Token, generation uint64) ([]string, error) {
	if r.paneBroker == nil || r.paneBroker.url == "" || r.dispatchURL == "" {
		return nil, errors.New("a Codex tmux pane requires Dispatch with dispatch_token_broker and a configured secrets broker")
	}
	if generation == 0 || generation > math.MaxInt64 {
		return nil, errors.New("a Codex tmux pane requires a positive broker registration generation")
	}
	dir := runtime.AgentSecretsDir(r.stateDir, token)
	return append(r.paneBroker.pairs("", codexPaneKeyDir(dir, generation)), codexPaneReceiptVar+"="+filepath.Join(dir, paneRegistrationFile)), nil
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

// LearnPaneRegistrar learns at the daemon's boot the machine identity under which the secrets broker keeps the
// sessions of this daemon's panes. A broker that does not list that identity in BROKER_PANE_REGISTRARS would refuse
// the registration of every pane, so the boot is refused. A broker that gives no answer leaves the registrar to the
// first launch that needs it.
func (r *Runtime) LearnPaneRegistrar(ctx context.Context) error {
	if r.paneBroker == nil {
		return nil
	}
	registrar, err := r.paneRegistrar(ctx, "")
	var refused *cipher.APIError
	switch {
	case err == nil:
		r.log.Info("tmux runtime: learned the registrar of this daemon's panes at the secrets broker", "registrar", registrar)
		return nil
	case errors.As(err, &refused) && refused.Code == "PANE_REGISTRAR_NOT_LISTED":
		return fmt.Errorf("tmux runtime: the secrets broker at %s does not list this daemon's machine identity in BROKER_PANE_REGISTRARS, so it refuses the registration of every pane; add the identity to the broker's BROKER_PANE_REGISTRARS and start the daemon again: %w",
			r.paneBroker.url, err)
	default:
		r.log.Warn("tmux runtime: the secrets broker did not answer the registrar of this daemon's panes at boot; the first launch that needs it asks again", "error", err)
		return nil
	}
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

func (r *Runtime) launcherPaneAdoption(adoption runtime.SessionAdoption) (bool, func(context.Context) error, error) {
	loc := adoption.Locator
	if r.paneBroker == nil || loc.Runtime != runtime.RuntimeTmux || loc.Tmux == nil || loc.Tmux.Generation == 0 {
		return false, nil, nil
	}
	generation := loc.Tmux.Generation
	r.paneMu.Lock()
	held := r.paneSessions[loc.Claim]
	r.paneMu.Unlock()
	if held != nil && held.incarnation == loc.Incarnation && held.registration.Session == adoption.Session &&
		held.registration.Generation == int64(generation) && adoption.Generation == generation {
		return true, nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(launchKeyDir(runtime.AgentSecretsDir(r.stateDir, loc.Claim), generation), cipherclient.RoleKeyFile))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil, nil
	}
	if err != nil {
		return true, nil, fmt.Errorf("read the key of the pane's launch: %w", err)
	}
	if adoption.Generation != generation || adoption.Session == "" {
		return true, nil, fmt.Errorf("the pane's agent registers the conversation %q of generation %d, and the pane runs generation %d",
			adoption.Session, adoption.Generation, generation)
	}
	thumbprint, err := cipher.PaneKeyThumbprint(raw)
	if err != nil {
		return true, nil, fmt.Errorf("the key of the pane's launch: %w", err)
	}
	reg := paneRegistration{Session: adoption.Session, Thumbprint: thumbprint, Generation: int64(generation), Incarnation: loc.Incarnation}
	return true, func(ctx context.Context) error { return r.registerLauncherPane(ctx, loc, reg) }, nil
}

func (r *Runtime) registerLauncherPane(ctx context.Context, loc runtime.Locator, reg paneRegistration) error {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	if !r.tracksCodexPane(loc) {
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

// PrepareSessionAdoption returns the broker write of the session that the agent of a pane registers: for a launcher
// pane its conversation (launcherPaneAdoption), for a Codex pane its verified native thread. The launcher of a Codex
// pane that holds no key of its launch, as where no secrets broker serves the panes, has nothing to write.
func (r *Runtime) PrepareSessionAdoption(ctx context.Context, adoption runtime.SessionAdoption) (func(context.Context) error, error) {
	if launched, activate, err := r.launcherPaneAdoption(adoption); launched {
		return activate, err
	}
	loc := adoption.Locator
	if adoption.Backend != runtime.BackendCodex || loc.Runtime != runtime.RuntimeTmux {
		return nil, nil
	}
	if adoption.Launcher && loc.Tmux != nil && loc.Tmux.Generation != 0 && loc.Tmux.Generation == adoption.Generation {
		return nil, nil
	}
	if adoption.PreviousSessionFile != "" && adoption.PreviousSessionFile != adoption.SessionFile {
		return nil, fmt.Errorf("the registering Codex transcript differs from the adopted transcript: %w", claim.SameAgentRefusal)
	}
	if _, _, err := r.paneOf(loc); err != nil {
		return nil, err
	}
	if _, err := r.codexPaneBrokerPairs(loc.Claim, adoption.Generation); err != nil {
		return nil, err
	}
	if !r.tracksCodexPane(loc) {
		return nil, errors.New("the registering Codex pane is no longer tracked")
	}
	root, err := codexSessionsDir(r.stateDir, loc.Claim)
	if err != nil {
		return nil, err
	}
	wanted := paneuser.VerifyCodexThreadRequest{Root: root, Generation: adoption.Generation, Session: adoption.Session, Transcript: adoption.SessionFile}
	if err := r.verifyCodexThread(ctx, wanted); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		return r.registerCodexPane(ctx, loc, runtime.SpawnSpec{
			Backend: adoption.Backend, Generation: adoption.Generation, ResumeSessionID: adoption.Session,
		})
	}, nil
}

func (r *Runtime) verifyCodexThread(ctx context.Context, wanted paneuser.VerifyCodexThreadRequest) error {
	if r.pane == nil {
		return VerifyCodexThread(wanted)
	}
	answer, err := paneuser.HostOne[paneuser.ActLine](ctx, r.pane.Switch(), paneuser.OpVerifyCodexThread, wanted)
	if err != nil {
		return err
	}
	if answer.Kind != paneuser.LineDone {
		return errors.New("the pane user did not confirm verification of the native Codex thread")
	}
	return nil
}

// VerifyCodexThread checks the exact native thread marker and rollout under the Codex claim's home.
func VerifyCodexThread(wanted paneuser.VerifyCodexThreadRequest) error {
	if wanted.Session == "" || wanted.Transcript == "" {
		return errors.New("verification requires a native Codex session and transcript")
	}
	home, err := runtime.CodexHome(wanted.Root, runtime.SpawnSpec{Generation: wanted.Generation,
		ResumeSessionID: wanted.Session, ResumeSessionFile: wanted.Transcript})
	if err != nil {
		return err
	}
	marker, err := readCodexPaneMarker(filepath.Join(home, fmt.Sprintf("thread-%d.json", wanted.Generation)))
	if err != nil {
		return err
	}
	if marker.ThreadID != wanted.Session || marker.TranscriptPath != wanted.Transcript {
		return fmt.Errorf("the registering session and transcript differ from the native Codex marker: %w", claim.SameAgentRefusal)
	}
	rollout, err := paneuser.OpenRegularNoFollow(wanted.Transcript)
	if err != nil {
		return fmt.Errorf("open the exact native Codex transcript: %w", err)
	}
	defer rollout.Close()
	info, err := rollout.Stat()
	if err != nil {
		return fmt.Errorf("stat the exact native Codex transcript: %w", err)
	}
	if info.Size() == 0 {
		return errors.New("the native Codex transcript is empty")
	}
	return nil
}

type codexPaneMarker struct {
	ThreadID       string `json:"threadId"`
	TranscriptPath string `json:"transcriptPath"`
}

func readCodexPaneMarker(path string) (marker codexPaneMarker, err error) {
	f, err := paneuser.OpenRegularNoFollow(path)
	if err != nil {
		return marker, fmt.Errorf("open the native Codex thread marker: %w", err)
	}
	defer f.Close()
	const markerLimit = 16 << 10
	info, err := f.Stat()
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() > markerLimit {
		return marker, errors.New("the Codex thread marker must be a bounded mode-0600 regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, markerLimit+1))
	if err != nil {
		return marker, fmt.Errorf("read the native Codex thread marker: %w", err)
	}
	if len(raw) > markerLimit || json.Unmarshal(raw, &marker) != nil {
		return marker, errors.New("the Codex thread marker must hold bounded native thread metadata")
	}
	return marker, nil
}

func (r *Runtime) tracksCodexPane(loc runtime.Locator) bool {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	p := r.tracked[loc.Incarnation]
	return p != nil && p.locator.Claim == loc.Claim && p.locator.Tmux != nil && *p.locator.Tmux == *loc.Tmux
}

func (r *Runtime) registerCodexPane(ctx context.Context, loc runtime.Locator, spec runtime.SpawnSpec) error {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	if !r.tracksCodexPane(loc) {
		return errors.New("the registering Codex pane is no longer tracked")
	}
	r.paneMu.Lock()
	held := r.paneSessions[loc.Claim]
	r.paneMu.Unlock()
	if held != nil {
		if held.incarnation == loc.Incarnation && held.registration.Generation == int64(spec.Generation) &&
			held.registration.Session == spec.ResumeSessionID {
			return nil
		}
		return errors.New("another pane registration still holds this claim")
	}
	identity, err := newPaneIdentity(spec, spec.ResumeSessionID)
	if err != nil {
		return err
	}
	identity.registration.Incarnation = loc.Incarnation
	if _, _, err := r.registerPane(ctx, loc.Claim, identity); err != nil {
		return err
	}
	if !r.keepPaneSession(loc.Claim, loc.Incarnation, identity.registration, false) {
		return errors.New("the Codex pane stopped during its registration")
	}
	return nil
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

func (r *Runtime) releasePane(token claim.Token, reg paneRegistration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), paneCallBound)
	defer cancel()
	if err := r.paneBroker.client.ReleasePaneSession(ctx, reg.Session, reg.Generation); err != nil {
		r.log.Warn("tmux runtime: the secrets broker did not release the pane's session registration; it lapses a day after its last write",
			"claim", token, "session", reg.Session, "generation", reg.Generation, "error", err)
		return false
	}
	r.log.Info("tmux runtime: released the pane's session registration at the secrets broker", "claim", token, "session", reg.Session, "generation", reg.Generation)
	return true
}

func (r *Runtime) releaseUnopened(token claim.Token, identity *paneIdentity) {
	if identity != nil {
		r.releasePane(token, identity.registration)
	}
}

func (r *Runtime) keepAdoptedPaneSessions(ctx context.Context, located []runtime.Locator, known []runtime.Known) {
	launches := make(map[claim.Token]runtime.Known, len(known))
	for _, entry := range known {
		launches[entry.Claim] = entry
	}
	for _, loc := range located {
		r.paneMu.Lock()
		_, kept := r.paneSessions[loc.Claim]
		r.paneMu.Unlock()
		if kept {
			continue
		}
		record := filepath.Join(runtime.AgentSecretsDir(r.stateDir, loc.Claim), paneRegistrationFile)
		raw, err := os.ReadFile(record)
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
		launch, launcher := launches[loc.Claim], loc.Tmux != nil && loc.Tmux.Generation != 0
		if launch.Backend == runtime.BackendCodex || launcher {
			generation := launch.Generation
			if launcher {
				generation = loc.Tmux.Generation
			}
			if reg.Incarnation != loc.Incarnation || reg.Registrar == "" || reg.Generation <= 0 || uint64(reg.Generation) != generation {
				continue
			}
		} else if reg.Incarnation != "" {
			continue
		}
		runs, ended := r.adoptedPaneRuns(ctx, loc)
		switch {
		case runs:
			r.keepPaneSession(loc.Claim, loc.Incarnation, reg, true)
		case ended && r.releasePane(loc.Claim, reg):
			if err := os.Remove(record); err != nil {
				r.log.Warn("tmux runtime: the record of an ended pane's released registration was not removed, so the next orphan sweep releases it again",
					"claim", loc.Claim, "error", err)
			}
		}
	}
}

func (r *Runtime) adoptedPaneRuns(ctx context.Context, loc runtime.Locator) (runs, ended bool) {
	pane, inc, err := r.paneOf(loc)
	if err != nil {
		return false, false
	}
	v, err := r.verifyPane(ctx, pane, inc)
	switch {
	case err != nil || v.reason == reasonListingFailed:
		return false, false
	case !v.verified():
		return false, true
	case inc.launcher && r.agentEnded(loc):
		return false, true
	}
	return true, false
}
