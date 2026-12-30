//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7486
//envoyboundary:allow import github.com/sjawhar/envoy/internal/envconf dispatch://INFRA-7180
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7180
package main

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/statetoken"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/principal"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/weborigin"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/pgdsn"
)

func collectBootCore(env settingValues, problems *settingProblems) bootConfig {
	refuseTestSettings(env, problems)
	if problems.stop() {
		return bootConfig{}
	}
	for _, name := range blankFileSettings(env) {
		problems.add(name, "empty", blankFileSetting(name))
	}
	if problems.stop() {
		return bootConfig{}
	}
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
	finalLog, err := finalMetricsLog(env)
	problems.invalid("DISPATCH_FINAL_METRICS_LOG", err)
	boot.FinalMetricsLog = finalLog
	set, err := dispatchroles.Parse(env.get("DISPATCH_ROLES"))
	if err != nil {
		problems.invalid("DISPATCH_ROLES", fmt.Errorf("DISPATCH_ROLES: %w", err))
	}
	boot.Roles = set
	boot.PoolSizes = collectPoolSizes(env, problems)
	var perProcess int
	if err == nil {
		perProcess = poolDemand(boot.Roles, boot.PoolSizes, problems)
	}
	if boot.DatabaseURL == "" {
		problems.add("DATABASE_URL", "required", errors.New("DATABASE_URL required"))
	} else {
		problems.invalid("DATABASE_URL", pgdsn.Refusal(store.DSNSetting, boot.DatabaseURL))
	}
	boot.ConnectionBudget = collectConnectionBudget(env, perProcess, problems)
	if boot.GitHubAPIBase != "" {
		problems.invalid("DISPATCH_GITHUB_API_BASE", gitHubAPIBaseRefusal(boot.GitHubAPIBase))
	}
	if fallback := boot.ProjectOwnerFallback; fallback != "" {
		if err := principal.CheckPersonLogin(fallback); err != nil {
			problems.invalid("DISPATCH_PROJECT_OWNER_FALLBACK", fmt.Errorf("DISPATCH_PROJECT_OWNER_FALLBACK must be a lowercase email, the one a full member signed in with; got a value of %d characters", len(fallback)))
		}
	}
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
	maxLiveRooms, _, err := integerSetting(env, "DISPATCH_MAX_LIVE_ROOMS")
	boot.MaxLiveRooms = int(maxLiveRooms)
	problems.invalid("DISPATCH_MAX_LIVE_ROOMS", err)
	maxDocConnections, _, err := integerSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS")
	boot.MaxDocConnections = int(maxDocConnections)
	problems.invalid("DISPATCH_MAX_DOC_CONNECTIONS", err)
	boot.OutboxLaneWindow, err = outboxLaneWindow(env)
	problems.invalid(outboxLaneWindowSetting, err)
	if !boot.NATSDisabled {
		boot.NATSCredential, err = resolveNATSCredential(env)
		problems.file(err)
	}
	boot.NATSReplicas, err = natsReplicas(env)
	problems.invalid(bus.ReplicasEnvVar, err)
	boot.MachineID = strings.TrimSpace(env.get(machineIDSetting))
	if !boot.NATSDisabled && boot.MachineID != "" && !natsgrant.DispatchMachineID(boot.MachineID) {
		problems.invalid(machineIDSetting, errors.New(machineIDSetting+" holds a wildcard, a space, a percent sign, a double quote, a character that does not print or a byte that is not UTF-8, or makes a durable name over NATS's 255-byte limit, "+
			"so it names no machine a NATS grant is built for, or spells an outbox inbox that collides with another machine or whose refusal by the server the outbox could not read"))
	}
	_, err = bus.ParseStreamsOperatorMade(env.get(bus.StreamsOperatorMadeEnvVar))
	problems.invalid(bus.StreamsOperatorMadeEnvVar, err)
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
	boot.VersionPassOff, err = fillOff(env, "DISPATCH_VERSION_PASS")
	problems.invalid("DISPATCH_VERSION_PASS", err)
	pauseBackends, _, err := integerSetting(env, "DISPATCH_TEXT_FILL_PAUSE_BACKENDS")
	problems.invalid("DISPATCH_TEXT_FILL_PAUSE_BACKENDS", err)
	boot.TextFillPauseBackends = cmp.Or(int(pauseBackends), textversions.DefaultPauseBackends)
	boot.SearchHedgeAfter, err = searchHedgeAfter(env)
	problems.invalid("DISPATCH_SEARCH_HEDGE_AFTER", err)
	boot.MeaningVectorArms, err = meaningVectorArms(env)
	problems.invalid("DISPATCH_MEANING_VECTOR_ARMS", err)
	if boot.MeaningVectorArms && boot.SearchHedgeAfter > 0 {
		problems.group("conflict", errHedgeBesideTheArms, "DISPATCH_SEARCH_HEDGE_AFTER", "DISPATCH_MEANING_VECTOR_ARMS")
	}
	slots, _, err := integerSetting(env, meaningSlotsSetting)
	problems.invalid(meaningSlotsSetting, err)
	boot.MeaningSlots = int(slots)
	checkMeaningSlotConnections(boot, problems)
	boot.IssueStreamBound, err = issueStreamBound(env)
	problems.invalid("DISPATCH_ISSUE_STREAM_BOUND", err)
	boot.SearchAddedIssues, err = settingOn(env, "DISPATCH_SEARCH_ADDED_ISSUES")
	problems.invalid("DISPATCH_SEARCH_ADDED_ISSUES", err)
	boot.MeaningVectorsFillPacing = meaningVectorsFillPacing(env, problems)
	boot.MeaningGraphBuild = meaningGraphBuildBudget(env, problems)
	boot.MeaningVectorPrewarm = meaningVectorPrewarm(env, problems)
	boot.SearchCoverageWindow = searchCoverageWindow(env, problems)
	return boot
}

