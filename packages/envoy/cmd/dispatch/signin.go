package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/weborigin"
)

const googleIssuer = "https://accounts.google.com"

func signInClientSettings(boot bootConfig) []struct{ name, value string } {
	return []struct{ name, value string }{
		{"DISPATCH_SIGNIN_ISSUER", boot.SignInIssuer},
		{"DISPATCH_SIGNIN_CLIENT_ID", boot.SignInClientID},
		{"DISPATCH_SIGNIN_CLIENT_SECRET", boot.SignInClientSecret},
	}
}

func signInSettings(boot bootConfig) []struct{ name, value string } {
	return append(signInClientSettings(boot),
		struct{ name, value string }{"DISPATCH_SIGNIN_GROUP", boot.SignInGroup},
		struct{ name, value string }{"DISPATCH_SIGNIN_DOMAIN", boot.SignInDomain},
	)
}

const signInRuleChoice = "DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN"

func signInSettingNames() string {
	settings := signInClientSettings(bootConfig{})
	names := make([]string, len(settings))
	for i, setting := range settings {
		names[i] = setting.name
	}
	return strings.Join(names, ", ") + " and one of " + signInRuleChoice
}

func checkSignInSettings(boot bootConfig, identityMode string, problems *settingProblems) {
	const issuer = "DISPATCH_SIGNIN_ISSUER"
	const group = "DISPATCH_SIGNIN_GROUP"
	const domain = "DISPATCH_SIGNIN_DOMAIN"
	problems.invalid(issuer, oidc.IssuerRefusal(issuer, boot.SignInIssuer))
	checkInvitedSignIn(boot, identityMode, problems)
	if identityModeRefusal(identityMode) != nil {
		checkSignInSettingsBesideRefusedIdentity(boot, problems)
		return
	}
	var set []string
	for _, setting := range signInSettings(boot) {
		if setting.value != "" {
			set = append(set, setting.name)
		}
	}
	if strings.HasPrefix(identityMode, "header:") && len(set) > 0 {
		problems.group("conflict", fmt.Errorf("%s must be unset because header identity and Google sign-in cannot share a deployment: header identity is only for tests and local harnesses", strings.Join(set, ", ")), set...)
		return
	}
	if identityMode == "iap" {
		checkIAPSignInSettings(boot, problems)
		return
	}
	if boot.SignInGroup != "" && boot.SignInDomain != "" {
		err := errors.New("DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN are both set; set one: a Cognito pool's group, or a Google Workspace domain")
		if checkDomainShape(boot.SignInDomain) == nil {
			problems.add(group, "conflict", err)
		}
		problems.add(domain, "conflict", err)
	}
	if len(set) > 0 {
		var missing []string
		for _, setting := range signInClientSettings(boot) {
			if setting.value == "" {
				missing = append(missing, setting.name)
			}
		}
		ruleMissing := boot.SignInGroup == "" && boot.SignInDomain == ""
		var err error
		switch {
		case ruleMissing && len(missing) == 0:
			err = fmt.Errorf("the Google sign-in needs %s: %s set, DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN missing", signInSettingNames(), strings.Join(set, ", "))
		case ruleMissing:
			err = fmt.Errorf("the Google sign-in needs %s: %s set, %s, %s missing", signInSettingNames(), strings.Join(set, ", "), strings.Join(missing, ", "), signInRuleChoice)
		case len(missing) > 0:
			err = fmt.Errorf("the Google sign-in needs %s: %s set, %s missing", signInSettingNames(), strings.Join(set, ", "), strings.Join(missing, ", "))
		}
		problems.group("required", err, missing...)
		if ruleMissing {
			problems.group("required", err, group, domain)
		}
	}
	if boot.SignInDomain != "" {
		if !problems.has(issuer) && boot.SignInIssuer != googleIssuer && !testDomainIssuer(boot) {
			problems.add(domain, "conflict", fmt.Errorf("DISPATCH_SIGNIN_DOMAIN needs DISPATCH_SIGNIN_ISSUER %s, since only Google's tokens carry hd; DISPATCH_SIGNIN_ISSUER is %s", googleIssuer, redact.URL(boot.SignInIssuer)))
		}
		problems.invalid(domain, checkDomainShape(boot.SignInDomain))
	}
	if boot.SignInGroup != "" && boot.SignInIssuer == googleIssuer {
		problems.add(group, "conflict", fmt.Errorf("DISPATCH_SIGNIN_GROUP is a Cognito pool's group, and a token from %s carries none; set DISPATCH_SIGNIN_DOMAIN instead", googleIssuer))
	}
}

