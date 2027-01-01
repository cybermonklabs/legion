package cipherclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/testport"
)

const printedSecret = "hunter2pwPRINTED"

func exampleFlow(t testing.TB, issuer string) *DeviceFlow {
	flow := exampleFlowWithNoHTTP(issuer)
	flow.HTTP = &http.Client{Transport: ownTransport(t)}
	return flow
}

func exampleFlowWithNoHTTP(issuer string) *DeviceFlow {
	client := "example-device-client"
	return &DeviceFlow{Issuer: issuer, ClientID: client, ClientSecret: client + "-value"}
}

func holdsNoSecret(t *testing.T, what, text string) {
	t.Helper()
	if strings.Contains(text, printedSecret) || strings.Contains(text, "tokuser9f3") {
		t.Errorf("%s = %q, which holds the credential", what, text)
	}
}

func namesAll(t *testing.T, what, text string, named ...string) {
	t.Helper()
	for _, name := range named {
		if !strings.Contains(text, name) {
			t.Errorf("%s = %q, want it to name %q", what, text, name)
		}
	}
}

func TestATokenFilePrintsItsSettingAndNeverItsPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	missing := NewProjectedToken(filepath.Join(dir, printedSecret))
	_, _, err := missing.Token(context.Background())
	if err == nil {
		t.Fatal("Token read a token file that is not there")
	}
	holdsNoSecret(t, "the missing file's error", err.Error())
	namesAll(t, "the missing file's error", err.Error(), MachineTokenFileVar, "no such file or directory")
	holdsNoSecret(t, "Describe", missing.Describe())
	namesAll(t, "Describe", missing.Describe(), MachineTokenFileVar)

	empty := filepath.Join(dir, "empty-"+printedSecret)
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := NewProjectedToken(empty).Token(context.Background()); err == nil || !strings.Contains(err.Error(), MachineTokenFileVar) {
		t.Errorf("the empty file's error = %v, want one naming %s", err, MachineTokenFileVar)
	} else {
		holdsNoSecret(t, "the empty file's error", err.Error())
	}

	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return 200, map[string]any{"access_token": "never", "token_type": "DPoP", "expires_in": 60}
	})
	var log logtest.Buffer
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: missing, Log: slog.New(slog.NewTextHandler(&log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Token(context.Background())
	if err == nil {
		t.Fatal("the trade went ahead with no token")
	}
	holdsNoSecret(t, "the trade's error", err.Error())
	namesAll(t, "the trade's error", err.Error(), MachineTokenFileVar)
	loop, cancel := context.WithCancel(context.Background())
	defer cancel()
	client.after = func(time.Duration) <-chan time.Time {
		cancel()
		return nil
	}
	if err := client.Run(loop, func(context.Context, *Token) error {
		t.Error("the loop handed its caller a token from a file that is not there")
		return nil
	}); err != nil {
		t.Fatalf("Run = %v, want the failed trade logged and asked again", err)
	}
	namesAll(t, "the client's log", log.String(), " in=", MachineTokenFileVar)
	holdsNoSecret(t, "the client's log", log.String())
}

func TestASecretFileThatCannotBeReadIsNamedBySetting(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		SignInClientIDVar:         "example-device-client",
		SignInClientSecretFileVar: filepath.Join(t.TempDir(), printedSecret),
	}
	_, err := SignInFlow(func(name string) string { return env[name] })
	if err == nil {
		t.Fatal("SignInFlow read a secret file that is not there")
	}
	holdsNoSecret(t, "SignInFlow's error", err.Error())
	namesAll(t, "SignInFlow's error", err.Error(), SignInClientSecretFileVar, "no such file or directory")
	secretFile := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(secretFile, []byte("example-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env[SignInClientSecretFileVar] = secretFile
	flow, err := SignInFlow(func(name string) string { return env[name] })
	if err != nil || flow.ClientSecret != "example-secret" {
		t.Fatalf("SignInFlow = %+v, %v; want the secret the file holds", flow, err)
	}
}

func TestASignInIssuerHoldingACredentialIsRefusedBySetting(t *testing.T) {
	t.Parallel()
	secretFile := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(secretFile, []byte("example-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	userinfo := "agent:" + printedSecret + "@"
	env := map[string]string{
		SignInClientIDVar:         "example-device-client",
		SignInClientSecretFileVar: secretFile,
		SignInIssuerVar:           "https://" + userinfo + "issuer.example",
	}
	_, err := SignInFlow(func(name string) string { return env[name] })
	if want := SignInIssuerVar + " cannot be read: it holds a user name or a password, which no issuer URL has"; err == nil || err.Error() != want {
		t.Fatalf("SignInFlow = %v, want %q", err, want)
	}
	env[SignInIssuerVar] = "https://issuer.example"
	if flow, err := SignInFlow(func(name string) string { return env[name] }); err != nil || flow.Issuer != "https://issuer.example" {
		t.Fatalf("SignInFlow = %+v, %v; want the plain issuer read", flow, err)
	}
}

func TestARefusedSettingIsNamedAndNotEchoed(t *testing.T) {
	t.Parallel()
	env := map[string]string{IdentityVar: printedSecret}
	getenv := func(name string) string { return env[name] }
	_, err := MachineIdentity(getenv)
	if err == nil {
		t.Fatal("MachineIdentity took an identity kind it does not know")
	}
	holdsNoSecret(t, "MachineIdentity's error", err.Error())
	namesAll(t, "MachineIdentity's error", err.Error(), IdentityVar, IdentityKubernetes, IdentityMetadata, IdentityPool, IdentityGitHubActions)

	run := map[string]string{
		ActionsIDTokenRequestURLVar:   "https://token.actions.example/idtoken?api-version=" + printedSecret,
		ActionsIDTokenRequestTokenVar: printedSecret,
		MachineAudienceVar:            "https://cipher.example/" + printedSecret,
	}
	for _, missing := range []string{ActionsIDTokenRequestURLVar, ActionsIDTokenRequestTokenVar, MachineAudienceVar} {
		t.Run(IdentityGitHubActions+" without "+missing, func(t *testing.T) {
			env := map[string]string{IdentityVar: IdentityGitHubActions}
			for name, value := range run {
				if name != missing {
					env[name] = value
				}
			}
			source, err := MachineIdentity(func(name string) string { return env[name] })
			selector := IdentityVar + "=" + IdentityGitHubActions
			if source != nil || err == nil || !strings.HasPrefix(err.Error(), missing+" ") || !strings.HasSuffix(err.Error(), " "+selector) || strings.ContainsAny(err.Error(), "\r\n") {
				t.Fatalf("MachineIdentity = %v, %v; want a one-line refusal that begins with %s and ends with %s", source, err, missing, selector)
			}
			holdsNoSecret(t, "MachineIdentity's error", err.Error())
		})
	}

	for _, projects := range []string{"lower-" + printedSecret, "HUNTER2 HUNTER2"} {
		env[ProjectsVar] = projects
		if _, err := TradeProjects(getenv); err == nil {
			t.Errorf("TradeProjects took %q", projects)
		} else {
			holdsNoSecret(t, "TradeProjects' error", err.Error())
			if strings.Contains(err.Error(), "HUNTER2") || !strings.Contains(err.Error(), ProjectsVar) {
				t.Errorf("TradeProjects' error = %q, want one naming %s and not the value", err, ProjectsVar)
			}
		}
	}
	env[ProjectsVar] = "INFRA BET"
	if projects, err := TradeProjects(getenv); err != nil || strings.Join(projects, " ") != "BET INFRA" {
		t.Errorf("TradeProjects = %v, %v; want BET INFRA", projects, err)
	}
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) { return 500, nil })
	if _, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: &scriptedSource{}, Projects: []string{"lower-" + printedSecret}}); err == nil {
		t.Error("New took a project list that is not one")
	} else {
		holdsNoSecret(t, "New's error", err.Error())
	}
}

