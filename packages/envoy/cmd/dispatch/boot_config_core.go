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
	envoyconfig "github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/pgdsn"
	"github.com/sjawhar/envoy/roleresolution"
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
		EnvoyAccountTokenFile: strings.TrimSpace(env.get(envoyconfig.DispatchAccountTokenFileEnvVar)),
		EnvoyGoogleAudience:   strings.TrimSpace(env.get(envoyconfig.DispatchGoogleAudienceEnvVar)),
		EnvoyMintedIdentity: dispatchenvoy.MintedIdentity{
			Account:  strings.TrimSpace(env.get(envoyconfig.DispatchIDTokenAccountEnvVar)),
			Audience: strings.TrimSpace(env.get(envoyconfig.DispatchIDTokenAudienceEnvVar)),
		},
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
	checkListenerIdentity(boot, problems)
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
	boot.NativeNATSURLs, err = config.NativeNATSURLs(env.lookup)
	problems.invalid(config.NativeNATSURLsVariable, err)
	boot.NATSReplicas, err = natsReplicas(env)
	problems.invalid(bus.ReplicasEnvVar, err)
	boot.MachineID = strings.TrimSpace(env.get(machineIDSetting))
	if !boot.NATSDisabled && boot.MachineID != "" {
		if refusal := natsgrant.DispatchMachineIDRefusal(boot.MachineID); refusal != "" {
			problems.invalid(machineIDSetting, errors.New(machineIDSetting+" "+refusal))
		}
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
	boot = collectBootTableCopies(env, boot, problems)
	boot = collectBootTextversionsPause(env, boot, problems)
	boot = collectBootSearchMeaning(env, boot, problems)
	boot = collectBootIssuesStreamBound(env, boot, problems)
	boot = collectBootSearchCore(env, boot, problems)
	return boot
}

func checkListenerIdentity(boot bootConfig, problems *settingProblems) {
	file, google := envoyconfig.DispatchAccountTokenFileEnvVar, envoyconfig.DispatchGoogleAudienceEnvVar
	account, audience := envoyconfig.DispatchIDTokenAccountEnvVar, envoyconfig.DispatchIDTokenAudienceEnvVar
	values := map[string]string{
		file: boot.EnvoyAccountTokenFile, google: boot.EnvoyGoogleAudience,
		account: boot.EnvoyMintedIdentity.Account, audience: boot.EnvoyMintedIdentity.Audience,
	}
	if (values[account] == "") != (values[audience] == "") {
		unset := account
		if values[audience] == "" {
			unset = audience
		}
		problems.group("invalid", fmt.Errorf("%s and %s are set together or not at all: %s is unset", account, audience, unset), account, audience)
	}
	var named, set []string
	for _, source := range [][]string{{file}, {google}, {account, audience}} {
		given := slices.DeleteFunc(slices.Clone(source), func(name string) bool { return values[name] == "" })
		if len(given) > 0 {
			named, set = append(named, source[0]), append(set, given...)
		}
	}
	if len(named) > 1 {
		last := len(named) - 1
		err := fmt.Errorf("%s and %s each name Dispatch's identity at the Envoy listener; set one of them", strings.Join(named[:last], ", "), named[last])
		problems.group("conflict", err, set...)
	}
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
	value, err := onOffSetting(env, name)
	return value == "off", err
}

func settingOn(env settingValues, name string) (bool, error) {
	value, err := onOffSetting(env, name)
	return value == "on", err
}

func onOffSetting(env settingValues, name string) (string, error) {
	switch value := env.get(name); value {
	case "", "on", "off":
		return value, nil
	default:
		return "", fmt.Errorf("%s=%q (expected on or off)", name, value)
	}
}

func roleHolderWindows(env settingValues, problems *settingProblems) roleresolution.Windows {
	lookup := env.lookup
	live, horizon, err := roleresolution.SessionWindows(problems.logger, lookup)
	if err != nil && strings.HasPrefix(err.Error(), "invalid ENVOY_SESSION_LIVE_WINDOW ") {
		const name = "ENVOY_SESSION_LIVE_WINDOW"
		problems.invalid(name, err)
		live, horizon, err = roleresolution.SessionWindows(problems.logger, func(key string) (string, bool) {
			if key == name {
				return "", false
			}
			return lookup(key)
		})
	}
	problems.invalid("ENVOY_SESSION_GONE_HORIZON", err)
	return roleresolution.Windows{Live: live, Horizon: horizon}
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
