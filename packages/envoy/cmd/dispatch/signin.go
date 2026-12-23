package main

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/weborigin"
)

// googleIssuer is Google's OpenID Connect issuer, the one issuer whose ID tokens carry `hd`, the
// Workspace domain of the account. go-oidc also accepts a token whose `iss` is Google's schemeless
// `accounts.google.com` when this is the configured issuer, as Google documents.
const googleIssuer = "https://accounts.google.com"

// iapAudienceShape is the start every audience Identity-Aware Proxy signs for shares,
// /projects/<project number>/ (https://cloud.google.com/iap/docs/signed-headers-howto): a load
// balancer's backend service, an App Engine app or a Cloud Run service follows it.
var iapAudienceShape = regexp.MustCompile(`^/projects/[0-9]+/\S+$`)

// signInClientSettings are the three settings every Google sign-in takes, each with boot's value:
// the issuer and Dispatch's confidential client there.
func signInClientSettings(boot bootConfig) []struct{ name, value string } {
	return []struct{ name, value string }{
		{"DISPATCH_SIGNIN_ISSUER", boot.SignInIssuer},
		{"DISPATCH_SIGNIN_CLIENT_ID", boot.SignInClientID},
		{"DISPATCH_SIGNIN_CLIENT_SECRET", boot.SignInClientSecret},
	}
}

// signInSettings are all five sign-in settings, each with boot's value: the client's three, then
// the group a Cognito sign-in pool admits and the Workspace domain Google admits, of which a
// sign-in takes exactly one.
func signInSettings(boot bootConfig) []struct{ name, value string } {
	return append(signInClientSettings(boot),
		struct{ name, value string }{"DISPATCH_SIGNIN_GROUP", boot.SignInGroup},
		struct{ name, value string }{"DISPATCH_SIGNIN_DOMAIN", boot.SignInDomain},
	)
}

// signInRuleChoice is how a refusal names the group-or-domain pair as one item.
const signInRuleChoice = "DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN"

// signInSettingNames is what a Google sign-in takes, as a refusal lists it: "A, B, C and one of D
// or E".
func signInSettingNames() string {
	settings := signInClientSettings(bootConfig{})
	names := make([]string, len(settings))
	for i, setting := range settings {
		names[i] = setting.name
	}
	return strings.Join(names, ", ") + " and one of " + signInRuleChoice
}

