package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func newControllerHarness(t *testing.T, launched bool) *harness {
	t.Helper()
	h := newHarness(t)
	h.serve(launched)
	return h
}

func (h *harness) serve(controllerLaunched bool) {
	h.t.Helper()
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), ControllerLaunched: controllerLaunched,
	}).Handler
}

func (h *harness) restartAPI(controllerLaunched bool) {
	h.t.Helper()
	h.tokens = NewBootTokens(h.store)
	h.serve(controllerLaunched)
}

func (h *harness) launchController() (claim.Token, string) {
	h.t.Helper()
	token := claim.ControllerToken(testProject)
	m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Role: claim.RoleController, State: supervise.StateQueued,
	}, "")
	if err != nil {
		h.t.Fatalf("create %s: %v", token, err)
	}
	if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		h.t.Fatalf("spawn %s: %v", token, err)
	}
	return token, h.bootToken(token)
}

func (h *harness) controllerSecret(bearer string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.controllerSecretFor(bearer, DaemonAPIVersion())
}

func (h *harness) controllerSecretFor(bearer string, contract int) *httptest.ResponseRecorder {
	h.t.Helper()
	header := http.Header{}
	if bearer != "" {
		header.Set("Authorization", "Bearer "+bearer)
	}
	return h.request(http.MethodPost, "/legion/v1/controller/secret", ControllerSecretRequest{PluginContract: contract}, header)
}

func (h *harness) mintedSecret() string {
	h.t.Helper()
	recorder := h.controllerSecret(testOperatorToken)
	if recorder.Code != http.StatusOK {
		h.t.Fatalf("controller secret = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var answer ControllerSecretResponse
	decodeInto(h.t, recorder, &answer)
	if answer.Secret == "" {
		h.t.Fatal("the controller secret route answered an empty secret")
	}
	return answer.Secret
}

func (h *harness) registeredController(capability, session string) ControllerRegisterResponse {
	h.t.Helper()
	recorder := h.register(capability, session)
	if recorder.Code != http.StatusOK {
		h.t.Fatalf("register %s with the controller capability = %d, want 200; body %s", session, recorder.Code, recorder.Body)
	}
	var response ControllerRegisterResponse
	decodeInto(h.t, recorder, &response)
	return response
}

func (h *harness) controllerSessionGrant(session, secret string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{SessionID: session, Secret: secret}, nil)
}

func newControllerCredentialHarness(t *testing.T, tokens appauth.Source, launched bool, project ...ghrepo.Repository) *harness {
	t.Helper()
	h := newHarness(t)
	if len(project) == 0 {
		project = []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("acme/widgets")}
	}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), ControllerLaunched: launched,
		Tokens: tokens, Served: servesOneOf(project...),
	}).Handler
	return h
}

func (h *harness) controllerGitHubCredential(secret string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/controller/github-credential", ControllerCredentialRequest{Secret: secret}, nil)
}

type failingTokens struct{}

func (failingTokens) Token(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{}, errors.New("github is down")
}

func (failingTokens) ReadToken(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	return appauth.Lease{}, errors.New("github is down")
}

func (failingTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"acme", "sjawhar"}, nil
}

type uninstalledTokens struct{ handoffTokens }

func (uninstalledTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return nil, nil
}

type refusingTokens struct {
	handoffTokens
	owner string
}

func (t refusingTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	if strings.EqualFold(owner, t.owner) {
		return appauth.Lease{}, fmt.Errorf("%w (owner %s)", appauth.ErrNarrowingRefused, owner)
	}
	return t.handoffTokens.ReadToken(ctx, role, owner)
}

type rateLimitedTokens struct {
	handoffTokens
	owner string
}

func (t rateLimitedTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	if strings.EqualFold(owner, t.owner) {
		return appauth.Lease{}, &appauth.TransientError{
			Err: fmt.Errorf("%w: GitHub App token exchange failed (422): you have exceeded a secondary rate limit (owner %s)",
				appauth.ErrNarrowingRefused, owner),
		}
	}
	return t.handoffTokens.ReadToken(ctx, role, owner)
}

