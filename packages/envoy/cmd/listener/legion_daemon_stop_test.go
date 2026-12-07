package main

// legion_daemon_stop_test.go holds a Legion daemon's own principal (ENVOY_LEGION_DAEMON_PRINCIPALS,
// legionDaemonPrincipals) to the one route it acts as a session on without that session's broker
// token, DELETE /v1/sessions/<session>, on the private rig (private_rig_test.go).

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// daemonStopPrincipal is a Legion daemon's own service account, which the rig's
	// ENVOY_LEGION_DAEMON_PRINCIPALS names for PRIV.
	daemonStopPrincipal = "system:serviceaccount:legion:example-daemon"
	// daemonStopOther is a private project the daemon does not serve.
	daemonStopOther = "OTHER"
)

// daemonStop is the clean stop a Legion daemon sends for session (notify.DeleteSession): a DELETE
// of its registration that names the moment the stop belongs to, under bearer.
func daemonStop(t *testing.T, rig *privateRig, bearer, session string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.callBearer(t, http.MethodDelete, bearer, fmt.Sprintf("/v1/sessions/%s?if_not_registered_after=%d", session, time.Now().UnixMilli()), "")
}

// requireStopped fails the test unless answer is the stop's 200 saying it deleted the registration
// and the session bucket's leader holds no record of session after it.
func requireStopped(t *testing.T, rig *privateRig, answer *httptest.ResponseRecorder, session, asked string) {
	t.Helper()
	requireStatus(t, answer, http.StatusOK, asked)
	var stopped listenerwire.DeleteSessionResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &stopped); err != nil || stopped.Deleted == nil || !*stopped.Deleted {
		t.Fatalf("%s answered %s (%v), want deleted: true", asked, strings.TrimSpace(answer.Body.String()), err)
	}
	if entry, err := rig.deps.sessions.RefreshFromLeader(t.Context(), session); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("after %s the bucket holds %+v (%v), want no record of %s", asked, entry, err, session)
	}
}

// requireStanding fails the test unless the session bucket's leader still holds session's record.
func requireStanding(t *testing.T, rig *privateRig, session, asked string) {
	t.Helper()
	if _, err := rig.deps.sessions.RefreshFromLeader(t.Context(), session); err != nil {
		t.Fatalf("after %s the bucket holds no record of %s (%v), want it standing", asked, session, err)
	}
}

