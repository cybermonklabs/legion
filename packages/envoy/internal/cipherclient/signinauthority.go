package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/ctxlock"
)

// SignInsDir is the directory that holds one record per person, so `agent-secrets login`, which
// writes them, and every reader of them name one directory in one place.
const SignInsDir = "signins"

// SignInDirVar names the directory a machine keeps its sign-ins in, for a deployment that
// places it itself; unset, SignIns answers the XDG state directory below.
const SignInDirVar = "AGENT_SECRETS_SIGNIN_DIR"

// SignIns is the sign-in store of the process reading getenv: SignInDirVar where it names one,
// and otherwise $XDG_STATE_HOME/agent-secrets/signins, which is $HOME/.local/state/… where
// XDG_STATE_HOME is unset, as the XDG base directory specification defines it.
//
// It is the state directory and not the key directory, where a session's own key and enrollment
// live, because the two have opposite lifetimes. A key directory is $XDG_RUNTIME_DIR, which a
// reboot and the user's last logout both empty, and that is right for a session's key: the
// session ends with the box. A sign-in must outlive both. Signing in is a person at a keyboard
// completing a device grant, and the broker goes on listing the sign-in until that person
// revokes it (store.PersonSignIns), so a box that loses its record at every reboot asks for
// that ceremony again and leaves a row behind whose box key no longer exists anywhere.
func SignIns(getenv func(string) string) SignInStore {
	if dir := getenv(SignInDirVar); dir != "" {
		return SignInStore{Dir: dir}
	}
	state := getenv("XDG_STATE_HOME")
	if state == "" {
		state = filepath.Join(getenv("HOME"), ".local", "state")
	}
	return SignInStore{Dir: filepath.Join(state, "agent-secrets", SignInsDir)}
}

// Authority is a launcher credential as the process holding its key sees it: the credential the
// broker minted, the key every launcher proof under it is signed with, and the person it acts
// for.
//
// Operator is empty for a machine's own credential, which carries no person, and an enrolment
// signed with such a credential must state no operator at all: the broker records the
// credential's own operator whatever is sent, and refuses an enrolment that states one the
// credential does not carry — any operator at all under a credential that carries none
// (enroll.Service.Create, ErrOperatorMismatch).
type Authority struct {
	Key          *ecdsa.PrivateKey
	CredentialID string
	Operator     string
}

// SignInAuthority is the launcher credential of the person signed in on this box, kept live for
// a process that enrols sessions under it. The zero value answers nothing: Store, Machine, Flow
// and BrokerURL are all required.
type SignInAuthority struct {
	Store     SignInStore
	Person    string
	Machine   Source
	Flow      *DeviceFlow
	BrokerURL cipheraddr.Address
	HTTP      *http.Client
	Log       *slog.Logger
	now       func() time.Time

	mu             ctxlock.Mutex
	held           *Client
	heldFor        string
	heldCredential string
	refused        map[string]bool
}

// Current is the launcher credential a session enrolling now acts under, or nil where this box
// offers none and the caller's own machine credential is what the session enrols under.
//
// It reads the store on every call rather than once at start, so a sign-in made or revoked
// while the process runs changes the next enrolment with no restart: the answer is never older
// than the enrolment it decides. Asking costs a read of one small directory, not a trade — the
// client holds one access token live and trades again only before that token lapses.
//
// Nobody signed in here is nil and no error, and so is a sign-in refused for good — the person
// revoked it, or the issuer no longer honours their refresh token — which is remembered so the
// next enrolment does not ask again. A refusal a later trade could still cure, an outage (a 408
// or the broker's 429) and a clock-skewed DPoP proof among them, is an error rather than that:
// remembering one of those would enrol every later session under this machine for the life of
// the process. Every other failure is an error too, which a caller must not read as "nobody is
// signed in": a broker that did not answer says nothing about who is signed in here, and a box
// with two sign-ins and nothing naming which is refused by name rather than acting as either
// (SignInStore.Choose).
//
// One call at a time reads and renews the held credential, and a call that finds another doing
// so waits for it only as long as its own ctx lives: once ctx ends it answers an error that
// wraps ctx's (SignInWaitEnded), so its own bound, and not the other call's trade, decides when
// it answers.
func (a *SignInAuthority) Current(ctx context.Context) (*Authority, error) {
	if a.Machine == nil || a.Flow == nil {
		return nil, errors.New("brokerclient: a sign-in's authority needs this machine's own identity and the sign-in client that renews the person's")
	}
	record, err := a.Store.Choose(a.Person)
	switch {
	case errors.Is(err, ErrNoSignIn):
		return nil, nil
	case err != nil:
		return nil, err
	}

	if err := a.mu.LockContext(ctx); err != nil {
		return nil, fmt.Errorf("%s: %w", SignInWaitEnded(record.Person, err), err)
	}
	defer a.mu.Unlock()
	name := record.Person + "\x00" + record.Thumbprint
	if a.refused[name] {
		return nil, nil
	}
	if a.held == nil || a.heldFor != name {
		key, err := record.Key()
		if err != nil {
			return nil, err
		}
		client, err := New(Config{
			BrokerURL: a.BrokerURL,
			Key:       key,
			Subject:   &PersonIdentity{Flow: a.Flow, RefreshToken: record.RefreshToken, Person: record.Person},
			Actor:     a.Machine,
			Session:   SessionFor(record),
			HTTP:      a.HTTP,
			Log:       a.Log,
			Now:       a.now,
		})
		if err != nil {
			return nil, err
		}
		a.held, a.heldFor, a.heldCredential = client, name, ""
	}
	token, err := a.held.Token(ctx)
	if IsFinalRefusal(err) {
		code := "invalid_grant"
		var refusal *RefusedError
		if errors.As(err, &refusal) {
			code = a.BrokerURL.Words(refusal.Code)
		}
		a.markRefused(name, record.Person, code)
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("trade %s's sign-in on this machine: %w", record.Person, err)
	}
	if token.CredentialID == "" {
		return nil, fmt.Errorf("the broker took %s's sign-in but named no launcher credential, so no session can enrol under it", record.Person)
	}
	a.heldCredential = token.CredentialID
	return &Authority{Key: a.held.Key(), CredentialID: token.CredentialID, Operator: record.Person}, nil
}

