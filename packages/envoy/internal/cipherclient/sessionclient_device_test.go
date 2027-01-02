package cipherclient

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testwait"
)

const fixtureDeviceAccess = "fixture-device-access"

func TestSessionClientTradesDeviceLoginUnderTheRightSession(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	key := testKey(t)
	env := sessionDeviceEnv(t, broker.URL(), key)
	for _, named := range []struct{ name, own, env, want string }{
		{"caller", " " + sessionTradeName + " ", sessionEnvName, sessionTradeName},
		{"environment", "", " " + sessionEnvName + " ", sessionEnvName},
		{"device login", "", "", "device-login-" + keyThumbprint(t, key)[:12]},
	} {
		t.Run(named.name, func(t *testing.T) {
			env[SessionVar] = named.env
			for _, mode := range []struct {
				name string
				read *ReadTrade
			}{{"ordinary", nil}, {"read", &ReadTrade{AsOf: sessionTradeCut}}} {
				t.Run(mode.name, func(t *testing.T) {
					made, request := makeSessionTrade(t, broker, getenvOf(env), named.own, mode.read)
					want := sessionTradeForm(oauthwire.SubjectTokenTypeAccessToken, fixtureDeviceAccess, named.want, mode.read != nil)
					want.Set("projects", "PRIV PUB")
					checkSessionTrade(t, made, request, named.want, want)
					checkSessionTradeSigner(t, broker, request.Proof, key)
					if mode.read != nil {
						checkSessionHolder(t, broker, request, made.Client, key)
					} else if len(request.HolderProofs) != 0 || !key.Equal(made.Client.Key()) {
						t.Fatal("an ordinary device trade should bind the token to the login key")
					}
				})
			}
		})
	}
}

func TestADeviceLoginWithPersonTradesOffIsRefusedAtEveryEntry(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	env := sessionDeviceEnv(t, broker.URL(), testKey(t))
	env["PERSON_SIGNIN_TRADE"] = " off "
	getenv := getenvOf(env)
	for _, entry := range []struct {
		name  string
		enter func() error
	}{
		{"NewSessionClient", func() error {
			_, err := NewSessionClient(testwait.Context(t), getenv, sessionTradeName, nil, SessionClientOptions{HTTP: ownHTTPClient(t)})
			return err
		}},
		{"MachineIdentity", func() error {
			_, err := MachineIdentity(getenv)
			return err
		}},
		{"MachineKey", func() error {
			_, err := MachineKey(getenv)
			return err
		}},
		{"NewMachineClient", func() error {
			_, err := NewMachineClient(getenv, sessionTradeName, "envoy-agent/test")
			return err
		}},
	} {
		err := entry.enter()
		if err == nil || !strings.Contains(err.Error(), "PERSON_SIGNIN_TRADE=off") || !strings.Contains(err.Error(), "AGENT_SECRETS_MACHINE_IDENTITY=device-login") || strings.ContainsAny(err.Error(), "\r\n") {
			t.Errorf("%s with person trades off gave %v, want a one-line refusal naming both settings", entry.name, err)
		}
	}
	if len(broker.Requests()) != 0 {
		t.Fatal("the device login reached the broker with person trades off")
	}
}

func TestADeviceLoginTradeNamesTheLoginsSessionWhenItsCallerNamesNone(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	key := testKey(t)
	getenv := getenvOf(sessionDeviceEnv(t, broker.URL(), key))
	source, err := MachineIdentity(getenv)
	if err != nil {
		t.Fatalf("collect the device login source: %v", err)
	}
	loginKey, err := MachineKey(getenv)
	if err != nil {
		t.Fatalf("read the device login key: %v", err)
	}
	for _, named := range []struct{ name, session, want string }{
		{"no session", "", "device-login-" + keyThumbprint(t, key)[:12]},
		{"the caller's session", sessionTradeName, sessionTradeName},
	} {
		before := len(broker.Requests())
		client, err := New(Config{BrokerURL: broker.Address(), Key: loginKey, Subject: source, Session: named.session, HTTP: ownHTTPClient(t)})
		if err == nil {
			_, err = client.Token(testwait.Context(t))
		}
		requests := broker.Requests()
		if err != nil || len(requests) != before+1 {
			t.Fatalf("%s: the trade gave %v after %d requests, want one request and a token", named.name, err, len(requests)-before)
		}
		if got := requests[before].Form.Get(oauthwire.FormSession); got != named.want {
			t.Errorf("%s: the trade named the session %q, want %q", named.name, got, named.want)
		}
	}
}

func TestSessionClientDeviceLoginRefusesAClientKeyOtherThanTheLogin(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	key := testKey(t)
	env := sessionDeviceEnv(t, broker.URL(), key)
	source, err := MachineIdentity(getenvOf(env))
	if err != nil {
		t.Fatalf("collect the device login source: %v", err)
	}
	read, err := MachineKey(getenvOf(env))
	if err != nil || !key.Equal(read) {
		t.Fatalf("MachineKey did not read the login's key: %v", err)
	}
	client, err := New(Config{BrokerURL: broker.Address(), Key: testKey(t), Subject: source, Session: sessionTradeName, HTTP: ownHTTPClient(t)})
	if err == nil {
		_, err = client.Token(testwait.Context(t))
	}
	var refused *RefusedError
	if err == nil || errors.As(err, &refused) || !strings.Contains(err.Error(), "DPoP") || strings.ContainsAny(err.Error(), "\r\n") || len(broker.Requests()) != 0 {
		t.Fatalf("a wrong client key gave %v, want a one-line refusal of the DPoP key before a request reaches the broker", err)
	}
	control, err := New(Config{BrokerURL: broker.Address(), Key: key, Subject: source, Session: sessionTradeName, HTTP: ownHTTPClient(t)})
	if err == nil {
		_, err = control.Token(testwait.Context(t))
	}
	if err != nil || len(broker.Requests()) != 1 {
		t.Fatalf("control: the login's own key gave %v after %d trades; want one trade and a token", err, len(broker.Requests()))
	}
}

func sessionDeviceEnv(t *testing.T, broker string, key *ecdsa.PrivateKey) map[string]string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "device-login.json")
	writeSessionDeviceLogin(t, path, broker, key)
	return map[string]string{BrokerURLVar: broker, IdentityVar: "device-login", DeviceLoginFileVar: path, ProjectsVar: "PUB  PRIV", SignInDirVar: t.TempDir()}
}

func writeSessionDeviceLogin(t *testing.T, path, broker string, key *ecdsa.PrivateKey) {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	data, err := json.Marshal(map[string]any{
		"key": base64.StdEncoding.EncodeToString(der), "credential_id": "fixture-login",
		"refresh_token": "fixture-device-refresh", "expires_at": now.Add(24 * time.Hour), "broker": broker,
		"access_token": fixtureDeviceAccess, "access_expires_at": now.Add(time.Hour), "access_life_seconds": 3600,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeTradeFixture(t, path, data)
}