func TestControllerSecretRefusesWithoutTheOperatorBearer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, bearer := range []string{"", "not-the-operator-token"} {
		wantRefusal(t, h.controllerSecret(bearer), http.StatusForbidden, invalidOperatorToken)
	}
	if _, found, err := h.store.Controller(context.Background(), testProject); err != nil || found {
		t.Fatalf("controller record after two refusals = %v, %v, want none minted", found, err)
	}
}

func TestAControllerSecretForAnotherContractLeavesTheIncumbentControllerAsItWas(t *testing.T) {
	t.Parallel()
	h := newCredentialHarness(t, &tokenSource{})
	capability := h.mintedSecret()
	registration := h.registeredController(capability, "ses_incumbent")
	before, _, err := h.store.Controller(context.Background(), testProject)
	if err != nil {
		t.Fatal(err)
	}

	wantRefusal(t, h.controllerSecretFor(testOperatorToken, DaemonAPIVersion()+1), http.StatusConflict, fmt.Sprintf(
		"legion controller start holds the controller's pi-legion to daemon API contract %d; this daemon requires %d: run the legion built with this daemon",
		DaemonAPIVersion()+1, DaemonAPIVersion()))
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/controller/secret", "{}", http.Header{"Authorization": {"Bearer " + testOperatorToken}}),
		http.StatusConflict, fmt.Sprintf(
			"legion controller start names no daemon API contract; this daemon requires %d: run the legion built with this daemon", DaemonAPIVersion()))

	after, _, err := h.store.Controller(context.Background(), testProject)
	if err != nil {
		t.Fatal(err)
	}
	if after.Generation != before.Generation || after.Session != "ses_incumbent" {
		t.Fatalf("controller record after the refusals = %+v, want generation %d still registered to ses_incumbent", after, before.Generation)
	}
	if recorder := h.controllerSessionGrant("ses_incumbent", registration.Secret); recorder.Code != http.StatusOK {
		t.Fatalf("the incumbent's grant after the refusals = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	h.registeredController(capability, "ses_incumbent")
}

func TestAControllerRegistersWithTheMintedCapability(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	capability := h.mintedSecret()

	recorder := h.register(capability, "ses_controller")
	if recorder.Code != http.StatusOK {
		t.Fatalf("register with the controller capability = %d; body %s", recorder.Code, recorder.Body)
	}
	var registration ControllerRegisterResponse
	decodeInto(t, recorder, &registration)
	if registration.ClaimToken != claim.ControllerToken(testProject) || registration.Role != claim.RoleController ||
		registration.Generation != 1 || registration.Secret == "" || registration.Secret == capability {
		t.Fatalf("registration = %+v, want %s, role controller, generation 1, and a secret of its own",
			registration, claim.ControllerToken(testProject))
	}

	record, found, err := h.store.Controller(context.Background(), testProject)
	if err != nil || !found || record.Session != "ses_controller" {
		t.Fatalf("controller record = %+v, %v, %v, want ses_controller registered", record, found, err)
	}
}

func TestAControllerSpeakingAnotherContractIsRefusedNamingBoth(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	capability := h.mintedSecret()
	recorder := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability, SessionID: "ses_controller", OmpSessionFile: "/sessions/ses_controller.jsonl",
		AgentID: "agent-ses_controller", PluginContract: DaemonAPIVersion() + 1,
	}, nil)
	wantRefusal(t, recorder, http.StatusConflict, fmt.Sprintf(
		"pi-legion speaks daemon API contract %d; this daemon requires %d", DaemonAPIVersion()+1, DaemonAPIVersion()))
	record, found, err := h.store.Controller(context.Background(), testProject)
	if err != nil || !found || record.Registered() {
		t.Fatalf("controller record = %+v, %v, %v, want the capability minted and no session registered", record, found, err)
	}
}

func TestTheRegisteredControllerMintsControllerGrants(t *testing.T) {
	t.Parallel()
	h := newCredentialHarness(t, &tokenSource{})
	registration := h.registeredController(h.mintedSecret(), "ses_controller")

	recorder := h.controllerSessionGrant("ses_controller", registration.Secret)
	if recorder.Code != http.StatusOK {
		t.Fatalf("controller-session grant = %d; body %s", recorder.Code, recorder.Body)
	}
	var grant GrantResponse
	decodeInto(t, recorder, &grant)

	for _, attempt := range []struct{ session, secret string }{
		{"ses_other", registration.Secret},
		{"ses_controller", "not-the-registration-secret"},
	} {
		refused(t, h.controllerSessionGrant(attempt.session, attempt.secret), http.StatusForbidden, "INVALID_SESSION_SECRET")
	}
}

