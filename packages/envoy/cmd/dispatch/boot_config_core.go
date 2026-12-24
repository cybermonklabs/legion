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
		NewIssueLabel:         strings.TrimSpace(env.get("DISPATCH_NEW_ISSUE_LABEL")),
		NewIssueSession:       strings.TrimSpace(env.get("DISPATCH_NEW_ISSUE_SESSION")),
		SpecRoots:             specRootsSetting(env),
		SignInIssuer:          strings.TrimSpace(env.get("DISPATCH_SIGNIN_ISSUER")),
		SignInClientID:        strings.TrimSpace(env.get("DISPATCH_SIGNIN_CLIENT_ID")),
		SignInClientSecret:    strings.TrimSpace(env.get("DISPATCH_SIGNIN_CLIENT_SECRET")),
		SignInGroup:           strings.TrimSpace(env.get("DISPATCH_SIGNIN_GROUP")),
		SignInDomain:          strings.TrimSpace(env.get("DISPATCH_SIGNIN_DOMAIN")),
		NATSDisabled:          env.get("DISPATCH_NATS_DISABLED") == "1",
		TestHooksEnabled:      env.get("DISPATCH_TEST_HOOKS") == "1",
		WebDist:               env.get("DISPATCH_WEB_DIST"),
		FileStoreBucket:       strings.TrimSpace(env.get("DISPATCH_FILE_STORE_BUCKET")),
		DevSignInSharedKey:    env.get("DISPATCH_DEV_SIGNIN_SHARED_KEY"),
		InsecureCookie:        env.get("DISPATCH_INSECURE_COOKIE") != "",
		EnvoyToken:            env.get("ENVOY_TOKEN"),
		EnvoyAccountTokenFile: strings.TrimSpace(env.get("ENVOY_ACCOUNT_TOKEN_FILE")),
		EnvoyGoogleAudience:   strings.TrimSpace(env.get("ENVOY_ACCOUNT_GOOGLE_AUDIENCE")),
		LegionStateTokenDir:   strings.TrimSpace(env.get(legion.StateTokenDirVariable)),
	}
	problems.judge(env, "DATABASE_URL", "required", func(env settingValues) error {
		boot.DatabaseURL = strings.TrimSpace(env.get("DATABASE_URL"))
		if boot.DatabaseURL == "" {
			return errors.New("DATABASE_URL required")
		}
		return nil
	})
	problems.judge(env, "DATABASE_URL", "invalid", func(env settingValues) error {
		raw := strings.TrimSpace(env.get("DATABASE_URL"))
		if raw == "" {
			return nil
		}
		return pgdsn.Refusal(store.DSNSetting, raw)
	})
	boot.ConnectionBudget = collectConnectionBudget(env, problems)
	problems.judge(env, "DISPATCH_GITHUB_API_BASE", "invalid", func(env settingValues) error {
		boot.GitHubAPIBase = strings.TrimSpace(env.get("DISPATCH_GITHUB_API_BASE"))
		if boot.GitHubAPIBase == "" {
			return nil
		}
		return gitHubAPIBaseRefusal(boot.GitHubAPIBase)
	})
	problems.judge(env, "DISPATCH_PROJECT_OWNER_FALLBACK", "invalid", func(env settingValues) error {
		boot.ProjectOwnerFallback = strings.TrimSpace(env.get("DISPATCH_PROJECT_OWNER_FALLBACK"))
		if fallback := boot.ProjectOwnerFallback; fallback != "" {
			if err := principal.CheckPersonLogin(fallback); err != nil {
				return fmt.Errorf("DISPATCH_PROJECT_OWNER_FALLBACK must be a lowercase email, the one a full member signed in with; got a value of %d characters", len(fallback))
			}
		}
		return nil
	})
	problems.judge(env, "DISPATCH_ADMINS", "invalid", func(env settingValues) error {
		var err error
		boot.Admins, err = adminsSetting(env)
		return err
	})
	for _, name := range []string{"ENVOY_ACCOUNT_TOKEN_FILE", "ENVOY_ACCOUNT_GOOGLE_AUDIENCE"} {
		problems.judge(env, name, "conflict", func(env settingValues) error {
			if strings.TrimSpace(env.get(name)) == "" {
				return nil
			}
			if strings.TrimSpace(env.get("ENVOY_ACCOUNT_TOKEN_FILE")) != "" &&
				strings.TrimSpace(env.get("ENVOY_ACCOUNT_GOOGLE_AUDIENCE")) != "" {
				return errors.New("ENVOY_ACCOUNT_TOKEN_FILE and ENVOY_ACCOUNT_GOOGLE_AUDIENCE each name Dispatch's identity at the Envoy listener; set one of them")
			}
			return nil
		})
	}
	problems.judge(env, largeFileStorageVariable, "invalid", func(env settingValues) error {
		boot.LargeFileStorage = strings.TrimSpace(env.get(largeFileStorageVariable))
		return largeFileStorageRefusal(boot.LargeFileStorage)
	})
	boot.GitHubLink = readGitHubLink(env, problems)
	problems.judge(env, "DISPATCH_AGENT_TOKEN", "invalid", func(env settingValues) error {
		agentTokens := env.get("DISPATCH_AGENT_TOKEN")
		if strings.TrimSpace(agentTokens) == "" {
			return nil
		}
		var err error
		if boot.AgentTokens, err = auth.ParseSharedAgentTokens(agentTokens); err != nil {
			return fmt.Errorf("DISPATCH_AGENT_TOKEN %w", err)
		}
		return nil
	})
	problems.judge(env, statetoken.URLsVariable, "invalid", func(env settingValues) error {
		var err error
		boot.LegionStateTokenURLs, err = statetoken.Parse(env.get(statetoken.URLsVariable))
		return err
	})
	problems.judge(env, "DISPATCH_SIGNING_KEY", "invalid", func(env settingValues) error {
		setting := env.get("DISPATCH_SIGNING_KEY")
		if strings.TrimSpace(setting) == "" {
			return nil
		}
		var err error
		if boot.SigningKey, err = auth.ParseSigningKeys(setting); err != nil {
			return fmt.Errorf("DISPATCH_SIGNING_KEY %w", err)
		}
		return nil
	})
	boot.ListenAddr, boot.ListenSocket = resolveListen(env, problems)
	problems.judge(env, "DISPATCH_PPROF_PORT", "invalid", func(env settingValues) error {
		var err error
		boot.PprofAddr, err = pprofAddress(env)
		return err
	})
	problems.judge(env, "DISPATCH_MAX_LIVE_ROOMS", "invalid", func(env settingValues) error {
		var err error
		boot.MaxLiveRooms, err = positiveSetting(env, "DISPATCH_MAX_LIVE_ROOMS")
		return err
	})
	problems.judge(env, "DISPATCH_MAX_DOC_CONNECTIONS", "invalid", func(env settingValues) error {
		var err error
		boot.MaxDocConnections, err = positiveSetting(env, "DISPATCH_MAX_DOC_CONNECTIONS")
		return err
	})
	problems.judge(env, bus.ReplicasEnvVar, "invalid", func(env settingValues) error {
		var err error
		boot.NATSReplicas, err = bus.ParseNATSReplicas(env.get(bus.ReplicasEnvVar))
		return err
	})
	boot.RoleHolderWindows = roleHolderWindows(env, problems)
	problems.judge(env, "DISPATCH_API_V1_END", "invalid", func(env settingValues) error {
		var err error
		boot.APIV1End, err = apiV1End(env)
		return err
	})
	problems.judge(env, "DISPATCH_SEARCH_FILL", "invalid", func(env settingValues) error {
		var err error
		boot.SearchFillOff, err = fillOff(env, "DISPATCH_SEARCH_FILL")
		return err
	})
	problems.judge(env, "DISPATCH_TEXT_TREE_FILL", "invalid", func(env settingValues) error {
		var err error
		boot.TextTreeFillOff, err = fillOff(env, "DISPATCH_TEXT_TREE_FILL")
		return err
	})
	problems.judge(env, "DISPATCH_SEARCH_HEDGE_AFTER", "invalid", func(env settingValues) error {
		var err error
		boot.SearchHedgeAfter, err = searchHedgeAfter(env)
		return err
	})
	boot.MeaningVectorsFillPacing = meaningVectorsFillPacing(env, problems)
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
	}
	problems.judge(env, "DISPATCH_GITHUB_WEB_ORIGIN", "invalid", func(env settingValues) error {
		raw := strings.TrimSpace(env.get("DISPATCH_GITHUB_WEB_ORIGIN"))
		if raw == "" {
			return nil
		}
		origin, err := weborigin.Parse(raw)
		if err != nil {
			return fmt.Errorf("DISPATCH_GITHUB_WEB_ORIGIN: %w", err)
		}
		link.WebOrigin = origin.String()
		return nil
	})
	problems.judge(env, "DISPATCH_GITHUB_LINK_CALLBACK_URL", "invalid", func(env settingValues) error {
		raw := strings.TrimSpace(env.get("DISPATCH_GITHUB_LINK_CALLBACK_URL"))
		if raw == "" {
			return nil
		}
		if err := gitHubLinkCallbackRefusal(raw); err != nil {
			return err
		}
		link.CallbackURL = raw
		return nil
	})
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

