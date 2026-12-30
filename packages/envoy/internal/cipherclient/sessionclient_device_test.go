package cipherclient

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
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

func TestSessionClientDeviceLoginPersonTradeOff(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	env := sessionDeviceEnv(t, broker.URL(), testKey(t))
	env["PERSON_SIGNIN_TRADE"] = " off "
	_, err := NewSessionClient(testwait.Context(t), getenvOf(env), sessionTradeName, nil, SessionClientOptions{HTTP: ownHTTPClient(t)})
	if err == nil || !strings.Contains(err.Error(), "PERSON_SIGNIN_TRADE=off turns off every trade made as a person") || !strings.Contains(err.Error(), "AGENT_SECRETS_MACHINE_IDENTITY=device-login") {
		t.Fatalf("the device login with person trades off gave %v, want a refusal naming both settings", err)
	}
	if len(broker.Requests()) != 0 {
		t.Fatal("the device login reached the broker with person trades off")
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
	if err == nil || !strings.Contains(err.Error(), "device login") || !strings.Contains(err.Error(), "key") || len(broker.Requests()) != 0 {
		t.Fatalf("a wrong client key gave %v, want an explanation before a request reaches the broker", err)
	}
}

func TestSessionPrincipalChangesWithTheDeviceLoginKey(t *testing.T) {
	t.Parallel()
	broker := newStubBroker(t, acceptSessionTrade)
	env := sessionDeviceEnv(t, broker.URL(), testKey(t))
	first := sessionPrincipalFor(t, env)
	if first != sessionPrincipalFor(t, env) {
		t.Fatal("the same login file produced a different principal")
	}
	writeSessionDeviceLogin(t, env[DeviceLoginFileVar], broker.URL(), testKey(t))
	if first == sessionPrincipalFor(t, env) {
		t.Fatal("replacing the login's key produced the same principal")
	}
	if len(broker.Requests()) != 0 {
		t.Fatal("reading the principal made a broker request")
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
