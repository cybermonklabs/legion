//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7347,dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/envconf dispatch://INFRA-7347,dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347,dispatch://INFRA-7349
package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/statetoken"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/principal"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/weborigin"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/pgdsn"
)

func collectBootCore(env settingValues, problems *settingProblems) bootConfig {
	boot := bootConfig{
		DatabaseURL:           strings.TrimSpace(env.get("DATABASE_URL")),
		ProjectOwnerFallback:  strings.TrimSpace(env.get("DISPATCH_PROJECT_OWNER_FALLBACK")),
		NewIssueLabel:         strings.TrimSpace(env.get("DISPATCH_NEW_ISSUE_LABEL")),
		NewIssueSession:       strings.TrimSpace(env.get("DISPATCH_NEW_ISSUE_SESSION")),
		SpecRoots:             specRootsSetting(env),
		GitHubAPIBase:         strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE")),
		SignInIssuer:          strings.TrimSpace(env.get("DISPATCH_SIGNIN_ISSUER")),
		SignInClientID:        strings.TrimSpace(env.get("DISPATCH_SIGNIN_CLIENT_ID")),
		SignInClientSecret:    strings.TrimSpace(env.get("DISPATCH_SIGNIN_CLIENT_SECRET")),
		SignInGroup:           strings.TrimSpace(env.get("DISPATCH_SIGNIN_GROUP")),
		SignInDomain:          strings.TrimSpace(env.get("DISPATCH_SIGNIN_DOMAIN")),
		NATSDisabled:          env.get("DISPATCH_NATS_DISABLED") == "1",
		TestHooksEnabled:      env.get("DISPATCH_TEST_HOOKS") == "1",
		WebDist:               env.get("DISPATCH_WEB_DIST"),
		FileStoreBucket:       strings.TrimSpace(env.get("DISPATCH_FILE_STORE_BUCKET")),
		LargeFileStorage:      strings.TrimSpace(env.get(largeFileStorageVariable)),
		DevSignInSharedKey:    env.get("DISPATCH_DEV_SIGNIN_SHARED_KEY"),
		InsecureCookie:        env.get("DISPATCH_INSECURE_COOKIE") != "",
		EnvoyToken:            env.get("ENVOY_TOKEN"),
		EnvoyAccountTokenFile: strings.TrimSpace(env.get("ENVOY_ACCOUNT_TOKEN_FILE")),
		EnvoyGoogleAudience:   strings.TrimSpace(env.get("ENVOY_ACCOUNT_GOOGLE_AUDIENCE")),
		LegionStateTokenDir:   strings.TrimSpace(env.get(legion.StateTokenDirVariable)),
	}
	if boot.DatabaseURL == "" {
		problems.add("DATABASE_URL", "required", errors.New("DATABASE_URL required"))
	} else {
		// Check the DSN before the dev sign-in fence parses it (loopbackDatabase).
		problems.invalid("DATABASE_URL", pgdsn.Refusal(store.DSNSetting, boot.DatabaseURL))
	}
	if boot.GitHubAPIBase != "" {
		problems.invalid("DISPATCH_GITHUB_API_BASE", gitHubAPIBaseRefusal(boot.GitHubAPIBase))
	}
	if fallback := boot.ProjectOwnerFallback; fallback != "" {
		if err := principal.CheckPersonLogin(fallback); err != nil {
			problems.invalid("DISPATCH_PROJECT_OWNER_FALLBACK", fmt.Errorf("DISPATCH_PROJECT_OWNER_FALLBACK must be a lowercase email, the one a full member signed in with; got a value of %d characters", len(fallback)))
		}
	}
	var err error
	boot.Admins, err = adminsSetting(env)
	problems.invalid("DISPATCH_ADMINS", err)
	if boot.EnvoyAccountTokenFile != "" && boot.EnvoyGoogleAudience != "" {
		err := errors.New("ENVOY_ACCOUNT_TOKEN_FILE and ENVOY_ACCOUNT_GOOGLE_AUDIENCE each name Dispatch's identity at the Envoy listener; set one of them")
		problems.group("conflict", err, "ENVOY_ACCOUNT_TOKEN_FILE", "ENVOY_ACCOUNT_GOOGLE_AUDIENCE")
	}
	problems.invalid(largeFileStorageVariable, largeFileStorageRefusal(boot.LargeFileStorage))
	boot.GitHubLink = readGitHubLink(env, problems)
	if agentTokens := env.get("DISPATCH_AGENT_TOKEN"); strings.TrimSpace(agentTokens) != "" {
		if boot.AgentTokens, err = auth.ParseSharedAgentTokens(agentTokens); err != nil {
			problems.invalid("DISPATCH_AGENT_TOKEN", fmt.Errorf("DISPATCH_AGENT_TOKEN %w", err))
		}
	}
	if boot.LegionStateTokenURLs, err = statetoken.Parse(env.get(statetoken.URLsVariable)); err != nil {
		problems.invalid(statetoken.URLsVariable, err)
	}
	if setting := env.get("DISPATCH_SIGNING_KEY"); strings.TrimSpace(setting) != "" {
		if boot.SigningKey, err = auth.ParseSigningKeys(setting); err != nil {
			problems.invalid("DISPATCH_SIGNING_KEY", fmt.Errorf("DISPATCH_SIGNING_KEY %w", err))
		}
	}
	if problems.stop() {
		return boot
	}
	boot.ListenAddr, boot.ListenSocket = resolveListen(env, problems)
	boot.PprofAddr, err = pprofAddress(env)
	problems.invalid("DISPATCH_PPROF_PORT", err)
	boot.MaxLiveRooms, err = positiveSetting(env, "DISPATCH_MAX_LIVE_ROOMS")
	problems.invalid("DISPATCH_MAX_LIVE_ROOMS", err)
	boot.MaxDocConnections, err = positiveSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS")
	problems.invalid("DISPATCH_MAX_DOC_CONNECTIONS", err)
	boot.NATSReplicas, err = bus.ParseNATSReplicas(env.get(bus.ReplicasEnvVar))
	problems.invalid(bus.ReplicasEnvVar, err)
	if problems.stop() {
		return boot
	}
	boot.RoleHolderWindows = roleHolderWindows(env, problems)
	boot.APIV1End, err = apiV1End(env)
	problems.invalid("DISPATCH_API_V1_END", err)
	boot.SearchFillOff, err = fillOff(env, "DISPATCH_SEARCH_FILL")
	problems.invalid("DISPATCH_SEARCH_FILL", err)
	boot.TextTreeFillOff, err = fillOff(env, "DISPATCH_TEXT_TREE_FILL")
	problems.invalid("DISPATCH_TEXT_TREE_FILL", err)
	boot.SearchHedgeAfter, err = searchHedgeAfter(env)
	problems.invalid("DISPATCH_SEARCH_HEDGE_AFTER", err)
	boot.MeaningVectorArms, err = meaningVectorArms(env)
	problems.invalid("DISPATCH_MEANING_VECTOR_ARMS", err)
	if boot.MeaningVectorArms && boot.SearchHedgeAfter > 0 {
		problems.group("conflict", errHedgeBesideTheArms, "DISPATCH_SEARCH_HEDGE_AFTER", "DISPATCH_MEANING_VECTOR_ARMS")
	}
	boot.MeaningVectorsFillPacing = meaningVectorsFillPacing(env, problems)
	boot.MeaningGraphBuild = meaningGraphBuildBudget(env, problems)
	boot.MeaningVectorPrewarm = meaningVectorPrewarm(env, problems)
	return boot
}