// SignedIn names the sign-in Current would act under, read from the store with no trade and no
// wait for a trade in progress: its person, and its box key's thumbprint, which no other sign-in
// shares, since each `agent-secrets login` makes a key of its own. Both are empty, with no error,
// where nobody is signed in here. A store it cannot read, or two sign-ins with nothing naming
// which, is an error, as it is for Current. A sign-in the broker has refused for good is still
// named: it is still on the box, though Current trades it no more.
func (a *SignInAuthority) SignedIn() (person, thumbprint string, err error) {
	record, err := a.Store.Choose(a.Person)
	switch {
	case errors.Is(err, ErrNoSignIn):
		return "", "", nil
	case err != nil:
		return "", "", err
	}
	return record.Person, record.Thumbprint, nil
}

// SignInWaitEnded says how a wait for person's sign-in on this machine, which another call holds
// while it trades (Current, Refused), ended with err, its context's error: "timed out waiting
// for …" when the context's deadline passed, and "wait for …" when it was cancelled. A message
// made from it wraps err after it, so errors.Is still reads the context's error.
func SignInWaitEnded(person string, err error) string {
	wait := "wait for "
	if errors.Is(err, context.DeadlineExceeded) {
		wait = "timed out waiting for "
	}
	return wait + person + "'s sign-in on this machine, which another call holds while it trades"
}

// SessionFor is the session name a person's trade on this box asks under. The exchange fixes
// none for a sign-in and requires the request to name one (the google identity provider's person
// decision, ErrSessionRequired), and a session name belongs to one identity, so the name this
// machine trades its own identity under (SessionVar) is not this trade's: the broker admits a
// person's trade under a name the machine holds only at a trade where the machine's own would be
// granted, and a person's trade under it first would hold it for the person and refuse the machine
// its own name. This name is the person's own and the same on every
// trade of that sign-in: their address and the box key's thumbprint, which is what tells two
// boxes of one person apart on the sign-ins page itself. It is never read back here — a caller
// of this package wants the launcher credential, not the access token — but the broker records
// who a name belongs to, so it must be theirs.
//
// It is exported because `agent-secrets login` makes the very first trade of a sign-in, before
// any record is written, and that trade must ask under the same name every later one does.
func SessionFor(record SignInRecord) string {
	name := "signin-" + record.Person
	if thumbprint := record.Thumbprint; thumbprint != "" {
		name += "-" + thumbprint[:min(12, len(thumbprint))]
	}
	return name
}

// Refused is how a caller tells this authority that the broker rejected a launcher proof signed
// with the credential Current answered: the sign-in behind it has ended, or the credential has
// lapsed, so the token in hand is not worth presenting again. The next Current trades afresh,
// which either answers a live credential or is refused and falls back to the machine, so one
// enrolment settles in one call rather than failing for the caller to retry. A credential this
// authority no longer holds — a trade since has replaced it — is nothing to do.
//
// It waits for a Current in progress as Current waits for another: a ctx that ends first
// answers its error and records nothing, so the credential stays held until a trade replaces it
// or the broker, refusing it again, tells this authority again.
func (a *SignInAuthority) Refused(ctx context.Context, credentialID string) error {
	if err := a.mu.LockContext(ctx); err != nil {
		return err
	}
	defer a.mu.Unlock()
	if credentialID != "" && credentialID == a.heldCredential {
		a.held, a.heldFor, a.heldCredential = nil, "", ""
	}
	return nil
}

func (a *SignInAuthority) markRefused(name, person, code string) {
	if a.refused == nil {
		a.refused = map[string]bool{}
	}
	a.refused[name] = true
	a.held, a.heldFor, a.heldCredential = nil, "", ""
	if a.Log != nil {
		a.Log.Warn("this machine's sign-in was refused; sessions enrol under this machine's own authority",
			"person", person, "code", code)
	}
}
