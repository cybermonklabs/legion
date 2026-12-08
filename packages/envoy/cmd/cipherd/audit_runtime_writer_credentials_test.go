//go:build multiprocess

package main

import (
	"context"
	"crypto/ecdsa"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
)

// form posts form to the token route and decodes its answer. The status is judged first (status),
// so the release's own unexpected 4xx answer stops a capture's step whatever its body, and an
// answer of the wanted status, an expected 400 included, that is no JSON fails the test.
func (r *writerRig) form(key *ecdsa.PrivateKey, form url.Values, want int) map[string]any {
	r.t.Helper()
	client := http.DefaultClient
	if key != nil {
		client = &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	}
	status, data := writerHTTP(r.t, client, http.MethodPost, r.front.URL+"/v1/oauth/token", formContentType, nil, []byte(form.Encode()))
	r.status(status, want)
	var answer map[string]any
	r.decode(data, &answer)
	return answer
}

func (r *writerRig) device(name string, dispatch bool) (launcher, string, string) {
	key := proofKey(r.t)
	tp, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		r.t.Fatal(err)
	}
	detail := record.AuthorizationDetail{Type: record.KindLauncherCredential, Identifier: name}
	scope := oauthwire.Scope
	if dispatch {
		detail.Actions = []string{oauthwire.ScopePerson}
		scope = oauthwire.ScopeDispatch
	}
	signed, err := record.Sign(key, r.front.URL, []record.AuthorizationDetail{detail}, "", ada, nil, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	form := url.Values{"client_id": {oauthwire.ClientID}, "scope": {scope}, "dpop_jkt": {tp}, "request": {signed}}
	status, data := writerHTTP(r.t, http.DefaultClient, http.MethodPost, r.front.URL+"/v1/oauth/device_authorization", formContentType, nil, []byte(form.Encode()))
	writerStatus(r.t, status, 200)
	var start struct {
		Device string `json:"device_code"`
		User   string `json:"user_code"`
	}
	writerDecode(r.t, data, &start)
	if start.Device == "" || start.User == "" {
		r.t.Fatal("device authorization returned no codes")
	}
	status, data = r.api(http.MethodPost, "/v1/machine-logins/lookup", map[string]string{"code": start.User})
	writerStatus(r.t, status, 200)
	var lookup struct {
		Record string `json:"record_id"`
	}
	writerDecode(r.t, data, &lookup)
	if lookup.Record == "" {
		r.t.Fatal("device lookup returned no record")
	}
	decision := map[string]any{"approver": ada, "code": start.User, "approver_issuer": r.issuer.URL(), "approver_subject": ada}
	if dispatch {
		decision["scopes"] = []string{oauthwire.ScopePerson}
	}
	status, data = r.api(http.MethodPost, "/v1/credential-requests/"+lookup.Record+"/approve", decision)
	writerStatus(r.t, status, 200)
	var approved struct {
		ID string `json:"credential_id"`
	}
	writerDecode(r.t, data, &approved)
	if approved.ID == "" {
		r.t.Fatal("device approval returned no credential")
	}
	tokens := r.form(key, url.Values{"grant_type": {deviceCodeGrantType}, "device_code": {start.Device}, "client_id": {oauthwire.ClientID}}, 200)
	access, _ := tokens["access_token"].(string)
	refresh, _ := tokens["refresh_token"].(string)
	if access == "" || refresh == "" {
		r.t.Fatal("device redemption returned no access/refresh token")
	}
	r.w.substitute(tp, "@launcher-key:"+name)
	r.w.substitute(approved.ID, "@credential:"+name)
	r.w.substitute(lookup.Record, "@record:"+name)
	return launcher{key: key, credentialID: approved.ID}, access, refresh
}

func (r *writerRig) signIn(key *ecdsa.PrivateKey, name, subject string) launcher {
	answer := r.form(key, signInForm(personTokenOf(r.t, r.issuer, r.key, subject, ada), mintMachineToken(r.t, r.issuer, r.key, writerVMAccount, machineAudience, true, "", ""), name), 200)
	id, _ := answer[oauthwire.ExtraCredentialID].(string)
	if id == "" {
		r.fatalf("sign-in exchange returned no machine credential")
	}
	tp, _ := proof.Thumbprint(&key.PublicKey)
	r.w.substitute(tp, "@launcher-key:"+name)
	r.w.substitute(id, "@credential:"+name)
	return launcher{key: key, credentialID: id}
}

