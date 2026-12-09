//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// writerSites places each row of a step by its kind alone: kind, site, kind, site, ...
func writerSites(pairs ...string) writerSiteOf {
	sites := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		sites[pairs[i]] = pairs[i+1]
	}
	return func(row writerCapturedRow, _ map[string]any) string { return sites[row.Kind] }
}

const (
	writerCreateSite   = "enroll.Service.createAttempt"
	writerTokenSite    = "enroll.Service.IssueTokenLoginTx"
	writerAdoptSite    = "enroll.auditAdoption"
	writerMoveSite     = "enroll.moveHeld"
	writerDormantSite  = "enroll.endEnrollment, dormant branch"
	writerTerminalSite = "enroll.endEnrollment, terminal branch"
	writerHandoverSite = "enroll.handOver"
	writerInsertSite   = "requests.Machine.insertRequest"
	writerDecideSite   = "requests.Machine.applyDecisionAttempt"
	writerRevokeSite   = "requests.Machine.revokeJudged"
)

func (w *writerRun) enrollmentFlows(t *testing.T) {
	w.run(t, "enrollment-producers", func(t *testing.T) {
		r := w.rig(t)
		var by launcher
		r.step("token-login/plain", "POST /v1/launcher-credentials/token; no pod binding", writerSites("launcher_credential.token_login", writerTokenSite), func() { by = r.login(writerService, writerLoginAccount, "") })
		r.step("token-login/person-pod", "POST token login; mapped operator and bound pod", writerSites("launcher_credential.token_login", writerTokenSite), func() { r.login("audit-person", writerPersonAccount, "writer-person-login") })
		for _, v := range []struct{ name, slot, claim string }{{"plain", "", ""}, {"slot", "audit-slot", ""}, {"claim", "", "audit-claim"}, {"slot-claim", "audit-slot", "audit-other-claim"}} {
			r.step("enrollment-created/"+v.name, "POST /v1/enrollments; independent slot and claim presence", writerSites("enrollment.created", writerCreateSite), func() { r.enroll(by, "writer-created-"+v.name, "", v.claim, v.slot, false) })
		}
		for _, dormant := range []bool{false, true} {
			name := "live"
			if dormant {
				name = "dormant"
			}
			first := r.enroll(by, "writer-session-first-"+name, "writer-session-"+name, "", "", false)
			r.ask(first, "session-move-"+name, "WRITER_AUTO")
			if dormant {
				r.step("session-end/"+name, "DELETE enrollment holding a live grant", writerSites("enrollment.revoked", writerDormantSite), func() { r.end(by, first) })
			}
			r.step("session-adoption/"+name, "POST enrollment with the same session name and principal", writerSites("grant.moved", writerMoveSite, "enrollment.created", writerCreateSite, "enrollment.adopted", writerAdoptSite), func() { r.enroll(by, "writer-session-next-"+name, "writer-session-"+name, "", "", false) })
		}
		for _, end := range []string{"revoke", "lapse", "dormant-adopt", "carry-expire"} {
			first := r.enroll(by, "writer-claim-first-"+end, "writer-claim-session-a-"+end, "writer-claim-"+end, "", false)
			r.ask(first, "claim-move-"+end, "WRITER_AUTO")
			if end == "revoke" || end == "lapse" {
				r.enroll(by, "writer-claim-next-"+end, "writer-claim-session-b-"+end, "writer-claim-"+end, "", false)
			}
			kind := "enrollment.revoked"
			if end == "lapse" {
				kind = "enrollment.expired"
			}
			site := writerHandoverSite
			if end == "dormant-adopt" || end == "carry-expire" {
				site = writerDormantSite
			}
			r.step("claim-end/"+end, "endEnrollment -> handOver, or dormant claim end", writerSites(kind, site, "grant.moved", writerMoveSite, "enrollment.adopted", writerAdoptSite), func() {
				if end == "lapse" {
					r.sql(`update enrollments set lease_expires_at=now()-interval '1 second' where id=$1`, first.enrollmentID)
					r.await(`select count(*) from enrollments where id=$1 and revoked_at is not null`, first.enrollmentID)
				} else {
					r.end(by, first)
				}
			})
			if end == "dormant-adopt" {
				r.step("claim-adoption/dormant", "POST successor after the old claim pod ended", writerSites("grant.moved", writerMoveSite, "enrollment.created", writerCreateSite, "enrollment.adopted", writerAdoptSite), func() {
					r.enroll(by, "writer-claim-next-"+end, "writer-claim-session-b-"+end, "writer-claim-"+end, "", false)
				})
			}
			if end == "carry-expire" {
				r.step("enrollment-carry-expired", "sweeper endCarriedBatch after a test-arranged carry deadline", writerSites("enrollment.carry_expired", writerTerminalSite), func() {
					r.sql(`update enrollments set dormant_since=now()-interval '2 days' where id=$1`, first.enrollmentID)
					r.await(`select count(*) from enrollments where id=$1 and dormant_since is null`, first.enrollmentID)
				})
			}
		}
		for _, carry := range []bool{false, true} {
			name := "terminal"
			session := ""
			site := writerTerminalSite
			if carry {
				name = "dormant"
				session = "writer-lapsed-session"
				site = writerDormantSite
			}
			p := r.enroll(by, "writer-lapsed-"+name, session, "", "", false)
			if carry {
				r.ask(p, "lapsed-carry", "WRITER_AUTO")
			}
			r.step("enrollment-expired/"+name, "sweeper endLapsedBatch", writerSites("enrollment.expired", site), func() {
				r.sql(`update enrollments set lease_expires_at=now()-interval '1 second' where id=$1`, p.enrollmentID)
				r.await(`select count(*) from enrollments where id=$1 and revoked_at is not null`, p.enrollmentID)
			})
		}
		p := r.enroll(by, "writer-terminal-revoke", "", "", "", false)
		r.ask(p, "cancel-on-enrollment-end", "WRITER_HUMAN")
		r.step("enrollment-revoked/terminal", "DELETE enrollment with pending request and no carry name", writerSites("enrollment.revoked", writerTerminalSite, "request.cancelled", "store.EndPendingRequests via enroll.endEnrollment"), func() { r.end(by, p) })
		// Stop the periodic sweeper before arranging the conflict. The next real enrollment,
		// not a sweep, is therefore the only actor that can end the lapsed predecessor.
		r.boot("BROKER_SWEEP_SECONDS=60")
		p = r.enroll(by, "writer-conflict", "", "", "", false)
		r.step("enrollment-expired/recover-conflict", "POST same runtime after lease expiry -> recoverConflict -> endLapsed", writerSites("enrollment.expired", writerTerminalSite, "enrollment.created", writerCreateSite), func() {
			r.sql(`update enrollments set lease_expires_at=now()-interval '1 second' where id=$1`, p.enrollmentID)
			r.enroll(by, "writer-conflict", "", "", "", false)
		})
	})
}