func TestASecondControllerSecretRevokesTheFirst(t *testing.T) {
	t.Parallel()
	h, _, statuses := newArchitectHarness(t, nil, nil)
	first := h.mintedSecret()
	registration := h.registeredController(first, "ses_first")
	recorder := h.controllerSessionGrant("ses_first", registration.Secret)
	if recorder.Code != http.StatusOK {
		t.Fatalf("first controller's grant = %d; body %s", recorder.Code, recorder.Body)
	}
	var earlier GrantResponse
	decodeInto(t, recorder, &earlier)

	second := h.mintedSecret()

	wantRefusal(t, h.register(first, "ses_first"), claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
	refused(t, h.controllerSessionGrant("ses_first", registration.Secret), http.StatusForbidden, "INVALID_SESSION_SECRET")
	status := h.request(http.MethodPost, "/legion/v1/issues/status",
		IssueStatusRequest{GrantID: earlier.GrantID, Issue: "LEGION-208", Status: "backlog", ExpectedSequence: 7}, nil)
	refused(t, status, http.StatusForbidden, "GRANT_UNAVAILABLE")
	if len(statuses.writes) != 0 {
		t.Fatalf("Dispatch writes = %+v, want none from a revoked controller grant", statuses.writes)
	}

	replacement := h.registeredController(second, "ses_second")
	if replacement.Generation != 2 {
		t.Fatalf("second registration generation = %d, want 2", replacement.Generation)
	}
	recorder = h.controllerSessionGrant("ses_second", replacement.Secret)
	if recorder.Code != http.StatusOK {
		t.Fatalf("second controller's grant = %d; body %s", recorder.Code, recorder.Body)
	}
	var current GrantResponse
	decodeInto(t, recorder, &current)
	status = h.request(http.MethodPost, "/legion/v1/issues/status",
		IssueStatusRequest{GrantID: current.GrantID, Issue: "LEGION-208", Status: "backlog", ExpectedSequence: 7}, nil)
	if status.Code != http.StatusOK {
		t.Fatalf("issue status with the second controller's grant = %d; body %s", status.Code, status.Body)
	}
	if len(statuses.writes) != 1 || statuses.writes[0] != (statusWrite{issue: "LEGION-208", status: "backlog", seq: 7}) {
		t.Fatalf("Dispatch writes = %+v, want LEGION-208 backlog", statuses.writes)
	}
}

func TestAnUnknownTokenIsRefusedWithOrWithoutAController(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	wantRefusal(t, h.register("never-minted", "ses_unknown"), claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
	h.mintedSecret()
	wantRefusal(t, h.register("never-minted", "ses_unknown"), claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
}

func TestAnOperatorsDaemonRefusesTheRegistrationOfALaunchedController(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, false)
	operator := h.registeredController(h.mintedSecret(), "ses_operator")
	if recorder := h.controllerSessionGrant("ses_operator", operator.Secret); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's controller's grant = %d; body %s", recorder.Code, recorder.Body)
	}
	token, boot := h.launchController()

	wantRefusal(t, h.register(boot, "ses_pod"), http.StatusConflict, fmt.Sprintf(
		"%s is a launch of the daemon's own controller, and this daemon leaves the controller to its operator (controller: operator)", token))

	record, _, err := h.store.Controller(context.Background(), testProject)
	if err != nil {
		t.Fatal(err)
	}
	if record.Generation != operator.Generation || record.Session != "ses_operator" {
		t.Fatalf("controller record = %+v, want generation %d still registered to ses_operator", record, operator.Generation)
	}
	if recorder := h.controllerSessionGrant("ses_operator", operator.Secret); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's controller's grant after the refusal = %d; body %s", recorder.Code, recorder.Body)
	}
	if stored := h.stored(token); stored.State != supervise.StateLaunching || stored.Session != "" {
		t.Fatalf("the launched controller's claim = %s with session %q, want it still launching and unregistered", stored.State, stored.Session)
	}
}