// With PRIV's key and OTHER's in envoy_private_projects and ENVOY_LEGION_DAEMON_PRINCIPALS naming
// a daemon principal for PRIV, read at start (resolveListenerLegionDaemonPrincipals):
//
//   - removes_its_projects: that principal's DELETE /v1/sessions/<session>, as the daemon's clean
//     stop sends it, removes a registration that lists PRIV, one that lists PRIV and the public
//     PUB, and one that lists only PUB;
//   - refused_outside_its_projects: it is refused 403 session_token_required for a registration
//     that lists OTHER, alone or beside PRIV, and the registration stands;
//   - broker_token_removes_its_project and broker_token_refused_outside_its_project: the daemon's
//     own broker token for PRIV (daemonCaller), which a daemon with no Envoy bearer presents for
//     its clean stop (sessionDeleteRefusal), is held to the same rule with its one project as the
//     project the daemon serves: its stop removes the same three registrations and is refused the
//     same two, which stand;
//   - refused_on_other_routes: the principal is refused 403 session_token_required on the publish,
//     send, subscribe, unsubscribe, role-claim and interests-removal routes when it acts as a
//     session of PRIV;
//   - shared_token_refused: the shared token's deletion of a session of PRIV is refused 403;
//   - all_public_unchanged: with neither setting, an all-public listener answers the daemon's stop
//     on the shared token and on the daemon's own platform identity token as on main;
//   - refused_at_start: the listener refuses to start with an entry whose principal neither
//     accounts list admits, or whose project is no project key;
//   - boot_line: the start-up log names each principal with its projects, or that none is named.
//
// The negative controls: passing the daemon's projects on the publish route fails
// refused_on_other_routes; passing a registration that lists a private project outside the
// daemon's list, or skipping the rule for the daemon's broker token, fails
// refused_outside_its_projects or broker_token_refused_outside_its_project.
func TestALegionDaemonsPrincipalStopsOnlyTheSessionsOfItsOwnProjects(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, bearers: true})
	daemons, err := resolveListenerLegionDaemonPrincipals(func(key string) string {
		if key == "ENVOY_LEGION_DAEMON_PRINCIPALS" {
			return daemonStopPrincipal + "=" + actsPriv
		}
		return ""
	}, rig.cluster.issuer.URL(), nil, nil)
	if err != nil {
		t.Fatalf("read ENVOY_LEGION_DAEMON_PRINCIPALS: %v", err)
	}
	rig.deps.legionDaemons = daemons
	rig.putValue(t, rig.projectValue(actsPriv, nil, []string{actsPerson}))
	revision := rig.putValue(t, rig.projectValue(daemonStopOther, nil, []string{actsPerson}))
	rig.startView(t)
	rig.awaitApplied(t, revision)
	daemon := rig.cluster.token(t, daemonStopPrincipal)

	t.Run("removes_its_projects", func(t *testing.T) {
		for _, tc := range []struct {
			what     string
			projects []string
		}{
			{"a registration that lists " + actsPriv, []string{actsPriv}},
			{"a registration that lists " + actsPriv + " and " + actsPub, []string{actsPriv, actsPub}},
			{"a registration that lists only " + actsPub, []string{actsPub}},
		} {
			session := "ses_daemon_stop_" + strings.ToLower(strings.Join(tc.projects, "_"))
			rig.register(t, rig.token(session, actsPerson, tc.projects...), session, actsTopic)
			requireStopped(t, rig, daemonStop(t, rig, daemon, session), session, "the daemon's stop of "+tc.what)
		}
	})

	t.Run("refused_outside_its_projects", func(t *testing.T) {
		for _, tc := range []struct {
			what     string
			projects []string
		}{
			{"a registration that lists " + daemonStopOther, []string{daemonStopOther}},
			{"a registration that lists " + actsPriv + " and " + daemonStopOther, []string{actsPriv, daemonStopOther}},
		} {
			session := "ses_daemon_outside_" + strings.ToLower(strings.Join(tc.projects, "_"))
			rig.register(t, rig.token(session, actsPerson, tc.projects...), session, actsTopic)
			asked := "the daemon's stop of " + tc.what
			refused := daemonStop(t, rig, daemon, session)
			requireEdgeRefusal(t, refused, http.StatusForbidden, sessionTokenRequired, asked)
			if strings.Contains(refused.Body.String(), daemonStopOther) {
				t.Errorf("the refusal of %s names the project: %s", asked, refused.Body.String())
			}
			requireStanding(t, rig, session, asked)
		}
	})

	daemonToken := "access-token-of-the-daemon-of-" + actsPriv
	rig.broker.Says(daemonToken, daemonAnswer(actsPriv, actsPerson, rig.caller.JKT()))

	t.Run("broker_token_removes_its_project", func(t *testing.T) {
		for _, tc := range []struct {
			what     string
			projects []string
		}{
			{"a registration that lists " + actsPriv, []string{actsPriv}},
			{"a registration that lists " + actsPriv + " and " + actsPub, []string{actsPriv, actsPub}},
			{"a registration that lists only " + actsPub, []string{actsPub}},
		} {
			session := "ses_daemon_token_stop_" + strings.ToLower(strings.Join(tc.projects, "_"))
			rig.register(t, rig.token(session, actsPerson, tc.projects...), session, actsTopic)
			requireStopped(t, rig, rig.call(t, http.MethodDelete, daemonToken, cleanStopPath(session), ""), session, "the daemon token's stop of "+tc.what)
		}
	})

	t.Run("broker_token_refused_outside_its_project", func(t *testing.T) {
		for _, tc := range []struct {
			what     string
			projects []string
		}{
			{"a registration that lists " + daemonStopOther, []string{daemonStopOther}},
			{"a registration that lists " + actsPriv + " and " + daemonStopOther, []string{actsPriv, daemonStopOther}},
		} {
			session := "ses_daemon_token_outside_" + strings.ToLower(strings.Join(tc.projects, "_"))
			rig.register(t, rig.token(session, actsPerson, tc.projects...), session, actsTopic)
			asked := "the daemon token's stop of " + tc.what
			refused := rig.call(t, http.MethodDelete, daemonToken, cleanStopPath(session), "")
			requireEdgeRefusal(t, refused, http.StatusForbidden, sessionTokenRequired, asked)
			if strings.Contains(refused.Body.String(), daemonStopOther) {
				t.Errorf("the refusal of %s names the project: %s", asked, refused.Body.String())
			}
			requireStanding(t, rig, session, asked)
		}
	})

	t.Run("refused_on_other_routes", func(t *testing.T) {
		const target = "ses_daemon_routes_target"
		requireStatus(t, rig.callBearer(t, http.MethodPost, privateRigSharedToken, "/v1/interests/subscribe", consumerRegistration(target, "epoch-1", actsTopic)),
			http.StatusOK, "the registration of "+target+" on the shared token")
		for _, route := range []struct {
			name, method, path string
			body               func(session string) string
		}{
			{"publish", http.MethodPost, "/v1/messages/publish", func(session string) string {
				return actsBody(t, publishFields(session, actsTopic, "a publish as "+session))
			}},
			{"send", http.MethodPost, "/v1/messages/send", func(session string) string {
				return actsBody(t, sendFields(session, target, "a send as "+session, ""))
			}},
			{"subscribe", http.MethodPost, "/v1/interests/subscribe", func(session string) string {
				return consumerRegistration(session, "epoch-2", actsTopic)
			}},
			{"unsubscribe", http.MethodPost, "/v1/interests/unsubscribe", func(session string) string {
				return actsBody(t, map[string]any{"session_id": session, "topics": []string{actsTopic}})
			}},
			{"role_claim", http.MethodPost, "/v1/roles/set", func(session string) string {
				return actsBody(t, map[string]any{"session_id": session, "role": "daemon-routes-" + session[strings.LastIndex(session, "_")+1:]})
			}},
			{"interests_removal", http.MethodDelete, "/v1/interests/", func(string) string { return "" }},
		} {
			t.Run(route.name, func(t *testing.T) {
				session := "ses_daemon_routes_" + route.name
				rig.register(t, rig.token(session, actsPerson, actsPriv), session, actsTopic)
				path := route.path
				if route.method == http.MethodDelete {
					path += session
				}
				requireEdgeRefusal(t, rig.callBearer(t, route.method, daemon, path, route.body(session)),
					http.StatusForbidden, sessionTokenRequired, route.name+" as the session of "+actsPriv+" from the daemon's principal")
			})
		}
	})

	t.Run("shared_token_refused", func(t *testing.T) {
		const session = "ses_daemon_shared_priv"
		rig.register(t, rig.token(session, actsPerson, actsPriv), session, actsTopic)
		requireEdgeRefusal(t, daemonStop(t, rig, privateRigSharedToken, session),
			http.StatusForbidden, sessionTokenRequired, "the shared token's stop of the session of "+actsPriv)
		requireStanding(t, rig, session, "the shared token's stop")
	})

	t.Run("all_public_unchanged", func(t *testing.T) {
		public := newPrivateRig(t, privateRigOptions{grant: listenerBucketGrant, bucket: true, bearers: true})
		public.startView(t)
		for _, tc := range []struct {
			what, session, bearer string
		}{
			{"the shared token", "ses_daemon_public_shared", privateRigSharedToken},
			{"the daemon's own platform identity token", "ses_daemon_public_identity", public.cluster.token(t, daemonStopPrincipal)},
		} {
			public.register(t, public.token(tc.session, actsPerson, actsPriv), tc.session, actsTopic)
			requireStopped(t, public, daemonStop(t, public, tc.bearer, tc.session), tc.session, "the daemon's stop on "+tc.what+" on an all-public listener")
		}
	})

	t.Run("refused_at_start", func(t *testing.T) {
		const issuer = "https://container.googleapis.com/v1/projects/example/locations/us-central1/clusters/example"
		for _, tc := range []struct {
			name      string
			value     string
			issuer    string
			accounts  []string
			google    []string
			want      legionDaemonPrincipals
			wantError string
		}{
			{name: "unset names no daemon", issuer: issuer},
			{name: "blank names no daemon", value: "  ", issuer: issuer},
			{name: "a subject and a listed Google address, each with its projects", value: " " + daemonStopPrincipal + "=PRIV,PUB  " + strings.ToUpper(listenerGoogleAccount) + "=OTHER ",
				issuer: issuer, accounts: []string{daemonStopPrincipal}, google: []string{listenerGoogleAccount},
				want: legionDaemonPrincipals{daemonStopPrincipal: {"PRIV", "PUB"}, listenerGoogleAccount: {"OTHER"}}},
			{name: "a subject ENVOY_OIDC_ACCOUNTS leaves out", value: daemonStopPrincipal + "=PRIV", issuer: issuer, accounts: []string{listenerListedSubject}, wantError: "ENVOY_OIDC_ACCOUNTS"},
			{name: "a subject with no projected-token verifier", value: daemonStopPrincipal + "=PRIV", wantError: "ENVOY_OIDC_ISSUER"},
			{name: "an address ENVOY_OIDC_GOOGLE_ACCOUNTS leaves out", value: listenerGoogleOtherEmail + "=PRIV", google: []string{listenerGoogleAccount}, wantError: "ENVOY_OIDC_GOOGLE_ACCOUNTS"},
			{name: "an address with no Google pair", value: listenerGoogleAccount + "=PRIV", issuer: issuer, wantError: "ENVOY_OIDC_GOOGLE_AUDIENCE"},
			{name: "a bare name", value: "legion=PRIV", issuer: issuer, wantError: `"legion"`},
			{name: "a project in lower case", value: daemonStopPrincipal + "=priv", issuer: issuer, wantError: `"priv", which is no project key`},
			{name: "a project in its private form", value: daemonStopPrincipal + "=private.PRIV", issuer: issuer, wantError: `"private.PRIV", which is no project key`},
			{name: "an empty project", value: daemonStopPrincipal + "=PRIV,", issuer: issuer, wantError: `"", which is no project key`},
			{name: "an entry with no projects", value: daemonStopPrincipal + "=", issuer: issuer, wantError: `got "` + daemonStopPrincipal + `="`},
			{name: "an entry with no principal", value: "=PRIV", issuer: issuer, wantError: `got "=PRIV"`},
			{name: "an entry with no equals sign", value: daemonStopPrincipal, issuer: issuer, wantError: `got "` + daemonStopPrincipal + `"`},
			{name: "a principal two entries name", value: daemonStopPrincipal + "=PRIV " + daemonStopPrincipal + "=PUB", issuer: issuer, wantError: "two entries"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, err := resolveListenerLegionDaemonPrincipals(func(key string) string {
					if key == "ENVOY_LEGION_DAEMON_PRINCIPALS" {
						return tc.value
					}
					return ""
				}, tc.issuer, tc.accounts, tc.google)
				if tc.wantError != "" {
					if err == nil || !strings.Contains(err.Error(), tc.wantError) || !strings.Contains(err.Error(), "ENVOY_LEGION_DAEMON_PRINCIPALS") {
						t.Fatalf("ENVOY_LEGION_DAEMON_PRINCIPALS=%q: %v, %v; want a refusal naming the setting and %s", tc.value, got, err, tc.wantError)
					}
					return
				}
				if err != nil || !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("ENVOY_LEGION_DAEMON_PRINCIPALS=%q: %v, %v; want %v", tc.value, got, err, tc.want)
				}
			})
		}
	})

	t.Run("boot_line", func(t *testing.T) {
		if got, want := describeListenerLegionDaemonPrincipals(nil), "refused for a session of a closing or private project (ENVOY_LEGION_DAEMON_PRINCIPALS is unset)"; got != want {
			t.Errorf("the boot line with no daemon = %q, want %q", got, want)
		}
		daemons := legionDaemonPrincipals{daemonStopPrincipal: {"PRIV", "PUB"}, listenerGoogleAccount: {"OTHER"}}
		if got, want := describeListenerLegionDaemonPrincipals(daemons), "accepted from "+listenerGoogleAccount+" for OTHER; "+daemonStopPrincipal+" for PRIV,PUB"; got != want {
			t.Errorf("the boot line = %q, want %q", got, want)
		}
	})
}
