package gcp

import (
	"net/url"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)

type clusteredHubListener struct {
	image, machineID              string
	seedSecretName, seedSecretKey string
	natsAudience                  string
	dispatchURL, dispatchAudience string
	clientNamespaces              []string
	cpu, memory                   string
	env                           []string
	credential                    *clusteredHubListenerCredential
	replaceUnderHold              bool
}

type clusteredHubListenerCredential struct {
	issuer, audience string
	accounts         []string
}

func clusteredHubListenerArgs(args *ClusteredNatsHubArgs) (*ClusteredHubListenerArgs, string, error) {
	var inTailnet *ClusteredHubListenerArgs
	if args.Tailnet != nil {
		inTailnet = args.Tailnet.Listener
	}
	switch {
	case args.Listener != nil && inTailnet != nil:
		return nil, "", core.InputErrorf("listener", "listener and tailnet.listener: the hub runs one session listener, and tailnet.listener is that listener declared inside the tailnet entry; declare it once")
	case args.Listener != nil:
		return args.Listener, "listener", nil
	case inTailnet != nil:
		return inTailnet, "tailnet.listener", nil
	}
	return nil, "", nil
}

func newClusteredHubListenerSettings(args *ClusteredNatsHubArgs, l *ClusteredHubListenerArgs, path string, s clusteredHubSettings) (*clusteredHubListener, *listenerUser, error) {
	if l == nil {
		if args.Tailnet != nil {
			return nil, nil, core.InputErrorf("tailnet.listener", "tailnet.listener is required with tailnet: the tailnet hosts forward the Tailscale Service's port %d to the session listener the hub runs as a workload of its own; declare it as tailnet.listener or as listener", core.DefaultListenerPort)
		}
		if args.NatsReplicas != nil {
			return nil, nil, core.InputErrorf("natsReplicas", "natsReplicas is given without a session listener (listener or tailnet.listener), which alone takes it (ENVOY_NATS_REPLICAS)")
		}
		if args.NotificationsRetention != nil {
			return nil, nil, core.InputErrorf("notificationsRetention", "notificationsRetention is given without a session listener (listener or tailnet.listener), which alone takes it (ENVOY_NOTIFICATIONS_RETENTION)")
		}
		return nil, nil, nil
	}
	if !imageRule.MatchString(l.Image) {
		return nil, nil, core.InputErrorf(path+".image", "%s.image %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", path, l.Image)
	}
	var machineID string
	switch {
	case l.MachineID != nil:
		machineID = *l.MachineID
	case s.tailnet != nil:
		machineID = s.tailnet.serviceName
	default:
		return nil, nil, core.InputErrorf(path+".machineId", "%s.machineId is required without tailnet, whose serviceName is the listener's machine id by default", path)
	}
	if err := core.CheckMachineIDInMode(path+".machineId", machineID, l.ConsumerNames); err != nil {
		return nil, nil, err
	}
	byToken := l.NatsAudience != ""
	if byToken {
		if err := checkClusteredHubListenerAudience(args, l, path); err != nil {
			return nil, nil, err
		}
	} else {
		if l.NKey == "" {
			return nil, nil, core.InputErrorf(path+".nkey", "%s.nkey is required", path)
		}
		if !dnsSubdomain(l.SeedSecretName) {
			return nil, nil, core.InputErrorf(path+".seedSecretName", "%s.seedSecretName %q must be a DNS subdomain, the name of a Secret in namespace %s", path, l.SeedSecretName, s.namespace)
		}
		if !isSecretKey(l.SeedSecretKey) {
			return nil, nil, core.InputErrorf(path+".seedSecretKey", "%s.seedSecretKey %q must match %s", path, l.SeedSecretKey, secretKeyRule)
		}
	}
	if err := checkNamespaces(path+".clientNamespaces", l.ClientNamespaces); err != nil {
		return nil, nil, err
	}
	if s.tailnet == nil && len(l.ClientNamespaces) == 0 {
		return nil, nil, core.InputErrorf(path+".clientNamespaces", "%s.clientNamespaces: at least one namespace is required without tailnet: no tailnet host forwards to the listener, and its NetworkPolicy admits nothing else, so nothing could reach it", path)
	}
	if err := core.CheckAllowedHosts(path+".allowedHosts", l.AllowedHosts); err != nil {
		return nil, nil, err
	}
	rate, burst, err := core.CheckSenderLimit(path+".", l.SenderMessagesPerMinute, l.SenderMessageBurst)
	if err != nil {
		return nil, nil, err
	}
	if err := core.CheckConsumerNames(path+".consumerNames", l.ConsumerNames); err != nil {
		return nil, nil, err
	}
	credential, err := clusteredHubListenerCredentialFor(args, l, path)
	if err != nil {
		return nil, nil, err
	}
	if byToken {
		if credential != nil && credential.audience == l.NatsAudience {
			return nil, nil, core.InputErrorf(path+".natsAudience", "%s.natsAudience is %s.oidcAudience's audience, %q: a token minted for one audience is spendable wherever that audience is verified, "+
				"and the listener receives its callers' projected tokens for oidcAudience while the auth service admits a token by its account alone, "+
				"so the listener could connect to NATS as any caller whose account the broker lists; give natsAudience the broker's BROKER_NATS_K8S_AUDIENCE and oidcAudience another",
				path, path, l.NatsAudience)
		}
		if credential != nil && credential.issuer == l.NatsAudience {
			return nil, nil, core.InputErrorf(path+".natsAudience", "%s.natsAudience is %s.oidcIssuer's URL, %q: a token minted for one audience is spendable wherever that audience is verified, "+
				"and on GKE the cluster's API server takes its issuer's URL as an audience, so the listener's NATS token would be spendable at the API server and a token minted for the API server "+
				"would be a bearer the auth service admits; give natsAudience, and the broker's BROKER_NATS_K8S_AUDIENCE with it, an audience of its own",
				path, path, l.NatsAudience)
		}
		if !natsgrant.ServiceMachineID(machineID) {
			return nil, nil, core.InputErrorf(path+".machineId", "%s.machineId %q holds a space, '*', '>', '/', '=' or a control character, or is '-', which no BROKER_NATS_SERVICES entry can name: "+
				"in the token mode the auth service admits the listener by its entry listener/<machine id>", path, machineID)
		}
	}
	dispatchURL, dispatchAudience, err := checkClusteredHubListenerDispatch(l, path, credential)
	if err != nil {
		return nil, nil, err
	}
	listener := &clusteredHubListener{
		image:            l.Image,
		machineID:        machineID,
		seedSecretName:   l.SeedSecretName,
		seedSecretKey:    l.SeedSecretKey,
		natsAudience:     l.NatsAudience,
		dispatchURL:      dispatchURL,
		dispatchAudience: dispatchAudience,
		clientNamespaces: l.ClientNamespaces,
		credential:       credential,
		replaceUnderHold: l.ReplaceUnderHold,
	}
	if listener.cpu, listener.memory, err = autopilotPodSize(autopilotPod{
		name:     "the listener pod",
		cpuInput: path + ".cpu", memoryInput: path + ".memory",
		cpu: l.Cpu, memory: l.Memory,
		defaultCPU: defaultClusteredHubListenerCPU, defaultMemory: defaultClusteredHubListenerMemory,
		memoryExamples: "1Gi or 512Mi",
	}); err != nil {
		return nil, nil, err
	}
	var hosts []string
	if credential == nil {
		hosts = append([]string{core.TailnetHostName(s.tailnet.serviceName, s.tailnet.tailnetDNSName)}, l.AllowedHosts...)
	}
	if listener.env, err = (core.ListenerConfig{
		MachineID:               machineID,
		Port:                    core.DefaultListenerPort,
		ListenHost:              "0.0.0.0",
		AllowedHosts:            hosts,
		NATSReplicas:            s.natsReplicas,
		StreamMaxBytes:          s.streamMaxBytes,
		NotificationsRetention:  s.notificationsRetention,
		SenderMessagesPerMinute: rate,
		SenderMessageBurst:      burst,
		ConsumerNames:           l.ConsumerNames,
	}).Env([]string{s.serviceURL}); err != nil {
		return nil, nil, err
	}
	return listener, &listenerUser{path: path, machineID: machineID, nkey: l.NKey, byToken: byToken}, nil
}

