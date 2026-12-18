// packages/envoy/cmd/cipher/login.go
//
// `agent-secrets login`: the one command a person runs to sign in on a machine.
//
// It makes a box key, runs Google's device authorization grant (RFC 8628) for whoever is at the
// keyboard — asking for `openid` and `email` and nothing else, so the grant they give reaches
// nothing of theirs but who they are — and trades their identity token at the broker with this
// machine's own as the actor token. The broker records the sign-in against the box key's
// thumbprint and answers an access token that names the person and the machine, with a launcher
// credential of its own, under which this person's session on this machine enrolls.
//
// With --approve, the first trade asks for Dispatch's approve scope. The CLI keeps the person
// sign-in before it prints the approval code and polls for the person's decision.
//
// Nothing of the person's travels beyond the broker: the key is made here and only its public
// half is ever sent, and the refresh token is kept beside it in that person's own record, mode
// 0600 in a 0700 directory (cipherclient.SignIns).
package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
)

// signInTimeout bounds a whole sign-in, the person's walk to another device included. The device
// code the issuer mints lives about as long.
var signInTimeout = 15 * time.Minute

// approvePollInterval is the default device-grant interval in RFC 8628.
var approvePollInterval = 5 * time.Second

// cmdLogin implements "login".
func cmdLogin(args []string, stdout, stderr io.Writer) int {
	flagArgs, positional := splitArgs(args, nil)
	flags := newFlagSet("login", stderr)
	approve := flags.Bool("approve", false, "Request Dispatch's approve scope for this sign-in")
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	if len(positional) > 0 {
		return refuseUnexpectedArgument(stderr, "login")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	err := login(ctx, stdout, stderr, *approve)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets login: %v\n", err)
		var decision *signInApproveError
		if errors.As(err, &decision) {
			if decision.state == oauthwire.ApproveRequestRefused {
				return exitDenied
			}
			return exitPending
		}
		return 1
	}
	return 0
}

// signInTradeTimeout bounds the trade of the person's identity inside the sign-in. The token
// client waits out a broker's 503 for as long as its context's deadline leaves room
// (cipherclient's Token), and the broker answers one while it cannot read the key set of the
// person's or the machine's issuer; inside signInTimeout alone the trade would wait for what is
// left of it, so this gives the trade two minutes of its own and the person at the terminal
// learns of such an outage within them.
const signInTradeTimeout = 2 * time.Minute