// largeFileStorageMaxBytes bounds DISPATCH_LARGE_FILE_STORAGE, so the refusal that ends with it
// stays one line of about 300 bytes.
const largeFileStorageMaxBytes = 200

// largeFileStorageRefusal is why value, DISPATCH_LARGE_FILE_STORAGE trimmed, refuses the boot, or
// nil: one that is not UTF-8, one that holds a control character (a line break, a terminal escape,
// NUL), or one longer than largeFileStorageMaxBytes, any of which the refusal of an upload would
// carry into every answer, and the CLI print to the agent's terminal as written. The refusal names
// the setting and the length, never the value.
func largeFileStorageRefusal(value string) error {
	switch {
	case !utf8.ValidString(value):
		return fmt.Errorf("%s is not UTF-8 text", largeFileStorageVariable)
	case strings.IndexFunc(value, unicode.IsControl) >= 0:
		return fmt.Errorf("%s holds a control character; it must be one line of text with none", largeFileStorageVariable)
	case len(value) > largeFileStorageMaxBytes:
		return fmt.Errorf("%s holds %d bytes; it may hold at most %d", largeFileStorageVariable, len(value), largeFileStorageMaxBytes)
	}
	return nil
}

// credentialURLRefusal is why raw, the value of the setting named setting, is refused as a URL
// that can carry a credential, or nil: one with a user name or a password, an "@" after its host
// (natsurl.UserinfoPastHost: where a credential holding a "/", "?" or "#" written as the user
// lands), a query or a fragment, each named by the setting alone, as the daemon refuses them in
// agent_secrets.url. what names the URL the setting holds, which has none of them. A value that
// does not parse is nil here: the caller's shape check names it through redact.URL. Dispatch
// builds every request to such a URL on it, and net/http masks a password but not a user name or
// a query in the errors it returns, which reach Dispatch's log and, from the Envoy listener's
// client, its API's answers.
func credentialURLRefusal(setting, what, raw string) error {
	parsed, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil
	case parsed.User != nil:
		return fmt.Errorf("%s cannot be read: it holds a user name or a password, which %s has none of", setting, what)
	case natsurl.UserinfoPastHost(parsed):
		return errors.New(setting + " cannot be read: " + natsurl.UserinfoPastHostReason)
	case parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" || strings.Contains(raw, "#"):
		return fmt.Errorf("%s cannot be read: it holds a query or a fragment, which %s has none of", setting, what)
	}
	return nil
}