func checkClusteredHubListenerAudience(args *ClusteredNatsHubArgs, l *ClusteredHubListenerArgs, path string) error {
	input := path + ".natsAudience"
	if args.AuthCallout == nil {
		return core.InputErrorf(input, "%s is set without authCallout: the listener presents its projected ServiceAccount token for natsAudience to the auth service, "+
			"which only a hub with authCallout asks about a connection; without authCallout give it %s.nkey, %s.seedSecretName and %s.seedSecretKey instead", input, path, path, path)
	}
	for _, seed := range []struct{ name, value string }{
		{"nkey", l.NKey}, {"seedSecretName", l.SeedSecretName}, {"seedSecretKey", l.SeedSecretKey},
	} {
		if seed.value != "" {
			return core.InputErrorf(input, "%s is set beside %s.%s: the listener connects to NATS as one identity, its projected ServiceAccount token for natsAudience "+
				"or its seed's user, and with natsAudience the hub renders no user for it and mounts no seed; unset %s.%s, or natsAudience", input, path, seed.name, path, seed.name)
		}
	}
	return checkNatsAudience(input, l.NatsAudience)
}

func checkClusteredHubListenerDispatch(l *ClusteredHubListenerArgs, path string, credential *clusteredHubListenerCredential) (string, string, error) {
	if l.DispatchUrl == "" && l.DispatchAudience == "" {
		return "", "", nil
	}
	urlInput, audInput := path+".dispatchUrl", path+".dispatchAudience"
	if l.DispatchUrl == "" {
		return "", "", core.InputErrorf(urlInput, "%s is required when %s is set: the listener reports to Dispatch only with both, and refuses a partial set when it boots", urlInput, audInput)
	}
	if l.DispatchAudience == "" {
		return "", "", core.InputErrorf(audInput, "%s is required when %s is set: the listener reports to Dispatch only with both, and refuses a partial set when it boots", audInput, urlInput)
	}
	if holdsSpaceOrControl(l.DispatchUrl) {
		return "", "", core.InputErrorf(urlInput, "%s holds whitespace or a control character (not echoed)", urlInput)
	}
	dispatchURL := strings.TrimSuffix(l.DispatchUrl, "/")
	parsed, err := url.Parse(dispatchURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return "", "", core.InputErrorf(urlInput, "%s must be an absolute http(s) URL (not echoed)", urlInput)
	}
	if urlCarriesExtras(dispatchURL, parsed) {
		return "", "", core.InputErrorf(urlInput, "%s must carry no user, password, query or fragment: it is rendered as a plain environment variable (not echoed)", urlInput)
	}
	if holdsSpaceOrControl(l.DispatchAudience) {
		return "", "", core.InputErrorf(audInput, "%s %q holds whitespace or a control character", audInput, l.DispatchAudience)
	}
	if l.DispatchAudience == l.NatsAudience {
		return "", "", core.InputErrorf(audInput, "%s is %s.natsAudience's audience, %q: a token minted for one audience is spendable wherever that audience is verified, "+
			"so the listener's NATS token, which crosses every CONNECT, would be a bearer Dispatch admits; give dispatchAudience Dispatch's DISPATCH_OIDC_AUDIENCE and natsAudience the broker's BROKER_NATS_K8S_AUDIENCE",
			audInput, path, l.DispatchAudience)
	}
	if credential != nil && l.DispatchAudience == credential.audience {
		return "", "", core.InputErrorf(audInput, "%s is %s.oidcAudience's audience, %q: a token minted for one audience is spendable wherever that audience is verified, "+
			"and the listener receives its callers' projected tokens for oidcAudience, so it could call Dispatch as any of its callers; give dispatchAudience Dispatch's DISPATCH_OIDC_AUDIENCE and oidcAudience another",
			audInput, path, l.DispatchAudience)
	}
	if credential != nil && l.DispatchAudience == credential.issuer {
		return "", "", core.InputErrorf(audInput, "%s is %s.oidcIssuer's URL, %q: a token minted for one audience is spendable wherever that audience is verified, "+
			"and on GKE the cluster's API server takes its issuer's URL as an audience, so the listener's Dispatch token would be spendable at the API server; give dispatchAudience an audience of its own",
			audInput, path, l.DispatchAudience)
	}
	return dispatchURL, l.DispatchAudience, nil
}