// login runs the whole sign-in ceremony and keeps the sign-in before waiting for any approve
// request its opening trade starts.
func login(ctx context.Context, stdout, stderr io.Writer, approve bool) error {
	base := brokerBaseURL()
	if base.Empty() {
		return fmt.Errorf("%s is required: it names the secrets broker this sign-in is recorded at", brokerURLVar)
	}
	flow, err := cipherclient.SignInFlow(clientGetenv)
	if err != nil {
		return err
	}
	if flow == nil {
		return fmt.Errorf("this machine is told of no sign-in client: set %s and %s to the device-flow client a person signs in with",
			cipherclient.SignInClientIDVar, cipherclient.SignInClientSecretFileVar)
	}
	machine, skipped, err := machineSource(ctx, true)
	if err != nil {
		return err
	}
	if machine == nil {
		return fmt.Errorf("a person signs in on a machine, and this machine proves no identity of its own (%s); set %s (%s or %s) to name one",
			joinSkipped(skipped), cipherclient.IdentityVar, cipherclient.IdentityMetadata, cipherclient.IdentityPool)
	}
	boxKey, err := proof.NewKey()
	if err != nil {
		return fmt.Errorf("make this machine's box key: %w", err)
	}
	thumbprint, err := proof.Thumbprint(&boxKey.PublicKey)
	if err != nil {
		return err
	}

	authorization, err := flow.Start(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintln(stderr, signInPrompt(authorization.VerificationURI, authorization.UserCode))
	signedIn, err := flow.Wait(ctx, authorization)
	if err != nil {
		return err
	}

	record := cipherclient.SignInRecord{
		Person: signedIn.Person, Issuer: flow.Issuer, ClientID: flow.ClientID,
		RefreshToken: signedIn.RefreshToken, BoxKey: string(keyPEM(boxKey)), Thumbprint: thumbprint,
		SignedInAt: time.Now().UTC(),
	}
	cfg := cipherclient.Config{
		BrokerURL:      base,
		Key:            boxKey,
		Subject:        &cipherclient.PersonIdentity{Flow: flow, RefreshToken: signedIn.RefreshToken, Person: signedIn.Person},
		Actor:          machine,
		Session:        cipherclient.SessionFor(record),
		HTTP:           cipherclient.HTTPClient(),
		ApproveRequest: approve,
	}
	client, err := cipherclient.New(cfg)
	if err != nil {
		return err
	}
	tradeCtx, cancelTrade := context.WithTimeout(ctx, signInTradeTimeout)
	token, err := client.Token(tradeCtx)
	cancelTrade()
	if err != nil {
		return err
	}
	if token.CredentialID == "" {
		return fmt.Errorf("the broker took the sign-in but named no launcher credential, so this machine can enrol no session for %s", signedIn.Person)
	}
	if record.EnrollmentID, err = enrollUnderCredential(ctx, base, boxKey, thumbprint, token.CredentialID, signedIn.Person); err != nil {
		return err
	}
	store := cipherclient.SignIns(homeGetenv)
	var earlierKey string
	if approve {
		// Read only this person's record. An unreadable old record does not prevent its replacement.
		if earlier, err := store.Read(store.Path(record.Person)); err == nil {
			earlierKey = earlier.Thumbprint
		}
	}
	if err := store.Write(record); err != nil {
		return err
	}
	// The enrollment is the broker's, so it prints as the broker's address lets its answer print
	// (cipheraddr.Address.Words); the record keeps it as it came. The person is the one Google's
	// identity token names.
	fmt.Fprintf(stdout, "%s is signed in on this machine (enrollment %s)\n", record.Person, idWords(base, record.EnrollmentID))
	if approve {
		if earlierKey != "" {
			fmt.Fprintf(stderr, "Your earlier sign-in (%s) stays live. Revoke it in Dispatch's Settings.\n", redact.OneLine(shortKey(earlierKey)))
		}
		request := token.ApproveRequest
		if request == nil {
			return errors.New("the broker opened no approve request. The sign-in holds person alone.")
		}
		page := approvePage(request.VerificationURI)
		if page == "" {
			page = "Dispatch's machine-login page (/credentials/machine)"
		}
		fmt.Fprintf(stderr, "Open %s. Enter code %s. Confirm only if the page shows the same box key (%s).\n",
			page, redact.OneLine(request.Code), shortKey(thumbprint))

		// Only the opening trade requests approve. The polls prove the same key and use the same
		// session name, but ask only for the sign-in's current token.
		cfg.ApproveRequest = false
		poller, err := cipherclient.New(cfg)
		if err != nil {
			return err
		}
		if err := waitForSignInApprove(ctx, poller, request.ExpiresAt); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "The sign-in holds approve. Sessions started before this sign-in act under the sign-in they started with until they restart.")
	}
	return nil
}

// shortKey is the box-key label Dispatch shows beside the approve choice.
func shortKey(thumbprint string) string {
	if len(thumbprint) > 12 {
		return "key " + thumbprint[:12] + "…"
	}
	return "key " + thumbprint
}

// approvePage prefers the configured Dispatch origin, then the broker's verification URL.
// It returns "" when neither is known.
func approvePage(verificationURI string) string {
	if base := approveURL(); base != "" {
		// The page prints as internal/redact's URL prints it - whole when it is a plain http(s)
		// URL, redact.NotPrinted otherwise - beside the setting that names its origin, which is
		// where a person who pasted a credential in place of Dispatch's address finds it.
		return redact.URL(base+"/credentials/machine") + " (AGENT_SECRETS_APPROVE_URL names its origin)"
	}
	if verificationURI != "" {
		// The broker's page, as the helper relayed it for machine login, prints as the page
		// above does: whole when it is a plain http(s) URL, redact.NotPrinted otherwise, so a
		// user, a password, a query or a control character in it does not print.
		return redact.URL(verificationURI)
	}
	return ""
}