// checkSignInSettings refuses the sign-in settings identityMode (DISPATCH_IDENTITY) cannot take.
// Any of them beside header identity, which is only for tests and local harnesses, is refused
// first. IAP identity takes DISPATCH_SIGNIN_DOMAIN alone (checkIAPSignInSettings). Otherwise each
// set one is judged on its own value first, the issuer's and the domain's, and the issuer, client
// ID, client secret and one of the group or domain are set together (setTogether); then these are
// refused among the ones taken: a group and a domain both set; a domain under an issuer other than
// Google's, whose tokens carry no `hd`; a group under Google's issuer, whose tokens carry no
// `cognito:groups`. A deployment with the issuer, client ID, client secret and group of a Cognito
// pool reaches none of them. Beside an identityMode resolveIdentity refuses, which a fix may make
// any identity, it refuses only what every identity refuses
// (checkSignInSettingsBesideRefusedIdentity).
func checkSignInSettings(boot bootConfig, identityMode string, problems *settingProblems) {
	const issuer = "DISPATCH_SIGNIN_ISSUER"
	const group = "DISPATCH_SIGNIN_GROUP"
	const domain = "DISPATCH_SIGNIN_DOMAIN"
	issuerRefusal := oidc.IssuerRefusal(issuer, boot.SignInIssuer)
	problems.invalid(issuer, issuerRefusal)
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
	var domainRefusal error
	if boot.SignInDomain != "" {
		domainRefusal = checkDomainShape(boot.SignInDomain)
		problems.invalid(domain, domainRefusal)
	}
	issuerTaken := boot.SignInIssuer != "" && issuerRefusal == nil
	domainTaken := boot.SignInDomain != "" && domainRefusal == nil
	if boot.SignInGroup != "" && domainTaken {
		err := errors.New("DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN are both set; set one: a Cognito pool's group, or a Google Workspace domain")
		problems.add(group, "conflict", err)
		problems.add(domain, "conflict", err)
	}
	var members []togetherMember
	for _, setting := range signInClientSettings(boot) {
		members = append(members, togetherMember{setting.name, setting.value != "", setting.value != "" && (setting.name != issuer || issuerTaken)})
	}
	// The group and the domain are one choice: either one set is the rule, and both unset are two
	// unset members.
	ruleMissing := boot.SignInGroup == "" && boot.SignInDomain == ""
	if boot.SignInGroup != "" || ruleMissing {
		members = append(members, togetherMember{group, boot.SignInGroup != "", boot.SignInGroup != ""})
	}
	if boot.SignInDomain != "" || ruleMissing {
		members = append(members, togetherMember{domain, boot.SignInDomain != "", domainTaken})
	}
	problems.setTogether(members, false, func(unset []string) error {
		missing := slices.DeleteFunc(slices.Clone(unset), func(name string) bool { return name == group || name == domain })
		switch {
		case ruleMissing && len(missing) == 0:
			return fmt.Errorf("the Google sign-in needs %s: %s set, DISPATCH_SIGNIN_GROUP and DISPATCH_SIGNIN_DOMAIN missing", signInSettingNames(), strings.Join(set, ", "))
		case ruleMissing:
			return fmt.Errorf("the Google sign-in needs %s: %s set, %s, %s missing", signInSettingNames(), strings.Join(set, ", "), strings.Join(missing, ", "), signInRuleChoice)
		}
		return fmt.Errorf("the Google sign-in needs %s: %s set, %s missing", signInSettingNames(), strings.Join(set, ", "), strings.Join(missing, ", "))
	})
	if domainTaken && issuerTaken && boot.SignInIssuer != googleIssuer {
		problems.add(domain, "conflict", fmt.Errorf("DISPATCH_SIGNIN_DOMAIN needs DISPATCH_SIGNIN_ISSUER %s, since only Google's tokens carry hd; DISPATCH_SIGNIN_ISSUER is %s", googleIssuer, redact.URL(boot.SignInIssuer)))
	}
	if boot.SignInGroup != "" && boot.SignInIssuer == googleIssuer {
		problems.add(group, "conflict", fmt.Errorf("DISPATCH_SIGNIN_GROUP is a Cognito pool's group, and a token from %s carries none; set DISPATCH_SIGNIN_DOMAIN instead", googleIssuer))
	}
}

// checkSignInSettingsBesideRefusedIdentity is checkSignInSettings beside a DISPATCH_IDENTITY that
// resolveIdentity refuses, which a fix may make cookie, iap or header identity. Each identity
// needs, takes or refuses the sign-in settings otherwise, so it names none as missing, and none as
// set beside an identity that does not read it. It names what every identity refuses: a domain
// that is not a lowercase DNS name, and a group beside a domain that is a lowercase DNS name or
// under Google's issuer, which cookie identity refuses and iap and header identity refuse whatever
// is beside it. A domain that is no lowercase DNS name is refused itself, and beside its fix to
// unset cookie identity takes the group. The issuer's own refusal is checkSignInSettings'.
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

// checkIAPSignInSettings refuses the sign-in settings IAP identity cannot take. Identity-Aware
// Proxy signs people in, so Dispatch runs no sign-in of its own: the issuer, client ID, client
// secret and group are refused, each by name. DISPATCH_SIGNIN_DOMAIN is required, a lowercase DNS
// name, since it is who may use Dispatch: an account whose assertion's hd is that domain.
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

// checkDomainShape refuses a DISPATCH_SIGNIN_DOMAIN that is not a lowercase DNS name
// (oidc.IsDomainName, the rule the secrets broker holds its Workspace domains to), naming its
// length and never its value.
func checkDomainShape(domain string) error {
	if !oidc.IsDomainName(domain) {
		return oidc.DomainNameRefusal("DISPATCH_SIGNIN_DOMAIN", domain)
	}
	return nil
}