func TestADeviceLoginWithoutABrokerNamesTheMissingSetting(t *testing.T) {
	t.Parallel()
	env := map[string]string{IdentityVar: "device-login"}
	source, err := MachineIdentity(getenvOf(env))
	if source != nil || err == nil || !strings.HasPrefix(err.Error(), BrokerURLVar+" ") || !strings.HasSuffix(err.Error(), " "+IdentityVar+"="+IdentityDeviceLogin) || strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("MachineIdentity gave %v, want a one-line refusal that begins with %s and ends with %s=%s", err, BrokerURLVar, IdentityVar, IdentityDeviceLogin)
	}
}

func TestGitHubActionsDescribePrintsNeitherTheRequestURLNorItsToken(t *testing.T) {
	t.Parallel()
	env := map[string]string{
		IdentityVar:                   IdentityGitHubActions,
		ActionsIDTokenRequestURLVar:   "https://tokuser9f3:" + printedSecret + "@token.actions.example/idtoken?api-version=2.0",
		ActionsIDTokenRequestTokenVar: printedSecret,
		MachineAudienceVar:            "https://cipher.example",
	}
	getenv := func(name string) string { return env[name] }
	source, err := MachineIdentity(getenv)
	if err != nil {
		t.Fatalf("MachineIdentity: %v", err)
	}
	holdsNoSecret(t, "Describe", source.Describe())
	namesAll(t, "Describe", source.Describe(), ActionsIDTokenRequestURLVar, ActionsIDTokenRequestTokenVar, MachineAudienceVar, "https://cipher.example")

	env[MachineAudienceVar] = "https://cipher.example/?token=" + printedSecret
	source, err = MachineIdentity(getenv)
	if err != nil {
		t.Fatalf("MachineIdentity: %v", err)
	}
	holdsNoSecret(t, "Describe", source.Describe())
	namesAll(t, "Describe", source.Describe(), ActionsIDTokenRequestURLVar, ActionsIDTokenRequestTokenVar, MachineAudienceVar)
}

