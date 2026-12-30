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

var signInTimeout = 15 * time.Minute

var approvePollInterval = 5 * time.Second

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

const signInTradeTimeout = 2 * time.Minute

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
	machine, skipped, err := machineSourceAt(ctx, base, true)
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
		UserAgent:      brokerUserAgent,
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
		if earlier, err := store.Read(store.Path(record.Person)); err == nil {
			earlierKey = earlier.Thumbprint
		}
	}
	if err := store.Write(record); err != nil {
		return err
	}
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

func shortKey(thumbprint string) string {
	if len(thumbprint) > 12 {
		return "key " + thumbprint[:12] + "…"
	}
	return "key " + thumbprint
}

func approvePage(verificationURI string) string {
	if base := approveURL(); base != "" {
		return redact.URL(base+"/credentials/machine") + " (AGENT_SECRETS_APPROVE_URL names its origin)"
	}
	if verificationURI != "" {
		return redact.URL(verificationURI)
	}
	return ""
}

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

func waitForSignInApprove(ctx context.Context, client *cipherclient.Client, expiresAt time.Time) error {
	ticker := time.NewTicker(approvePollInterval)
	defer ticker.Stop()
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

func signInPrompt(page, code string) string {
	return "To sign in, open " + redact.URL(page) + " and type the code " + redact.OneLine(code)
}

func keyPEM(key *ecdsa.PrivateKey) []byte {
	pemBytes, err := encodeKeyPEM(key)
	if err != nil {
		panic("agent-secrets: a key this process made could not be written: " + err.Error())
	}
	return pemBytes
}

type launcherKeySigner struct {
	key          *ecdsa.PrivateKey
	credentialID string
}

func (l *launcherKeySigner) Sign(method, url string) (string, error) {
	return proof.SignLauncher(l.key, l.credentialID, method, url, time.Now())
}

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
	raw, err := newClient(base).doProof(ctx, &launcherKeySigner{key: key, credentialID: credentialID},
		"POST", "/v1/enrollments", body)
	if err != nil {
		return "", fmt.Errorf("register %s's session on this machine: %w", who, err)
	}
	var answer struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil || answer.EnrollmentID == "" {
		return "", fmt.Errorf("the broker registered %s's session but named no enrollment", who)
	}
	return answer.EnrollmentID, nil
}

func registerSignInSession(ctx context.Context, base cipheraddr.Address, store cipherclient.SignInStore, record cipherclient.SignInRecord, boxKey *ecdsa.PrivateKey, bound bool) (cipherclient.SignInRecord, error) {
	if base.Empty() {
		return record, fmt.Errorf("%s is required: it names the secrets broker %s's session registers at", brokerURLVar, record.Person)
	}
	token, err := tradeSignIn(ctx, base, record, boxKey)
	if err != nil {
		return record, err
	}
	enrollment, err := enrollUnderCredential(ctx, base, boxKey, record.Thumbprint, token.CredentialID, record.Person)
	if err != nil {
		return record, err
	}
	if bound {
		return store.UpdateBoundEnrollment(record, enrollment)
	}
	return store.UpdateEnrollment(record, enrollment)
}

func tradeSignIn(ctx context.Context, base cipheraddr.Address, record cipherclient.SignInRecord, boxKey *ecdsa.PrivateKey) (*cipherclient.Token, error) {
	flow, err := signInRenewal(record)
	if errors.Is(err, errSignInUnrenewable) {
		return nil, cipherclient.WithHint(err, cipherclient.FailureSignInRefused)
	}
	if err != nil {
		return nil, err
	}
	machine, skipped, err := machineSourceAt(ctx, base, true)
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
		UserAgent: brokerUserAgent,
	})
	if err != nil {
		return nil, err
	}
	token, err := client.Token(ctx)
	if err != nil {
		return nil, err
	}
	if token.CredentialID == "" {
		return nil, fmt.Errorf("the broker took %s's sign-in but named no launcher credential, so no session can be registered under it", record.Person)
	}
	return token, nil
}

var errSignInUnrenewable = errors.New("this machine cannot renew the sign-in")

type unrenewableSignIn struct{ reason, why string }

func (e *unrenewableSignIn) Error() string        { return e.reason }
func (e *unrenewableSignIn) Is(target error) bool { return target == errSignInUnrenewable }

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
