package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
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

var iapAudienceShape = regexp.MustCompile(`^/projects/[0-9]+/\S+$`)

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

func checkSignInSettings(env settingValues, problems *settingProblems) {
	const issuer = "DISPATCH_SIGNIN_ISSUER"
	const group = "DISPATCH_SIGNIN_GROUP"
	const domain = "DISPATCH_SIGNIN_DOMAIN"
	problems.judge(env, issuer, "invalid", func(view settingValues) error {
		return oidc.IssuerRefusal(issuer, strings.TrimSpace(view.get(issuer)))
	})
	problems.judge(env, domain, "invalid", func(view settingValues) error {
		value := strings.TrimSpace(view.get(domain))
		if value != "" {
			return checkDomainShape(value)
		}
		return nil
	})
	var set []string
	for _, setting := range signInSettings(bootConfig{}) {
		if strings.TrimSpace(env.get(setting.name)) != "" {
			set = append(set, setting.name)
		}
		problems.judge(env, setting.name, "conflict", func(view settingValues) error {
			if strings.TrimSpace(view.get(setting.name)) == "" {
				return nil
			}
			rawMode, valid := view.fact("DISPATCH_IDENTITY", func(raw string) error {
				return identityModeRefusal(strings.TrimSpace(raw))
			})
			if !valid {
				return nil
			}
			mode := strings.TrimSpace(rawMode)
			switch {
			case strings.HasPrefix(mode, "header:"):
				return fmt.Errorf("%s must be unset because header identity and Google sign-in cannot share a deployment: header identity is only for tests and local harnesses", setting.name)
			case mode == "iap" && setting.name != domain:
				return fmt.Errorf("%s must be unset under DISPATCH_IDENTITY=iap: Identity-Aware Proxy signs people in, so Dispatch runs no sign-in of its own and admits the people of DISPATCH_SIGNIN_DOMAIN", setting.name)
			}
			return nil
		})
	}
	problems.judge(env, group, "conflict", func(view settingValues) error {
		if strings.TrimSpace(view.get(group)) == "" {
			return nil
		}
		value, valid := view.fact(domain, func(raw string) error {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				return nil
			}
			return checkDomainShape(raw)
		})
		if strings.TrimSpace(value) != "" && valid {
			return errors.New("DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN are both set; set one: a Cognito pool's group, or a Google Workspace domain")
		}
		return nil
	})
	problems.judge(env, group, "conflict", func(view settingValues) error {
		if strings.TrimSpace(view.get(group)) == "" {
			return nil
		}
		value, valid := view.fact(issuer, func(raw string) error {
			return oidc.IssuerRefusal(issuer, strings.TrimSpace(raw))
		})
		if valid && strings.TrimSpace(value) == googleIssuer {
			return fmt.Errorf("DISPATCH_SIGNIN_GROUP is a Cognito pool's group, and a token from %s carries none; set DISPATCH_SIGNIN_DOMAIN instead", googleIssuer)
		}
		return nil
	})
	problems.judge(env, domain, "conflict", func(view settingValues) error {
		value := strings.TrimSpace(view.get(domain))
		if value == "" || checkDomainShape(value) != nil {
			return nil
		}
		if other, _ := view.fact(group, nil); strings.TrimSpace(other) == "" {
			return nil
		}
		if mode := strings.TrimSpace(view.get("DISPATCH_IDENTITY")); mode != "" && mode != "cookie" {
			return nil
		}
		return errors.New("DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN are both set; set one: a Cognito pool's group, or a Google Workspace domain")
	})
	problems.judge(env, domain, "conflict", func(view settingValues) error {
		value := strings.TrimSpace(view.get(domain))
		if value == "" || checkDomainShape(value) != nil {
			return nil
		}
		mode := strings.TrimSpace(view.get("DISPATCH_IDENTITY"))
		if mode != "" && mode != "cookie" {
			return nil
		}
		value = strings.TrimSpace(view.get(issuer))
		if value != "" && value != googleIssuer {
			return fmt.Errorf("DISPATCH_SIGNIN_DOMAIN needs DISPATCH_SIGNIN_ISSUER %s, since only Google's tokens carry hd; DISPATCH_SIGNIN_ISSUER is %s", googleIssuer, redact.URL(value))
		}
		return nil
	})
	mode := strings.TrimSpace(env.get("DISPATCH_IDENTITY"))
	if mode == "iap" {
		problems.setTogether([]togetherMember{newTogetherMember(domain, strings.TrimSpace(env.get(domain)) != "")}, func(accepted func(string) bool) bool {
			return accepted("DISPATCH_IDENTITY")
		}, func([]string) error {
			return errors.New("DISPATCH_IDENTITY=iap needs DISPATCH_SIGNIN_DOMAIN: the Google Workspace domain whose accounts may use Dispatch, which each assertion's hd must name")
		})
		return
	}
	if mode != "" && mode != "cookie" {
		return
	}
	var members []togetherMember
	for _, setting := range signInClientSettings(bootConfig{}) {
		members = append(members, newTogetherMember(setting.name, strings.TrimSpace(env.get(setting.name)) != ""))
	}
	rule := oneOf(newTogetherMember(group, strings.TrimSpace(env.get(group)) != ""), newTogetherMember(domain, strings.TrimSpace(env.get(domain)) != ""))
	ruleName := strings.Join(rule.names, " or ")
	members = append(members, rule)
	problems.setTogether(members, nil, func(unset []string) error {
		ruleMissing := slices.Contains(unset, ruleName)
		missing := slices.DeleteFunc(slices.Clone(unset), func(name string) bool { return name == ruleName })
		switch {
		case ruleMissing && len(missing) == 0:
			return fmt.Errorf("the Google sign-in needs %s: %s set, DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN missing", signInSettingNames(), strings.Join(set, ", "))
		case ruleMissing:
			return fmt.Errorf("the Google sign-in needs %s: %s set, %s, %s missing", signInSettingNames(), strings.Join(set, ", "), strings.Join(missing, ", "), signInRuleChoice)
		}
		return fmt.Errorf("the Google sign-in needs %s: %s set, %s missing", signInSettingNames(), strings.Join(set, ", "), strings.Join(missing, ", "))
	})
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
		return nil
	}
	if boot.DevSignIn {
		return fmt.Errorf("%s must be unset with DISPATCH_DEV_SIGNIN=1, which answers every Host but DISPATCH_SERVER_URL's 421 HOST_MISMATCH, so Dispatch could serve no other address", strings.Join(set, " and "))
	}
	canonical, err := url.Parse(serverURL)
	if err != nil || canonical.Hostname() == "" {
		return fmt.Errorf("%s: needs DISPATCH_SERVER_URL (or dispatch.serverUrl in envoy.json), the canonical origin each address is beside", strings.Join(set, " and "))
	}
	const ownHost = "each address of Dispatch's must be on a host name of its own"
	held := []taken{{canonical, "DISPATCH_SERVER_URL's", ownHost}}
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
			if err := refuseTakenHost(list.name, index, len(list.entries), origin, others); err != nil {
				return err
			}
			held = append(held, taken{origin, fmt.Sprintf("%s entry %d's", list.name, index+1), ownHost})
		}
	}
	return nil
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
		return identity.DomainRule{Domain: boot.SignInDomain}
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
		append(oidcDiscoveryRetry(boot), options...)...)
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
			Verifier: oidc.NewIAPVerifier(boot.IAPAudience, oidc.NewKeysAt(boot.IAPKeySetURL)),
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
		cookieIdentity.Membership = &identity.Membership{People: people, Sessions: sessions, SignIn: signIn, Rule: signInRule(boot), Cache: cache}
	} else if recorded, ok := people.(interface {
		RecordRequest(context.Context, string) error
	}); ok {
		cookieIdentity.RecordRequest = recorded.RecordRequest
	}
	return cookieIdentity
}