func TestAnIssuerThatCarriesACredentialIsNotPrinted(t *testing.T) {
	t.Parallel()
	closed := testport.Refused(t)
	for _, row := range []struct{ name, issuer string }{
		{"a user and password in the issuer", "http://tokuser9f3:" + printedSecret + "@" + closed},
		{"a password alone in the issuer", "http://" + printedSecret + "@" + closed},
		{"a token in the issuer's query", "http://" + closed + "/?token=" + printedSecret},
		{"an invalid escape in the issuer's path", "http://" + closed + "/%zz" + printedSecret},
	} {
		issuer := row.issuer
		t.Run(row.name, func(t *testing.T) {
			flow := exampleFlow(t, issuer)
			for name, call := range map[string]func() error{
				"Start":   func() error { _, err := flow.Start(context.Background()); return err },
				"Refresh": func() error { _, err := flow.Refresh(context.Background(), "a-refresh-token"); return err },
			} {
				err := call()
				if err == nil {
					t.Fatalf("%s reached an issuer that is not there", name)
				}
				holdsNoSecret(t, name+"'s error", err.Error())
				namesAll(t, name+"'s error", err.Error(), SignInIssuerVar)
			}
		})
	}
	t.Run("a plain issuer", func(t *testing.T) {
		flow := exampleFlow(t, "http://"+closed)
		_, err := flow.Start(context.Background())
		if err == nil || !strings.Contains(err.Error(), "http://"+closed) || !strings.Contains(err.Error(), redact.ClassRefused) {
			t.Errorf("Start's error = %v, want one naming http://%s and the refused connection", err, closed)
		}
	})
}

