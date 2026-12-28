package e2e

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// The App-operations route and the two refusals of its own that answer before any decision.
const (
	appOperationsPath = "/v1/github/app-operations"

	codeRepositoryNotPermitted = "APP_REPOSITORY_NOT_PERMITTED"
	codeOperationNotPermitted  = "APP_OPERATION_NOT_PERMITTED"
	codeOperationInvalid       = "APP_OPERATION_INVALID"
	codeBindingMismatch        = "APP_BINDING_MISMATCH"
)

// bindingProfile is the profile row the conversion writes for one caller's binding, the one row
// with a BindingAppID and the only resource an App operation is decided on.
func bindingProfile(credential, caller string) string {
	return credential + ".app-operations." + caller
}

// fixtureAppID is the App the fixture credential's stored value names, read from that value rather
// than written here: a binding whose id differs from it is the mismatch case, and a test that
// copied the id would pass against any value.
func fixtureAppID(t *testing.T) string {
	t.Helper()
	var value struct {
		AppID string `json:"app_id"`
	}
	if err := json.Unmarshal([]byte(policytest.TypeValue(policy.TypeGitHubApp)), &value); err != nil || value.AppID == "" {
		t.Fatalf("the fixture github-app value names no app_id: %v", err)
	}
	return value.AppID
}

// boundRig is the rig with one binding of the caller dispatch to credential A, whose account's
// patterns name acme/widgets alone: the shape BROKER_GITHUB_APP_OPERATIONS and
// BROKER_GITHUB_APP_REPOSITORIES convert from.
func boundRig(t *testing.T, appID string, decide func(appops.Decision) appops.Decision) *policyRig {
	t.Helper()
	return newPolicyRig(t, policyRigOptions{
		appOperations:   map[string]config.AppOperationBinding{appOperationsCaller: {Source: appA, AppID: appID}},
		appRepositories: map[string][]string{appOperationsAccount: {widgets}},
		appDecide:       decide,
	})
}

// appOperation sends one operation as the caller whose token is given and answers what the route
// answered.
func (r *policyRig) appOperation(t *testing.T, token string, body any) (int, []byte) {
	t.Helper()
	return r.send(t, http.MethodPost, appOperationsPath, map[string]string{"Authorization": "Bearer " + token}, body)
}

// repositoryInstallation is the operation that names a repository, and its fixed GitHub path,
// which the decision record holds.
func repositoryInstallation(owner, repository string) wire.AppOperationRequest {
	return wire.AppOperationRequest{Operation: wire.AppOperationGetRepositoryInstallation, Owner: owner, Repo: repository}
}

func installationPath(repository string) string { return "/repos/" + repository + "/installation" }

// forbidBinding is a forbid on the caller's binding profile for one repository, as the
// credential's owner writes one.
func forbidBinding(credential, caller, repository string) policyfile.Policy {
	return policyfile.Policy{ID: "widgets/no-app-operations", Text: `forbid (principal, action == Action::"app-operation", ` +
		`resource == Profile::"` + bindingProfile(credential, caller) + `") ` +
		`when { context.target has repository && context.target.repository == GitHubRepository::"` + repository + `" };`}
}