// signInApproveError ends the approve wait without undoing the recorded person sign-in.
type signInApproveError struct {
	state     string
	stopped   error
	expiresAt time.Time
}

func (e *signInApproveError) Error() string {
	const retry = " The sign-in holds person alone and stays live until revoked in Dispatch's Settings." +
		" A new `agent-secrets login --approve` asks again with a new box key."
	switch e.state {
	case oauthwire.ApproveRequestRefused:
		return "the approve request was refused." + retry
	case oauthwire.ApproveRequestExpired:
		return "the approve request expired undecided." + retry
	}
	reason := "the approve wait timed out."
	if errors.Is(e.stopped, context.Canceled) {
		reason = "the approve wait was interrupted."
	}
	until := "it expires"
	if !e.expiresAt.IsZero() {
		until = e.expiresAt.Format(time.RFC3339Nano)
	}
	return reason + retry + " You can still decide the code on the page until " + until + "."
}

// waitForSignInApprove trades again at each tick, never reading a cached token as a decision.
// Transient errors leave the sign-in waiting until the next tick or the deadline.
func waitForSignInApprove(ctx context.Context, client *cipherclient.Client, expiresAt time.Time) error {
	ticker := time.NewTicker(approvePollInterval)
	defer ticker.Stop()
	// This client starts with no held token. After each pending poll, drop its token before
	// asking again: a cached person token cannot tell us whether the person has decided.
	var token *cipherclient.Token
	for {
		select {
		case <-ctx.Done():
			return &signInApproveError{stopped: ctx.Err(), expiresAt: expiresAt}
		case <-ticker.C:
		}
		client.Drop(token)
		var err error
		token, err = client.Token(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return &signInApproveError{stopped: ctx.Err(), expiresAt: expiresAt}
			}
			if cipherclient.IsFinalRefusal(err) {
				return err
			}
			continue
		}
		for scope := range strings.FieldsSeq(token.Scope) {
			if scope == oauthwire.ScopeApprove {
				return nil
			}
		}
		if request := token.ApproveRequest; request != nil {
			switch request.State {
			case oauthwire.ApproveRequestRefused, oauthwire.ApproveRequestExpired:
				return &signInApproveError{state: request.State}
			}
		}
	}
}

// signInPrompt is the line that tells a person where to sign in and what to type there: the
// issuer's verification page and user code, both the issuer's text. The page prints as
// internal/redact's URL prints it - whole where it is a plain http(s) URL, redact.NotPrinted
// otherwise, so a page that carries a user, a password or a query does not print - and the code
// on one line (redact.OneLine), so a line break in it cannot start a line of its own.
func signInPrompt(page, code string) string {
	return "To sign in, open " + redact.URL(page) + " and type the code " + redact.OneLine(code)
}

// keyPEM is a key as the bytes a record keeps, failing nothing: a key this process just made
// always marshals.
func keyPEM(key *ecdsa.PrivateKey) []byte {
	pemBytes, err := encodeKeyPEM(key)
	if err != nil {
		// An ECDSA key made by crypto/ecdsa always marshals; a failure here is a broken build.
		panic("agent-secrets: a key this process made could not be written: " + err.Error())
	}
	return pemBytes
}

// launcherKeySigner signs a launcher call with a credential this machine holds the key of: the
// box key a sign-in made, and the credential the trade minted under it. The helper's own
// launcher proofs are signed the same way, by the helper, with the key it holds.
type launcherKeySigner struct {
	key          *ecdsa.PrivateKey
	credentialID string
}

