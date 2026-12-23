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

// A pane's own Dispatch identity under dispatch_token_broker (Options.DispatchTokenBroker). Each Oh
// My Pi pane's `dispatch` trades at the secrets broker as the pane identity kind
// (AGENT_SECRETS_MACHINE_IDENTITY=pane): it presents only the Oh My Pi session the pane runs, the
// registrar that registered it (AGENT_SECRETS_PANE_REGISTRAR) and a proof of a key of the pane's
// own, so Dispatch reads each write as that role's proven session rather than as the shared bearer.
// The pane holds nothing of the box's machine identity: that token also trades for the daemon's own
// entry, legion-daemon:<project>. The broker admits a pane's trade only under a registration this
// daemon wrote with the box's machine identity (cipher.Client.RegisterPaneSession): the launch makes
// the pane's key, chooses or reads the session the pane runs, and registers the two at the launch's
// generation before the pane opens, under the launch lock and past the refusal of a claim whose
// process still runs, so no registration of a live pane's session is written over. A registration
// the broker refuses is a failed launch. The runtime writes the registration again every
// cipher.RegistrationRenewal while the pane runs, takes it up again for a pane it adopts after a
// restart from the record the launch left beside the key, and releases it at the pane's end. A
// Claude Code pane is told the shared bearer, as before.

// The pane identity kind's variables: the kind a broker pane's AGENT_SECRETS_MACHINE_IDENTITY names,
// and the variable that names the registrar, the machine the broker answered at the pane's own
// registration, which the pane's trade names.
const (
	paneIdentityKind = "pane"
	paneRegistrarVar = "AGENT_SECRETS_PANE_REGISTRAR"
)

// paneBrokerOwned are the variables that say how a pane trades at the secrets broker: those a broker
// pane is told by the runtime, and those of the box's machine identity, which it is never told. No
// operator's pane variable may name one under dispatch_token_broker (CheckBrokerPaneEnv).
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

// paneCallBound bounds one registration write or release; paneRetryInitial and paneRetryMax bound
// the wait after a renewal that failed for a reason a retry can change: the first wait is
// paneRetryInitial, each one after it doubles, up to paneRetryMax.
const (
	paneCallBound    = 30 * time.Second
	paneRetryInitial = 15 * time.Second
	paneRetryMax     = 5 * time.Minute
)

// paneRegistrationFile is the record of a launch's registration in the pane's agent-secrets
// directory (runtime.AgentSecretsDir), beside its key, which a restarted daemon reads to keep the
// registration of a pane it adopts written and to release it.
const paneRegistrationFile = "registration.json"

// paneBroker is the secrets broker a runtime under dispatch_token_broker registers its panes at,
// under the box's machine identity, which only the daemon's own process holds, and url its address,
// which every broker pane is told.
type paneBroker struct {
	client *cipher.Client
	url    string
}

// newPaneBroker is the pane broker of the daemon's environment environ: the broker
// AGENT_SECRETS_URL names and the machine identity AGENT_SECRETS_MACHINE_IDENTITY names, which the
// daemon's own trade presents. Either missing is an error naming it.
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

// pairs are the -e pairs a broker pane is told in place of DISPATCH_TOKEN_FILE, NAME=value each: the
// broker, the pane identity kind, registrar (the machine the broker answered at the pane's
// registration), the pane's own key directory keyDir, and DISPATCH_TOKEN_BROKER=1. Nothing of the
// box's machine identity is among them.
func (b *paneBroker) pairs(registrar, keyDir string) []string {
	return []string{
		cipherclient.BrokerURLVar + "=" + b.url, cipherclient.IdentityVar + "=" + paneIdentityKind, paneRegistrarVar + "=" + registrar,
		cipherclient.KeyDirVar + "=" + keyDir, shimwire.DispatchTokenBrokerVariable + "=1",
	}
}

// environValue reads environ, `os.Environ()` form, as os.Getenv reads the process's own: the first
// entry of a name, and "" for a name it has none of.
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

// paneRegistration is one broker pane's registration: the Oh My Pi session it runs, the RFC 7638
// thumbprint of its own key, and its launch's generation.
type paneRegistration struct {
	Session    string `json:"session"`
	Thumbprint string `json:"thumbprint"`
	Generation int64  `json:"generation"`
}