func (r *writerRig) api(method, path string, body any) (int, []byte) {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			r.t.Fatal(err)
		}
	}
	token := accountToken(r.t, r.issuer, r.key, apiAccount)
	return writerHTTP(r.t, http.DefaultClient, method, r.front.URL+path, "application/json", map[string]string{"Authorization": "Bearer " + token}, data)
}

// decide decides a's record as ada on the broker's approval page, as ciphertest.Decide does. The
// page answers a decision with redirects and its page, never a 4xx: in a capture's step, the
// release's own 4xx answer to one of the browser's requests, the very answer the browser received
// (refusal), ends the step as its refusal before the browser fails the test.
func (r *writerRig) decide(a writerAsk, approve bool) {
	if a.Record == nil {
		r.t.Fatal("human decision needs a real pending record")
	}
	b := ciphertest.NewBrowser(r.t, r.front.URL, http.DefaultTransport, r.issuer)
	b.Check = func(_ *testing.T, req *http.Request, res ciphertest.Response) {
		if answer, ok := r.refusal(); ok && answer == (writerResponse{Method: req.Method, Path: req.URL.Path, Status: res.Status}) {
			panic(writerRefusal{answer})
		}
	}
	b.SignIn(r.t, *a.Record, ciphertest.Person(ada))
	b.Decide(r.t, *a.Record, approve)
	var grant *string
	if err := r.db.QueryRow(context.Background(), `select (select id::text from grants where request_id=$1)`, a.ID).Scan(&grant); err != nil {
		r.t.Fatal(err)
	}
	if grant != nil {
		r.w.substitute(*grant, "@grant:"+strings.TrimPrefix(r.w.rules[a.ID], "@request:"))
	}
}