func clusteredHubListenerCredentialFor(args *ClusteredNatsHubArgs, l *ClusteredHubListenerArgs, path string) (*clusteredHubListenerCredential, error) {
	inputs := []struct {
		name string
		set  bool
	}{
		{path + ".oidcIssuer", l.OidcIssuer != ""},
		{path + ".oidcAudience", l.OidcAudience != ""},
		{path + ".oidcAccounts", len(l.OidcAccounts) > 0},
	}
	inTailnet := l != args.Listener
	if inTailnet && len(l.ClientNamespaces) == 0 {
		for _, in := range inputs {
			if in.set {
				return nil, core.InputErrorf(in.name, "%s is given on a tailnet.listener with no clientNamespaces, which serves the tailnet hosts with no credential, so it would check nothing; declare the listener as listener, or give it clientNamespaces, to require a token of its callers", in.name)
			}
		}
		return nil, nil
	}
	why := "the listener is the hub's own listener input"
	if inTailnet {
		why = "tailnet.listener has clientNamespaces"
	}
	for _, in := range inputs {
		if !in.set {
			return nil, core.InputErrorf(in.name, "%s is required because %s: the listener then requires every caller's projected ServiceAccount token, issued by %s.oidcIssuer for %s.oidcAudience to a subject %s.oidcAccounts lists, since its NetworkPolicy alone would let every pod it admits send as any session", in.name, why, path, path, path)
		}
	}
	if len(l.AllowedHosts) > 0 {
		return nil, core.InputErrorf(path+".allowedHosts", "%s.allowedHosts is given on a listener that requires a credential, which serves /v1 to any Host and reads no ENVOY_ALLOWED_HOSTS, so it would do nothing; unset it", path)
	}
	if holdsSpaceOrControl(l.OidcIssuer) || !issuerURL(l.OidcIssuer) {
		return nil, core.InputErrorf(path+".oidcIssuer", "%s.oidcIssuer %q must be an https URL with a host and no user, query or fragment, such as https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>", path, l.OidcIssuer)
	}
	if holdsSpaceOrControl(l.OidcAudience) {
		return nil, core.InputErrorf(path+".oidcAudience", "%s.oidcAudience %q holds whitespace or a control character", path, l.OidcAudience)
	}
	seen := make(map[string]int, len(l.OidcAccounts))
	for i, account := range l.OidcAccounts {
		rest, prefixed := strings.CutPrefix(account, "system:serviceaccount:")
		namespace, name, found := strings.Cut(rest, ":")
		if !prefixed || !found || !dnsLabel(namespace) || !dnsSubdomain(name) {
			return nil, core.InputErrorf(path+".oidcAccounts", "%s.oidcAccounts[%d] %q must be system:serviceaccount:<namespace>:<name>, a ServiceAccount's subject", path, i, account)
		}
		if first, repeated := seen[account]; repeated {
			return nil, core.InputErrorf(path+".oidcAccounts", "%s.oidcAccounts[%d] %q repeats %s.oidcAccounts[%d]", path, i, account, path, first)
		}
		seen[account] = i
	}
	return &clusteredHubListenerCredential{issuer: l.OidcIssuer, audience: l.OidcAudience, accounts: l.OidcAccounts}, nil
}

func issuerURL(raw string) bool {
	issuer, err := url.Parse(raw)
	return err == nil && issuer.Scheme == "https" && issuer.Host != "" && !urlCarriesExtras(raw, issuer)
}

func holdsSpaceOrControl(value string) bool {
	return strings.ContainsFunc(value, unicode.IsSpace) || strings.ContainsFunc(value, unicode.IsControl)
}