// TestAppOperationInsideItsPatternsReachesTheBoundApp: the repository inside the account's patterns
// gets the bound App's answer, its record has the form of an App operation, and the request
// authenticates its account once and its launcher not at all.
func TestAppOperationInsideItsPatternsReachesTheBoundApp(t *testing.T) {
	t.Parallel()
	r := boundRig(t, fixtureAppID(t), nil)

	before, from := r.authCalls(), r.mark()
	status, body := r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "widgets"))
	r.requireReachedWithAppToken(t, "the operation on "+widgets, from, status, body, http.MethodGet, installationPath(widgets))
	r.requireAuthenticatedOnce(t, "an App operation", before, 1, 0)

	row := r.decisionOf(t, "app-operation:"+wire.AppOperationGetRepositoryInstallation, installationPath(widgets))
	if !row.Allowed || row.Reason != "" || row.Route != "app-operation" {
		t.Fatalf("the record = %+v; want an allowed decision on the app-operation route", row)
	}
	if row.Profile != bindingProfile(appA, appOperationsCaller) || row.Kind != "automatic" {
		t.Fatalf("the record = %+v; want the caller's binding profile decided at the automatic kind", row)
	}
	if row.Host != gitHubAPIHost || !slices.Equal(row.Repositories, []string{widgets}) || len(row.RequestType) != 0 {
		t.Fatalf("the record = %+v; want api.github.com, the one repository and no request type", row)
	}
	if row.LifetimeSeconds != 0 || row.Session || row.Project != "" || row.Issue != "" {
		t.Fatalf("the record = %+v; an App operation carries no lifetime, session, project or issue", row)
	}
	if len(row.Policies) == 0 {
		t.Fatalf("the record names no deciding policy: %+v", row)
	}
}

// TestAppOperationOutsideItsPatternsIsRefused: the repository outside the account's patterns is
// refused with the body requireAppRefused reads and reaches nothing.
func TestAppOperationOutsideItsPatternsIsRefused(t *testing.T) {
	t.Parallel()
	r := boundRig(t, fixtureAppID(t), nil)

	// The authorized path first, so a refusal of everything cannot read as this protection.
	from := r.mark()
	status, body := r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "widgets"))
	r.requireReachedWithAppToken(t, "the operation on "+widgets, from, status, body, http.MethodGet, installationPath(widgets))

	status, body = r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "gadgets"))
	read := requireAppRefused(t, "the operation on "+gadgets, status, body, "none")
	if len(read.Policies) != 0 || !slices.Equal(read.Repositories, []string{gadgets}) {
		t.Fatalf("the refusal = %+v; a none names no policy and carries the repository it was asked about", read)
	}
	r.requireStandNotSeen(t, "the refused operation", http.MethodGet, installationPath(gadgets))

	// And the authorized path again after it: the refusal of one operation ends nothing.
	from = r.mark()
	status, body = r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "widgets"))
	r.requireReachedWithAppToken(t, "the operation on "+widgets+" after the refusal", from, status, body, http.MethodGet, installationPath(widgets))
}

// TestAppOperationForbiddenRepositoryIsRefused: after the credential's owner adds a forbid on the
// binding profile for the inside repository, the operation is refused naming that policy. Its
// control keeps the settings' pattern check in place of Cedar and serves it.
func TestAppOperationForbiddenRepositoryIsRefused(t *testing.T) {
	t.Parallel()
	appID := fixtureAppID(t)
	r := boundRig(t, appID, nil)
	from := r.mark()
	status, body := r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "widgets"))
	r.requireReachedWithAppToken(t, "the operation before the forbid", from, status, body, http.MethodGet, installationPath(widgets))

	forbid := forbidBinding(appA, appOperationsCaller, widgets)
	revision := r.addPolicies(t, forbid)
	status, body = r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "widgets"))
	read := requireAppRefused(t, "the operation under the forbid", status, body, "forbid")
	if !slices.Equal(read.Policies, []string{forbid.ID}) {
		t.Fatalf("the refusal names %v, want the forbid on the binding profile", read.Policies)
	}
	// Both operations are recorded, and one batch stamps its rows with one time, so each is found
	// by what it says rather than by which came last.
	method, path, profile := "app-operation:"+wire.AppOperationGetRepositoryInstallation, installationPath(widgets), bindingProfile(appA, appOperationsCaller)
	r.oneDecision(t, "the refusal of the operation under the forbid", func(row decisionRow) bool {
		return !row.Allowed && row.Reason == "forbid" && row.Method == method && row.Path == path && row.Profile == profile &&
			row.Revision == revision && slices.Equal(row.Policies, []string{forbid.ID})
	})
	r.oneDecision(t, "the operation allowed before the forbid", func(row decisionRow) bool {
		return row.Allowed && row.Method == method && row.Path == path && row.Profile == profile && row.Revision < revision
	})

	// The control: the settings' pattern check in place of Cedar, which knows nothing of the forbid
	// and serves the repository.
	c := boundRig(t, appID, func(appops.Decision) appops.Decision {
		return func(_ *cedarpolicy.Snapshot, _ policy.Requester, _ record.Groups, _, _, repository string) ghrequest.Outcome {
			if repository == "" || repository == widgets || repository == gadgets {
				return ghrequest.Outcome{Allowed: true}
			}
			return ghrequest.Outcome{Refusal: &ghrequest.Refusal{Code: codeRepositoryNotPermitted, Reason: "none"}}
		}
	})
	c.addPolicies(t, forbidBinding(appA, appOperationsCaller, widgets))
	status, body = c.appOperation(t, c.uiToken, repositoryInstallation(standAccount, "widgets"))
	if cipherCode(body) == codeRepositoryNotPermitted {
		t.Fatalf("the control that keeps the settings' pattern check refused the operation: %d %s; it must serve the repository this check requires to be refused", status, body)
	}
}