// decideOnPage decides a's record as ada on the broker's approval page, as decide does, and
// answers the status of the page's answer to the decision and where it sent the browser, judging
// neither: a decision the broker could not commit is a 303 whose address names its refusal.
func (r *writerRig) decideOnPage(a writerAsk, approve bool) (int, string) {
	r.t.Helper()
	if a.Record == nil {
		r.t.Fatal("human decision needs a real pending record")
	}
	b := ciphertest.NewBrowser(r.t, r.front.URL, http.DefaultTransport, r.issuer)
	b.SignIn(r.t, *a.Record, ciphertest.Person(ada))
	form := ciphertest.DecisionForm(r.t, b.Page(r.t, *a.Record).Body, *a.Record)
	if form == nil {
		r.t.Fatal("the approval page offers ada no decision of the pending record")
	}
	value := "deny"
	if approve {
		value = "approve"
	}
	res := b.FromPage(r.t, "/approve", ciphertest.Decision(form, value))
	return res.Status, res.Header.Get("Location")
}

func (r *writerRig) retag(name, tag, value string) {
	data, err := os.ReadFile(r.secrets)
	if err != nil {
		r.t.Fatal(err)
	}
	var body struct {
		Secrets []struct {
			Name  string            `json:"name"`
			Tags  map[string]string `json:"tags"`
			Value any               `json:"value"`
			Type  string            `json:"type,omitempty"`
		} `json:"secrets"`
	}
	writerDecode(r.t, data, &body)
	found := false
	for i := range body.Secrets {
		if strings.TrimPrefix(body.Secrets[i].Name, testSecretsPrefix) == name {
			if value == "" {
				delete(body.Secrets[i].Tags, tag)
			} else {
				body.Secrets[i].Tags[tag] = value
			}
			found = true
		}
	}
	if !found {
		r.t.Fatal("retag source not found")
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	writeWhole(r.t, r.secrets, string(encoded))
	// The rig's broker verifies a proof against its BROKER_PUBLIC_URL, the front's URL, not the
	// address it bound.
	status, _, _ := r.broker.sessionRereadAt(r.t, r.front.URL, r.dbURL, strings.ToUpper(strings.ReplaceAll(name, "-", "_")))
	writerStatus(r.t, status, 200)
}

func (w *writerRun) requestFlows(t *testing.T) {
	w.run(t, "request-producers", func(t *testing.T) {
		r := w.rig(t)
		by := r.login(writerService, writerLoginAccount, "")
		cli := r.cliPod(by, "writer-cli-pod")
		var auto writerAsk
		r.step("request-created/cli-granted", "real agent-secrets request; service pod, automatic grant", writerSites("request.created", writerInsertSite), func() { auto = r.askCLI(cli, "cli-auto", "WRITER_AUTO") })
		if auto.State != "granted" || auto.Grant == nil {
			t.Fatal("automatic CLI request did not grant")
		}
		for _, reason := range []string{"writer asks cli-auto", "writer release has another purpose"} {
			name := "same-reason"
			if reason != "writer asks cli-auto" {
				name = "call-reason"
			}
			r.step("grant-used/session-"+name, "real agent-secrets exec; values fetched before command execution", writerSites("grant.used", "requests.Machine.auditGrantUsed"), func() {
				code, _ := r.cli(cli, "WRITER_AUTO", "--reason", reason, "--", "sh", "-c", "test -n \"$WRITER_AUTO\"")
				r.exited("real CLI exec", code, 0)
			})
		}
		p := r.enroll(by, "writer-request-pod", "", "", "", false)
		var pending writerAsk
		r.step("request-created/pending", "POST signed request; no person, service present", writerSites("request.created", writerInsertSite), func() { pending = r.ask(p, "cancel-pending", "WRITER_HUMAN") })
		r.step("request-cancelled/session", "session POST /v1/requests/{id}/cancel -> Machine.Cancel", writerSites("request.cancelled", "store.EndPendingRequests via requests.Machine.Cancel"), func() {
			status, _ := r.call(http.MethodPost, "/v1/requests/"+pending.ID+"/cancel", nil, &p, nil)
			r.status(status, 200)
		})
		pending = r.ask(p, "expire-pending", "WRITER_HUMAN")
		r.step("request-expired/sweeper", "sweeper expirePending after test-arranged pending deadline", writerSites("request.expired", "store.EndPendingRequests via requests.Machine.expirePending"), func() {
			r.sql(`update requests set pending_expires_at=now()-interval '1 second' where id=$1`, pending.ID)
			r.await(`select count(*) from requests where id=$1 and state='expired'`, pending.ID)
		})
		// Deny an otherwise served source by its current requester rule, not by a fake audit row.
		r.retag("writer-auto", "requesters", ada)
		// grant.revoked ends cli-auto's live grant when the CLI's release recheck sees the retag.
		r.step("request-created/denied", "real agent-secrets request refused by requester policy", writerSites("request.created", writerInsertSite, "grant.revoked", "requests.Machine.endGrant"), func() {
			a := r.askCLI(cli, "cli-denied", "WRITER_AUTO")
			if a.State != "denied" {
				r.fatalf("requester policy did not deny")
			}
		})
		r.retag("writer-auto", "requesters", "")
		machine, _, _ := r.device("writer-person-device", false)
		personPod := r.enroll(machine, "writer-person-session", "writer-person-session", "", "", true)
		r.step("request-created/person", "signed request on a person's machine session; service absent", writerSites("request.created", writerInsertSite), func() { r.ask(personPod, "person-auto", "WRITER_PERSON") })
		r.step("request-created/project-missing", "signed request of a project the session did not name", writerSites("request.created", writerInsertSite), func() { r.ask(personPod, "project-missing", "WRITER_PROJECT") })
		for _, approve := range []bool{true, false} {
			name := "grant"
			if !approve {
				name = "deny"
			}
			p := r.enroll(by, "writer-human-"+name, "", "", "", false)
			a := r.ask(p, "human-"+name, "WRITER_HUMAN")
			kind := "request.granted"
			if !approve {
				kind = "request.denied"
			}
			r.step("decision/human-"+name, "actual broker approval page and OIDC sign-in", writerSites(kind, writerDecideSite), func() { r.decide(a, approve) })
		}
		p = r.enroll(by, "writer-policy-decision", "", "", "", false)
		a := r.ask(p, "policy-decision", "WRITER_HUMAN")
		r.retag("writer-human", "requesters", ada)
		r.step("decision/policy-denied", "approval page approves after requesters changed; policy denies", writerSites("request.denied", writerDecideSite), func() { r.decide(a, true) })
		r.retag("writer-human", "requesters", "")
		a = r.ask(p, "session-revoke", "WRITER_AUTO")
		r.step("grant-revoked/session", "POST /v1/grants/{id}/revoke signed by its session", writerSites("grant.revoked", "requests.Machine.RevokeGrant"), func() {
			if a.Grant == nil {
				r.fatalf("no grant to revoke")
			}
			status, _ := r.call(http.MethodPost, "/v1/grants/"+*a.Grant+"/revoke", nil, &p, nil)
			r.status(status, 200)
		})
		p = r.enroll(by, "writer-release-recheck", "", "", "", false)
		a = r.ask(p, "release-recheck", "WRITER_AUTO")
		r.retag("writer-auto", "requesters", ada)
		// The shared endGrant producer appends the ending in either transaction
		// boundary; finishReleaseRefusal constructs only the refusal row.
		r.step("grant-revoked/release-recheck", "release rereads the changed requester policy -> its ending", writerSites(
			"grant.revoked", "requests.Machine.endGrant",
			"grant.release_refused", writerReleaseRefusalSite,
		), func() {
			if a.Grant == nil {
				r.fatalf("no grant to recheck")
			}
			status, _ := r.call(http.MethodPost, "/v1/grants/"+*a.Grant+"/values", nil, &p, nil)
			if status == 200 {
				r.fatalf("rechecked release returned a value")
			}
			// Any other answer is the refused release this step expects, never a refusal of its flow.
			r.forget()
		})
		r.retag("writer-auto", "requesters", "")
		pending = r.ask(p, "signin-off-pending", "WRITER_HUMAN")
		r.step("request-denied/signin-off", "restart tested broker with sign-in off; sweeper denyUndecidable", writerSites("request.denied", "store.EndPendingRequests via requests.Machine.denyUndecidable"), func() {
			// Off refuses beside it the device audience this rig's broker trades a person's own
			// sign-in at (config.go, signInOffRefuses), so the restart clears that too.
			r.boot(append(signInOffEnv(), "BROKER_SIGNIN_DEVICE_AUDIENCE=")...)
			r.await(`select count(*) from requests where id=$1 and state='denied'`, pending.ID)
		})
	})
	w.withholdFlows(t)
	w.brokerMovedFlows(t)
	w.refusalFlows(t)
}

const writerReleaseRefusalSite = "requests.Machine.finishReleaseRefusal"

// refusalFlows drives each decided refusal producer through the tested broker's own routes: a
// name no secret carries, a second ask beside a pending request of another lifetime, and a
// person's session while Dispatch holds that person, on both credential routes. A release
// whose broker writes no refusal row answers the same status and commits none.
func (w *writerRun) refusalFlows(t *testing.T) {
	w.run(t, "refusal-producers", func(t *testing.T) {
		r := w.rig(t)
		by := r.login(writerService, writerLoginAccount, "")
		p := r.enroll(by, "writer-refusal-pod", "", "", "", false)
		r.step("request-refused/no-new-request", "POST /v1/requests for a name no secret carries", writerSites("request.refused", "requests.Machine.refuseCreate"), func() {
			status, _ := r.call(http.MethodPost, "/v1/requests", nil, &p, map[string]any{"request": r.signedAsk(p, "unknown-name", "WRITER_NO_SUCH_NAME", nil)})
			r.status(status, http.StatusBadRequest)
		})
		r.ask(p, "conflict-pending", "WRITER_HUMAN")
		lifetime := 600
		r.step("request-refused/pending-conflict", "POST /v1/requests beside a pending request of another lifetime", writerSites("request.refused", "requests.Machine.createChecked"), func() {
			status, _ := r.call(http.MethodPost, "/v1/requests", nil, &p, map[string]any{"request": r.signedAsk(p, "conflict-again", "WRITER_HUMAN", &lifetime)})
			r.status(status, http.StatusConflict)
		})
		machine, _, _ := r.device("writer-refusal-device", false)
		person := r.enroll(machine, "writer-refusal-session", "writer-refusal-session", "", "", true)
		granted := r.ask(person, "held-grant", "WRITER_PERSON")
		if granted.Grant == nil {
			t.Fatal("the person's automatic request did not grant")
		}
		// A restart drops every hold answer the process keeps, so the gate asks Dispatch again.
		r.dispatch.SetHeld(ada, true)
		r.boot()
		r.step("request-refused/held", "a held person's session POST /v1/requests", writerSites("request.refused", "requests.Machine.RecordHeldRequest"), func() {
			status, _ := r.call(http.MethodPost, "/v1/requests", nil, &person, map[string]any{"request": r.signedAsk(person, "held-ask", "WRITER_PERSON", nil)})
			r.status(status, http.StatusForbidden)
		})
		r.step("grant-release-refused/held", "a held person's session POST /v1/grants/{id}/values", writerSites("grant.release_refused", "requests.Machine.RecordHeldRelease"), func() {
			status, _ := r.call(http.MethodPost, "/v1/grants/"+*granted.Grant+"/values", nil, &person, nil)
			r.status(status, http.StatusForbidden)
		})
		r.dispatch.SetHeld(ada, false)
	})
}

// signedAsk is a request object of p's for secret, with lifetime seconds where it is not nil.
func (r *writerRig) signedAsk(p pod, label, secret string, lifetime *int) string {
	signed, err := record.Sign(p.key, r.front.URL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: secret, Actions: []string{"inject"}}}, "writer asks "+label, "", lifetime, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	return signed
}