func (l *launcherKeySigner) Sign(method, url string) (string, error) {
	return proof.SignLauncher(l.key, l.credentialID, method, url, time.Now())
}

// enrollUnderCredential registers a session on this machine under the launcher credential a
// trade minted, and answers its enrollment id. who names whose session it is, for the refusal
// alone: a person's address, or the machine itself.
//
// It states no operator. An enrollment's operator is its credential's — the person a sign-in
// recorded, or nobody at all for a machine, whose session is its fleet's service's — and a
// stated operator that names anyone else, or any operator at all under a service credential, is
// refused (enroll.Service.Create, ErrOperatorMismatch).
//
// For a person, the key enrolled is the box key itself: one key per person per machine, which
// the broker already knows as the sign-in's, signs that session's proofs too. For a machine, it
// is the key the process made to prove the trade.
//
// The enrollment id is the broker's text, or the text of whatever answers in its place, which can
// echo the launcher proof the registration carried. It is held as redact.RemoteText with that
// request's record, and answered only as RemoteText.SendBack answers it: every later call signs
// with it and a sign-in's record keeps it, so an id the rule does not print as it came is refused
// here, not printed, and kept nowhere.
func enrollUnderCredential(ctx context.Context, base cipheraddr.Address, key *ecdsa.PrivateKey, thumbprint, credentialID, who string) (string, error) {
	hostname, err := os.Hostname()
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]any{
		"kind": "session", "runtime_id": hostname, "thumbprint": thumbprint,
	})
	if err != nil {
		return "", err
	}
	enrolled, err := newClient(base).doProof(ctx, &launcherKeySigner{key: key, credentialID: credentialID},
		"POST", "/v1/enrollments", body)
	if err != nil {
		return "", fmt.Errorf("register %s's session on this machine: %w", who, err)
	}
	var answer struct {
		EnrollmentID redact.RemoteText `json:"enrollment_id"`
	}
	if err := enrolled.Decode(&answer); err != nil || answer.EnrollmentID.IsEmpty() {
		return "", fmt.Errorf("the broker registered %s's session but named no enrollment", who)
	}
	enrollmentID, sent := answer.EnrollmentID.SendBack()
	if !sent {
		return "", fmt.Errorf("the broker registered %s's session, but its enrollment id is text the rule does not print as it came (not printed), so this machine signs with it nowhere", who)
	}
	return enrollmentID, nil
}

// registerSignInSession registers this person's session on this machine for a record that holds
// no enrollment yet: it trades the kept sign-in for an access token (tradeSignIn), enrolls the box
// key under the launcher credential that trade mints, and keeps the enrollment in the record. A
// machine or a sign-in client the deployment no longer configures is refused by name, and so is a
// record made with another client than this machine now has, since nothing here could renew that
// person's identity token (signInRenewal).
func registerSignInSession(ctx context.Context, record cipherclient.SignInRecord, boxKey *ecdsa.PrivateKey) (cipherclient.SignInRecord, error) {
	base := brokerBaseURL()
	if base.Empty() {
		return record, fmt.Errorf("%s is required: it names the secrets broker %s's session registers at", brokerURLVar, record.Person)
	}
	token, err := tradeSignIn(ctx, base, record, boxKey)
	if err != nil {
		return record, err
	}
	if record.EnrollmentID, err = enrollUnderCredential(ctx, base, boxKey, record.Thumbprint, token.CredentialID, record.Person); err != nil {
		return record, err
	}
	return record, cipherclient.SignIns(homeGetenv).Write(record)
}