// agentSecretsURLRefusal is why raw, DISPATCH_AGENT_SECRETS_URL's value, is no broker URL, or nil:
// one credentialURLRefusal refuses, and one that is no absolute http(s) URL with no path, named
// through redact.URL. Dispatch's introspection and its broker client build every request on it.
func agentSecretsURLRefusal(raw string) error {
	if err := credentialURLRefusal("DISPATCH_AGENT_SECRETS_URL", "the broker's URL", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Path != "" {
		return fmt.Errorf("DISPATCH_AGENT_SECRETS_URL=%q (expected an absolute http(s) URL with no path)", redact.URL(raw))
	}
	return nil
}

// gitHubAPIBaseRefusal is why raw, DISPATCH_GITHUB_API_BASE's value, is refused, or nil: one
// credentialURLRefusal refuses, and one that is no absolute http(s) URL with a host, named through
// redact.URL, as ENVOY_URL's shape refusal is. credentialURLRefusal reads only a value net/url
// parses as a URL with an authority, so the shape check refuses what it cannot read: a value that
// does not parse (an unencoded "%" or a space in its password), and one with no "//" after its
// scheme (`ghuser:<token>@ghe.example/api/v3`, read as the scheme `ghuser` and an opaque rest). The
// GitHub App client builds every request on the base and names the request's URL in its own
// words on a failed call (githubapp's `<method> <target>: …`), password and all, which reaches
// the 502 of the App installation route, a CI check's detail and the GitHub read record /healthz
// serves. The server and redeliver-webhooks each read it. A base with a path (GitHub Enterprise's
// `/api/v3`) loads.
func gitHubAPIBaseRefusal(raw string) error {
	if err := credentialURLRefusal("DISPATCH_GITHUB_API_BASE", "the GitHub API's base URL", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("DISPATCH_GITHUB_API_BASE=%q (expected an absolute http(s) URL with a host)", redact.URL(raw))
	}
	return nil
}

// defaultGitHubWebOrigin is GitHub's own web origin, where a link start sends a browser unless
// DISPATCH_GITHUB_WEB_ORIGIN names another.
const defaultGitHubWebOrigin = "https://github.com"

// readGitHubLink is how the boot takes the GitHub account link's settings (routes.GitHubLink): the
// App's client id, DISPATCH_APP_CLIENT_ID trimmed, the one the App's JWT names; its OAuth client
// secret, DISPATCH_GITHUB_LINK_CLIENT_SECRET trimmed; the GitHub web origin,
// DISPATCH_GITHUB_WEB_ORIGIN as weborigin.Parse writes it, GitHub's own when unset or blank; and
// the one callback the App registers, DISPATCH_GITHUB_LINK_CALLBACK_URL trimmed, empty when
// unset. A web origin that is no origin, and a callback that is no absolute http(s) URL or that
// holds a user, a query or a fragment, are each a problem under its own setting, so config check
// names both and the start refuses, naming the setting and never quoting a credential the value
// could hold. The client secret is never quoted.
func readGitHubLink(env settingValues, problems *settingProblems) routes.GitHubLink {
	link := routes.GitHubLink{
		ClientID:     strings.TrimSpace(env.get("DISPATCH_APP_CLIENT_ID")),
		ClientSecret: strings.TrimSpace(env.get("DISPATCH_GITHUB_LINK_CLIENT_SECRET")),
		WebOrigin:    defaultGitHubWebOrigin,
		CallbackURL:  strings.TrimSpace(env.get("DISPATCH_GITHUB_LINK_CALLBACK_URL")),
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_GITHUB_WEB_ORIGIN")); raw != "" {
		if origin, err := weborigin.Parse(raw); err != nil {
			problems.invalid("DISPATCH_GITHUB_WEB_ORIGIN", fmt.Errorf("DISPATCH_GITHUB_WEB_ORIGIN: %w", err))
		} else {
			link.WebOrigin = origin.String()
		}
	}
	if link.CallbackURL != "" {
		if err := gitHubLinkCallbackRefusal(link.CallbackURL); err != nil {
			problems.invalid("DISPATCH_GITHUB_LINK_CALLBACK_URL", err)
			link.CallbackURL = ""
		}
	}
	return link
}

// gitHubLinkCallbackRefusal is why raw, DISPATCH_GITHUB_LINK_CALLBACK_URL's value, is refused, or
// nil: one credentialURLRefusal refuses, and one that is no absolute http(s) URL with a host,
// named through redact.URL.
func gitHubLinkCallbackRefusal(raw string) error {
	const setting = "DISPATCH_GITHUB_LINK_CALLBACK_URL"
	if err := credentialURLRefusal(setting, "the GitHub App's callback", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("%s=%q (expected an absolute http(s) URL, the callback the GitHub App registers)", setting, redact.URL(raw))
	}
	return nil
}

// adminsSetting reads DISPATCH_ADMINS, a comma-separated list of lowercase emails, each trimmed
// and named once; unset or empty, it names nobody. An entry that is no person's email as Dispatch
// stores one refuses startup, naming the entry's place and never its text, which can be an email.
func adminsSetting(env settingValues) ([]string, error) {
	var admins []string
	for i, entry := range strings.Split(env.get("DISPATCH_ADMINS"), ",") {
		email := strings.TrimSpace(entry)
		if email == "" {
			continue
		}
		if err := principal.CheckPersonLogin(email); err != nil {
			return nil, fmt.Errorf("DISPATCH_ADMINS must be a comma-separated list of lowercase emails; entry %d is not one", i+1)
		}
		if !slices.Contains(admins, email) {
			admins = append(admins, email)
		}
	}
	return admins, nil
}

// parsePort reads the port a setting names: decimal digits alone, 1-65535. The error names the
// setting, so a refusal says which variable to fix.
func parsePort(name, raw string) (int, error) {
	port, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid %s %q: want a port number 1-65535", name, raw)
	}
	return port, nil
}