func parsePort(name, raw string) (int, error) {
	port, err := strconv.Atoi(raw)
	if err != nil || strings.TrimLeft(raw, "0123456789") != "" || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid %s %q: want a port number 1-65535", name, raw)
	}
	return port, nil
}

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

func roleHolderWindows(env settingValues, problems *settingProblems) roles.Windows {
	live, horizon, _ := envconf.SessionWindows(problems.logger, func(string) (string, bool) {
		return "", false
	})
	problems.judge(env, "ENVOY_SESSION_LIVE_WINDOW", "invalid", func(env settingValues) error {
		var err error
		live, err = envconf.PositiveDuration(problems.logger, env.lookup, "ENVOY_SESSION_LIVE_WINDOW", live)
		return err
	})
	problems.judge(env, "ENVOY_SESSION_GONE_HORIZON", "invalid", func(env settingValues) error {
		var err error
		horizon, err = envconf.PositiveDuration(problems.logger, env.lookup, "ENVOY_SESSION_GONE_HORIZON", horizon)
		return err
	})
	return roles.Windows{Live: live, Horizon: horizon}
}

func resolveListen(env settingValues, problems *settingProblems) (string, *listenfd.Socket) {
	var socket *listenfd.Socket
	var descriptorSet bool
	var host, port string
	problems.judge(env, "DISPATCH_LISTEN_FD", "invalid", func(env settingValues) error {
		descriptor, set := env.lookup("DISPATCH_LISTEN_FD")
		descriptorSet = set
		if !set {
			return nil
		}
		value, err := listenfd.Inspect("DISPATCH_LISTEN_FD", descriptor)
		if err == nil {
			socket = &value
		}
		return err
	})
	problems.judge(env, "DISPATCH_LISTEN_HOST", "invalid", func(env settingValues) error {
		host = listenHost(env)
		return nil
	})
	problems.judge(env, "DISPATCH_PORT", "invalid", func(env settingValues) error {
		raw := strings.TrimSpace(env.get("DISPATCH_PORT"))
		if raw == "" {
			port = defaultListenPort
			return nil
		}
		if _, err := parsePort("DISPATCH_PORT", raw); err != nil {
			return fmt.Errorf("DISPATCH_PORT=%s: %w", raw, err)
		}
		port = raw
		return nil
	})
	for _, name := range []string{"DISPATCH_LISTEN_HOST", "DISPATCH_PORT"} {
		problems.judge(env, name, "conflict", func(env settingValues) error {
			raw := strings.TrimSpace(env.get(name))
			if raw == "" {
				return nil
			}
			descriptor, set := env.lookup("DISPATCH_LISTEN_FD")
			if !set {
				return nil
			}
			value, err := listenfd.Inspect("DISPATCH_LISTEN_FD", descriptor)
			if err != nil {
				return nil
			}
			setting := listenfd.Setting{Name: name, Value: raw, Set: true}
			if name == "DISPATCH_LISTEN_HOST" {
				return value.CheckAgainst(setting, listenfd.Setting{})
			}
			return value.CheckAgainst(listenfd.Setting{}, setting)
		})
	}
	if socket != nil {
		return socket.Addr().String(), socket
	}
	if descriptorSet || port == "" {
		return "", nil
	}
	return net.JoinHostPort(host, port), nil
}