// checkInvitedSignIn refuses DISPATCH_SIGNIN_INVITED=on beside any sign-in but Google's with a
// domain under cookie identity, the one sign-in that admits an invited account.
func checkInvitedSignIn(boot bootConfig, identityMode string, problems *settingProblems) {
	if !boot.SignInInvited {
		return
	}
	if boot.SignInDomain == "" || boot.SignInIssuer == "" || identityMode == "iap" || strings.HasPrefix(identityMode, "header:") {
		problems.add("DISPATCH_SIGNIN_INVITED", "conflict", errors.New("DISPATCH_SIGNIN_INVITED=on needs Google sign-in with DISPATCH_SIGNIN_DOMAIN under cookie identity, the one sign-in that admits an invited account; unset it"))
	}
}

func checkSignInSettingsBesideRefusedIdentity(boot bootConfig, problems *settingProblems) {
	domainTaken := false
	if boot.SignInDomain != "" {
		err := checkDomainShape(boot.SignInDomain)
		problems.invalid("DISPATCH_SIGNIN_DOMAIN", err)
		domainTaken = err == nil
	}
	if boot.SignInGroup != "" && (domainTaken || boot.SignInIssuer == googleIssuer) {
		problems.add("DISPATCH_SIGNIN_GROUP", "conflict", fmt.Errorf("DISPATCH_SIGNIN_GROUP is refused by every DISPATCH_IDENTITY beside DISPATCH_SIGNIN_DOMAIN or %s: cookie identity takes a Cognito pool's group alone, with no domain and from no Google token, and iap and header identity take no group", googleIssuer))
	}
}

func testDomainIssuer(boot bootConfig) bool {
	if !testSignInDomainIssuer(boot) {
		return false
	}
	issuer, err := url.Parse(boot.SignInIssuer)
	return err == nil && net.ParseIP(issuer.Hostname()).IsLoopback()
}

func checkIAPSignInSettings(boot bootConfig, problems *settingProblems) {
	var refused []string
	for _, setting := range append(signInClientSettings(boot), struct{ name, value string }{"DISPATCH_SIGNIN_GROUP", boot.SignInGroup}) {
		if setting.value != "" {
			refused = append(refused, setting.name)
		}
	}
	if len(refused) > 0 {
		problems.group("conflict", fmt.Errorf("%s must be unset under DISPATCH_IDENTITY=iap: Identity-Aware Proxy signs people in, so Dispatch runs no sign-in of its own and admits the people of DISPATCH_SIGNIN_DOMAIN", strings.Join(refused, ", ")), refused...)
	}
	if boot.SignInDomain == "" {
		problems.add("DISPATCH_SIGNIN_DOMAIN", "required", errors.New("DISPATCH_IDENTITY=iap needs DISPATCH_SIGNIN_DOMAIN: the Google Workspace domain whose accounts may use Dispatch, which each assertion's hd must name"))
	} else {
		problems.invalid("DISPATCH_SIGNIN_DOMAIN", checkDomainShape(boot.SignInDomain))
	}
}

func checkDomainShape(domain string) error {
	if !oidc.IsDomainName(domain) {
		return oidc.DomainNameRefusal("DISPATCH_SIGNIN_DOMAIN", domain)
	}
	return nil
}

func parseOriginList(name, value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	entries := strings.Split(value, ",")
	origins := make([]string, len(entries))
	for index, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("%s entry %d of %d is empty", name, index+1, len(entries))
		}
		origin, err := weborigin.Parse(entry)
		if err != nil {
			return nil, fmt.Errorf("%s entry %d of %d: %w", name, index+1, len(entries), err)
		}
		origins[index] = origin.String()
	}
	return origins, nil
}

func parseAddressLists(env settingValues) (served, former []string, err error) {
	if served, err = parseOriginList("DISPATCH_SERVED_ORIGINS", env.get("DISPATCH_SERVED_ORIGINS")); err != nil {
		return nil, nil, err
	}
	if former, err = parseOriginList("DISPATCH_FORMER_ORIGINS", env.get("DISPATCH_FORMER_ORIGINS")); err != nil {
		return nil, nil, err
	}
	return served, former, nil
}

func checkServedOrigins(boot bootConfig, serverURL string) error {
	var problems settingProblems
	collectServedOrigins(boot, serverURL, &problems)
	return problems.first()
}

