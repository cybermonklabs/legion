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
	said := map[string]map[string]string{}
	for _, row := range []struct {
		name          string
		env           map[string]string
		prefix        string
		names, absent []string
		group         string
		notConfigured bool
		selected      bool
	}{
		{"no broker", map[string]string{IdentityVar: "kubernetes"}, "", []string{BrokerURLVar}, []string{IdentityVar}, "no broker", true, false},
		{"no identity", map[string]string{BrokerURLVar: "https://broker.example"}, "", []string{IdentityVar}, []string{"broker.example"}, "no identity", true, false},
		{"wrong scheme", map[string]string{BrokerURLVar: "file:///broker", IdentityVar: "kubernetes", MachineTokenFileVar: "/unused"}, BrokerURLVar + " ", []string{"http", "https"}, []string{"file:", "127.0.0.1"}, "scheme", false, true},
		{"device login with the wrong scheme", map[string]string{BrokerURLVar: "file:///broker", IdentityVar: IdentityDeviceLogin, DeviceLoginFileVar: "/must-not-be-opened"}, BrokerURLVar + " ", []string{"http", "https"}, []string{"file:", "127.0.0.1"}, "scheme", false, true},
		{"device login over http off this machine", map[string]string{BrokerURLVar: "http://broker.example", IdentityVar: IdentityDeviceLogin, DeviceLoginFileVar: "/must-not-be-opened"}, BrokerURLVar + " ", []string{"https", "127.0.0.1", "::1", "localhost"}, []string{"broker.example"}, "off loopback", false, true},
		{"token file without its files", map[string]string{IdentityVar: IdentityTokenFile}, TokenFileVar + " ", []string{IdentityVar + "=" + IdentityTokenFile}, nil, "required", false, true},
		{"incomplete identity", map[string]string{BrokerURLVar: "https://broker.example", IdentityVar: "pane"}, "AGENT_SECRETS_PANE_REGISTRAR ", []string{IdentityVar + "=pane"}, nil, "required", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			getenv := getenvOf(row.env)
			for where, err := range map[string]error{"BrokerRoute": BrokerRoute(getenv), "NewSessionClient": sessionClientSetupError(ctx, getenv)} {
				if where == "BrokerRoute" && row.selected {
					if err != nil {
						t.Errorf("BrokerRoute: %v, want nil: the environment selects this route, and NewSessionClient alone refuses it", err)
					}
					continue
				}
				if err == nil || errors.Is(err, ErrNoBrokerRoute) != row.notConfigured || strings.ContainsAny(err.Error(), "\r\n") {
					t.Errorf("%s: %v, want a one-line refusal, and missing route=%t", where, err, row.notConfigured)
					continue
				}
				text := err.Error()
				if row.notConfigured {
					text = strings.TrimPrefix(text, ErrNoBrokerRoute.Error()+": ")
				}
				if !strings.HasPrefix(text, row.prefix) {
					t.Errorf("%s: %q, want it to begin with %q", where, err, row.prefix)
				}
				for _, name := range row.names {
					if !strings.Contains(text, name) {
						t.Errorf("%s: %q, want it to name %q", where, err, name)
					}
				}
				for _, value := range row.absent {
					if strings.Contains(text, value) {
						t.Errorf("%s: %q names %q", where, err, value)
					}
				}
				if said[where] == nil {
					said[where] = map[string]string{}
				}
				for group, before := range said[where] {
					if group != row.group && before == err.Error() {
						t.Errorf("%s: %q, both for %s and for %s; want one refusal per gap", where, err, row.group, group)
					}
				}
				said[where][row.group] = err.Error()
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
		{"live", http.StatusOK, "", "", "no sign-in client"},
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
			} else if noClient := new(NoSignInClientError); row.failure == "no sign-in client" && !errors.As(err, &noClient) || row.failure != "no sign-in client" && (err == nil || !strings.Contains(err.Error(), row.failure)) || trades.Load() != 0 {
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
	if err == nil || !strings.HasPrefix(err.Error(), "PERSON_SIGNIN_TRADE ") || strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("an invalid person trade setting gave %v, want a one-line refusal that begins with the setting", err)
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
	check := func(names, absent []string) string {
		t.Helper()
		err := sessionClientSetupError(testwait.Context(t), getenvOf(env))
		if err == nil || strings.ContainsAny(err.Error(), "\r\n") {
			t.Fatalf("settings-file error = %v, want a one-line refusal", err)
		}
		for _, name := range names {
			if !strings.Contains(err.Error(), name) {
				t.Errorf("settings-file error = %q, want it to name %q", err, name)
			}
		}
		for _, value := range absent {
			if strings.Contains(err.Error(), value) {
				t.Errorf("settings-file error = %q names %q", err, value)
			}
		}
		holdsNoSecret(t, "settings-file refusal", err.Error())
		return err.Error()
	}
	shown := "~/.config/agent-secrets/config"
	writable := check([]string{shown, "0660", "go-w"}, []string{env["HOME"]})
	if err := os.Chmod(configPath, 0o600); err != nil {
		t.Fatal(err)
	}
	writeTradeFixture(t, configPath, []byte(printedSecret+"=fixture\n"))
	if unknown := check([]string{shown, BrokerURLVar, SignInClientIDVar}, []string{"0600", "go-w", env["HOME"]}); unknown == writable {
		t.Fatalf("settings-file error = %q, for an unknown key and for a writable file alike", unknown)
	}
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
		enrollment := func(err error, names, absent []string) {
			t.Helper()
			if err == nil || strings.ContainsAny(err.Error(), "\r\n") {
				t.Fatalf("setup gave %v, want a one-line refusal", err)
			}
			for _, name := range names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("setup gave %q, want it to name %q", err, name)
				}
			}
			for _, name := range absent {
				if strings.Contains(err.Error(), name) {
					t.Errorf("setup gave %q, which names %q", err, name)
				}
			}
		}
		err := sessionClientSetupError(t.Context(), getenvOf(env))
		enrollment(err, []string{KeyDirVar, pendingEnrollmentFile, RoleKeyFile, boxEnrollmentFile, EnrollWaitVar}, []string{dir})
		key := testKey(t)
		writeRoleKey(t, dir, key)
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}
		err = sessionClientSetupError(t.Context(), getenvOf(env))
		enrollment(err, []string{KeyDirVar, boxEnrollmentFile}, []string{dir, pendingEnrollmentFile, RoleKeyFile, EnrollWaitVar})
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