func TestASupersededControllerLaunchNeverRegistersAfterARestart(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, true)
	token, first := h.launchController()
	h.registeredController(first, "ses_first")
	before, _, err := h.store.Controller(context.Background(), testProject)
	if err != nil {
		t.Fatal(err)
	}
	h.relaunch(token)
	h.restartAPI(true)

	wantRefusal(t, h.register(first, "ses_stale"), http.StatusConflict, "Stale generation")

	after, _, err := h.store.Controller(context.Background(), testProject)
	if err != nil {
		t.Fatal(err)
	}
	if after.Session != "ses_first" || after.Generation != before.Generation {
		t.Fatalf("controller record = %+v, want ses_first's registration at generation %d untouched", after, before.Generation)
	}
}

func TestALaunchedControllersBootTokenNeverRegistersAsTheOperatorsCapability(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, true)
	token, first := h.launchController()
	h.registeredController(first, "ses_first")
	record, found, err := h.store.Controller(context.Background(), testProject)
	if err != nil {
		t.Fatal(err)
	}
	if !found || slices.Equal(record.CapabilityHash, capabilityHash(first)) {
		t.Fatal("the launched controller's capability must not be its boot token")
	}
	h.relaunch(token)
	h.restartAPI(false)

	wantRefusal(t, h.register(first, "ses_stale"), http.StatusConflict, fmt.Sprintf(
		"%s is a launch of the daemon's own controller, and this daemon leaves the controller to its operator (controller: operator)", token))
}

func TestCredentialAndWorkflowRoutesRefuseAMissingFieldWithACode(t *testing.T) {
	t.Parallel()
	h, _, _ := newArchitectHarness(t, nil, nil)
	for _, route := range []struct{ path, body, field string }{
		{"/legion/v1/grants", `{"sessionId":"s","tree":"LEGION-208","issue":"LEGION-208"}`, "secret"},
		{"/legion/v1/grants", `{"sessionId":"s"}`, "secret"},
		{"/legion/v1/handoff/complete", `{"grantId":"g"}`, "summary"},
		{"/legion/v1/issues/status", `{"grantId":"g","issue":"LEGION-208"}`, "status"},
		{"/legion/v1/issues/status", `{"grantId":"g","issue":"LEGION-208","status":"todo"}`, "expectedSequence"},
		{"/legion/v1/signoff", `{"grantId":"g"}`, "issue"},
		{"/legion/v1/controller/github-credential", "{}", "secret"},
		{"/legion/v1/children/rerun", `{"grantId":"g"}`, "issue"},
	} {
		t.Run(route.path+" "+route.body, func(t *testing.T) {
			refusedSaying(t, h.request(http.MethodPost, route.path, route.body, nil), http.StatusBadRequest, "MISSING_FIELD", route.field+" is required")
		})
	}
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/ready", `{"claimToken":"c","sessionId":"s","generation":1}`, nil),
		http.StatusBadRequest, "secret is required")
}

