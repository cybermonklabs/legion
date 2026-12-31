package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSessionClientRequiresAConfiguredBrokerRoute(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	for _, row := range []struct {
		name          string
		env           map[string]string
		gap           string
		notConfigured bool
	}{
		{"no broker", map[string]string{IdentityVar: "kubernetes"}, "AGENT_SECRETS_URL names no secrets broker to trade it at", true},
		{"no identity", map[string]string{BrokerURLVar: "https://broker.example"}, "AGENT_SECRETS_MACHINE_IDENTITY names no identity this machine proves", true},
		{"wrong scheme", map[string]string{BrokerURLVar: "file:///broker", IdentityVar: "kubernetes", MachineTokenFileVar: "/unused"}, "AGENT_SECRETS_URL is not an http or https URL", false},
		{"incomplete identity", map[string]string{BrokerURLVar: "https://broker.example", IdentityVar: "pane"}, "AGENT_SECRETS_PANE_REGISTRAR is required by AGENT_SECRETS_MACHINE_IDENTITY=pane", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			getenv := getenvOf(row.env)
			for where, err := range map[string]error{"BrokerRoute": BrokerRoute(getenv), "NewSessionClient": sessionClientSetupError(ctx, getenv)} {
				if !row.notConfigured && row.name == "wrong scheme" && where == "BrokerRoute" {
					continue
				}
				if err == nil || !strings.Contains(err.Error(), row.gap) || errors.Is(err, ErrNoBrokerRoute) != row.notConfigured {
					t.Errorf("%s: %v, want %q and missing route=%t", where, err, row.gap, row.notConfigured)
				}
			}
		})
	}
	getenv := getenvOf(map[string]string{BrokerURLVar: "https://broker.example", IdentityVar: "kubernetes", MachineTokenFileVar: "/must-not-be-opened"})
	if err := BrokerRoute(getenv); err != nil {
		t.Fatalf("BrokerRoute with a syntactically configured machine: %v", err)
	}
}

func TestSessionClientPassesOverOnlyAnEndedSignInEnrollment(t *testing.T) {
	t.Parallel()
	const enrollment = "fixture-enrollment"
	type passOver struct {
		name                string
		status              int
		code, text, failure string
	}
	rows := []passOver{
		{"ended", http.StatusUnauthorized, "ENROLLMENT_NOT_LIVE", "enrollment is not live", ""},
		{"older broker ended", http.StatusUnauthorized, "PROOF_INVALID", "proof invalid: not live", ""},
		{"live", http.StatusOK, "", "", "names no sign-in client"},
		{"unregistered code", http.StatusBadRequest, unregisteredSelfCode, "fixture response", "HTTP 400"},
	}
	for _, refusal := range enrollmentSelfRefusals(t) {
		var status int
		var code string
		if _, err := fmt.Sscanf(refusal, "%d %s", &status, &code); err != nil {
			t.Fatalf("the broker reference lists %q, not a status and a code", refusal)
		}
		rows = append(rows, passOver{code, status, code, "fixture response", fmt.Sprintf("HTTP %d %s", status, code)})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var checks, trades atomic.Int32
			record := signedIn(t, sessionTradePerson)
			record.EnrollmentID = enrollment
			key, err := record.Key()
			if err != nil {
				t.Fatal(err)
			}
			thumbprint := keyThumbprint(t, key)
			server := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/enrollments/self":
					checks.Add(1)
					verifier := proof.Verifier{
						Skew: time.Minute,
						Lookup: func(_ context.Context, id string) (proof.Enrollment, bool, error) {
							return proof.Enrollment{Thumbprint: thumbprint}, id == enrollment, nil
						},
						Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil },
					}
					if _, err := verifier.Verify(r.Context(), r.Header.Get("Proof"), http.MethodGet, "http://"+r.Host+r.URL.Path, time.Now()); err != nil {
						t.Error("the enrollment check did not prove the sign-in's box key and enrollment")
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.WriteHeader(row.status)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": row.code, "error": row.text})
				case r.Method == http.MethodPost && r.URL.Path == TokenPath:
					trades.Add(1)
					want := sessionTradeForm("urn:envoy:params:oauth:token-type:kubernetes-service-account", "fixture.pod", sessionTradeName, false)
					want.Set("launcher_credential", "false")
					if r.ParseForm() != nil || r.PostForm.Encode() != want.Encode() {
						t.Error("pass-over did not trade the machine with its own form")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_ = json.NewEncoder(w).Encode(mintedToken(1))
				default:
					t.Error("the client made an unplanned broker request")
					http.NotFound(w, r)
				}
			})
			env := sessionPodEnv(t, server)
			if err := (SignInStore{Dir: env[SignInDirVar]}).Write(record); err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			base := ownTransport(t)
			httpClient := &http.Client{Transport: sessionTradeRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/v1/enrollments/self" {
					if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 15*time.Second {
						t.Error("the enrollment check had no deadline within 15 seconds")
					}
				}
				return base.RoundTrip(r)
			})}
			made, err := NewSessionClient(ctx, getenvOf(env), sessionTradeName, nil, SessionClientOptions{HTTP: httpClient})
			if row.failure == "" {
				if err != nil {
					t.Fatalf("an ended enrollment should trade as the machine: %v", err)
				}
				if _, err := made.Client.Token(ctx); err != nil {
					t.Fatal(err)
				}
				if trades.Load() != 1 {
					t.Fatal("an ended enrollment did not send one exchange")
				}
			} else if err == nil || !strings.Contains(err.Error(), row.failure) || trades.Load() != 0 {
				t.Fatalf("an enrollment without an ended answer gave %v and %d trades, want %q and no trade", err, trades.Load(), row.failure)
			} else if strings.Contains(err.Error(), unregisteredSelfCode) {
				t.Fatal("the failure printed a code the broker does not answer on this route")
			}
			if checks.Load() != 1 {
				t.Fatalf("the broker received %d enrollment checks, want one", checks.Load())
			}
		})
	}
}