func sessionClientSetupError(ctx context.Context, getenv func(string) string) error {
	_, err := NewSessionClient(ctx, getenv, "", nil, SessionClientOptions{})
	return err
}

func TestSessionCachePrincipalFollowsTheResolvedRoute(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	env := sessionPodEnv(t, broker.URL())
	initial := cachePrincipalFor(t, env)
	if initial == "" || initial != cachePrincipalFor(t, env) {
		t.Fatal("the same environment and files gave no principal or two different ones")
	}
	env[MachineAudienceVar] = "https://other-audience.example"
	if cachePrincipalFor(t, env) != initial {
		t.Error("the projected route's principal used an audience absent from its source")
	}
	env[IdentityVar], env[PaneRegistrarVar] = IdentityPane, "fixture.pod"
	if cachePrincipalFor(t, env) == initial {
		t.Error("changing only the route that presented the assertion gave the same principal")
	}
	device := sessionDeviceEnv(t, broker.URL(), testKey(t))
	first := cachePrincipalFor(t, device)
	if first != cachePrincipalFor(t, device) {
		t.Fatal("the same device login gave two different principals")
	}
	writeSessionDeviceLogin(t, device[DeviceLoginFileVar], broker.URL(), testKey(t))
	if first == cachePrincipalFor(t, device) {
		t.Error("replacing the device login's key gave the same principal")
	}
	if len(broker.Requests()) != 0 {
		t.Fatal("resolving the principal made a broker request")
	}
}

func cachePrincipalFor(t *testing.T, env map[string]string) string {
	t.Helper()
	ctx := testwait.Context(t)
	made, err := NewSessionClient(ctx, getenvOf(env), "", nil, SessionClientOptions{HTTP: ownHTTPClient(t)})
	if err != nil {
		t.Fatalf("construct the session client: %v", err)
	}
	if err := made.bindPrincipal(ctx); err != nil {
		t.Fatalf("resolve the session principal: %v", err)
	}
	return made.cachePrincipal
}
