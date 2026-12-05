package main

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

// removalKind is the member kind a removed registration leaves email with, read from rule, the
// router's rule, as the removal reads it: the domain rule's KindWithoutRegistration, and full under
// any other rule, by which no sign-in makes a person limited.
func removalKind(rule identity.SignInRule, email string) model.MemberKind {
	if domain, ok := rule.(identity.DomainRule); ok {
		return domain.KindWithoutRegistration(email)
	}
	return model.MemberFull
}

// One boot fact chooses the rule, Google sign-in with a domain, and boot hands the one rule it
// builds to the request identity and the router (appContextFor builds both as main does:
// signInRule, requestIdentityFor, appContextOptions). Under DISPATCH_IDENTITY=iap, which sets the
// domain and no issuer, Identity-Aware Proxy signs people in: the request identity's rule and the
// router's are the Workspace's alone (identity.WorkspaceRule), which admits no invitation, so a
// removed registration leaves every address full, one outside the Workspace too. Under Google
// sign-in with a domain both are the domain rule (identity.DomainRule) over the Workspace's
// domains, DISPATCH_SIGNIN_DOMAIN's and DISPATCH_SIGNIN_WORKSPACE_DOMAINS', and a removal leaves an
// address outside the Workspace limited and an address of it, a subdomain of a listed domain among
// them, full.
func TestIAPBootAdmitsNoInvitationAndLeavesARemovalFull(t *testing.T) {
	t.Parallel()
	const outside = "pat@partner.example"
	workspaceAddresses := []string{"a.person@example.com", "a.person@eng.example.net"}

	t.Run("iap", func(t *testing.T) {
		boot, err := resolveBootConfig(envGetter(iapIdentityEnvironment(nil)))
		if err != nil {
			t.Fatalf("resolve an IAP boot: %v", err)
		}
		app, err := appContextFor(t, boot, routes.AppContextOptions{Lifetime: t.Context()})
		if err != nil {
			t.Fatalf("build the router: %v", err)
		}
		iap, ok := app.Identity.(identity.IAPIdentity)
		if want := (identity.WorkspaceRule{Domain: "example.com"}); !ok || iap.Rule != want {
			t.Fatalf("the request identity is %#v, want IAP identity under %#v", app.Identity, want)
		}
		if rule, ok := app.SignInRule.(identity.WorkspaceRule); !ok || rule != iap.Rule {
			t.Errorf("the router's rule is %#v, want the request identity's %#v", app.SignInRule, iap.Rule)
		}
		for _, email := range append([]string{outside}, workspaceAddresses...) {
			if kind := removalKind(app.SignInRule, email); kind != model.MemberFull {
				t.Errorf("under IAP a removal leaves %s %q, want %q", email, kind, model.MemberFull)
			}
		}
	})

	t.Run("google sign-in with a domain", func(t *testing.T) {
		boot, err := resolveBootConfig(envGetter(googleSignInEnvironment(map[string]string{"DISPATCH_SIGNIN_WORKSPACE_DOMAINS": "example.net"})))
		if err != nil {
			t.Fatalf("resolve a Google sign-in boot: %v", err)
		}
		app, err := appContextFor(t, boot, routes.AppContextOptions{SignIn: signInFlow(boot), Lifetime: t.Context()})
		if err != nil {
			t.Fatalf("build the router: %v", err)
		}
		cookie, ok := app.Identity.(identity.CookieIdentity)
		if !ok || cookie.Membership == nil {
			t.Fatalf("the request identity is %#v, want cookie identity confirming its people", app.Identity)
		}
		confirming, ok := cookie.Membership.Rule.(identity.DomainRule)
		if !ok {
			t.Fatalf("the membership check's rule is %#v, want the domain rule", cookie.Membership.Rule)
		}
		if rule, ok := app.SignInRule.(identity.DomainRule); !ok || !reflect.DeepEqual(rule, confirming) {
			t.Errorf("the router's rule is %#v, want the membership check's %#v", app.SignInRule, confirming)
		}
		if kind := removalKind(app.SignInRule, outside); kind != model.MemberRestricted {
			t.Errorf("under Google sign-in a removal leaves %s %q, want %q", outside, kind, model.MemberRestricted)
		}
		for _, email := range workspaceAddresses {
			if kind := removalKind(app.SignInRule, email); kind != model.MemberFull {
				t.Errorf("under Google sign-in a removal leaves %s %q, want %q", email, kind, model.MemberFull)
			}
		}
	})
}