func (w *writerRun) credentialFlows(t *testing.T) {
	for _, nonempty := range []bool{false, true} {
		name := "empty"
		if nonempty {
			name = "enrolled"
		}
		w.run(t, "credential-revoke-"+name, func(t *testing.T) {
			r := w.rig(t)
			service := r.login(writerService, writerLoginAccount, "")
			if nonempty {
				r.enroll(service, "writer-credential-service-"+name, "", "", "", false)
			}
			r.step("credential-revoke/service-"+name, "human revokeCredential through revoke-by-approver", writerSites("launcher_credential.revoked", "enroll.endCredential", "enrollment.revoked", writerTerminalSite), func() {
				status, _ := r.api(http.MethodPost, "/v1/launcher-credentials/"+service.credentialID+"/revoke-by-approver", map[string]string{"approver": ada})
				r.status(status, 200)
			})
			humanOwn, _, _ := r.device("writer-human-owned-"+name, false)
			if nonempty {
				r.enroll(humanOwn, "writer-human-owned-session-"+name, "", "", "", true)
			}
			r.step("credential-revoke/human-person-"+name, "human revokeCredential of a device login without service", writerSites("launcher_credential.revoked", "enroll.endCredential", "enrollment.revoked", writerTerminalSite), func() {
				status, _ := r.api(http.MethodPost, "/v1/launcher-credentials/"+humanOwn.credentialID+"/revoke-by-approver", map[string]string{"approver": ada})
				r.status(status, 200)
			})
			own, _, _ := r.device("writer-own-"+name, false)
			if nonempty {
				p := r.enroll(own, "writer-credential-person-"+name, "", "", "", true)
				r.ask(p, "credential-end-pending-"+name, "WRITER_HUMAN")
			}
			r.step("credential-revoke/operator-"+name, "operator launcher POST /v1/operator/machines/{id}/revoke", writerSites("launcher_credential.revoked", "enroll.endCredential", "enrollment.revoked", writerTerminalSite, "request.cancelled", "requests.endPendingRequests via enroll.endEnrollment"), func() {
				status, _ := r.call(http.MethodPost, "/v1/operator/machines/"+own.credentialID+"/revoke", &own, nil, nil)
				r.status(status, 200)
			})
		})
	}
	w.run(t, "credential-retire", func(t *testing.T) {
		r := w.rig(t)
		by := r.login(writerService, writerLoginAccount, "")
		r.step("credential-retired/service", "service launcher retires itself over the operator retire route", writerSites("launcher_credential.retired", "enroll.Service.RetireCredential"), func() {
			status, _ := r.call(http.MethodPost, "/v1/operator/machines/"+by.credentialID+"/retire", &by, nil, nil)
			r.status(status, 204)
		})
		by, _, _ = r.device("writer-retired-person", false)
		r.step("credential-retired/person", "device-login launcher retires itself", writerSites("launcher_credential.retired", "enroll.Service.RetireCredential"), func() {
			status, _ := r.call(http.MethodPost, "/v1/operator/machines/"+by.credentialID+"/retire", &by, nil, nil)
			r.status(status, 204)
		})
	})
	w.run(t, "credential-exchange", func(t *testing.T) {
		r := w.rig(t)
		key := proofKey(t)
		r.step("token-login/oauth-machine", "OAuth MachineCredentials -> IssueTokenLoginTx", writerSites("launcher_credential.token_login", writerTokenSite), func() {
			answer := r.form(key, machineForm(mintMachineToken(t, r.issuer, r.key, writerVMAccount, machineAudience, true, "", ""), "writer-machine-exchange"), 200)
			id, _ := answer[oauthwire.ExtraCredentialID].(string)
			if id == "" {
				r.fatalf("machine exchange returned no credential")
			}
			tp, _ := proof.Thumbprint(&key.PublicKey)
			w.substitute(id, "@credential:writer-machine-exchange")
			w.substitute(tp, "@launcher-key:writer-machine-exchange")
		})
		for _, route := range []string{"signin", "no-account", "subject"} {
			key := proofKey(t)
			var by launcher
			r.step("token-login/oauth-signin-"+route, "actual OAuth person sign-in through MachineCredentials", writerSites("launcher_credential.token_login", writerTokenSite), func() { by = r.signIn(key, "writer-signin-"+route, ada) })
			p := r.enroll(by, "writer-signin-session-"+route, "", "", "", true)
			r.ask(p, "signin-end-"+route, "WRITER_HUMAN")
			var signin string
			if err := r.db.QueryRow(context.Background(), `select id::text from person_signins where thumbprint=(select key_thumbprint from launcher_credentials where id=$1) and revoked_at is null`, by.credentialID).Scan(&signin); err != nil {
				t.Fatal(err)
			}
			w.substitute(signin, "@signin:"+route)
			sites := []string{"launcher_credential.revoked", "enroll.endCredential", "enrollment.revoked", writerTerminalSite, "request.cancelled", "requests.endPendingRequests via enroll.endEnrollment"}
			if route == "no-account" {
				// Arrange the pre-0047 domain state without updating an immutable recorded
				// account or disabling its trigger. This inserts no audit row.
				r.sql(`with legacy as (delete from person_signins where id=$1 returning person,thumbprint,machine_account)
					insert into person_signins(person,thumbprint,machine_account) select person,thumbprint,machine_account from legacy`, signin)
				// launcher_credential.token_login records the replacement sign-in's new credential.
				sites = append(sites, "launcher_credential.token_login", writerTokenSite)
			}
			r.step("credential-revoke/"+route, "real person-signin/subject revoke or sign-in trade ending a legacy unrecorded account", writerSites(sites...), func() {
				switch route {
				case "signin":
					status, _ := r.api(http.MethodPost, "/v1/person-signins/"+signin+"/revoke", map[string]string{"person": ada})
					r.status(status, 200)
				case "subject":
					status, _ := r.api(http.MethodPost, "/v1/person-subjects/revoke", map[string]any{"person": ada, "issuer": r.issuer.URL(), "subject": ada, "holder_subject": "writer-replacement-account", "session_generation": 1})
					r.status(status, 200)
				case "no-account":
					// A fresh provider subject replaces the legacy row whose account was absent.
					answer := r.form(key, signInForm(personTokenOf(t, r.issuer, r.key, "writer-replacement-account", ada), mintMachineToken(t, r.issuer, r.key, writerVMAccount, machineAudience, true, "", ""), "writer-signin-no-account"), 200)
					id, _ := answer[oauthwire.ExtraCredentialID].(string)
					if id == "" {
						r.fatalf("replacement sign-in returned no credential")
					}
					w.substitute(id, "@credential:writer-signin-no-account-new")
				}
			})
		}
	})
	w.run(t, "credential-refresh-reuse", func(t *testing.T) {
		r := w.rig(t)
		by, _, refresh := r.device("writer-refresh-reuse", false)
		r.enroll(by, "writer-reuse-session", "", "", "", true)
		form := url.Values{"grant_type": {refreshGrantType}, "refresh_token": {refresh}, "client_id": {oauthwire.ClientID}}
		r.form(by.key, form, 200)
		r.sql(`update oauth_refresh_tokens set grace_until=now()-interval '1 second' where grace_until is not null`)
		r.step("credential-revoke/refresh-reuse", "replay rotated real refresh token after its test-arranged grace deadline", writerSites("launcher_credential.revoked", "enroll.endCredential", "enrollment.revoked", writerTerminalSite), func() { r.form(by.key, form, 400) })
	})
	w.run(t, "credential-dispatch-revoke", func(t *testing.T) {
		// The broker takes on, or unset for off; any other value refuses its start (config.go).
		r := w.rig(t, "BROKER_DISPATCH_SIGNIN=on")
		r.device("writer-dispatch-signin", true)
		r.step("credential-revoke/dispatch-subcommand", "actual tested envoy-broker revoke-dispatch-signins subcommand; Dispatch credentials cannot enroll sessions", writerSites("launcher_credential.revoked", "enroll.endCredential"), func() {
			cmd := exec.Command(w.in.broker, "revoke-dispatch-signins")
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "BROKER_DATABASE_URL=" + r.dbURL}
			if err := cmd.Run(); err != nil {
				t.Fatal("tested revoke-dispatch-signins command failed")
			}
		})
	})
}