func TestAnIssuersAnswerPrintsItsStatusAndCodeAlone(t *testing.T) {
	t.Parallel()
	var base string
	discoveryFails := true
	base = newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			if discoveryFails {
				w.WriteHeader(http.StatusInternalServerError)
				w.Write([]byte("echo of client_secret=" + printedSecret))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"issuer":"` + base + `","device_authorization_endpoint":"` + base + `/device","token_endpoint":"` + base + `/token","authorization_endpoint":"` + base + `/auth","jwks_uri":"` + base + `/jwks"}`))
		case "/device":
			w.WriteHeader(http.StatusBadGateway)
			w.Write([]byte("echo of " + printedSecret))
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":"invalid_client","error_description":"echo of ` + printedSecret + `"}`))
		}
	})
	flow := exampleFlow(t, base)
	if _, err := flow.Start(context.Background()); err == nil {
		t.Fatal("Start read a discovery document the issuer did not serve")
	} else {
		holdsNoSecret(t, "the failed discovery", err.Error())
		namesAll(t, "the failed discovery", err.Error(), "HTTP 500")
	}
	discoveryFails = false
	flow = exampleFlow(t, base)
	if _, err := flow.Start(context.Background()); err == nil {
		t.Fatal("Start took a device code the issuer refused")
	} else {
		holdsNoSecret(t, "the refused device code", err.Error())
		namesAll(t, "the refused device code", err.Error(), "HTTP 502")
	}
	if _, err := flow.Refresh(context.Background(), "a-refresh-token"); err == nil {
		t.Fatal("Refresh took a refresh the issuer refused")
	} else {
		holdsNoSecret(t, "the refused refresh", err.Error())
		namesAll(t, "the refused refresh", err.Error(), "HTTP 400", "invalid_client")
	}
}

func TestDiscoveryGoesThroughTheClientEveryOtherCallDoes(t *testing.T) {
	t.Parallel()
	const issuer = "https://issuer.invalid"
	document := `{"issuer":"` + issuer + `","device_authorization_endpoint":"` + issuer + `/device","token_endpoint":"` + issuer + `/token","authorization_endpoint":"` + issuer + `/auth","jwks_uri":"` + issuer + `/jwks"}`
	asked := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		asked++
		if r.URL.String() != issuer+"/.well-known/openid-configuration" {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: r}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(document)), Request: r}, nil
	})}
	config, err := exampleFlowWithNoHTTP(issuer).discover(context.WithValue(t.Context(), oauth2.HTTPClient, client))
	if err != nil {
		t.Fatalf("discover = %v; want the context client's discovery document", err)
	}
	if asked != 1 || config.Endpoint.DeviceAuthURL != issuer+"/device" {
		t.Fatalf("discover asked the context's client %d times and read the device endpoint %q", asked, config.Endpoint.DeviceAuthURL)
	}
}

func TestARedirectedDiscoveryPrintsWhereItEnded(t *testing.T) {
	t.Parallel()
	closed := testport.Refused(t)
	redirected := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://"+closed+"/.well-known/openid-configuration", http.StatusFound)
	})
	_, err := exampleFlow(t, redirected).Start(context.Background())
	if err == nil {
		t.Fatal("Start read a discovery document from a port that is closed")
	}
	namesAll(t, "the redirected discovery", err.Error(), redact.ClassRefused)
	if strings.Contains(err.Error(), "HTTP 302") || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("the redirected discovery = %q (errors.Is ECONNREFUSED: %t), want the refused connection it ended in", err, errors.Is(err, syscall.ECONNREFUSED))
	}

	missing := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("echo of " + printedSecret))
	})
	_, err = exampleFlow(t, missing).Start(context.Background())
	if err == nil {
		t.Fatal("Start read a discovery document the issuer answered 404")
	}
	holdsNoSecret(t, "the 404 discovery", err.Error())
	answered := redact.Answered(http.StatusNotFound, nil)
	if !strings.Contains(answered, "404") {
		t.Fatalf("the class of another server's bare 404 is %q; want it to name the status", answered)
	}
	if !strings.HasSuffix(err.Error(), ": "+answered) {
		t.Errorf("the 404 discovery = %q; want it to end with %q, the class of another server's 404", err, answered)
	}
	for cause := errors.Unwrap(err); cause != nil; cause = errors.Unwrap(cause) {
		holdsNoSecret(t, "a cause of the 404 discovery error", cause.Error())
	}
}

