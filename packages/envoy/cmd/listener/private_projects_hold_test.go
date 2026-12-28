package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The tests here spell each wire reason and the setting's name and values, rather than read the
// production constants, so a change of any of them fails them.
const (
	wantHoldSetting      = "ENVOY_PRIVATE_PROJECTS_HOLD"
	wantRoleNotInProject = "role_not_in_project"
	wantTopicNotInProj   = "topic_not_in_project"
	holdPubTopic         = "notifications.dispatch.issue.PUB.>"
	holdPubRole          = "legion-pub-pub-3-architect"
	holdInfraRole        = "legion-infra-infra-3-architect"
	holdPubHolder        = "ses_pub_holder"
)

func TestThePrivateProjectsHoldSettingNamesWhichCallersAreHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value       string
		everyCaller bool
		refused     bool
	}{
		{"", false, false},
		{"broker-tokens", false, false},
		{"every-caller", true, false},
		{"yes", false, true},
		{"Every-Caller", false, true},
	} {
		everyCaller, err := privateProjectsHoldFrom(func(name string) string {
			if name == wantHoldSetting {
				return row.value
			}
			return ""
		})
		if everyCaller != row.everyCaller || (err != nil) != row.refused {
			t.Errorf("%s=%q: every caller %t, error %v; want every caller %t, refused %t", wantHoldSetting, row.value, everyCaller, err, row.everyCaller, row.refused)
		}
		if row.refused && (err == nil || !strings.Contains(err.Error(), wantHoldSetting)) {
			t.Errorf("%s=%q: the refusal %v does not name the setting", wantHoldSetting, row.value, err)
		}
	}
}

// callAs calls the rig's identity-token listener as the verified principal subject.
func (p *privateRig) callAs(t *testing.T, subject, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Host = "127.0.0.1:9020"
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Authorization", "Bearer "+p.issuer.token(t, subject))
	recorder := httptest.NewRecorder()
	p.identity.ServeHTTP(recorder, request)
	return recorder
}

func holdStates() []bool { return []bool{false, true} }

func holdName(everyCaller bool) string {
	if everyCaller {
		return "every-caller"
	}
	return "broker-tokens (control: the default)"
}

func TestEveryCallerHoldsTheServiceCredentialsToNoPrivateProject(t *testing.T) {
	t.Parallel()
	for _, everyCaller := range holdStates() {
		t.Run(holdName(everyCaller), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{everyCaller: everyCaller})
			rig.ownedPrivRole(t)
			rig.makePrivate(t, "PRIV")
			requireStatus(t, rig.callAs(t, testDispatchPrincipal, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(holdPubHolder, "epoch-1")), http.StatusOK,
				"the registration of PUB's role holder")
			requireStatus(t, rig.callAs(t, testDispatchPrincipal, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, holdPubHolder, holdPubRole)), http.StatusOK,
				"the claim of PUB's role")
			for name, call := range rig.services(t) {
				session := "ses_service_" + strings.ReplaceAll(name, " ", "_")
				read := call(http.MethodGet, "/v1/roles/"+privRole, "")
				registration := call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", privTopic, holdPubTopic))
				requireStatus(t, call(http.MethodGet, "/v1/roles/"+holdPubRole, ""), http.StatusOK, "control: the read of a public project's role on "+name)
				if !everyCaller {
					requireStatus(t, read, http.StatusOK, "the read of PRIV's role on "+name)
					requireStatus(t, registration, http.StatusOK, "the registration of PRIV's topic on "+name)
					continue
				}
				requireEdgeRefusal(t, read, http.StatusForbidden, wantRoleNotInProject, "the read of PRIV's role on "+name)
				requireTopicRefusal(t, registration, wantTopicNotInProj, privTopic)
				requireStatus(t, call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1", holdPubTopic)), http.StatusOK,
					"control: the registration of a public project's topic on "+name)
			}
			requireStatus(t, rig.callAs(t, testDispatchPrincipal, http.MethodGet, "/v1/roles/"+privRole, ""), http.StatusOK, "Dispatch's read of PRIV's role")
			requireStatus(t, rig.callAs(t, testDispatchPrincipal, http.MethodPost, "/v1/interests/subscribe", consumerRegistration("ses_dispatch", "epoch-1", privTopic)), http.StatusOK,
				"Dispatch's registration of PRIV's topic")
		})
	}
}

