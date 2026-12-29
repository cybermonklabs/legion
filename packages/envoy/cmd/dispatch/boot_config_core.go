//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7347,dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/envconf dispatch://INFRA-7347,dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/roles dispatch://INFRA-7347,dispatch://INFRA-7349
package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/pgdsn"
)

func collectBootCore(env settingValues, problems *settingProblems) bootConfig {
	boot := bootConfig{
		DatabaseURL:           strings.TrimSpace(env.get("DATABASE_URL")),
		NATSDisabled:          env.get("DISPATCH_NATS_DISABLED") == "1",
		TestHooksEnabled:      env.get("DISPATCH_TEST_HOOKS") == "1",
		WebDist:               env.get("DISPATCH_WEB_DIST"),
		FileStoreBucket:       strings.TrimSpace(env.get("DISPATCH_FILE_STORE_BUCKET")),
		LargeFileStorage:      strings.TrimSpace(env.get(largeFileStorageVariable)),
		EnvoyToken:            env.get("ENVOY_TOKEN"),
		EnvoyAccountTokenFile: strings.TrimSpace(env.get("ENVOY_ACCOUNT_TOKEN_FILE")),
		EnvoyGoogleAudience:   strings.TrimSpace(env.get("ENVOY_ACCOUNT_GOOGLE_AUDIENCE")),
	}
	boot = resolveBootIssuesCore(env, boot)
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
	if boot.ExtraLeaseCaller = env.get("DISPATCH_TEST_EXTRA_LEASE_CALLER"); boot.ExtraLeaseCaller != "" && !boot.TestHooksEnabled {
		problems.invalid("DISPATCH_TEST_EXTRA_LEASE_CALLER", errors.New("DISPATCH_TEST_EXTRA_LEASE_CALLER requires DISPATCH_TEST_HOOKS=1"))
	}
	if boot.DatabaseURL == "" {
		problems.add("DATABASE_URL", "required", errors.New("DATABASE_URL required"))
	} else {
		problems.invalid("DATABASE_URL", pgdsn.Refusal(store.DSNSetting, boot.DatabaseURL))
	}
	boot.ConnectionBudget = collectConnectionBudget(env, perProcess, problems)
	boot = collectBootGitHubAPIBase(env, boot, problems)
	boot = collectBootProjectsCore(env, boot, problems)
	if boot.EnvoyAccountTokenFile != "" && boot.EnvoyGoogleAudience != "" {
		err := errors.New("ENVOY_ACCOUNT_TOKEN_FILE and ENVOY_ACCOUNT_GOOGLE_AUDIENCE each name Dispatch's identity at the Envoy listener; set one of them")
		problems.group("conflict", err, "ENVOY_ACCOUNT_TOKEN_FILE", "ENVOY_ACCOUNT_GOOGLE_AUDIENCE")
	}
	problems.invalid(largeFileStorageVariable, largeFileStorageRefusal(boot.LargeFileStorage))
	boot = collectBootGitHubLink(env, boot, problems)
	boot = collectBootIdentityCore(env, boot, problems)
	boot = collectBootLegionCore(env, boot, problems)
	boot = collectBootIdentitySigningKey(env, boot, problems)
	if problems.stop() {
		return boot
	}
	boot.ListenAddr, boot.ListenSocket = resolveListen(env, problems)
	boot.PprofAddr, err = pprofAddress(env)
	problems.invalid("DISPATCH_PPROF_PORT", err)
	boot = collectBootDocsCore(env, boot, problems)
	boot.NATSReplicas, err = bus.ParseNATSReplicas(env.get(bus.ReplicasEnvVar))
	problems.invalid(bus.ReplicasEnvVar, err)
	_, err = bus.ParseStreamsOperatorMade(env.get(bus.StreamsOperatorMadeEnvVar))
	problems.invalid(bus.StreamsOperatorMadeEnvVar, err)
	if problems.stop() {
		return boot
	}
	boot.RoleHolderWindows = roleHolderWindows(env, problems)
	boot.APIV1End, err = apiV1End(env)
	problems.invalid("DISPATCH_API_V1_END", err)
	boot = collectBootTextversionsCore(env, boot, problems)
	boot = collectBootDocumentsCore(env, boot, problems)
	boot = collectBootSearchHedge(env, boot, problems)
	boot = collectBootIssuesStreamBound(env, boot, problems)
	boot = collectBootSearchCore(env, boot, problems)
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
		_, err = listenAddress(env)
		problems.invalid("DISPATCH_PORT", err)
		return "", nil
	}
	setting := func(name string) listenfd.Setting {
		value := strings.TrimSpace(env.get(name))
		return listenfd.Setting{Name: name, Value: value, Set: value != ""}
	}
	if err := socket.CheckAgainst(setting("DISPATCH_LISTEN_HOST"), setting("DISPATCH_PORT")); err != nil {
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