func TestADiscoveryWhoseBodyFailsPrintsTheReadFailure(t *testing.T) {
	t.Parallel()
	another := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"issuer":"https://another-issuer.example"}`))
	})
	_, anotherErr := exampleFlow(t, another).Start(context.Background())
	if anotherErr == nil {
		t.Fatal("Start read a discovery document that names another issuer")
	}
	namesAll(t, "the other issuer's discovery", anotherErr.Error(), SignInIssuerVar)
	_, mismatch, found := strings.Cut(anotherErr.Error(), another+"): ")
	if !found || mismatch == "" || slices.Contains([]string{redact.ClassRequestFailed, redact.ClassTimedOut, redact.ClassRefused}, mismatch) {
		t.Fatalf("the other issuer's discovery = %q; want the issuer named, then a mismatch of its own", anotherErr)
	}
	half := `{"issuer":"echo of ` + printedSecret + `","device_authorization_endpoint":`
	cut := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack the discovery's connection: %v", err)
			return
		}
		defer conn.Close()
		buffered.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 4096\r\n\r\n" + half)
		buffered.Flush()
	})
	_, err := exampleFlow(t, cut).Start(context.Background())
	if err == nil {
		t.Fatal("Start read a discovery document whose connection was cut")
	}
	holdsNoSecret(t, "the cut discovery", err.Error())
	namesAll(t, "the cut discovery", err.Error(), SignInIssuerVar, redact.ClassRequestFailed)
	if strings.Contains(err.Error(), mismatch) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("the cut discovery = %q (errors.Is ErrUnexpectedEOF: %t), want the cut read it ended in", err, errors.Is(err, io.ErrUnexpectedEOF))
	}

	synctest.Test(t, func(t *testing.T) {
		flow := exampleFlowWithNoHTTP("https://stalled-issuer.example")
		readHalf := make(chan struct{})
		flow.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			reader, writer := io.Pipe()
			go func() {
				if _, err := io.WriteString(writer, half); err == nil {
					close(readHalf)
				}
				<-r.Context().Done()
				_ = writer.CloseWithError(r.Context().Err())
			}()
			return &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: reader, Request: r,
			}, nil
		})}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := flow.Start(ctx)
		select {
		case <-readHalf:
		default:
			t.Fatalf("Start returned %v before the discovery body was partially read", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the stalled discovery = %v; want the deadline to end the read", err)
		}
		holdsNoSecret(t, "the stalled discovery", err.Error())
		namesAll(t, "the stalled discovery", err.Error(), SignInIssuerVar, redact.ClassTimedOut)
		if strings.Contains(err.Error(), mismatch) {
			t.Errorf("the stalled discovery = %q; want a read failure, not an issuer mismatch", err)
		}
	})
}

func TestAnIssuerWhoseEndpointsRefuseTheConnectionPrintsTheClass(t *testing.T) {
	t.Parallel()
	closed := testport.Refused(t)
	endpoint := "http://tokuser9f3:" + printedSecret + "@" + closed
	issuer := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		asked := "http://" + r.Host
		if user, pass, ok := r.BasicAuth(); ok {
			asked = "http://" + user + ":" + pass + "@" + r.Host
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"issuer":                        asked,
			"device_authorization_endpoint": endpoint + "/device?token=" + printedSecret,
			"token_endpoint":                endpoint + "/token?token=" + printedSecret,
			"authorization_endpoint":        endpoint + "/auth",
			"jwks_uri":                      endpoint + "/jwks",
		})
	})
	host := strings.TrimPrefix(issuer, "http://")
	for _, row := range []struct {
		name, issuer string
		named        []string
	}{
		{"an issuer that carries a credential", "http://tokuser9f3:" + printedSecret + "@" + host, []string{redact.NotPrinted}},
		{"control: a plain issuer", issuer, []string{issuer + ")"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			flow := exampleFlow(t, row.issuer)
			ctx := context.Background()
			_, startErr := flow.Start(ctx)
			_, waitErr := flow.Wait(ctx, &oauth2.DeviceAuthResponse{DeviceCode: "a-device-code", Interval: 1})
			_, refreshErr := flow.Refresh(ctx, "a-refresh-token")
			for name, err := range map[string]error{"Start": startErr, "Wait": waitErr, "Refresh": refreshErr} {
				if err == nil {
					t.Errorf("%s reached an endpoint that refuses the connection", name)
					continue
				}
				holdsNoSecret(t, name+"'s error", err.Error())
				namesAll(t, name+"'s error", err.Error(), append([]string{SignInIssuerVar, redact.ClassRefused}, row.named...)...)
				if !errors.Is(err, syscall.ECONNREFUSED) {
					t.Errorf("%s's error = %q, want it to unwrap to the refused connection", name, err)
				}
			}
		})
	}
}

func TestATradeWhoseBrokerRefusesTheConnectionKeepsTheDialForCallers(t *testing.T) {
	t.Parallel()
	closed := testport.Refused(t)
	client, err := New(Config{BrokerURL: cipheraddr.New("http://" + closed), Key: testKey(t), Subject: projectedStub(), HTTP: &http.Client{Transport: ownTransport(t)}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = client.Token(watchdogContext(t, 10*time.Second, "the trade"))
	var dial *net.OpError
	if !errors.Is(err, syscall.ECONNREFUSED) || !errors.As(err, &dial) || dial.Op != "dial" || dial.Addr == nil || dial.Addr.String() != closed {
		t.Errorf("Token = %v (dial %+v), want a dial to %s refused (ECONNREFUSED) that errors.As reaches", err, dial, closed)
	}
	if err != nil && (!strings.Contains(err.Error(), closed) || dial != nil && strings.Contains(err.Error(), dial.Error())) {
		t.Errorf("Token = %q, want it to name %s and to hold none of the dial's own text", err, closed)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAnIdentityTokenThatDoesNotParseIsNotQuoted(t *testing.T) {
	t.Parallel()
	segment := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	for _, token := range []string{
		segment(`{"alg":"`+printedSecret+`"}`) + "." + segment(`{"email":"ada@example.com"}`) + ".c2ln",
		segment(`{"alg":"RS256"}`) + "." + segment(`{"email":`+printedSecret+`}`) + ".c2ln",
		segment(`{"alg":"RS256"}`) + "." + segment(`{"email":123456789012345678901234567890`+"9"+`}`) + ".c2ln",
	} {
		if _, err := PersonOf(token); err == nil {
			t.Errorf("PersonOf read a token that does not parse: %q", token)
		} else {
			holdsNoSecret(t, "PersonOf's error", err.Error())
			if strings.Contains(err.Error(), "1234567890") {
				t.Errorf("PersonOf's error = %q, which quotes the token's claims", err)
			}
		}
	}
	good := segment(`{"alg":"RS256"}`) + "." + segment(`{"email":"Ada@Example.com"}`) + ".c2ln"
	if person, err := PersonOf(good); err != nil || person != "ada@example.com" {
		t.Errorf("PersonOf(a token that parses) = %q, %v; want ada@example.com", person, err)
	}
}

func TestTheSignInStorePrintsItsSettingAndNeverItsPathOrContent(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	blocked := filepath.Join(parent, printedSecret)
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	store := SignInStore{Dir: filepath.Join(blocked, "signins")}
	if err := store.Write(signedIn(t, "ada@example.com")); err == nil {
		t.Fatal("Write kept a record under a file")
	} else {
		holdsNoSecret(t, "Write's error", err.Error())
		namesAll(t, "Write's error", err.Error(), SignInDirVar)
	}
	if _, err := (SignInStore{Dir: blocked}).List(); err == nil {
		t.Fatal("List read a directory that is a file")
	} else {
		holdsNoSecret(t, "List's error", err.Error())
		namesAll(t, "List's error", err.Error(), SignInDirVar)
	}

	dir := filepath.Join(parent, "store-"+printedSecret)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	good, err := json.Marshal(signedIn(t, "ada@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		content string
		reads   bool
	}{
		{`{"person":"ada@example.com","refresh_token":"` + printedSecret + `","box_key":"k","signed_in_at":"` + printedSecret + `"}`, false},
		{`{"person":"ada@example.com","refresh_token":` + printedSecret + `}`, false},
		{`{"person":"ada@example.com"}`, false},
		{string(good), true},
	} {
		if err := os.WriteFile(filepath.Join(dir, "record.json"), []byte(row.content), 0o600); err != nil {
			t.Fatal(err)
		}
		records, err := (SignInStore{Dir: dir}).List()
		switch {
		case row.reads:
			if err != nil || len(records) != 1 || records[0].Person != "ada@example.com" {
				t.Errorf("List = %v, %v; want the one record a sign-in keeps", records, err)
			}
		case err == nil:
			t.Errorf("List read a record that is not one: %s", row.content)
		default:
			holdsNoSecret(t, "the bad record's error", err.Error())
			namesAll(t, "the bad record's error", err.Error(), SignInDirVar)
		}
	}
}

func TestASignInStoreWriteThatFailsPastItsDirectoryNamesItsSetting(t *testing.T) {
	t.Parallel()
	ada := signedIn(t, "ada@example.com")
	t.Run("a directory whose mode cannot change", func(t *testing.T) {
		if info, err := os.Stat("/proc/self"); err != nil || !info.IsDir() {
			t.Skip("no /proc/self directory, so nothing here refuses a chmod to every user")
		}
		link := filepath.Join(t.TempDir(), printedSecret)
		if err := os.Symlink("/proc/self", link); err != nil {
			t.Fatal(err)
		}
		err := SignInStore{Dir: link}.Write(ada)
		if err == nil {
			t.Fatal("Write held a directory whose mode cannot change to this user")
		}
		holdsNoSecret(t, "the refused chmod", err.Error())
		namesAll(t, "the refused chmod", err.Error(), SignInDirVar)
		if !errors.Is(err, os.ErrPermission) {
			t.Errorf("Write returned %v, want a permission error", err)
		}
	})
	t.Run("a directory where the record goes", func(t *testing.T) {
		store := SignInStore{Dir: filepath.Join(t.TempDir(), printedSecret, "signins")}
		if err := os.MkdirAll(store.Path(ada.Person), 0o700); err != nil {
			t.Fatal(err)
		}
		err := store.Write(ada)
		if err == nil {
			t.Fatal("Write put a record in place over a directory")
		}
		holdsNoSecret(t, "the refused rename", err.Error())
		namesAll(t, "the refused rename", err.Error(), SignInDirVar)
		if info, err := os.Stat(store.Path(ada.Person)); err != nil || !info.IsDir() {
			t.Fatalf("the refused write did not preserve the directory: %v", err)
		}

		if err := os.Remove(store.Path(ada.Person)); err != nil {
			t.Fatal(err)
		}
		if err := store.Write(ada); err != nil {
			t.Fatalf("Write with the way clear: %v", err)
		}
		if records, err := store.List(); err != nil || len(records) != 1 || records[0].Person != ada.Person {
			t.Fatalf("List = %v, %v; want the record Write kept", records, err)
		}
	})
}