// positiveSetting reads the positive whole number the setting name holds: decimal digits alone,
// at least 1, with whitespace at either end ignored; unset or empty, it is 0. The error names the
// setting and the value, so a refusal says which variable to fix.
func positiveSetting(env settingValues, name string) (int, error) {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || value < 1 {
		return 0, fmt.Errorf("%s=%q (expected a positive integer)", name, raw)
	}
	return value, nil
}

// apiV1End reads DISPATCH_API_V1_END, the instant /api/v1 ends, as time.RFC3339 parses it once
// whitespace at either end is trimmed (envoy-infra's gcp:Dispatch parses its apiV1End input the
// same way but untrimmed, so it refuses a value with such whitespace before it renders the
// variable); unset or empty, it is the zero time, no end. A value it cannot read refuses startup,
// since serving on would keep /api/v1 past the end the deployment set.
func apiV1End(env settingValues) (time.Time, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_API_V1_END"))
	if raw == "" {
		return time.Time{}, nil
	}
	end, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("DISPATCH_API_V1_END=%q is not an RFC 3339 time, such as 2027-01-01T00:00:00Z; leave it unset for no end of /api/v1", raw)
	}
	return end, nil
}

// fillOff reads a background fill's switch once at boot, the setting name: DISPATCH_SEARCH_FILL for
// the keyword fill, DISPATCH_TEXT_TREE_FILL for the display tree fill. On or unset starts the fill
// at its saved cursor. Off takes no hold and starts no writer; boot logs the fill's deferred line
// (searchFillDeferredLine with searchFillTableRows, or textTreeFillDeferredLine). Any other value
// refuses boot, naming the variable. Present-time search does not read the keyword fill's tables.
// Search at a cut uses Store.TextVersionsAt and requires the fill to reach the cut (api.search).
func fillOff(env settingValues, name string) (bool, error) {
	switch value := env.get(name); value {
	case "", "on":
		return false, nil
	case "off":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%q (expected on or off)", name, value)
	}
}