const unregisteredSelfCode = "MARKED_CODE_5BE1"

func enrollmentSelfRefusals(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../../cmd/cipher-refgen/testdata/refusals.json")
	if err != nil {
		t.Fatalf("read the broker's refusal reference: %v", err)
	}
	var reference struct {
		Routes map[string][]string `json:"routes"`
	}
	if err := json.Unmarshal(raw, &reference); err != nil {
		t.Fatalf("read the broker's refusal reference: %v", err)
	}
	refusals := reference.Routes["GET /v1/enrollments/self"]
	if len(refusals) == 0 {
		t.Fatal("the broker's refusal reference lists no refusal of GET /v1/enrollments/self")
	}
	return refusals
}

func TestSessionClientWithPersonTradeOffUsesTheMachine(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	env := sessionPodEnv(t, broker.URL())
	record := signedIn(t, sessionTradePerson)
	record.EnrollmentID = "fixture-must-not-be-probed"
	if err := (SignInStore{Dir: env[SignInDirVar]}).Write(record); err != nil {
		t.Fatal(err)
	}
	env["PERSON_SIGNIN_TRADE"] = " off "
	env[SignInClientSecretFileVar] = "/must-not-be-read"
	made, request := makeSessionTrade(t, broker, getenvOf(env), sessionTradeName, nil)
	want := sessionTradeForm("urn:envoy:params:oauth:token-type:kubernetes-service-account", "fixture.pod", sessionTradeName, false)
	want.Set("launcher_credential", "false")
	checkSessionTrade(t, made, request, sessionTradeName, want)

	env["PERSON_SIGNIN_TRADE"] = printedSecret
	err := sessionClientSetupError(testwait.Context(t), getenvOf(env))
	if err == nil || !strings.Contains(err.Error(), "PERSON_SIGNIN_TRADE holds a value other than off") {
		t.Fatalf("an invalid person trade setting gave %v, want a refusal naming the setting", err)
	}
	holdsNoSecret(t, "PERSON_SIGNIN_TRADE refusal", err.Error())
}

func TestSessionClientRefusesAnUnsafeSignInSettingsFile(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	env := sessionPodEnv(t, broker.URL())
	env["HOME"] = t.TempDir()
	if err := (SignInStore{Dir: env[SignInDirVar]}).Write(signedIn(t, sessionTradePerson)); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(env["HOME"], ".config", "agent-secrets", "config")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTradeFixture(t, configPath, []byte(SignInClientIDVar+"=fixture\n"))
	if err := os.Chmod(configPath, 0o660); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		err := sessionClientSetupError(testwait.Context(t), getenvOf(env))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("settings-file error = %v, want %q", err, want)
		}
		holdsNoSecret(t, "settings-file refusal", err.Error())
	}
	check("can be written by its group or by others")
	if err := os.Chmod(configPath, 0o600); err != nil {
		t.Fatal(err)
	}
	writeTradeFixture(t, configPath, []byte(printedSecret+"=fixture\n"))
	check("sets a key this file does not take")
	if len(broker.Requests()) != 0 {
		t.Fatal("a rejected settings file produced a broker exchange")
	}
}