func listenMayBeLoopback(env settingValues) bool {
	if descriptor, set := env.lookup("DISPATCH_LISTEN_FD"); set {
		socket, err := listenfd.Inspect("DISPATCH_LISTEN_FD", descriptor)
		return err != nil || routes.LoopbackHostPort(socket.Addr().String())
	}
	return routes.LoopbackIP(listenHost(env))
}

func listenHost(env settingValues) string {
	host := strings.TrimSpace(env.get("DISPATCH_LISTEN_HOST"))
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return host
}

func listenAddress(env settingValues) (string, error) {
	host := listenHost(env)
	port := strings.TrimSpace(env.get("DISPATCH_PORT"))
	if port != "" {
		if _, err := parsePort("DISPATCH_PORT", port); err != nil {
			return "", err
		}
	}
	return joinListenAddress(host, port), nil
}

func joinListenAddress(host, port string) string {
	if port == "" {
		port = defaultListenPort
	}
	return net.JoinHostPort(host, port)
}

func meaningVectorsFillPacing(env settingValues, problems *settingProblems) api.MeaningVectorsPacing {
	pacing := api.DefaultMeaningVectorsPacing
	problems.judge(env, "DISPATCH_MEANING_FILL_DUTY", "invalid", func(env settingValues) error {
		raw := strings.TrimSpace(env.get("DISPATCH_MEANING_FILL_DUTY"))
		if raw == "" {
			return nil
		}
		duty, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(duty >= api.MeaningVectorsMinDuty && duty <= 1) {
			return fmt.Errorf("DISPATCH_MEANING_FILL_DUTY=%q (expected a number from 0.001 to 1, such as 0.25)", raw)
		}
		pacing.Duty = duty
		return nil
	})
	problems.judge(env, "DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", "invalid", func(env settingValues) error {
		raw := strings.TrimSpace(env.get("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND"))
		if raw == "" {
			return nil
		}
		rate, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || rate <= 0 {
			return fmt.Errorf("DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND=%q (expected a positive whole number of bytes, such as 2097152)", raw)
		}
		pacing.WALBytesPerSecond = rate
		return nil
	})
	return pacing
}