// paneIdentity is what a broker pane's launch makes before the launch lock: its registration, the
// key that registration binds, and whether the pane starts its session fresh, under
// `--session-id`, rather than resuming it.
type paneIdentity struct {
	registration paneRegistration
	key          []byte
	fresh        bool
}

// newPaneIdentity makes the identity of spec's pane: a fresh key, and the session the pane runs —
// for a fresh launch a new Oh My Pi session id (a UUIDv7, as the sandbox runtime chooses one), and
// for a resume the session it resumes: byID, the id a resume by the id alone named, else the id the
// claim recorded beside its file (runtime.SpawnSpec.ResumeSessionID), else the id the resumed
// file's name `<timestamp>_<id>.jsonl` gives (supervise.HoldFileID's rule). A resumed file whose
// name gives none is refused: the pane would trade under a session nobody registered.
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

// registerPane writes identity's key and the record of its registration into token's pane's
// agent-secrets directory (runtime.AgentSecretsDir) — the directory and both files at the mode and
// in the group a pane reads them by (paneuser.Modes), owner-only with no pane user — and then
// registers it at the broker, its caller holding the launch lock past the refusal of a live claim.
// It answers the directory, the pane's AGENT_SECRETS_KEY_DIR, and the machine the broker answered
// as the registration's registrar, the pane's AGENT_SECRETS_PANE_REGISTRAR.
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

// writePaneRegistration is one write of reg at the broker, bounded by paneCallBound.
func (r *Runtime) writePaneRegistration(ctx context.Context, reg paneRegistration) (cipher.PaneSessionRow, error) {
	ctx, cancel := context.WithTimeout(ctx, paneCallBound)
	defer cancel()
	return r.paneBroker.client.RegisterPaneSession(ctx, reg.Session, reg.Thumbprint, reg.Generation)
}

// paneSession is a broker pane's registration as the runtime keeps it written: the incarnation of
// the pane it is for, the registration, and the stop of its renewal, which returns once a write in
// flight has been answered.
type paneSession struct {
	incarnation  string
	registration paneRegistration
	stop         func()
}

// keepPaneSession keeps the registration of token's pane of incarnation written: again
// cipher.RegistrationRenewal after each write the broker takes — the first at once where now is
// set, for a pane adopted after a restart, whose last write may be hours old — and after a write
// that failed for a reason a retry can change on a backoff from paneRetryInitial doubling to
// paneRetryMax; a permanent refusal ends it, logged at Error. Its waits run on the runtime's clock.
// A renewal the runtime kept for an earlier pane of the claim is stopped first. The process watch
// owns the registration: its every removal ends the renewal (untrack, untrackClaim, adoptExactly),
// and a renewal kept for an incarnation the runtime no longer watches — a sweep found the pane gone
// after its launch or adoption published the watch and before this call — is ended at once.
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

// endPaneSession ends the registration the runtime keeps for token's pane where it keeps one for
// incarnation ("" for whichever it keeps): it stops the renewal, waiting for a write in flight, and
// then releases the registration at the broker (releasePane). It does nothing for a claim it keeps
// none for, which every claim is under a runtime with no broker.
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

// releasePane releases reg at the broker, bounded by paneCallBound whatever its caller's context:
// from then on no trade under it is admitted. A release the broker did not answer is logged at
// Warn and not tried again: the pane it was for has ended, and the registration lapses a day after
// its last write.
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

// releaseUnopened releases the registration of a broker pane whose launch failed after it
// registered, so no trade under it is admitted for a pane that never ran; identity nil is a launch
// that registered nothing.
func (r *Runtime) releaseUnopened(token claim.Token, identity *paneIdentity) {
	if identity != nil {
		r.releasePane(token, identity.registration)
	}
}

// keepAdoptedPaneSessions takes up the registration of each pane in located that the runtime keeps
// none for, from the record its launch left beside its key (paneRegistrationFile), writing it at
// once and then on the renewal's schedule: the panes a daemon recorded before it restarted. A pane
// with no record — one launched with no broker, or a Claude Code pane — has nothing to keep; a
// record that cannot be read is logged, and its pane's registration lapses a day after its last
// write.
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
