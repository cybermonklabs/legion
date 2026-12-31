package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/pgdsn"
)

func collectBootCore(env settingValues, problems *settingProblems) bootConfig {
	refuseTestSettings(env, problems)
	for _, name := range blankFileSettings(env, settings()) {
		problems.add(name, "empty", blankFileSetting(name))
	}
	if problems.stop() {
		return bootConfig{}
	}
	boot := bootConfig{
		DatabaseURL:           strings.TrimSpace(env.get("DATABASE_URL")),
		NATSDisabled:          env.get("DISPATCH_NATS_DISABLED") == "1",
		WebDist:               env.get("DISPATCH_WEB_DIST"),
		FileStoreBucket:       strings.TrimSpace(env.get("DISPATCH_FILE_STORE_BUCKET")),
		LargeFileStorage:      strings.TrimSpace(env.get(largeFileStorageVariable)),
		EnvoyToken:            env.get("ENVOY_TOKEN"),
		EnvoyAccountTokenFile: strings.TrimSpace(env.get("ENVOY_ACCOUNT_TOKEN_FILE")),
		EnvoyGoogleAudience:   strings.TrimSpace(env.get("ENVOY_ACCOUNT_GOOGLE_AUDIENCE")),
	}
	boot = resolveBootIssuesCore(env, boot)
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
	} else {
		for _, refused := range poolSizesEverySetOfRolesRefuses(boot.PoolSizes) {
			problems.invalid(refused.Setting, refused)
		}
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
	boot = collectBootOutboxCore(env, boot, problems)
	if !boot.NATSDisabled {
		var credentialErr *settingFileError
		boot.NATSCredential, boot.NATSSeedRead, credentialErr = resolveNATSCredential(env)
		problems.file(credentialErr)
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
	_, err = bus.LoadMessageIDKey(env.lookup)
	problems.invalid(bus.MessageIDKeyFileEnvVar, err)
	if problems.stop() {
		return boot
	}
	boot.RoleHolderWindows = roleHolderWindows(env, problems)
	boot = collectBootTextversionsCore(env, boot, problems)
	boot = collectBootDocumentsCore(env, boot, problems)
	boot = collectBootVersionsCore(env, boot, problems)
	boot = collectBootTextversionsPause(env, boot, problems)
	boot = collectBootSearchHedge(env, boot, problems)
	boot = collectBootSearchMeaning(env, boot, problems)
	boot = collectBootIssuesStreamBound(env, boot, problems)
	boot = collectBootSearchCore(env, boot, problems)
	return boot
}

const largeFileStorageMaxBytes = 200

func poolSizesEverySetOfRolesRefuses(sizes store.PoolSizes) []*store.PoolSizeError {
	refusedByEachRole := sizes.Refusals(apiRole)
	for _, role := range []dispatchroles.Set{roomsRole, workerRole} {
		refusedByThisRole := sizes.Refusals(role)
		refusedByEachRole = slices.DeleteFunc(refusedByEachRole, func(size *store.PoolSizeError) bool {
			return !slices.ContainsFunc(refusedByThisRole, func(other *store.PoolSizeError) bool { return other.Setting == size.Setting })
		})
	}
	return refusedByEachRole
}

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

func resolveNATSCredential(env settingValues) (cred natscred.Credential, seedRead bool, err *settingFileError) {
	if err := refuseBlankFileSettings(env, natsSettings.Settings); err != nil {
		return natscred.Credential{}, false, err
	}
	if service := natscred.EnvironmentCredential(env.lookup); service.ServiceTokenFileSet || service.ServiceGoogleAudienceSet {
		service.ServiceTokenFile = strings.TrimSpace(service.ServiceTokenFile)
		return service, false, nil
	}
	// EnvironmentCredential's own Credential would open the seed's file again at each connection.
	cred.Seed, cred.SeedVariable, err = fileSetting(env, natscred.NkeySeedEnvVar)
	return cred, true, err
}

func inheritedSocket(env settingValues) (*listenfd.Socket, error) {
	descriptor, set, err := integerSetting(env, "DISPATCH_LISTEN_FD")
	if err != nil || !set {
		return nil, err
	}
	socket, err := listenfd.InspectFD("DISPATCH_LISTEN_FD", int(descriptor))
	if err != nil {
		return nil, err
	}
	return &socket, nil
}

func resolveListen(env settingValues, problems *settingProblems) (string, *listenfd.Socket) {
	socket, err := inheritedSocket(env)
	if err != nil {
		problems.invalid("DISPATCH_LISTEN_FD", err)
		_, err = listenAddress(env)
		problems.invalid("DISPATCH_PORT", err)
		return "", nil
	}
	if socket == nil {
		address, err := listenAddress(env)
		problems.invalid("DISPATCH_PORT", err)
		return address, nil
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
	return socket.Addr().String(), socket
}

func listenMayBeLoopback(env settingValues, listenAddr string) bool {
	if listenAddr != "" {
		return routes.LoopbackHostPort(listenAddr)
	}
	socket, err := inheritedSocket(env)
	if err != nil {
		return true
	}
	if socket != nil {
		return routes.LoopbackHostPort(socket.Addr().String())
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