func collectServedOrigins(boot bootConfig, serverURL string, problems *settingProblems) {
	lists := []struct {
		name    string
		entries []string
	}{{"DISPATCH_SERVED_ORIGINS", boot.ServedOrigins}, {"DISPATCH_FORMER_ORIGINS", boot.FormerOrigins}}
	var set []string
	for _, list := range lists {
		if len(list.entries) > 0 {
			set = append(set, list.name)
		}
	}
	if len(set) == 0 {
		return
	}
	if boot.DevSignIn && !problems.has("DISPATCH_DEV_SIGNIN") {
		problems.group("conflict", fmt.Errorf("%s must be unset with DISPATCH_DEV_SIGNIN=1, which answers every Host but DISPATCH_SERVER_URL's 421 HOST_MISMATCH, so Dispatch could serve no other address", strings.Join(set, " and ")), set...)
		return
	}
	const ownHost = "each address of Dispatch's must be on a host name of its own"
	var held []taken
	if problems.has("DISPATCH_SERVER_URL", "XDG_CONFIG_HOME") {
		serverURL = ""
	} else {
		canonical, err := url.Parse(serverURL)
		if err != nil || canonical.Hostname() == "" {
			for _, name := range set {
				problems.add(name, "conflict", fmt.Errorf("%s: needs DISPATCH_SERVER_URL (or dispatch.serverUrl in envoy.json), the canonical origin each address is beside", name))
			}
			return
		}
		held = append(held, taken{canonical, "DISPATCH_SERVER_URL's", ownHost})
	}
	var proofs []taken
	for _, origin := range proofOrigins(serverURL, boot.ProofOrigins)[1:] {
		parsed, _ := url.Parse(origin)
		proofs = append(proofs, taken{parsed, "that of the proof origin " + origin, "a former address passes no proof check"})
	}
	for _, list := range lists {
		former := list.name == "DISPATCH_FORMER_ORIGINS"
		for index, entry := range list.entries {
			origin, _ := url.Parse(entry)
			others := held
			if former {
				others = slices.Concat(held, proofs)
			}
			problems.add(list.name, "conflict", refuseTakenHost(list.name, index, len(list.entries), origin, others))
			held = append(held, taken{origin, fmt.Sprintf("%s entry %d's", list.name, index+1), ownHost})
		}
	}
}

type taken struct {
	origin     *url.URL
	whose, why string
}

func refuseTakenHost(name string, index, count int, origin *url.URL, held []taken) error {
	for _, other := range held {
		if weborigin.SameHostName(origin, other.origin) {
			return fmt.Errorf("%s entry %d of %d: its host name %s is %s; %s", name, index+1, count, origin.Hostname(), other.whose, other.why)
		}
	}
	return nil
}

func signInRule(boot bootConfig) identity.SignInRule {
	switch {
	case boot.SignInDomain != "":
		// Only Google sign-in admits an invitation (checkInvitedSignIn); IAP identity names the
		// Workspace alone.
		return identity.DomainRule{Domain: boot.SignInDomain, WorkspaceDomains: boot.SignInWorkspaceDomains,
			InvitedSignIn: boot.SignInInvited}
	case boot.SignInGroup != "":
		return identity.GroupRule{Group: boot.SignInGroup}
	default:
		return nil
	}
}

func signInFlow(boot bootConfig, options ...oidc.LazyOption) *oidc.CodeFlow {
	return signInFlowOn(boot, clock.Real(), options...)
}

func signInFlowOn(boot bootConfig, c clock.Clock, options ...oidc.LazyOption) *oidc.CodeFlow {
	if boot.SignInIssuer == "" {
		return nil
	}
	return oidc.NewCodeFlowOn(boot.SignInIssuer, boot.SignInClientID, boot.SignInClientSecret, boot.SignInDomain, c,
		append(oidcOptions(boot), options...)...)
}

func openPeople(boot bootConfig, dataDir string, pool *store.Pool, signIn *oidc.CodeFlow) (*peoplestore.PgPeopleStore, auth.SigningKeys, error) {
	signingKey, err := sessionSigningKey(boot, dataDir)
	if err != nil {
		return nil, auth.SigningKeys{}, err
	}
	var revoker peoplestore.RefreshTokenRevoker
	if signIn != nil {
		revoker = signIn
	}
	return peoplestore.NewPgPeopleStore(pool, signingKey, revoker), signingKey, nil
}

func requestIdentityFor(boot bootConfig, signingKey auth.SigningKeys, people auth.PeopleStore, sessions auth.SessionStore, signIn *oidc.CodeFlow, cache *identity.Cache) identity.Identity {
	if boot.IdentityHeader != "" {
		return identity.HeaderIdentity{People: people, Cache: cache}
	}
	if boot.IAPAudience != "" {
		return identity.IAPIdentity{
			Verifier: oidc.NewIAPVerifier(boot.IAPAudience, oidc.NewKeysAt(boot.IAPKeySetURL, oidcGiveUp(boot)...)),
			Rule:     signInRule(boot),
			People:   people,
			Cache:    cache,
		}
	}
	if boot.SignInIssuer == "" && !boot.DevSignIn {
		return identity.NoBrowserIdentity{}
	}
	cookieIdentity := identity.CookieIdentity{SigningKey: signingKey, Sessions: sessions, Cache: cache}
	if principals, ok := people.(auth.PrincipalStore); ok {
		cookieIdentity.Principals = principals
	}
	if signIn != nil {
		cookieIdentity.Membership = &identity.Membership{People: people, SignIn: signIn, Rule: signInRule(boot), Cache: cache, Clock: oidcGiveUpClock(boot)}
	} else if recorded, ok := people.(interface {
		RecordRequest(context.Context, string) error
	}); ok {
		cookieIdentity.RecordRequest = recorded.RecordRequest
	}
	return cookieIdentity
}