// A signed sibling name-set makes Create write a second automatic grant of WRITER_AUTO.
func recordForWriterSibling(p pod, base string) (string, error) {
	return record.Sign(p.key, base, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: "WRITER_AUTO", Actions: []string{"inject"}},
		{Type: record.KindAgentSecret, Identifier: "WRITER_PERSON", Actions: []string{"inject"}},
	}, "writer sibling automatic grant", "", nil, time.Now())
}

func (w *writerRun) brokerMovedFlows(t *testing.T) {
	for _, reuse := range []bool{false, true} {
		name := "createChecked"
		if reuse {
			name = "endBesideReusedGrant"
		}
		w.run(t, "broker-moved-"+name, func(t *testing.T) {
			r := w.rig(t)
			by := r.login(writerService, writerLoginAccount, "")
			p := r.enroll(by, "writer-moved-"+name, "", "", "", false)
			// Two actual broker public origins on the same DB. The stale record was genuinely
			// signed for A, never edited by SQL. In the reuse arm B already has a live grant.
			other := r.newFront()
			env := append(append([]string(nil), r.env...), "BROKER_PUBLIC_URL="+other.URL)
			b := startBroker(t, brokerOptions{Binary: w.in.broker, Env: env})
			other.route(t, b)
			w.substitute(other.URL, "@broker-other")
			if reuse {
				original := r.front
				r.front = other
				a := r.ask(p, "moved-existing-grant", "WRITER_HUMAN")
				r.decide(a, true)
				r.front = original
			}
			if reuse {
				signed, err := record.Sign(p.key, r.front.URL, []record.AuthorizationDetail{
					{Type: record.KindAgentSecret, Identifier: "WRITER_HUMAN", Actions: []string{"inject"}},
					{Type: record.KindAgentSecret, Identifier: "WRITER_PERSON", Actions: []string{"inject"}},
				}, "writer stale overlapping request", "", nil, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				status, data := r.call(http.MethodPost, "/v1/requests", nil, &p, map[string]any{"request": signed})
				writerStatus(t, status, 200)
				a := r.asked(data, "moved-stale-"+name)
				if a.State != "pending" {
					t.Fatal("overlapping stale request did not wait")
				}
			} else {
				r.ask(p, "moved-stale-"+name, "WRITER_HUMAN")
			}
			r.front = other
			r.step("request-cancelled/broker-moved-"+name, "real ask on B beside a pending request signed for A", writerSites("request.cancelled", "requests.endPendingRequests via requests.brokerMovedEnd", "request.created", writerInsertSite), func() { r.ask(p, "moved-new-"+name, "WRITER_HUMAN") })
		})
	}
}