func TestEveryCallerAnswersUnknownWhileTheListIsUnknown(t *testing.T) {
	t.Parallel()
	for _, everyCaller := range holdStates() {
		t.Run(holdName(everyCaller), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{everyCaller: everyCaller, noBucket: true})
			rig.private.refresh(t.Context())
			if _, ok := rig.private.current(); ok {
				t.Fatal("the copy holds a list with no bucket")
			}
			callers := rig.services(t)
			callers["Dispatch's principal"] = func(method, path, body string) *httptest.ResponseRecorder {
				return rig.callAs(t, testDispatchPrincipal, method, path, body)
			}
			claims := func(t *testing.T, known bool) {
				for name, call := range callers {
					session := "ses_unknown_" + strings.ReplaceAll(strings.ReplaceAll(name, " ", "_"), "'", "")
					requireStatus(t, call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1")), http.StatusOK, "the registration on "+name)
					claim := call(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, session, holdPubRole))
					if !everyCaller || known || name == "Dispatch's principal" {
						requireStatus(t, claim, http.StatusOK, "the claim of a PUB role on "+name)
						continue
					}
					requireEdgeRefusal(t, claim, http.StatusServiceUnavailable, wantUnknownReason, "the claim of a PUB role on "+name)
					if retry := claim.Header().Get("Retry-After"); retry != "1" {
						t.Errorf("the claim of a PUB role on %s: Retry-After = %q, want 1", name, retry)
					}
				}
			}
			t.Run("no list", func(t *testing.T) { claims(t, false) })
			createSyncedBucket(t, rig.harness.client.JS())
			rig.read(t)
			t.Run("a synced list, no project private", func(t *testing.T) { claims(t, true) })
		})
	}
}

// A listener that connects as a static NATS user reads no bucket. With the default it reads no
// project as private and serves every caller; with every-caller it holds no list at all, so it
// answers every held caller, a broker token's included, 503 for a project the caller does not
// name, for as long as it runs, and serves Dispatch's principal and a token's own project.
func TestEveryCallerHoldsEveryCallerOnAStaticNATSUser(t *testing.T) {
	t.Parallel()
	for _, everyCaller := range holdStates() {
		t.Run(holdName(everyCaller), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{everyCaller: everyCaller, static: true, unread: true})
			if _, err := rig.bucket.Put("PRIV", []byte("private")); err != nil {
				t.Fatalf("make PRIV private: %v", err)
			}
			rig.private.refresh(t.Context())
			projects, known := rig.private.current()
			if known == everyCaller || len(projects) != 0 {
				t.Fatalf("the static user's copy reads %v (a list %t) with PRIV private in the bucket; want no project, a list %t", projects, known, !everyCaller)
			}
			wantUnknown := int64(0)
			if everyCaller {
				wantUnknown = 1
			}
			if got := rig.private.unknown(); got != wantUnknown {
				t.Errorf("envoy_private_projects_unknown = %d, want %d", got, wantUnknown)
			}
			const brokerToken = "a broker token of INFRA"
			infra := rig.namedToken(privIntruder, "INFRA")
			callers := rig.services(t)
			callers["Dispatch's principal"] = func(method, path, body string) *httptest.ResponseRecorder {
				return rig.callAs(t, testDispatchPrincipal, method, path, body)
			}
			callers[brokerToken] = func(method, path, body string) *httptest.ResponseRecorder {
				return rig.call(t, method, infra, path, body)
			}
			for name, call := range callers {
				session := "ses_static_" + strings.ReplaceAll(strings.ReplaceAll(name, " ", "_"), "'", "")
				if name == brokerToken {
					session = privIntruder
				}
				requireStatus(t, call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1")), http.StatusOK, "the registration on "+name)
				claim := call(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, session, holdPubRole))
				if !everyCaller || name == "Dispatch's principal" {
					requireStatus(t, claim, http.StatusOK, "the claim of a PUB role on "+name)
					continue
				}
				requireEdgeRefusal(t, claim, http.StatusServiceUnavailable, wantUnknownReason, "the claim of a PUB role on "+name)
				if retry := claim.Header().Get("Retry-After"); retry != "1" {
					t.Errorf("the claim of a PUB role on %s: Retry-After = %q, want 1", name, retry)
				}
			}
			own := rig.call(t, http.MethodPost, infra, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, privIntruder, holdInfraRole))
			requireStatus(t, own, http.StatusOK, "control: the INFRA token's claim of its own project's role")
		})
	}
}

func TestEveryCallerWithholdsAPrivateFrameFromAServiceSession(t *testing.T) {
	t.Parallel()
	for _, everyCaller := range holdStates() {
		t.Run(holdName(everyCaller), func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{everyCaller: everyCaller})
			standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(privIntruder, "epoch-1", issueWild)), http.StatusOK,
				"the shared bearer's registration of "+issueWild+" while PRIV is public")
			rig.makePrivate(t, "PRIV")
			priv, _ := rig.storeEvent(t, privEvent)
			marker, _ := rig.storeEvent(t, infraEvent)
			if everyCaller {
				standIn.noneBefore(t, marker)
				if got := rig.withheld(t, "private_project_not_named"); got != 1 {
					t.Errorf(`envoy_private_frames_withheld_total{reason="private_project_not_named"} = %d, want 1`, got)
				}
				return
			}
			frames := receiveFrames(t, standIn, 2)
			if frames[0].item.EventID != priv.EventID || frames[1].item.EventID != marker.EventID {
				t.Errorf("the session received %s then %s, want PRIV's event %s then INFRA's %s",
					frames[0].item.EventID, frames[1].item.EventID, priv.EventID, marker.EventID)
			}
		})
	}
}