// tradeSignIn trades record's sign-in on this machine at the broker base names: a fresh identity
// token minted from the person's kept refresh token, presented beside this machine's own identity
// under the person's own session name (cipherclient.SessionFor). The broker answers the launcher
// credential the sign-in holds on this box, with its expiry moved to the new identity token's
// (token.CredentialExpiresAt): the same credential row at every trade of the same box key, so a
// session enrolled under it renews on. registerSignInSession enrolls under it, and a sign-in's
// renewer trades again before it expires (signin_renewer.go), since the broker renews no
// sign-in's session past it (enroll.Service.Renew, ErrSignInCredentialEnded). A sign-in this
// machine cannot renew is errSignInUnrenewable (signInRenewal).
func tradeSignIn(ctx context.Context, base cipheraddr.Address, record cipherclient.SignInRecord, boxKey *ecdsa.PrivateKey) (*cipherclient.Token, error) {
	flow, err := signInRenewal(record)
	if errors.Is(err, errSignInUnrenewable) {
		return nil, cipherclient.WithHint(err, cipherclient.FailureSignInRefused)
	}
	if err != nil {
		return nil, err
	}
	machine, skipped, err := machineSource(ctx, true)
	if err != nil {
		return nil, err
	}
	if machine == nil {
		return nil, fmt.Errorf("a person's session acts on a machine, and this machine proves no identity of its own (%s); set %s to name one", joinSkipped(skipped), cipherclient.IdentityVar)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: base,
		Key:       boxKey,
		Subject:   &cipherclient.PersonIdentity{Flow: flow, RefreshToken: record.RefreshToken, Person: record.Person},
		Actor:     machine,
		Session:   cipherclient.SessionFor(record),
		HTTP:      cipherclient.HTTPClient(),
	})
	if err != nil {
		return nil, err
	}
	token, err := client.Token(ctx)
	if err != nil {
		// The broker's own words name the cure where one exists, and an ended sign-in carries
		// its own hint, so a failed trade adds none (cipherclient.Hint).
		return nil, err
	}
	if token.CredentialID == "" {
		return nil, fmt.Errorf("the broker took %s's sign-in but named no launcher credential, so no session can be registered under it", record.Person)
	}
	return token, nil
}

// errSignInUnrenewable is what signInRenewal answers, through unrenewableSignIn, for a sign-in
// this machine cannot renew.
var errSignInUnrenewable = errors.New("this machine cannot renew the sign-in")

// unrenewableSignIn is why this machine cannot renew a sign-in: reason in the words a refusal
// prints as they stand, and why, the same cause in a clause that names neither the person nor the
// cure, for the line that says the chain passed the sign-in over (signInPassedOver). It is
// errSignInUnrenewable to errors.Is.
type unrenewableSignIn struct{ reason, why string }

func (e *unrenewableSignIn) Error() string        { return e.reason }
func (e *unrenewableSignIn) Is(target error) bool { return target == errSignInUnrenewable }

// signInRenewal is the device-flow client this machine renews record's identity token with. It
// is errSignInUnrenewable, saying why, where this machine is told of no sign-in client, or of
// another client than the one the person signed in with: nothing here could renew that sign-in.
// A sign-in client it cannot read (one of its two settings alone, a secret file it cannot open)
// is that error, which is not errSignInUnrenewable.
func signInRenewal(record cipherclient.SignInRecord) (*cipherclient.DeviceFlow, error) {
	flow, err := cipherclient.SignInFlow(clientGetenv)
	if err != nil {
		return nil, err
	}
	switch {
	case flow == nil:
		return nil, &unrenewableSignIn{
			reason: fmt.Sprintf("this machine is told of no sign-in client, so %s's sign-in cannot be renewed: set %s and %s, then sign in again",
				record.Person, cipherclient.SignInClientIDVar, cipherclient.SignInClientSecretFileVar),
			why: fmt.Sprintf("no sign-in client is set (%s and %s)", cipherclient.SignInClientIDVar, cipherclient.SignInClientSecretFileVar),
		}
	case record.ClientID != "" && record.ClientID != flow.ClientID:
		return nil, &unrenewableSignIn{
			reason: fmt.Sprintf("%s signed in with another client than this machine now has (%s), so their sign-in cannot be renewed",
				record.Person, record.ClientID),
			why: fmt.Sprintf("it was made with the sign-in client %s, and this machine has %s", record.ClientID, flow.ClientID),
		}
	}
	return flow, nil
}