func TestControllerGitHubCredential(t *testing.T) {
	t.Parallel()
	h := newControllerCredentialHarness(t, handoffTokens{}, false)
	secret := h.mintedSecret()

	for _, tc := range []struct{ asked, want string }{{"", "acme"}, {"Sjawhar", "sjawhar"}} {
		recorder := h.request(http.MethodPost, "/legion/v1/controller/github-credential", ControllerCredentialRequest{Secret: secret, Default: tc.asked}, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("controller github credential asking %q = %d, want 200; body %s", tc.asked, recorder.Code, recorder.Body)
		}
		var answer ControllerCredentialResponse
		decodeInto(t, recorder, &answer)
		want := map[string]ControllerOwnerCredential{
			"acme":    {Hosts: ghconfig.Hosts("review-token-for-acme-read"), Config: ghconfig.Config},
			"sjawhar": {Hosts: ghconfig.Hosts("review-token-for-sjawhar-read"), Config: ghconfig.Config},
		}
		if !maps.Equal(answer.Owners, want) || answer.Default != tc.want || answer.App != "review" {
			t.Fatalf("controller github credential asking %q = %+v, want the review App's read-only files of both owners, default %s", tc.asked, answer, tc.want)
		}
		if want := []string{"acme", "sjawhar"}; !slices.Equal(answer.Installed, want) {
			t.Fatalf("controller github credential asking %q answers installed %q, want %q, the accounts the review App is installed on", tc.asked, answer.Installed, want)
		}
		if _, err := time.Parse(timeFormat, answer.ExpiresAt); err != nil {
			t.Fatalf("expiresAt %q does not parse: %v", answer.ExpiresAt, err)
		}
	}
	refused(t, h.request(http.MethodPost, "/legion/v1/controller/github-credential", ControllerCredentialRequest{Secret: secret, Default: "../x"}, nil),
		http.StatusBadRequest, "INVALID_DEFAULT_OWNER")
	notInstalled := h.request(http.MethodPost, "/legion/v1/controller/github-credential", ControllerCredentialRequest{Secret: secret, Default: "not-installed"}, nil)
	if body := notInstalled.Body.String(); !strings.Contains(body, `\"not-installed\"`) || strings.Contains(body, "token-for") {
		t.Errorf("a default the review App is not installed on answered %s, want a refusal naming it and no token", body)
	}
	refused(t, notInstalled, http.StatusBadRequest, "DEFAULT_OWNER_NOT_INSTALLED")

	refused(t, h.controllerGitHubCredential("not-the-capability"), http.StatusForbidden, "INVALID_CONTROLLER_CAPABILITY")

	superseded := secret
	h.mintedSecret()
	refused(t, h.controllerGitHubCredential(superseded), http.StatusForbidden, "INVALID_CONTROLLER_CAPABILITY")

	managed := newControllerCredentialHarness(t, installedTokens{installed: []string{"acme", "mona-cat_octo", "sjawhar"}}, false,
		ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("Mona-Cat_Octo/widgets"))
	recorder := managed.request(http.MethodPost, "/legion/v1/controller/github-credential",
		ControllerCredentialRequest{Secret: managed.mintedSecret(), Default: "Mona-Cat_Octo"}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("controller github credential asking Mona-Cat_Octo = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var answer ControllerCredentialResponse
	decodeInto(t, recorder, &answer)
	if got, want := answer.Owners["mona-cat_octo"], (ControllerOwnerCredential{Hosts: ghconfig.Hosts("review-token-for-mona-cat_octo-read"), Config: ghconfig.Config}); answer.Default != "mona-cat_octo" || got != want {
		t.Errorf("controller github credential asking Mona-Cat_Octo = default %q with mona-cat_octo's files %+v, want default mona-cat_octo holding %+v", answer.Default, got, want)
	}
}

type installedTokens struct {
	refusingTokens
	installed []string
}

func (t installedTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return t.installed, nil
}

func TestControllerGitHubCredentialAnswersTheOwnersTheReviewAppIsInstalledOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	project := []ghrepo.Repository{ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("globex/thing")}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil),
		Tokens: installedTokens{installed: []string{"acme", "globex", "initech"}}, Served: servesOneOf(project...),
	}).Handler
	secret := h.mintedSecret()
	every := h.controllerGitHubCredential(secret)
	if every.Code != http.StatusOK {
		t.Fatalf("controller github credential of a review App installed on three accounts, two of them the project's = %d, want 200; body %s", every.Code, every.Body)
	}
	var each ControllerCredentialResponse
	decodeInto(t, every, &each)
	if want := map[string]ControllerOwnerCredential{
		"acme":    {Hosts: ghconfig.Hosts("review-token-for-acme-read"), Config: ghconfig.Config},
		"globex":  {Hosts: ghconfig.Hosts("review-token-for-globex-read"), Config: ghconfig.Config},
		"initech": {Hosts: ghconfig.Hosts("review-token-for-initech-read"), Config: ghconfig.Config},
	}; !maps.Equal(each.Owners, want) {
		t.Fatalf("the answer's owners = %+v, want %+v: a directory for every installed account", each.Owners, want)
	}
	if want := []string{"acme", "globex", "initech"}; !slices.Equal(each.Installed, want) {
		t.Errorf("the answer's installed = %q, want %q", each.Installed, want)
	}
	unservedDefault := h.request(http.MethodPost, "/legion/v1/controller/github-credential",
		ControllerCredentialRequest{Secret: secret, Default: "initech"}, nil)
	if unservedDefault.Code != http.StatusOK {
		t.Fatalf("controller github credential with an installed owner outside the project as default = %d, want 200; body %s", unservedDefault.Code, unservedDefault.Body)
	}
	var unservedAnswer ControllerCredentialResponse
	decodeInto(t, unservedDefault, &unservedAnswer)
	if unservedAnswer.Default != "initech" || unservedAnswer.Owners["initech"].Hosts != ghconfig.Hosts("review-token-for-initech-read") {
		t.Errorf("controller github credential with initech default = %+v, want its own read credential", unservedAnswer)
	}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil),
		Tokens:            installedTokens{refusingTokens: refusingTokens{owner: "acme"}, installed: []string{"acme", "cybermonklabs"}},
		Served:            servesOneOf(ghrepo.MustParse("cybermonklabs/legion")),
		RepositoryRenames: transferredLegion,
	}).Handler
	served := h.controllerGitHubCredential(h.mintedSecret())
	if served.Code != http.StatusOK {
		t.Fatalf("controller github credential = %d, want 200; body %s", served.Code, served.Body)
	}
	raw := slices.Clone(served.Body.Bytes())
	var answer ControllerCredentialResponse
	decodeInto(t, served, &answer)
	moved := ControllerOwnerCredential{Hosts: ghconfig.Hosts("review-token-for-cybermonklabs-read"), Config: ghconfig.Config}
	if want := map[string]ControllerOwnerCredential{"cybermonklabs": moved, "sjawhar": moved}; !maps.Equal(answer.Owners, want) {
		t.Fatalf("the answer's owners = %+v, want %+v: the alias directory sjawhar beside cybermonklabs, both holding cybermonklabs' lease, and no directory for acme, whose lease GitHub refused; this case proves nothing otherwise",
			answer.Owners, want)
	}
	if want := []string{"acme", "cybermonklabs"}; !slices.Equal(answer.Installed, want) {
		t.Errorf("the answer's installed = %q, want %q: the accounts the review App is installed on, sorted, whatever directories the bundle holds", answer.Installed, want)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the body as an object: %v", err)
	}
	if _, array := body["installed"].([]any); !array {
		t.Errorf("the body's installed = %v, want an array", body["installed"])
	}
}