// parseOriginList reads value, the setting name holds (DISPATCH_SERVED_ORIGINS or
// DISPATCH_FORMER_ORIGINS): each comma-separated entry, trimmed, as the origin weborigin.Parse
// returns for it, an absolute http or https URL with no path, user, query or fragment, written as
// a browser writes an origin in its Origin header. A value of nothing but whitespace is unset. It
// refuses an empty entry and any other, naming the entry by its position and echoing no user or
// query, which weborigin.Parse never does; nil for none. Their hosts beside the server's other
// origins are checkServedOrigins'.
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

// parseAddressLists reads DISPATCH_SERVED_ORIGINS and DISPATCH_FORMER_ORIGINS from env, each list
// as parseOriginList reads it, for rebuild-refs (rebuildRefsOrigins); the boot reads each list
// beside the other settings (collectBootFeatures).
func parseAddressLists(env settingValues) (served, former []string, err error) {
	if served, err = parseOriginList("DISPATCH_SERVED_ORIGINS", env.get("DISPATCH_SERVED_ORIGINS")); err != nil {
		return nil, nil, err
	}
	if former, err = parseOriginList("DISPATCH_FORMER_ORIGINS", env.get("DISPATCH_FORMER_ORIGINS")); err != nil {
		return nil, nil, err
	}
	return served, former, nil
}