func (w *writerRun) withholdFlows(t *testing.T) {
	for _, ended := range []bool{false, true} {
		for _, otherBox := range []bool{false, true} {
			name := "live"
			if ended {
				name = "ended"
			}
			if otherBox {
				name += "-other-box"
			}
			w.run(t, "withhold-"+name, func(t *testing.T) {
				r := w.rig(t)
				by, _, _ := r.device("writer-withhold-"+name, false)
				p := r.enroll(by, "writer-withhold-first-"+name, "writer-withhold-"+name, "", "", true)
				if otherBox {
					r.enroll(by, "writer-withhold-second-"+name, "writer-withhold-"+name, "", "", true)
				}
				a := r.ask(p, "withhold-"+name, "WRITER_AUTO")
				if a.Grant == nil {
					t.Fatal("no automatic grant")
				}
				// A second request with a different name-set shares the automatic source. This is
				// a real sibling grant, not an inserted grant fixture.
				signed, err := recordForWriterSibling(p, r.front.URL)
				if err != nil {
					t.Fatal(err)
				}
				status, data := r.call(http.MethodPost, "/v1/requests", nil, &p, map[string]any{"request": signed})
				writerStatus(t, status, 200)
				sibling := r.asked(data, "sibling-"+name)
				if sibling.Grant == nil {
					t.Fatal("sibling automatic request did not grant")
				}
				if ended {
					status, _ := r.call(http.MethodPost, "/v1/grants/"+*a.Grant+"/revoke", nil, &p, nil)
					writerStatus(t, status, 200)
				}
				// withhold and revokeJudged share grant.revoked: the step places each such row by
				// its grant identity, rather than counting one row as both producers.
				sites := writerSites("grant.withheld", writerRevokeSite)
				r.step("approver-withhold/"+name, "operator launcher revoke -> revokeJudged -> withholdOnSession -> withhold", func(row writerCapturedRow, d map[string]any) string {
					switch {
					case row.Kind != "grant.revoked":
						return sites(row, d)
					case row.GrantID == *sibling.Grant:
						return "requests.withhold"
					default:
						return writerRevokeSite
					}
				}, func() {
					status, _ := r.call(http.MethodPost, "/v1/operator/grants/"+*a.Grant+"/revoke", &by, nil, nil)
					r.status(status, 200)
				})
			})
		}
	}
	// A named approver's revoke during an uncached Dispatch outage writes the unchecked flag.
	w.run(t, "approver-revoke-plain-and-unchecked", func(t *testing.T) {
		r := w.rig(t)
		by := r.login(writerService, writerLoginAccount, "")
		for _, unchecked := range []bool{false, true} {
			name := "checked"
			if unchecked {
				name = "unchecked"
			}
			p := r.enroll(by, "writer-approver-"+name, "", "", "", false)
			a := r.ask(p, "approver-"+name, "WRITER_HUMAN")
			r.decide(a, true)
			var grant string
			if err := r.db.QueryRow(context.Background(), `select id::text from grants where request_id=$1`, a.ID).Scan(&grant); err != nil {
				t.Fatal(err)
			}
			if unchecked {
				r.dispatch.SetDown(true)
				r.sql(`delete from person_member_kind where person=$1`, ada)
				r.boot()
			}
			r.step("approver-revoke/"+name, "named human approver revoke; no operator withholding", writerSites("grant.revoked", writerRevokeSite), func() {
				status, _ := r.api(http.MethodPost, "/v1/grants/"+grant+"/revoke-by-approver", map[string]string{"approver": ada})
				r.status(status, 200)
			})
		}
	})
}