// TestAppOperationChecksInTodaysOrder: a malformed body and an operation outside the caller's
// table get the settings' answers, before any decision, and record nothing.
func TestAppOperationChecksInTodaysOrder(t *testing.T) {
	t.Parallel()
	r := boundRig(t, fixtureAppID(t), nil)
	// A known decision first, so an empty record table cannot read as "no decision was made".
	from := r.mark()
	status, body := r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "widgets"))
	r.requireReachedWithAppToken(t, "the known operation", from, status, body, http.MethodGet, installationPath(widgets))
	r.decisionOf(t, "app-operation:"+wire.AppOperationGetRepositoryInstallation, installationPath(widgets))

	status, body = r.appOperation(t, r.uiToken, map[string]any{"operation": wire.AppOperationGetRepositoryInstallation, "owner": standAccount})
	if status != http.StatusBadRequest || cipherCode(body) != codeOperationInvalid {
		t.Fatalf("an operation missing its repository = %d %s, want 400 %s, as today", status, body, codeOperationInvalid)
	}

	status, body = r.appOperation(t, r.daemonToken, wire.AppOperationRequest{Operation: wire.AppOperationRedeliverHookDelivery, DeliveryID: 1})
	if status != http.StatusForbidden || cipherCode(body) != codeOperationNotPermitted {
		t.Fatalf("an operation outside the caller's table = %d %s, want 403 %s, as today", status, body, codeOperationNotPermitted)
	}
	r.requireNoDecision(t, "an operation outside the caller's table", "app-operation:"+wire.AppOperationRedeliverHookDelivery, "")
}

// TestAppOperationWithoutAPermitIsRefused: an API account that no permit names, and a caller with
// no binding profile, are refused with reason none, where the settings' route answered 503
// APP_OPERATIONS_UNBOUND.
func TestAppOperationWithoutAPermitIsRefused(t *testing.T) {
	t.Parallel()
	r := boundRig(t, fixtureAppID(t), nil)
	from := r.mark()
	status, body := r.appOperation(t, r.uiToken, wire.AppOperationRequest{Operation: wire.AppOperationGetApp})
	r.requireReachedWithAppToken(t, "the bound caller's own operation", from, status, body, http.MethodGet, "/app")

	status, body = r.appOperation(t, r.daemonToken, wire.AppOperationRequest{Operation: wire.AppOperationGetApp})
	read := requireAppRefused(t, "the account no permit names", status, body, "none")
	if len(read.Policies) != 0 {
		t.Fatalf("the refusal names %v; a none names no policy", read.Policies)
	}
}