// checkServedOrigins refuses boot's served and former addresses (DISPATCH_SERVED_ORIGINS and
// DISPATCH_FORMER_ORIGINS, as parseOriginList reads them) beside serverURL, the canonical origin
// (DISPATCH_SERVER_URL, or dispatch.serverUrl in envoy.json), and the origins a broker token's
// proof may name (proofOrigins: serverURL's and DISPATCH_PROOF_ORIGINS'). Every pair is compared
// by host name alone, at any port (weborigin.SameHostName: the name without regard to case, an
// IPv6 literal's brackets or a trailing dot): a browser keeps one host name's cookies for every
// port of it, and a former address is fenced at its host name at every port. It refuses:
//   - either list under dev sign-in (DISPATCH_DEV_SIGNIN=1), whose fence answers 421 to every Host
//     but the canonical origin's (routes' requireHost), so no address of either could be reached;
//   - either list with no canonical origin to be beside;
//   - a served or a former address on the host name of the canonical origin or of an address
//     listed before it, served or former, since each address of Dispatch's must be on a host name
//     of its own;
//   - a former address on the host name of a proof origin, since a former address passes no proof
//     check.
//
// Main checks it once the canonical origin resolves, and rebuild-refs before it opens the database
// (rebuildRefsOrigins). Two empty lists pass.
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
	if problems.has("DISPATCH_SERVER_URL", "XDG_CONFIG_HOME") {
		return
	}
	canonical, err := url.Parse(serverURL)
	if err != nil || canonical.Hostname() == "" {
		for _, name := range set {
			problems.add(name, "conflict", fmt.Errorf("%s: needs DISPATCH_SERVER_URL (or dispatch.serverUrl in envoy.json), the canonical origin each address is beside", name))
		}
		return
	}
	const ownHost = "each address of Dispatch's must be on a host name of its own"
	held := []taken{{canonical, "DISPATCH_SERVER_URL's", ownHost}}
	// The proof origins after the first, which is serverURL's and held already; each is one
	// proofOriginEntries parsed.
	var proofs []taken
	for _, origin := range proofOrigins(serverURL, boot.ProofOrigins)[1:] {
		parsed, _ := url.Parse(origin)
		proofs = append(proofs, taken{parsed, "that of the proof origin " + origin, "a former address passes no proof check"})
	}
	for _, list := range lists {
		former := list.name == "DISPATCH_FORMER_ORIGINS"
		for index, entry := range list.entries {
			// Each entry is one weborigin.Parse returned (parseOriginList), so it parses.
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

// taken is an address of Dispatch's whose host name an entry of a setting may not have: whose
// names it in a refusal, and why says why.
type taken struct {
	origin     *url.URL
	whose, why string
}

// refuseTakenHost refuses origin, entry index (from 0) of the count entries of the setting name,
// when its host name is that of one of held, compared by name alone at any port
// (weborigin.SameHostName), naming the address it shares and why that refuses it; nil when none
// does. checkServedOrigins and checkConversationFrameOrigins both refuse through it, so Dispatch
// compares its own host names one way.
func refuseTakenHost(name string, index, count int, origin *url.URL, held []taken) error {
	for _, other := range held {
		if weborigin.SameHostName(origin, other.origin) {
			return fmt.Errorf("%s entry %d of %d: its host name %s is %s; %s", name, index+1, count, origin.Hostname(), other.whose, other.why)
		}
	}
	return nil
}

// signInRule is who boot's sign-in admits: the members of a Cognito pool's group, or the people of
// a Google Workspace domain, whether Google signs them in to Dispatch or Identity-Aware Proxy signs
// them in to the load balancer in front of it; nil when boot configures neither (header identity,
// dev sign-in, or a cookie server with no DISPATCH_SIGNIN_* setting, which admits nobody at all),
// matching signInFlow.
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

// signInFlow is the sign-in issuer's code flow for boot's DISPATCH_SIGNIN_* settings, asking
// Google for boot's Workspace domain in domain mode; nil when boot configures no sign-in (header
// identity, dev sign-in, or a cookie server with no DISPATCH_SIGNIN_* setting, which signs nobody
// in). It reads nothing: the issuer's discovery document is read when first needed
// (oidc.CodeFlow.Run, which main starts at boot, or the first request), so a sign-in issuer that
// is down at boot delays sign-ins and nothing else. A test of its own pool's answers passes its
// wait arm (oidc.WithWaitArm) in options; main passes none.
func signInFlow(boot bootConfig, options ...oidc.LazyOption) *oidc.CodeFlow {
	return signInFlowOn(boot, clock.Real(), options...)
}

// signInFlowOn is signInFlow with each refresh request's and revocation's bound, oidc.TokenTimeout,
// armed on c (oidc.NewCodeFlowOn). signInFlow uses clock.Real. A test that passes a clocktest.Fake
// must move it to time out a request the pool holds. A wait arm in options (oidc.WithWaitArm)
// replaces every IO bound of the flow with the test's give-up: the discovery read, the key read,
// the code exchange, and each refresh and revocation in c's place.
func signInFlowOn(boot bootConfig, c clock.Clock, options ...oidc.LazyOption) *oidc.CodeFlow {
	if boot.SignInIssuer == "" {
		return nil
	}
	// A zero OIDCDiscoveryRetry, every deployment's, leaves discovery's waits as they are.
	return oidc.NewCodeFlowOn(boot.SignInIssuer, boot.SignInClientID, boot.SignInClientSecret, boot.SignInDomain, c,
		append(oidcDiscoveryRetry(boot), options...)...)
}

// openPeople is the people store main serves boot with over pool, and the keys session cookies are
// signed with (sessionSigningKey): the store seals each refresh token under the current key and
// opens one sealed under any of them, and revokes a token stored in plain text at signIn's pool,
// nil when boot configures none. A revocation the undiscovered issuer cannot take fails that one
// token, which stays for the next repair pass.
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

// requestIdentityFor is how a browser request names its person under boot: a header-identity
// server takes the header's email; an IAP server verifies the assertion Identity-Aware Proxy signs
// for each request, against IAP's key set at boot.IAPKeySetURL, and admits the people of
// DISPATCH_SIGNIN_DOMAIN (signInRule); a cookie server verifies its signed session cookie and, with
// sign-in configured, confirms at least hourly that the person is still in DISPATCH_SIGNIN_GROUP
// or DISPATCH_SIGNIN_DOMAIN (signInRule). A cookie server with no sign-in setting names nobody
// (identity.NoBrowserIdentity): nobody can sign in there, and a cookie minted while sign-in was on
// would otherwise go on naming its person for its thirty days, signed by the deployment's own
// DISPATCH_SIGNING_KEY and confirmed by nobody. Dev sign-in has no issuer either and keeps its
// cookie: it mints that cookie itself. That case is read from boot, which says what the
// deployment configured, and not from signIn. The cookie identity reads browser principals from
// people where it keeps them (auth.PrincipalStore: peoplestore.PgPeopleStore does), so a verified
// sign-in's principal cookie names its principal (identity.CookieIdentity.Principal). Each
// identity, and the cookie identity's membership, keeps and drops its entries in cache, the
// process's one identity cache, which main gives the router too, so the API's personal tokens,
// its sign-out and its sign-in callback share it.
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
	}
	return cookieIdentity
}