func TestSessionClientRequiresTheLauncherToFinishEnrolling(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "enrollment.pending")
		writeTradeFixture(t, marker, []byte("pending\n"))
		if err := os.Chtimes(marker, time.Now(), time.Now()); err != nil {
			t.Fatal(err)
		}
		env := map[string]string{
			BrokerURLVar: "https://broker.example", IdentityVar: "metadata", MachineAudienceVar: "https://broker.example",
			KeyDirVar: dir, "AGENT_SECRETS_ENROLL_WAIT": "0", SignInDirVar: t.TempDir(),
		}
		err := sessionClientSetupError(t.Context(), getenvOf(env))
		if err == nil || !strings.Contains(err.Error(), "no key.pem and enrollment within AGENT_SECRETS_ENROLL_WAIT") {
			t.Errorf("the pending launch with a zero wait gave %v", err)
		}
		key := testKey(t)
		writeRoleKey(t, dir, key)
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		err = sessionClientSetupError(t.Context(), getenvOf(env))
		if err == nil || !strings.Contains(err.Error(), "is not enrolled: the directory holds no enrollment") {
			t.Errorf("a key with no enrollment gave %v", err)
		}
		writeTradeFixture(t, marker, []byte("pending\n"))
		if err := os.Chtimes(marker, time.Now(), time.Now()); err != nil {
			t.Fatal(err)
		}
		env["AGENT_SECRETS_ENROLL_WAIT"] = "1s"
		stop, done := make(chan struct{}), make(chan struct{})
		defer func() {
			close(stop)
			<-done
		}()
		go func() {
			defer close(done)
			select {
			case <-stop:
				return
			case <-time.After(150 * time.Millisecond):
			}
			if err := os.WriteFile(filepath.Join(dir, "enrollment"), []byte("fixture-enrollment\n"), 0o600); err != nil {
				t.Error(err)
			}
		}()
		made, err := NewSessionClient(t.Context(), getenvOf(env), "", nil, SessionClientOptions{})
		if err != nil || !key.Equal(made.Client.Key()) {
			t.Fatalf("the completed launcher enrollment did not use the enrolled key: %v", err)
		}
	})
}

func TestSessionPrincipalUsesTheIdentityEnvironmentAndTheSelectedSignIn(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	env := sessionPodEnv(t, broker.URL())
	initial := sessionPrincipalFor(t, env)
	if initial != sessionPrincipalFor(t, env) {
		t.Fatal("the same environment and files gave different principals")
	}
	base := env[IdentityVar]
	env[IdentityVar] = "pane"
	env["AGENT_SECRETS_PANE_REGISTRAR"] = "account:system:serviceaccount:example-ns:legion-daemon"
	if initial == sessionPrincipalFor(t, env) {
		t.Fatal("changing the identity gave the same principal")
	}
	env[IdentityVar] = base
	delete(env, "AGENT_SECRETS_PANE_REGISTRAR")
	env[MachineAudienceVar] = "https://other-audience.example"
	if initial == sessionPrincipalFor(t, env) {
		t.Fatal("changing a broker environment variable gave the same principal")
	}
	delete(env, MachineAudienceVar)
	store := SignInStore{Dir: env[SignInDirVar]}
	ada := signedIn(t, sessionTradePerson)
	if err := store.Write(ada); err != nil {
		t.Fatal(err)
	}
	withAda := sessionPrincipalFor(t, env)
	if withAda == initial {
		t.Fatal("adding the selected sign-in record gave the same principal")
	}
	if err := os.Remove(store.Path(ada.Person)); err != nil {
		t.Fatal(err)
	}
	grace := signedIn(t, "grace@example.com")
	grace.Thumbprint = ada.Thumbprint
	if err := store.Write(grace); err != nil {
		t.Fatal(err)
	}
	withGrace := sessionPrincipalFor(t, env)
	if withGrace == withAda {
		t.Fatal("changing the person in the store, holding the thumbprint fixed, gave the same principal")
	}
	grace.Thumbprint = "fixture-other-thumbprint"
	if err := store.Write(grace); err != nil {
		t.Fatal(err)
	}
	if withGrace == sessionPrincipalFor(t, env) {
		t.Fatal("changing the person's key thumbprint gave the same principal")
	}
	if err := store.Write(ada); err != nil {
		t.Fatal(err)
	}
	if _, err := SessionPrincipal(getenvOf(env)); err == nil || !strings.Contains(err.Error(), "2 people are signed in") {
		t.Fatalf("two sign-ins without a chosen person gave %v", err)
	}
	env[PersonVar] = " ADA@EXAMPLE.COM "
	chosen := sessionPrincipalFor(t, env)
	if !strings.Contains(chosen, ada.Person) || !strings.Contains(chosen, ada.Thumbprint) {
		t.Error("the principal omitted the selected record's person or thumbprint")
	}
	if len(broker.Requests()) != 0 {
		t.Fatal("reading the principal made a broker request")
	}
}

func sessionClientSetupError(ctx context.Context, getenv func(string) string) error {
	_, err := NewSessionClient(ctx, getenv, "", nil, SessionClientOptions{})
	return err
}

func sessionPrincipalFor(t *testing.T, env map[string]string) string {
	t.Helper()
	principal, err := SessionPrincipal(getenvOf(env))
	if err != nil {
		t.Fatalf("read the session principal: %v", err)
	}
	if principal == "" || !json.Valid([]byte(principal)) {
		t.Fatal("the principal was not JSON text")
	}
	return principal
}