// TestAppOperationWithoutARepositoryReachesTheBoundApp: an operation that names no repository is
// decided on the binding profile and answered by the bound App, and its record holds no repository
// and an empty path.
func TestAppOperationWithoutARepositoryReachesTheBoundApp(t *testing.T) {
	t.Parallel()
	r := boundRig(t, fixtureAppID(t), nil)
	status, body := r.appOperation(t, r.uiToken, wire.AppOperationRequest{Operation: wire.AppOperationGetApp})
	if status != http.StatusOK {
		t.Fatalf("getApp = %d, want the bound App's answer: %s", status, body)
	}
	call := r.awaitStandCall(t, http.MethodGet, "/app")
	if call.Status != http.StatusOK {
		t.Fatalf("the stand answered %+v; want the App's own read verified", call)
	}
	row := r.decisionOf(t, "app-operation:"+wire.AppOperationGetApp, "")
	if !row.Allowed || len(row.Repositories) != 0 || row.Path != "" {
		t.Fatalf("the record = %+v; an operation that names no repository records none and an empty path", row)
	}
}

// TestAppOperationBindingMismatchAnswers503: a binding whose App id differs from the App the
// stored value names keeps its permits, so Cedar allows and the signing step refuses with 503
// inside the patterns, while a repository outside them is still 403.
func TestAppOperationBindingMismatchAnswers503(t *testing.T) {
	t.Parallel()
	differs := fixtureAppID(t) + "7"
	r := boundRig(t, differs, nil)

	status, body := r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "widgets"))
	if status != http.StatusServiceUnavailable || cipherCode(body) != codeBindingMismatch {
		t.Fatalf("the mismatched binding inside its patterns = %d %s, want 503 %s", status, body, codeBindingMismatch)
	}
	r.requireStandNotSeen(t, "the mismatched binding's operation", http.MethodGet, installationPath(widgets))

	status, body = r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "gadgets"))
	requireAppRefused(t, "the mismatched binding outside its patterns", status, body, "none")
}

// TestAppOperationNeverAsksAnotherProfile requires that one operation is decided on the caller's
// binding profile and on no other name, whatever else the policy store holds.
func TestAppOperationNeverAsksAnotherProfile(t *testing.T) {
	t.Parallel()
	var asked struct {
		sync.Mutex
		profiles []string
	}
	r := boundRig(t, fixtureAppID(t), func(next appops.Decision) appops.Decision {
		return func(snap *cedarpolicy.Snapshot, account policy.Requester, groups record.Groups, profile, operation, repository string) ghrequest.Outcome {
			asked.Lock()
			asked.profiles = append(asked.profiles, profile)
			asked.Unlock()
			return next(snap, account, groups, profile, operation, repository)
		}
	})
	from := r.mark()
	status, body := r.appOperation(t, r.uiToken, repositoryInstallation(standAccount, "widgets"))
	r.requireReachedWithAppToken(t, "the operation on "+widgets, from, status, body, http.MethodGet, installationPath(widgets))

	asked.Lock()
	defer asked.Unlock()
	if !slices.Equal(asked.profiles, []string{bindingProfile(appA, appOperationsCaller)}) {
		t.Fatalf("the decision was asked about %v, want the caller's binding profile once: after a refusal nothing is tried on another profile", asked.profiles)
	}
}

// requireAppRefused requires 403 APP_REPOSITORY_NOT_PERMITTED with reason and exactly the fields
// of a refusal under that code, and answers the body.
func requireAppRefused(t *testing.T, what string, status int, body []byte, reason string) refusal {
	t.Helper()
	if status != http.StatusForbidden {
		t.Fatalf("%s = %d, want 403: %s", what, status, body)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("%s answered no JSON object: %v (%s)", what, err, body)
	}
	read := decode[refusal](t, body)
	if read.Code != codeRepositoryNotPermitted || read.Reason != reason {
		t.Fatalf("%s = %s/%s, want %s/%s: %s", what, read.Code, read.Reason, codeRepositoryNotPermitted, reason, body)
	}
	return read
}