func TestControllerGitHubCredentialWithoutAnOwner(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Tokens: uninstalledTokens{},
	}).Handler
	served := h.controllerGitHubCredential(h.mintedSecret())
	if served.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d; body %s", served.Code, http.StatusInternalServerError, served.Body)
	}
	var failure Failure
	decodeInto(t, served, &failure)
	want := Failure{Code: "GITHUB_OWNER_UNCONFIGURED", Error: "the review App is installed on no account, so the controller has no GitHub owner"}
	if failure != want {
		t.Fatalf("failure = %+v, want %+v", failure, want)
	}
}

func TestControllerGitHubCredentialRefusesADaemonThatLaunchesItsOwnController(t *testing.T) {
	t.Parallel()
	h := newControllerCredentialHarness(t, tokenSource{}, false)
	secret := h.mintedSecret()
	h.serve(true)
	refused(t, h.controllerGitHubCredential(secret), http.StatusConflict, "CONTROLLER_LAUNCHED")
}

func TestControllerGitHubCredentialWithoutATokenSource(t *testing.T) {
	t.Parallel()
	h := newControllerCredentialHarness(t, nil, false)
	secret := h.mintedSecret()
	refused(t, h.controllerGitHubCredential(secret), http.StatusInternalServerError, "GITHUB_TOKEN_SOURCE_UNAVAILABLE")
}

func TestControllerGitHubCredentialWhenTheMintFails(t *testing.T) {
	t.Parallel()
	h := newControllerCredentialHarness(t, failingTokens{}, false)
	secret := h.mintedSecret()
	refused(t, h.controllerGitHubCredential(secret), http.StatusBadGateway, "GITHUB_TOKEN_FAILED")
}

func (h *harness) serveSteps(steps []record.DesignStep) {
	h.t.Helper()
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Steps: steps,
	}).Handler
}

