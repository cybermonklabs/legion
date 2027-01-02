package gcp

import (
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolefront"
)

var kubernetesLabelRule = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)

type clusteredHubListener struct {
	image, machineID              string
	seedSecretName, seedSecretKey string
	natsAudience                  string
	clientNamespaces              []string
	cpu, memory                   string
	env                           []string
	credential                    *clusteredHubListenerCredential
	replaceUnderHold              bool
}

type clusteredHubListenerCredential struct {
	issuer, audience string
	accounts         []string
	roleFront        []string
	enforce          bool
	frontNamespace   string
	frontPods        map[string]string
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
		if args.StreamsOperatorMade != nil && args.AuthCallout == nil {
			return nil, nil, core.InputErrorf("streamsOperatorMade", "streamsOperatorMade is given without a session listener (listener or tailnet.listener) or authCallout: the listener takes it (ENVOY_STREAMS_OPERATOR_MADE), and beside authCallout it narrows the hub's static users")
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
	if err := core.CheckMachineID(path+".machineId", machineID); err != nil {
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
	listener := &clusteredHubListener{
		image:            l.Image,
		machineID:        machineID,
		seedSecretName:   l.SeedSecretName,
		seedSecretKey:    l.SeedSecretKey,
		natsAudience:     l.NatsAudience,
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
		StreamsOperatorMade:     args.StreamsOperatorMade != nil && *args.StreamsOperatorMade,
		ConsumerNames:           l.ConsumerNames,
		SourceCheck:             l.SourceCheck,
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

func clusteredHubListenerCredentialFor(args *ClusteredNatsHubArgs, l *ClusteredHubListenerArgs, path string) (*clusteredHubListenerCredential, error) {
	inputs := []struct {
		name string
		set  bool
	}{
		{path + ".oidcIssuer", l.OidcIssuer != ""},
		{path + ".oidcAudience", l.OidcAudience != ""},
		{path + ".oidcAccounts", len(l.OidcAccounts) > 0},
	}
	roleFront := []roleFrontInput{{path + ".roleFront", l.RoleFront}, {path + ".roleGroup", l.RoleGroup}, {path + ".rolePrincipalPrefix", l.RolePrincipalPrefix}}
	inTailnet := l != args.Listener
	if inTailnet && len(l.ClientNamespaces) == 0 {
		given := make([]string, 0, len(inputs)+len(roleFront))
		for _, in := range inputs {
			if in.set {
				given = append(given, in.name)
			}
		}
		for _, in := range roleFront {
			if in.value != "" {
				given = append(given, in.name)
			}
		}
		if l.RoleFrontNamespace != "" {
			given = append(given, path+".roleFrontNamespace")
		}
		if len(l.RoleFrontPods) > 0 {
			given = append(given, path+".roleFrontPods")
		}
		if len(given) > 0 {
			return nil, core.InputErrorf(given[0], "%s is given on a tailnet.listener with no clientNamespaces, which serves the tailnet hosts with no credential, so it would check nothing; declare the listener as listener, or give it clientNamespaces, to require a token of its callers", given[0])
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
	front, env, err := listenerRoleFront(roleFront[0], roleFront[1], roleFront[2])
	if err != nil {
		return nil, err
	}
	if err := checkRoleFrontPods(l, path, front); err != nil {
		return nil, err
	}
	credential := &clusteredHubListenerCredential{issuer: l.OidcIssuer, audience: l.OidcAudience, accounts: l.OidcAccounts, roleFront: env, enforce: front.Enforced()}
	if len(l.RoleFrontPods) > 0 {
		credential.frontNamespace, credential.frontPods = args.Namespace, l.RoleFrontPods
		if l.RoleFrontNamespace != "" {
			credential.frontNamespace = l.RoleFrontNamespace
		}
	}
	return credential, nil
}

func checkRoleFrontPods(l *ClusteredHubListenerArgs, path string, front rolefront.Front) error {
	if l.RoleFrontNamespace != "" {
		if !dnsLabel(l.RoleFrontNamespace) {
			return core.InputErrorf(path+".roleFrontNamespace", "%s.roleFrontNamespace %q must be a DNS label, the namespace of the front's pods", path, l.RoleFrontNamespace)
		}
		if len(l.RoleFrontPods) == 0 {
			return core.InputErrorf(path+".roleFrontNamespace", "%s.roleFrontNamespace needs %s.roleFrontPods: it names the namespace of the pods that %s.roleFrontPods selects", path, path, path)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(l.RoleFrontPods)) {
		if !kubernetesLabel(key, l.RoleFrontPods[key]) {
			return core.InputErrorf(path+".roleFrontPods", "%s.roleFrontPods %q=%q must be a Kubernetes label: an optional DNS subdomain and / before a name, and a value, "+
				"each of letters, digits, '-', '_' and '.', at most 63, starting and ending with a letter or digit", path, key, l.RoleFrontPods[key])
		}
	}
	if front.Enforced() && len(l.RoleFrontPods) == 0 {
		return core.InputErrorf(path+".roleFrontPods", "%s.roleFrontPods is required when %s.roleFront is enforce: the listener then takes each caller's roles from the %s header, "+
			"which any peer that its NetworkPolicy admits could send itself, so the NetworkPolicy admits the front's pods alone", path, path, rolefront.Header)
	}
	return nil
}

func kubernetesLabel(key, value string) bool {
	name := key
	if prefix, rest, found := strings.Cut(key, "/"); found {
		if !dnsSubdomain(prefix) {
			return false
		}
		name = rest
	}
	return kubernetesLabelRule.MatchString(name) && kubernetesLabelRule.MatchString(value)
}

func issuerURL(raw string) bool {
	issuer, err := url.Parse(raw)
	return err == nil && issuer.Scheme == "https" && issuer.Host != "" && !urlCarriesExtras(raw, issuer)
}

func holdsSpaceOrControl(value string) bool {
	return strings.ContainsFunc(value, unicode.IsSpace) || strings.ContainsFunc(value, unicode.IsControl)
}