// meaningVectorArms reads DISPATCH_MEANING_VECTOR_ARMS, whether a search of the present runs the
// document and comment meaning arms over meaning_vectors (api.Deps.MeaningVectors). off, or unset,
// runs none; on runs them. The prewarm runs either way. Any other value refuses the boot,
// naming the variable. It turns the read side alone on or off: the copies, the hides' deletes and
// wants, the repair and the stale-copy sweep run either way, so a partition is current when the
// arms are turned on.
func meaningVectorArms(env settingValues) (bool, error) {
	switch value := env.get("DISPATCH_MEANING_VECTOR_ARMS"); value {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, fmt.Errorf("DISPATCH_MEANING_VECTOR_ARMS=%q (expected on or off)", value)
	}
}

// errHedgeBesideTheArms refuses the boot of a process that sets both DISPATCH_SEARCH_HEDGE_AFTER
// and DISPATCH_MEANING_VECTOR_ARMS=on. With the arms on, a search of the present runs its vector
// arms on a second connection beside its keyword read (api's search_meaning_vectors_parallel.go),
// and the hedge starts a keyword read of its own on a third, which repeats the one the meaning
// transaction already runs: one search would hold three of the pool's connections. Production sets
// no hedge.
var errHedgeBesideTheArms = errors.New("DISPATCH_SEARCH_HEDGE_AFTER and DISPATCH_MEANING_VECTOR_ARMS=on are both set: with the arms on, a search already runs its keyword read beside its vector arms on a second connection, and the hedge would repeat that read on a third; unset DISPATCH_SEARCH_HEDGE_AFTER or set DISPATCH_MEANING_VECTOR_ARMS=off")