// If this test fails because it is brittle, delete it.
func TestControllerSecretAnswersTheConfiguredSteps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []record.DesignStep
		want  []any
	}{
		{"two steps, in the order the deployment gates them",
			[]record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}, []any{"criteria", "spec"}},
		{"root-issues", config.DesignGateRootIssues.Steps(), []any{"spec"}},
		{"off", config.DesignGateOff.Steps(), []any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.serveSteps(tc.steps)
			recorder := h.controllerSecret(testOperatorToken)
			if recorder.Code != http.StatusOK {
				t.Fatalf("controller secret = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			raw := slices.Clone(recorder.Body.Bytes())
			var answer ControllerSecretResponse
			if err := json.Unmarshal(raw, &answer); err != nil {
				t.Fatalf("decode the body: %v", err)
			}
			if answer.Secret == "" {
				t.Error("the route answered an empty capability")
			}
			if !slices.Equal(answer.DesignGateSteps, tc.steps) {
				t.Errorf("designGateSteps = %v, want %v", answer.DesignGateSteps, tc.steps)
			}
			var body map[string]any
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("decode the body as an object: %v", err)
			}
			steps, named := body["designGateSteps"].([]any)
			if !named || !slices.Equal(steps, tc.want) {
				t.Errorf("the body's designGateSteps = %v (named %t), want %v", body["designGateSteps"], named, tc.want)
			}
			if _, old := body["designGate"]; old {
				t.Errorf("the body still carries the design gate policy word: %v", body["designGate"])
			}
		})
	}
}

func (h *harness) controllerRegistration(launched bool, session string) []byte {
	h.t.Helper()
	if launched {
		_, boot := h.launchController()
		return h.registration(boot, session, 0)
	}
	return h.registration(h.mintedSecret(), session, 0)
}

func TestControllerSecretResponseNamesAnEmptyWatchedWorkflowList(t *testing.T) {
	t.Parallel()
	h := newControllerHarness(t, false)
	recorder := h.controllerSecret(testOperatorToken)
	if recorder.Code != http.StatusOK {
		t.Fatalf("controller secret = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	got, named := answerKeys(t, recorder.Body.Bytes())["watchedWorkflows"]
	if list, isList := got.([]any); !named || !isList || len(list) != 0 {
		t.Errorf("the body's watchedWorkflows = %v (named %t), want []", got, named)
	}
}

func TestControllerGitHubCredentialWhenTheDefaultOwnerIsRefused(t *testing.T) {
	t.Parallel()
	h := newControllerCredentialHarness(t, refusingTokens{owner: "acme"}, false)
	secret := h.mintedSecret()

	refusal := h.request(http.MethodPost, "/legion/v1/controller/github-credential", ControllerCredentialRequest{Secret: secret, Default: "acme"}, nil)
	body := refusal.Body.String()
	refused(t, refusal, http.StatusInternalServerError, "DEFAULT_OWNER_UNREACHABLE")
	if !strings.Contains(body, "acme") || strings.Contains(body, "token-for") {
		t.Errorf("the refusal is %s, want it to name the owner and carry no token", body)
	}

	served := h.controllerGitHubCredential(secret)
	if served.Code != http.StatusOK {
		t.Fatalf("the controller naming no default = %d, want 200 from the owners that answered; body %s", served.Code, served.Body)
	}
	var answer ControllerCredentialResponse
	decodeInto(t, served, &answer)
	want := map[string]ControllerOwnerCredential{"sjawhar": {Hosts: ghconfig.Hosts("review-token-for-sjawhar-read"), Config: ghconfig.Config}}
	if !maps.Equal(answer.Owners, want) || answer.Default != "sjawhar" || answer.App != "review" {
		t.Errorf("the controller naming no default = %+v, want sjawhar's files alone and sjawhar the default", answer)
	}
}

func TestControllerGitHubCredentialWhenGitHubIsRateLimited(t *testing.T) {
	t.Parallel()
	h := newControllerCredentialHarness(t, rateLimitedTokens{owner: "acme"}, false)
	secret := h.mintedSecret()

	refusal := h.request(http.MethodPost, "/legion/v1/controller/github-credential", ControllerCredentialRequest{Secret: secret, Default: "acme"}, nil)
	refused(t, refusal, http.StatusBadGateway, "GITHUB_TOKEN_FAILED")
	if body := refusal.Body.String(); strings.Contains(body, "token-for") {
		t.Errorf("the refusal is %s, want it to carry no token", body)
	}
}