const largeFileStorageMaxBytes = 200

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

func agentSecretsURLRefusal(raw string) error {
	if err := credentialURLRefusal("DISPATCH_AGENT_SECRETS_URL", "the broker's URL", raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Path != "" {
		return fmt.Errorf("DISPATCH_AGENT_SECRETS_URL=%q (expected an absolute http(s) URL with no path)", redact.URL(raw))
	}
	if cipherclient.ProxiedLocalhost(raw) {
		return fmt.Errorf("DISPATCH_AGENT_SECRETS_URL %w", cipherclient.ErrProxiedLocalhost)
	}
	return nil
}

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

const defaultGitHubWebOrigin = "https://github.com"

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

var errHedgeBesideTheArms = errors.New("DISPATCH_SEARCH_HEDGE_AFTER and DISPATCH_MEANING_VECTOR_ARMS=on are both set: with the arms on, a search already runs its keyword read beside its vector arms on a second connection, and the hedge would repeat that read on a third; unset DISPATCH_SEARCH_HEDGE_AFTER or set DISPATCH_MEANING_VECTOR_ARMS=off")

func settingOn(env settingValues, name string) (bool, error) {
	switch value := env.get(name); value {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%q (expected on or off)", name, value)
	}
}

func searchHedgeAfter(env settingValues) (time.Duration, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_SEARCH_HEDGE_AFTER"))
	if raw == "" {
		return 0, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 || value >= core.SearchStatementBound {
		return 0, fmt.Errorf("DISPATCH_SEARCH_HEDGE_AFTER=%q (expected a positive Go duration below %s, the bound on a search statement, such as 9s; leave it unset for no hedge)", raw, core.SearchStatementBound)
	}
	return value, nil
}

func issueStreamBound(env settingValues) (time.Duration, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_ISSUE_STREAM_BOUND"))
	if raw == "" {
		return 0, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("DISPATCH_ISSUE_STREAM_BOUND=%q (expected a positive Go duration, such as 130s; leave it unset for the default %s)", raw, api.DefaultIssueStreamBound)
	}
	return value, nil
}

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

var natsReplicasRule = &integerRule{Min: 1, Max: bus.MaxReplicas, Expected: fmt.Sprintf("a whole number of copies from 1 to %d", bus.MaxReplicas)}

func natsReplicas(env settingValues) (int, error) {
	replicas, set, err := integerSetting(env, bus.ReplicasEnvVar)
	switch {
	case err != nil:
		return 0, err
	case !set:
		return 1, nil
	}
	return int(replicas), nil
}

func blankNATSCredential(env settingValues) error {
	for _, name := range []string{natscred.NkeySeedFileEnvVar, natscred.NkeySeedEnvVar, natscred.ServiceTokenFileEnvVar} {
		if value, set := env.lookup(name); set && strings.TrimSpace(value) == "" {
			return blankFileSetting(name)
		}
	}
	return nil
}

func resolveNATSCredential(env settingValues) (natscred.Credential, error) {
	if err := blankNATSCredential(env); err != nil {
		return natscred.Credential{}, err
	}
	var cred natscred.Credential
	cred.ServiceTokenFile = strings.TrimSpace(env.get(natscred.ServiceTokenFileEnvVar))
	cred.ServiceTokenFileSet = cred.ServiceTokenFile != ""
	cred.ServiceGoogleAudience, cred.ServiceGoogleAudienceSet = env.lookup(natscred.ServiceGoogleAudienceEnvVar)
	if cred.ServiceTokenFileSet || cred.ServiceGoogleAudienceSet {
		for _, name := range []string{natscred.NkeySeedFileEnvVar, natscred.NkeySeedEnvVar} {
			if _, set := env.lookup(name); set {
				cred.SeedSet, cred.SeedVariable = true, name
				break
			}
		}
		return cred, nil
	}
	var err error
	if cred.Seed, cred.SeedVariable, err = fileSetting(env, natscred.NkeySeedEnvVar); err != nil {
		return natscred.Credential{}, err
	}
	cred.SeedSet = cred.SeedVariable != ""
	return cred, nil
}

func resolveListen(env settingValues, problems *settingProblems) (string, *listenfd.Socket) {
	descriptor, set, err := integerSetting(env, "DISPATCH_LISTEN_FD")
	if err != nil {
		problems.invalid("DISPATCH_LISTEN_FD", err)
		_, err = listenAddress(env)
		problems.invalid("DISPATCH_PORT", err)
		return "", nil
	}
	if !set {
		address, err := listenAddress(env)
		problems.invalid("DISPATCH_PORT", err)
		return address, nil
	}
	socket, err := listenfd.InspectFD("DISPATCH_LISTEN_FD", int(descriptor))
	if err != nil {
		problems.invalid("DISPATCH_LISTEN_FD", err)
		_, err = listenAddress(env)
		problems.invalid("DISPATCH_PORT", err)
		return "", nil
	}
	port, portSet, portErr := integerSetting(env, "DISPATCH_PORT")
	problems.invalid("DISPATCH_PORT", portErr)
	host := strings.TrimSpace(env.get("DISPATCH_LISTEN_HOST"))
	if err := socket.CheckAgainstNumber(
		listenfd.Setting{Name: "DISPATCH_LISTEN_HOST", Value: host, Set: host != ""},
		listenfd.PortNumber{Name: "DISPATCH_PORT", Number: int(port), Set: portSet},
	); err != nil {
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
	if portErr != nil {
		return "", nil
	}
	return socket.Addr().String(), &socket
}

func listenMayBeLoopback(env settingValues, listenAddr string) bool {
	if listenAddr != "" {
		return routes.LoopbackHostPort(listenAddr)
	}
	descriptor, set, err := integerSetting(env, "DISPATCH_LISTEN_FD")
	if err != nil {
		return true
	}
	if set {
		socket, err := listenfd.InspectFD("DISPATCH_LISTEN_FD", int(descriptor))
		return err != nil || routes.LoopbackHostPort(socket.Addr().String())
	}
	host := strings.TrimSpace(env.get("DISPATCH_LISTEN_HOST"))
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return routes.LoopbackIP(host)
}

func listenAddress(env settingValues) (string, error) {
	host := strings.TrimSpace(env.get("DISPATCH_LISTEN_HOST"))
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	port, set, err := integerSetting(env, "DISPATCH_PORT")
	if err != nil {
		return "", err
	}
	if !set {
		return net.JoinHostPort(host, defaultListenPort), nil
	}
	return net.JoinHostPort(host, strconv.FormatInt(port, 10)), nil
}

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
	rate, set, err := integerSetting(env, "DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND")
	problems.invalid("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", err)
	if set {
		pacing.WALBytesPerSecond = rate
	}
	return pacing
}

func meaningGraphBuildBudget(env settingValues, problems *settingProblems) store.GraphBuildBudget {
	budget := store.GraphBuildBudget{MemoryBytes: store.DefaultGraphBuildMemory, CPUs: 1}
	workers, _, err := integerSetting(env, "DISPATCH_MEANING_GRAPH_BUILD_WORKERS")
	problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_WORKERS", err)
	budget.Workers = int(workers)
	cpus, set, err := integerSetting(env, "DISPATCH_MEANING_GRAPH_BUILD_CPUS")
	problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_CPUS", err)
	switch {
	case err != nil:
		budget.CPUs = 1 + budget.Workers
	case set:
		budget.CPUs = int(cpus)
	}
	if budget.CPUs < 1+budget.Workers {
		problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_CPUS", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_CPUS=%d is under 1 + DISPATCH_MEANING_GRAPH_BUILD_WORKERS=%d: each build counts one CPU and one for each worker", budget.CPUs, budget.Workers))
	}
	if raw := strings.TrimSpace(env.get("DISPATCH_MEANING_GRAPH_BUILD_MEMORY")); raw != "" {
		memory, err := parseGraphBuildMemory(raw)
		switch {
		case err != nil:
			problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_MEMORY", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_MEMORY: %w", err))
		case memory < store.MinGraphBuildMemory:
			problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_MEMORY", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_MEMORY=%q (expected at least 64MB, the least a graph build gets)", raw))
		default:
			if err := validateGraphBuildMemory(memory, budget.Workers); err != nil {
				problems.invalid("DISPATCH_MEANING_GRAPH_BUILD_MEMORY", fmt.Errorf("DISPATCH_MEANING_GRAPH_BUILD_MEMORY=%q: %w", raw, err))
			} else {
				budget.MemoryBytes = memory
			}
		}
	}
	return budget
}

