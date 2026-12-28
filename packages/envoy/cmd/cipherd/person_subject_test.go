package main

import (
	"crypto/ecdsa"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

const (
	replacedSub = "109000000000000000001"
	holderSub   = "109000000000000000002"
)

func personTokenOf(t *testing.T, google *oidctest.Issuer, key *oidctest.Key, sub, login string) string {
	t.Helper()
	claims := google.Claims(sub, deviceAudience)
	claims["email"] = login
	claims["email_verified"] = true
	claims["hd"] = signInDomain
	return google.Mint(t, key, claims)
}

func (l *liveBroker) approvedMachineLogin(t *testing.T, key *ecdsa.PrivateKey, bearer, issuer, approverSub string) string {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	request, err := record.Sign(key, l.base, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: revocationHost},
	}, "", person, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	status, body := l.post(t, l.plain, "/v1/oauth/device_authorization", url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {oauthwire.Scope},
		"dpop_jkt": {thumbprint}, "request": {request},
	}, "")
	deviceCode, _ := body["device_code"].(string)
	userCode, _ := body["user_code"].(string)
	if status != http.StatusOK || deviceCode == "" || userCode == "" {
		t.Fatalf("the machine login's device authorization = %d %v, want 200 with a device code and a user code", status, body)
	}
	status, body = l.postJSON(t, "/v1/machine-logins/lookup", map[string]any{"code": userCode}, bearer)
	recordID, _ := body["record_id"].(string)
	if status != http.StatusOK || recordID == "" {
		t.Fatalf("looking the machine login up by its code = %d %v, want 200 with a record id", status, body)
	}
	status, body = l.postJSON(t, "/v1/credential-requests/"+recordID+"/approve", map[string]any{
		"approver": person, "code": userCode, "approver_issuer": issuer, "approver_subject": approverSub,
	}, bearer)
	if status != http.StatusOK {
		t.Fatalf("%s approves her machine login as %s = %d %v, want 200", person, approverSub, status, body)
	}
	status, body = l.post(t, l.dpop, "/v1/oauth/token", url.Values{
		"grant_type": {deviceCodeGrantType}, "device_code": {deviceCode}, "client_id": {oauthwire.ClientID},
	}, "")
	access, _ := body["access_token"].(string)
	if status != http.StatusOK || access == "" {
		t.Fatalf("the approved machine polls its device code = %d %v, want 200 with an access token", status, body)
	}
	return access
}

func TestTheBinaryRevokesAReplacedAccountBySubject(t *testing.T) {
	t.Parallel()
	databaseURL := storetest.URL(t)
	cluster, github, google := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	github.PublishKey(t, "github-key")
	clusterKey := cluster.PublishKey(t, "cluster-key")
	googleKey := google.PublishKey(t, "google-key")
	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
	binary, giveUp := brokerGivingUp(t)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: append(googleExchangeEnv(t, databaseURL, cluster, github, google, longAccessSeconds), giveUp)})
	plain := newPlainBroker(broker.Addr)
	machineToken := func() string {
		return mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName)
	}
	replacedToken := personTokenOf(t, google, googleKey, replacedSub, person)

	replacedBox := newLiveBroker(broker.Addr, proofKey(t))
	replacedSignIn := replacedBox.exchanged(t, signInForm(replacedToken, machineToken(), "ada-replaced-box"))
	machineKey := proofKey(t)
	replacedMachine := newLiveBroker(broker.Addr, machineKey)
	replacedLogin := replacedMachine.approvedMachineLogin(t, machineKey, apiToken, google.URL(), replacedSub)

	holderBox := newLiveBroker(broker.Addr, proofKey(t))
	holderSignIn := holderBox.exchanged(t, signInForm(personTokenOf(t, google, googleKey, holderSub, person), machineToken(), "ada-holder-box"))

	revoke := func(t *testing.T) map[string]any {
		t.Helper()
		status, body := plain.postJSON(t, "/v1/person-subjects/revoke", map[string]any{
			"person": person, "issuer": google.URL(), "subject": replacedSub, "holder_subject": holderSub, "session_generation": 1,
		}, apiToken)
		if status != http.StatusOK || body["state"] != "revoked" {
			t.Fatalf("POST /v1/person-subjects/revoke = %d %v, want 200 revoked", status, body)
		}
		return body
	}
	t.Run("the revoke ends the replaced account's sign-in and machine login", func(t *testing.T) {
		body := revoke(t)
		if body["signins"] != float64(1) || body["machine_logins"] != float64(1) {
			t.Fatalf("the revoke answered %v, want the one sign-in and the one machine login the replaced account made", body)
		}
		if ended, _ := body["tokens_ended"].(float64); ended < 2 {
			t.Fatalf("the revoke ended %v access tokens, want at least the sign-in's and the machine login's", body["tokens_ended"])
		}
		plain.requireActive(t, replacedSignIn, apiToken, false, "the replaced account's sign-in ended with its tokens")
		plain.requireActive(t, replacedLogin, apiToken, false, "the replaced account's machine login ended with its tokens")
	})

	t.Run("the replaced account's token minted before the move trades nothing on a new box key", func(t *testing.T) {
		status, body := newLiveBroker(broker.Addr, proofKey(t)).exchange(t, signInForm(replacedToken, machineToken(), "ada-replaced-new-box"))
		description, _ := body["error_description"].(string)
		if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
			t.Fatalf("the replaced account's trade on a new box key = %d %v %q, want 400 invalid_grant and no access token", status, body["error"], description)
		}
		for _, names := range []string{person, "no longer holds"} {
			if !strings.Contains(description, names) {
				t.Errorf("the refusal reads %q, which does not name %q", description, names)
			}
		}
		if status, body := replacedBox.exchange(t, signInForm(replacedToken, machineToken(), "ada-replaced-box")); status != http.StatusBadRequest || body["access_token"] != nil {
			t.Fatalf("the replaced account's trade on its old box = %d %v, want 400 and no access token", status, body)
		}
	})

	t.Run("the holder's sign-in made before the revoke landed survives it and trades on", func(t *testing.T) {
		plain.requireActive(t, holderSignIn, apiToken, true, "the holder's sign-in is the holder's, made after the move")
		holderBox.exchanged(t, signInForm(personTokenOf(t, google, googleKey, holderSub, person), machineToken(), "ada-holder-box"))
	})

	t.Run("the holder signs in on another box after the revoke and trades", func(t *testing.T) {
		later := newLiveBroker(broker.Addr, proofKey(t))
		token := later.exchanged(t, signInForm(personTokenOf(t, google, googleKey, holderSub, person), machineToken(), "ada-holder-later"))
		plain.requireActive(t, token, apiToken, true, "a sign-in the holder made after the revoke")
	})

	t.Run("a repeat revoke ends nothing", func(t *testing.T) {
		body := revoke(t)
		for _, field := range []string{"signins", "machine_logins", "tokens_ended"} {
			if body[field] != float64(0) {
				t.Errorf("the repeat revoke answered %s %v, want 0", field, body[field])
			}
		}
		plain.requireActive(t, holderSignIn, apiToken, true, "a repeat revoke takes nothing from the holder")
	})
}
