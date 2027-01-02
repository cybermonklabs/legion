package cipherclient_test

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type deviceLoginFixture struct {
	path, credentialID, refreshToken, accessToken string
	key                                           *ecdsa.PrivateKey
}

func deviceFlowClient(t *testing.T, rig *ciphertest.Rig) *ciphertest.Client {
	t.Helper()
	parsed, err := url.Parse(rig.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := ciphertest.NewClient(t, rig.URL, parsed.Host)
	client.DPoP, client.UIToken = cipherclient.NewDPoPTransport, rig.UIToken
	return client
}

func newDeviceLogin(t *testing.T, rig *ciphertest.Rig) deviceLoginFixture {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	client := deviceFlowClient(t, rig)
	authorization := client.DeviceLogin(t, key, rig.Operator, "e2e-devbox")
	credentialID := rig.DecideMachineLogin(t, authorization.UserCode, true)
	token, err := client.DeviceToken(t, key, authorization)
	if err != nil {
		t.Fatal("could not redeem the approved device code")
	}
	expires, _ := token.Extra("credential_expires_at").(string)
	answered, _ := token.Extra("credential_id").(string)
	life, _ := token.Extra("expires_in").(float64)
	if token.AccessToken == "" || token.RefreshToken == "" || expires == "" || answered != credentialID || life <= 0 {
		t.Fatal("the device token answer did not carry the approved credential, expiry, access token and refresh token")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	file, err := json.Marshal(struct {
		Key               string `json:"key"`
		CredentialID      string `json:"credential_id"`
		RefreshToken      string `json:"refresh_token"`
		ExpiresAt         string `json:"expires_at"`
		Broker            string `json:"broker"`
		AccessToken       string `json:"access_token"`
		AccessExpiresAt   string `json:"access_expires_at"`
		AccessLifeSeconds int64  `json:"access_life_seconds"`
	}{
		Key: base64.StdEncoding.EncodeToString(der), CredentialID: credentialID, RefreshToken: token.RefreshToken,
		ExpiresAt: expires, Broker: rig.URL, AccessToken: token.AccessToken,
		AccessExpiresAt: token.Expiry.UTC().Format("2006-01-02T15:04:05.000Z"), AccessLifeSeconds: int64(life),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "legion")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "device-login.json")
	if err := os.WriteFile(path, file, 0o600); err != nil {
		t.Fatal(err)
	}
	return deviceLoginFixture{path: path, credentialID: credentialID, refreshToken: token.RefreshToken, accessToken: token.AccessToken, key: key}
}

//nolint:paralleltest // the trade sends on http.DefaultTransport, whose idle connections another test's httptest.Server.Close closes
func TestAnApprovedDeviceLoginTradesAsTheSelectedMachineIdentity(t *testing.T) {
	rig := ciphertest.NewRig(t)
	login := newDeviceLogin(t, rig)
	env := map[string]string{
		"AGENT_SECRETS_URL": rig.URL, "AGENT_SECRETS_MACHINE_IDENTITY": "device-login",
		"AGENT_SECRETS_DEVICE_LOGIN_FILE": login.path,
	}
	subject, err := cipherclient.MachineIdentity(func(name string) string { return env[name] })
	if err != nil || subject == nil {
		t.Fatal("the Go client refused the approved device-login identity before exchange")
	}
	const session = "e2e-device-machine-identity"
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(rig.URL), Key: login.key, Subject: subject, Session: session,
	})
	if err != nil {
		t.Fatal("the Go client could not configure the exchange")
	}
	token, err := client.Token(testwait.Context(t))
	if err != nil || token == nil || token.AccessToken == "" {
		t.Fatal("the Go client could not trade the approved device login")
	}
	if got := rig.Introspect(t, token.AccessToken); !got.Active || got.Person != rig.Operator || got.Session != session {
		t.Error("the broker did not issue an active credential for the approving person and requested session")
	}
}