const maxGraphBuildWorkers = 8

const graphBuildMemoryCeiling int64 = 44 << 30

const maxMaintenanceWorkMemKB = 2147483647

var graphBuildMemoryPattern = regexp.MustCompile(`^([0-9]+)(kB|MB|GB|TB)$`)

var graphBuildMemoryUnitsKB = map[string]int64{"kB": 1, "MB": 1 << 10, "GB": 1 << 20, "TB": 1 << 30}

func parseGraphBuildMemory(raw string) (int64, error) {
	parts := graphBuildMemoryPattern.FindStringSubmatch(raw)
	if parts == nil {
		return 0, fmt.Errorf("the build memory %q is no PostgreSQL size: write a whole number and kB, MB, GB or TB, such as 44GB", raw)
	}
	number, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || number > maxMaintenanceWorkMemKB/graphBuildMemoryUnitsKB[parts[2]] {
		return 0, fmt.Errorf("the build memory %q is more than PostgreSQL's largest maintenance_work_mem, %dkB", raw, int64(maxMaintenanceWorkMemKB))
	}
	return number * graphBuildMemoryUnitsKB[parts[2]] << 10, nil
}

func validateGraphBuildMemory(bytes int64, workers int) error {
	switch {
	case bytes <= 0:
		return fmt.Errorf("the build memory is %d bytes; it must be positive", bytes)
	case bytes > maxMaintenanceWorkMemKB<<10:
		return fmt.Errorf("the build memory is %d bytes, more than PostgreSQL's largest maintenance_work_mem, %dkB", bytes, int64(maxMaintenanceWorkMemKB))
	case workers > 0 && bytes > graphBuildMemoryCeiling:
		return fmt.Errorf("the build memory is %d bytes, more than 44 GiB, with %d build workers: on the production tier a "+
			"parallel HNSW build's shared-memory segment of 47 GiB was allocated at 2 and 4 workers and one of 47.25 GiB "+
			"was refused with SQLSTATE 53100, and 44 GiB keeps about 3 GiB for the instance's other shared-memory users", bytes, workers)
	}
	return nil
}