// searchHedgeAfter reads DISPATCH_SEARCH_HEDGE_AFTER, a Go duration with whitespace at either end
// ignored: how long a search of the present lets its meaning statement run before it starts its
// keyword statement beside it. Unset or empty, it is 0, no hedge, and search runs the meaning
// statement under its whole bound and then one keyword read of 1 s, the fallback after the
// bound. A value that is not a positive duration below api.SearchStatementBound refuses the
// boot, naming the variable: a hedge at or past the bound would leave the keyword statement no
// time inside it.
func searchHedgeAfter(env settingValues) (time.Duration, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_SEARCH_HEDGE_AFTER"))
	if raw == "" {
		return 0, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 || value >= api.SearchStatementBound {
		return 0, fmt.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q (expected a positive Go duration below %s, the bound on a search statement, such as 9s; leave it unset for no hedge)", raw, api.SearchStatementBound)
	}
	return value, nil
}

// roleHolderWindows are the session windows Dispatch judges a role route's holder by, read
// through the helper the listener reads its own with (envconf.SessionWindows): the listener's
// two settings, their compiled defaults, a warning and the default for a value no duration can
// be read from, and a refusal to start for one that is not positive. It hands the helper the
// settings table's own lookup, so Dispatch still reads its environment in one place
// (settings.go, TestNoReaderBypassesTheSettingsTable).
//
// Both processes judge the same holder, so both carry the same values. Dispatch left to the
// compiled windows calls a holder gone whose horizon the deployment raised, counts its role
// route reached and marks the event published with nothing sent (forwardOf), while the
// listener, carrying the raise, still calls that holder unresponsive and keeps its claim: the
// event reaches it never (dispatch://INFRA-392).
func roleHolderWindows(env settingValues, problems *settingProblems) roles.Windows {
	lookup := env.lookup
	live, horizon, err := envconf.SessionWindows(problems.logger, lookup)
	if err != nil && strings.HasPrefix(err.Error(), "invalid ENVOY_SESSION_LIVE_WINDOW ") {
		const name = "ENVOY_SESSION_LIVE_WINDOW"
		problems.invalid(name, err)
		live, horizon, err = envconf.SessionWindows(problems.logger, func(key string) (string, bool) {
			if key == name {
				return "", false
			}
			return lookup(key)
		})
	}
	problems.invalid("ENVOY_SESSION_GONE_HORIZON", err)
	return roles.Windows{Live: live, Horizon: horizon}
}

// resolveListen says where the server serves. With DISPATCH_LISTEN_FD it is the inherited socket
// that names, at the socket's own address, and DISPATCH_LISTEN_HOST and DISPATCH_PORT, each only
// when set, must name that address: no default stands in for one that is unset. An empty value
// reads as unset: without the socket an empty one is its default, and the listener reads an empty
// ENVOY_LISTEN_HOST or PORT as unset too. Without DISPATCH_LISTEN_FD, it is the address
// listenAddress builds, for main to bind. It only inspects the socket; main adopts it, so nothing a
// caller of resolveBootConfig gets owns a descriptor.
func resolveListen(env settingValues, problems *settingProblems) (string, *listenfd.Socket) {
	descriptor, set := env.lookup("DISPATCH_LISTEN_FD")
	if !set {
		address, err := listenAddress(env)
		problems.invalid("DISPATCH_PORT", err)
		return address, nil
	}
	socket, err := listenfd.Inspect("DISPATCH_LISTEN_FD", descriptor)
	if err != nil {
		problems.invalid("DISPATCH_LISTEN_FD", err)
		// Every fix of the descriptor refuses a port listenAddress refuses: unset, the address is
		// listenAddress's, and a socket takes only a port number equal to its own
		// (listenfd.Socket.CheckAgainst), which no such port is.
		_, err = listenAddress(env)
		problems.invalid("DISPATCH_PORT", err)
		return "", nil
	}
	setting := func(name string) listenfd.Setting {
		value := strings.TrimSpace(env.get(name))
		return listenfd.Setting{Name: name, Value: value, Set: value != ""}
	}
	if err := socket.CheckAgainst(setting("DISPATCH_LISTEN_HOST"), setting("DISPATCH_PORT")); err != nil {
		// Keep the joined error for serving boot, while reporting each mismatched setting.
		joined, ok := err.(interface{ Unwrap() []error })
		if !ok {
			problems.add("DISPATCH_LISTEN_FD", "conflict", err)
			return "", nil
		}
		for _, refusal := range joined.Unwrap() {
			name := "DISPATCH_PORT"
			if strings.HasPrefix(refusal.Error(), "DISPATCH_LISTEN_HOST") {
				name = "DISPATCH_LISTEN_HOST"
			}
			problems.add(name, "conflict", err)
		}
		return "", nil
	}
	return socket.Addr().String(), &socket
}

// listenMayBeLoopback says whether some fix of the listen settings leaves the server on a loopback
// address, given listenAddr, resolveListen's address, which is "" where it refused one of them.
// With DISPATCH_LISTEN_FD the server listens on the socket's address: a fix of a refused
// descriptor may name a socket on any address, since the rule that DISPATCH_LISTEN_HOST match the
// socket narrows no fix of the descriptor, and beside a socket that was read, no fix of a host or
// port that does not match it moves the address. Without one, a fix of DISPATCH_PORT keeps
// DISPATCH_LISTEN_HOST's host, which alone says whether the address is loopback.
func listenMayBeLoopback(env settingValues, listenAddr string) bool {
	if listenAddr != "" {
		return routes.LoopbackHostPort(listenAddr)
	}
	if descriptor, set := env.lookup("DISPATCH_LISTEN_FD"); set {
		socket, err := listenfd.Inspect("DISPATCH_LISTEN_FD", descriptor)
		return err != nil || routes.LoopbackHostPort(socket.Addr().String())
	}
	host := strings.TrimSpace(env.get("DISPATCH_LISTEN_HOST"))
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return routes.LoopbackIP(host)
}

// listenAddress builds the listen address from DISPATCH_LISTEN_HOST and DISPATCH_PORT
// (defaultListenPort when unset). An empty host binds every interface (the containerized
// production default); local compose deployments set 127.0.0.1. An IPv6 host may be written with
// or without brackets: one pair comes off here and JoinHostPort puts it back.
func listenAddress(env settingValues) (string, error) {
	host := strings.TrimSpace(env.get("DISPATCH_LISTEN_HOST"))
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	port := strings.TrimSpace(env.get("DISPATCH_PORT"))
	if port == "" {
		port = defaultListenPort
	} else if _, err := parsePort("DISPATCH_PORT", port); err != nil {
		return "", err
	}
	return net.JoinHostPort(host, port), nil
}

// meaningVectorsFillPacing reads the background meaning vector fill's pacing:
// DISPATCH_MEANING_FILL_DUTY and DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND, each
// api.DefaultMeaningVectorsPacing's value when unset or blank. A value it cannot read is a problem
// under its own setting, so config check names each setting that is wrong.
func meaningVectorsFillPacing(env settingValues, problems *settingProblems) api.MeaningVectorsPacing {
	pacing := api.DefaultMeaningVectorsPacing
	if raw := strings.TrimSpace(env.get("DISPATCH_MEANING_FILL_DUTY")); raw != "" {
		duty, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(duty >= api.MeaningVectorsMinDuty && duty <= 1) {
			problems.invalid("DISPATCH_MEANING_FILL_DUTY", fmt.Errorf("DISPATCH_MEANING_FILL_DUTY=%q (expected a number from 0.001 to 1, such as 0.25)", raw))
		} else {
			pacing.Duty = duty
		}
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND")); raw != "" {
		rate, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || rate <= 0 {
			problems.invalid("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", fmt.Errorf("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND=%q (expected a positive whole number of bytes, such as 2097152)", raw))
		} else {
			pacing.WALBytesPerSecond = rate
		}
	}
	return pacing
}

// meaningGraphBuildBudget reads the meaning graph builds' budget: DISPATCH_MEANING_GRAPH_BUILD_MEMORY
// (indexupkeep.ParseMemory, at least store.MinGraphBuildMemory, and held to what
// indexupkeep.ValidateBuildMemory takes at the workers), DISPATCH_MEANING_GRAPH_BUILD_CPUS (at least
// 1 + the workers) and DISPATCH_MEANING_GRAPH_BUILD_WORKERS (0 to 8), each its default where unset
// or blank: 1GB, 1 and 0, one serial build at a time. A value any of them refuses is a problem of its
// setting. Beside refused workers the others are held to what no worker count refuses, since a fix
// of the workers can be none.
func meaningGraphBuildBudget(env settingValues, problems *settingProblems) store.GraphBuildBudget {
	budget := store.GraphBuildBudget{MemoryBytes: store.DefaultGraphBuildMemory, CPUs: 1}
	if raw := strings.TrimSpace(env.get("DISPATCH_MEANING_GRAPH_BUILD_WORKERS")); raw != "" {
		if workers, err := strconv.Atoi(raw); err != nil || workers < 0 || workers > maxGraphBuildWorkers {
			problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_WORKERS", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_WORKERS=%q (expected a whole number from 0 to %d)", raw, maxGraphBuildWorkers))
		} else {
			budget.Workers = workers
		}
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_MEANING_GRAPH_BUILD_CPUS")); raw != "" {
		if cpus, err := strconv.Atoi(raw); err != nil || cpus < 1 {
			problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_CPUS", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_CPUS=%q (expected a whole number of at least 1)", raw))
			budget.CPUs = 1 + budget.Workers
		} else {
			budget.CPUs = cpus
		}
	}
	if budget.CPUs < 1+budget.Workers {
		problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_CPUS", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_CPUS=%d is under 1 + DISPATCH_MEANING_GRAPH_BUILD_WORKERS=%d: each build counts one CPU and one for each worker", budget.CPUs, budget.Workers))
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_MEANING_GRAPH_BUILD_MEMORY")); raw != "" {
		memory, err := indexupkeep.ParseMemory(raw)
		switch {
		case err != nil:
			problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_MEMORY", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_MEMORY: %w", err))
		case memory < store.MinGraphBuildMemory:
			problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_MEMORY", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_MEMORY=%q (expected at least 64MB, the least a graph build gets)", raw))
		default:
			if err := indexupkeep.ValidateBuildMemory(memory, budget.Workers); err != nil {
				problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_MEMORY", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_MEMORY=%q: %w", raw, err))
			} else {
				budget.MemoryBytes = memory
			}
		}
	}
	return budget
}

// maxGraphBuildWorkers is the most parallel workers a graph build takes, as pgmigrate.BuildSettings
// takes them.
const maxGraphBuildWorkers = 8
