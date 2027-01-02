package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	frontGroupForm  = "access-dispatch-{role}@example.com"
	frontIssuer     = "cluster"
	frontListed     = "system:serviceaccount:agent-secrets:broker"
	frontUnlisted   = "system:serviceaccount:ops:other"
	frontGoogleMail = "cipher@project.iam.gserviceaccount.com"
)

func enforcedFront(t *testing.T) rolefront.Front {
	t.Helper()
	front, err := rolefront.Enforce(frontGroupForm, "wp-")
	if err != nil {
		t.Fatal(err)
	}
	return front
}

func frontRequest(groups ...string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/api/v2/access/person", nil)
	if groups != nil {
		r.Header.Set(rolefront.Header, strings.Join(groups, ","))
	}
	return r
}

func roleGroup(role string) string { return strings.Replace(frontGroupForm, "{role}", role, 1) }

func frontCaller(t *testing.T, front rolefront.Front, subject string, groups ...string) model.Actor {
	t.Helper()
	h := http.Header{}
	h.Set(rolefront.Header, strings.Join(groups, ","))
	roles, err := front.Roles(h)
	if err != nil {
		t.Fatalf("the roles of %v: %v", groups, err)
	}
	return model.Actor{Service: &subject, Credential: &model.Credential{ServiceAccount: true, ServiceAccountIssuer: frontIssuer, Roles: roles}}
}

func frontServer(front rolefront.Front) *Server {
	listed := []ServiceSubject{{Issuer: frontIssuer, Subject: frontListed}}
	return &Server{Deps: Deps{ProjectsDeps: ProjectsDeps{
		RoleFront: front, AccessAccounts: listed, ProjectRepositoryReaders: listed, SessionMoveConsumers: listed,
		PrivacyStores:     PrivacyStores{{Issuer: frontIssuer, Subject: frontListed}: "archive"},
		SessionMoveLegacy: sightkit.SessionMoveLegacy{Watch: ServiceSubject{Issuer: frontIssuer, Subject: frontListed}, Account: "legacy"},
	}}}
}

func refusalCode(err error) apicode.Code {
	refused, ok := err.(*apicode.Refused)
	if !ok {
		return apicode.Code{}
	}
	return refused.Code
}

// TestAGoogleTokenOfAWorkloadPrincipalIsRefusedUnderEnforce: under DISPATCH_ROLE_FRONT=enforce,
// frontRoles refuses 401 OIDC_TOKEN_INVALID a token of Google's issuer whose email is a workload
// principal (DISPATCH_ROLE_PRINCIPAL_PREFIX) or empty, before it reads x-theorem-roles; a Google
// token of another service account, and a cluster's projected token whose subject has the prefix's
// shape, are read for their roles. A request without the header, or with two, is 401 UNAUTHORIZED.
// Control: frontRoles without its Google check reads the workload principal's roles.
func TestAGoogleTokenOfAWorkloadPrincipalIsRefusedUnderEnforce(t *testing.T) {
	t.Parallel()
	s := frontServer(enforcedFront(t))
	withRole := frontRequest(roleGroup("access-read"))
	for _, row := range []struct {
		name, issuer, email string
		request             *http.Request
		want                apicode.Code
	}{
		{"a workload principal's Google token", oidc.GoogleIssuer, "wp-cipher@project.iam.gserviceaccount.com", withRole, apicode.OIDCTokenInvalid},
		{"a workload principal's Google token, in capitals", oidc.GoogleIssuer, "WP-Cipher@Project.iam.gserviceaccount.com", withRole, apicode.OIDCTokenInvalid},
		{"a Google token with no email", oidc.GoogleIssuer, "", withRole, apicode.OIDCTokenInvalid},
		{"a Google token of another service account", oidc.GoogleIssuer, frontGoogleMail, withRole, apicode.Code{}},
		{"a cluster's projected token", "https://cluster.example/id/CLUSTER", "", withRole, apicode.Code{}},
		{"a cluster token whose email has the prefix", "https://cluster.example/id/CLUSTER", "wp-cipher@project.iam.gserviceaccount.com", withRole, apicode.Code{}},
		{"no x-theorem-roles header", "https://cluster.example/id/CLUSTER", "", frontRequest(), apicode.Unauthorized},
		{"a Google token with no x-theorem-roles header", oidc.GoogleIssuer, frontGoogleMail, frontRequest(), apicode.Unauthorized},
	} {
		t.Run(row.name, func(t *testing.T) {
			roles, err := s.frontRoles(row.request, row.issuer, row.email)
			if got := refusalCode(err); got != row.want {
				t.Fatalf("frontRoles answered %v (code %v), want code %v", err, got, row.want)
			}
			if row.want == (apicode.Code{}) && !roles.Holds("access-read") {
				t.Fatalf("frontRoles read roles %v, want access-read", roles.All())
			}
		})
	}
	twice := frontRequest()
	twice.Header.Add(rolefront.Header, roleGroup("access-read"))
	twice.Header.Add(rolefront.Header, roleGroup("repo-read"))
	if _, err := s.frontRoles(twice, "https://cluster.example/id/CLUSTER", ""); refusalCode(err) != apicode.Unauthorized {
		t.Fatalf("two x-theorem-roles headers answered %v, want 401 UNAUTHORIZED", err)
	}
}

// TestUnderEnforceTheRolesDecideWhatTheListsDecided: with the front off, each list check admits
// the subject its list names and no other, whatever roles the credential carries; under enforce it
// admits the caller whose roles hold the list's role, whatever the lists name. The legacy watch
// under enforce is a session mover while DISPATCH_SESSION_MOVE_LEGACY_ACCOUNT is set. The privacy
// store is the one privacy-<store> role alone. Control: ServiceListAdmits that reads the lists under
// enforce admits the listed subject without its role.
func TestUnderEnforceTheRolesDecideWhatTheListsDecided(t *testing.T) {
	t.Parallel()
	front := enforcedFront(t)
	every := []string{roleGroup("access-read"), roleGroup("repo-read"), roleGroup("session-move"), roleGroup("group-set"), roleGroup("privacy-archive")}
	lists := map[ServiceList]string{
		serviceListAccessAccounts:           "access-read",
		serviceListProjectRepositoryReaders: "repo-read",
		serviceListSessionMoveConsumers:     "session-move",
		serviceListGroupSetters:             "group-set",
		serviceListPrivacyStores:            "privacy-archive",
	}
	off, enforce := frontServer(rolefront.Front{}), frontServer(front)
	for list, role := range lists {
		if list != serviceListGroupSetters && !off.ServiceListAdmits(list, frontCaller(t, front, frontListed)) {
			t.Errorf("off: list %v does not admit the subject it names", list)
		}
		if off.ServiceListAdmits(list, frontCaller(t, front, frontUnlisted, every...)) {
			t.Errorf("off: list %v admits an unlisted subject whose credential carries every role", list)
		}
		if !enforce.ServiceListAdmits(list, frontCaller(t, front, frontUnlisted, roleGroup(role))) {
			t.Errorf("enforce: list %v does not admit an unlisted subject with its role %s", list, role)
		}
		if enforce.ServiceListAdmits(list, frontCaller(t, front, frontListed)) {
			t.Errorf("enforce: list %v admits the subject it names, with no role", list)
		}
		for other, otherRole := range lists {
			if other != list && other != serviceListPrivacyStores && list != serviceListPrivacyStores &&
				enforce.ServiceListAdmits(list, frontCaller(t, front, frontListed, roleGroup(otherRole))) {
				t.Errorf("enforce: list %v admits the role %s of list %v", list, otherRole, other)
			}
		}
	}
	if off.ServiceListAdmits(serviceListGroupSetters, frontCaller(t, front, frontListed, every...)) {
		t.Error("off: the group setters admit a caller; with the front off nobody sends the group set")
	}

	if !off.AdmitsLegacySessionMove(frontCaller(t, front, frontListed)) || off.AdmitsLegacySessionMove(frontCaller(t, front, frontUnlisted, every...)) {
		t.Error("off: the legacy watch is not the one the setting names")
	}
	if !enforce.AdmitsLegacySessionMove(frontCaller(t, front, frontUnlisted, roleGroup("session-move"))) || enforce.AdmitsLegacySessionMove(frontCaller(t, front, frontListed)) {
		t.Error("enforce: the legacy watch is not the holder of session-move")
	}
	noLegacy := frontServer(front)
	noLegacy.Deps.SessionMoveLegacy.Account = ""
	if noLegacy.AdmitsLegacySessionMove(frontCaller(t, front, frontUnlisted, roleGroup("session-move"))) {
		t.Error("enforce: a legacy move is admitted with the legacy moves off")
	}

	for _, row := range []struct {
		name   string
		server *Server
		caller model.Actor
		want   string
	}{
		{"off, the listed store", off, frontCaller(t, front, frontListed), "archive"},
		{"off, a role and no entry", off, frontCaller(t, front, frontUnlisted, roleGroup("privacy-archive")), ""},
		{"enforce, one store role", enforce, frontCaller(t, front, frontUnlisted, roleGroup("privacy-transcripts")), "transcripts"},
		{"enforce, the listed subject with no role", enforce, frontCaller(t, front, frontListed), ""},
		{"enforce, two store roles", enforce, frontCaller(t, front, frontUnlisted, roleGroup("privacy-archive"), roleGroup("privacy-transcripts")), ""},
	} {
		if got := row.server.PrivacyStoreOf(row.caller); got != row.want {
			t.Errorf("%s: the privacy store is %q, want %q", row.name, got, row.want)
		}
	}
}
