// Package core holds the logic Envoy's infrastructure components share that touches no cloud.
package core

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
)

// DefaultListenerPort is the port the listener serves on when PORT is unset (cmd/listener/main.go,
// `config.Load(9020)`), and so a component's default for its port.
const DefaultListenerPort = 9020

// EnvNATSSeed names the variable holding the nkey seed of the NATS user the listener connects as,
// the one its bus client reads the seed from. Its value is a secret, so Env never renders it: the
// component appends it.
const EnvNATSSeed = bus.NkeySeedEnvVar

// ListenerConfig is the part of a listener's environment a component knows when it is constructed.
// NATS_URLS is not in it: the URLs may come from another resource or stack and so be known only
// later. A component checks the config once, before it registers anything, and Env adds the URLs
// when they are known.
type ListenerConfig struct {
	MachineID   string // ENVOY_MACHINE_ID
	Port        int    // PORT, 1-65535: a component resolves its default, DefaultListenerPort
	ListenHost  string // "" leaves ENVOY_LISTEN_HOST unset, so the listener binds 127.0.0.1
	SOCKS5Proxy string // "" leaves ENVOY_NATS_SOCKS5_PROXY unset
	// AllowedHosts are the names a client may reach the listener's /v1 interface by,
	// ENVOY_ALLOWED_HOSTS. An empty list leaves the variable unset, and a listener that requires
	// no bearer then answers 421 to every request whose Host is not loopback
	// (cmd/listener/apiauth.go, servesHost); an entry is rendered as written, since the listener
	// normalizes what it reads.
	AllowedHosts []string
	// NATSReplicas is ENVOY_NATS_REPLICAS, at most bus.MaxReplicas. 0 leaves the variable unset.
	// The setting is retired in a serving program: the listener makes no stream or bucket, logs a
	// set value once as retired and changes nothing (cmd/listener's warnRetiredSettings); the
	// provisioning step holds every store's copies. It is still rendered, so a deployed config that
	// sets it renders what it rendered.
	NATSReplicas int
	// StreamMaxBytes is ENVOY_STREAM_MAX_BYTES. 0 leaves the variable unset. It is retired in a
	// serving program as NATSReplicas is: logged once as retired, changing nothing; the provisioning
	// step holds the notification stream's byte limit.
	StreamMaxBytes int
	// NotificationsRetention is the retention the listener holds the notification stream it owns
	// to, ENVOY_NOTIFICATIONS_RETENTION: "limits", which leaves a deployed stream's retention as it
	// is, or "interest", which switches the stream to interest retention once the listener's
	// retention durable exists. "" leaves the variable unset, and the listener then runs limits.
	// CheckNotificationsRetention holds the rule.
	NotificationsRetention string
	// SenderMessagesPerMinute and SenderMessageBurst are the listener's limit on the messages
	// each agent session sends through it, bus.SenderMessagesPerMinuteEnvVar and
	// bus.SenderMessageBurstEnvVar: how many a minute, at most bus.MaxSenderMessagesPerMinute, and
	// how many at once. 0 leaves a variable unset: with no rate the listener limits nothing, and
	// with a rate and no burst it takes the rate as the burst.
	SenderMessagesPerMinute int
	SenderMessageBurst      int
	// AgentSecretsURL, AgentSecretsAudience and PublicURL are the listener's broker check,
	// which the listener reads as one all-or-nothing set (cmd/listener/brokerauth.go,
	// resolveListenerBrokerConfig): the secrets broker a caller's broker access token is
	// introspected at, ENVOY_AGENT_SECRETS_URL; the audience this listener's own Google
	// identity token is minted for, ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE, which is the
	// identity each introspection presents; and this listener's own origin,
	// ENVOY_PUBLIC_URL, which a DPoP proof's target URI is checked against. Set all three or
	// none: CheckBroker holds that rule. All three empty leaves every variable unset, and the
	// listener then takes no broker token at all.
	//
	// The audience is a VM's identity. A listener in a pod presents a projected
	// ServiceAccount token instead, through a variable of its own, and the listener refuses
	// that file beside the audience, so a component renders one identity and never both.
	AgentSecretsURL      string
	AgentSecretsAudience string
	PublicURL            string
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	// StreamsOperatorMade is bus.StreamsOperatorMadeEnvVar: true renders
	// ENVOY_STREAMS_OPERATOR_MADE=1, for a listener beside the NATS auth service, which, once its
	// broker's BROKER_NATS_STREAMS_OPERATOR_MADE is true, answers no client but the operator with a
	// stream create or update, so the listener's start reads its streams and makes none (the
	// operator's envoy-infra streams update makes them). False leaves the variable unset, and the
	// listener makes and reconciles its streams as before.
	StreamsOperatorMade bool
=======
	// StreamsOperatorMade is bus.StreamsOperatorMadeEnvVar: true renders
	// ENVOY_STREAMS_OPERATOR_MADE=1, false leaves the variable unset. The setting is retired: no
	// listener makes or changes a stream or a bucket, so both are the one mode there is, and the
	// listener logs a set 1 once as retired (bus.CheckStreamsOperatorMade, cmd/listener's
	// warnRetiredSettings).
	StreamsOperatorMade bool
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	// HostListener renders ENVOY_LISTENER_ROLE=host (bus.ListenerRoleEnvVar): the listener of a
	// host, connecting as the NATS user that host's sessions share (HostPermissions), which runs
	// fixed consumer names for good and reads no cutover marker its user may not read. host:Listener
	// sets it only under its hostUser input; every other listener leaves it false and renders no role.
	HostListener bool
	// ConsumerNames is how the listener names the JetStream consumers it creates,
	// EnvConsumerNames: "fixed" or "fresh". "" leaves the variable unset, and the listener then
	// runs fixed. CheckConsumerNames holds the rule.
	ConsumerNames string
}

// TailnetHostName is the address a client reaches the listener of the tailnet machine hostname by,
// a tailnet's MagicDNS giving every machine a name under its tailnet's DNS name, and so the entry
// that machine's listener must serve for a client to be answered at all.
func TailnetHostName(hostname, tailnetDNSName string) string {
	return hostname + "." + tailnetDNSName
}

// hostEntry is an allowed host's shape: a name or an IPv4 address, or an IPv6 address with or
// without its brackets, and never a port, a scheme or a path. dnsName is a host name
// allowedHostName has normalized: dot-separated labels of letters, digits and inner hyphens.
// Both mirror packages/envoy/internal/config, whose parseAllowedHosts refuses at boot what Check
// refuses here, and which core may not import, since the plugin's release is cut from what
// `go list -deps ./cmd/...` names; core/allowed_hosts_agreement_test.go holds the two to one rule.
var (
	hostEntry = regexp.MustCompile(`^(\[[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*\]|[0-9A-Fa-f:.]+|[A-Za-z0-9.-]+)$`)
	dnsName   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
)

// allowedHostName is an entry as the listener compares it, config.HostName's normalization: the
// port stripped, the brackets taken off an IPv6 address, ASCII letters lower-cased, and one
// trailing dot dropped. Only ASCII is folded, as DNS folds it.
func allowedHostName(entry string) string {
	if name, _, err := net.SplitHostPort(entry); err == nil {
		entry = name
	} else if strings.HasPrefix(entry, "[") && strings.HasSuffix(entry, "]") {
		entry = entry[1 : len(entry)-1]
	}
	return strings.TrimSuffix(strings.Map(asciiLower, entry), ".")
}

func asciiLower(r rune) rune {
	if 'A' <= r && r <= 'Z' {
		return r + 'a' - 'A'
	}
	return r
}

// CheckAllowedHosts refuses every entry of hosts the listener would refuse in its own
// ENVOY_ALLOWED_HOSTS at boot, so a component that renders one is refused before it registers
// anything rather than deploying a listener that will not start. It is the one rule, and input is
// the caller's own path for the list — "allowedHosts" for a listener's config, and the
// component's spelling, such as "listener.allowedHosts", where the component renders entries of
// its own beside the operator's: each refusal names input and the entry's index within hosts, so
// an operator reads the index of the entry they wrote. A seed is refused first, naming the entry
// and never its value, since the refusal below quotes it.
//
// This mirrors parseAllowedHosts in packages/envoy/internal/config, by hand: core may not import
// that package, since a non-test import would put it in `go list -deps ./cmd/...`, the path list
// a plugin release is cut from (packages/envoy/infra/README.md, "Changing the module"), so an
// edit to the listener's config would cut a plugin release. core/allowed_hosts_agreement_test.go
// runs the same entries through both rules and keeps the copy honest, the asymmetry included: the
// rule here runs one way, since parseAllowedHosts trims an entry and skips an empty one before it
// applies the shape rule, while this applies it to the entry as written. That extra strictness is
// deliberate — Env renders the list comma-joined into the unit's docker run argument, where a
// space would split the argument and an empty entry would render a stray comma.
func CheckAllowedHosts(input string, hosts []string) error {
	for i, entry := range hosts {
		if bus.HoldsSeed(entry) {
			return InputErrorf(input, "%w", SeedRefusal(fmt.Sprintf("%s[%d]", input, i)))
		}
		_, _, withPort := net.SplitHostPort(entry)
		name := allowedHostName(entry)
		if withPort == nil || !hostEntry.MatchString(entry) || (net.ParseIP(name) == nil && !dnsName.MatchString(name)) {
			return InputErrorf(input, "%s[%d] is %q: want a host name or address with no port, scheme or path", input, i, entry)
		}
	}
	return nil
}

// brokerVars are the three variables of the listener's broker check, in the order Env renders
// them, each with the schema input a refusal names it by. The names are copied from
// packages/envoy/cmd/listener/brokerauth.go by hand, as the allowed-host rule above copies its
// own: core may not import that package, since it is a main package and since a non-test import
// would put it in `go list -deps ./cmd/...`, the path list a plugin release is cut from
// (packages/envoy/infra/README.md, "Changing the module").
var brokerVars = [3]struct{ input, variable string }{
	{"agentSecretsUrl", "ENVOY_AGENT_SECRETS_URL"},
	{"agentSecretsAudience", "ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE"},
	{"publicUrl", "ENVOY_PUBLIC_URL"},
}

// CheckBroker refuses a broker check the listener would refuse at boot. prefix is the caller's
// own path for the three inputs — "" for a listener's config, and a component's spelling, such
// as "listener.", where it carries them under one input — so each refusal names the input as the
// operator wrote it, as CheckAllowedHosts names the list.
//
// The listener reads the three as one all-or-nothing set (cmd/listener/brokerauth.go,
// resolveListenerBrokerConfig), so a partial set is refused here, naming the missing input and
// the one that asks for it, rather than deploying a listener that refuses its own environment at
// boot. A value holding an nkey seed is refused first, naming the input and never the value, for
// Check's reason; and one holding whitespace or a control character is refused because a
// component renders each as one KEY=value argument of the unit's docker run command, where a
// space splits the argument and a line break ends the heredoc a watchdog writes it into, and
// because the listener trims what it reads, so a blank value is no value there at all.
func CheckBroker(prefix, brokerURL, audience, origin string) error {
	values := [3]string{brokerURL, audience, origin}
	for i, v := range brokerVars {
		input := prefix + v.input
		if bus.HoldsSeed(values[i]) {
			return InputErrorf(input, "%w", SeedRefusal(input))
		}
		if strings.ContainsFunc(values[i], unicode.IsSpace) || strings.ContainsFunc(values[i], unicode.IsControl) {
			return InputErrorf(input, "%s holds whitespace or a control character, which %s cannot carry (not echoed)", input, v.variable)
		}
	}
	set := -1
	for i, value := range values {
		if value != "" {
			set = i
			break
		}
	}
	if set < 0 {
		return nil
	}
	for i, value := range values {
		if value == "" {
			return InputErrorf(prefix+brokerVars[i].input,
				"%s is required when %s is set: the listener takes a broker access token only with %s, %s and %s together, and refuses a partial set when it boots",
				prefix+brokerVars[i].input, prefix+brokerVars[set].input,
				brokerVars[0].variable, brokerVars[1].variable, brokerVars[2].variable)
		}
	}
	return nil
}

// CheckSenderLimit refuses a sender limit a component's operator gave that the listener would
// refuse at boot or that limits nothing, and answers the two values for ListenerConfig, 0 for an
// input left unset. prefix is the caller's own path for the two inputs, as CheckBroker's is, so
// each refusal is an InputError naming prefix+"senderMessagesPerMinute" or
// prefix+"senderMessageBurst" as the operator wrote it.
//
// An unset rate is how an operator sets no limit, so a rate of 0 is refused as one above
// bus.MaxSenderMessagesPerMinute is, which the listener refuses. A burst below 1 is refused, and
// so is a burst with no rate, which the listener refuses when it boots; a rate with no burst
// leaves the listener to take the rate as the burst.
func CheckSenderLimit(prefix string, perMinute, burst *int) (int, int, error) {
	rateInput, burstInput := prefix+"senderMessagesPerMinute", prefix+"senderMessageBurst"
	var rate, size int
	if perMinute != nil {
		if *perMinute < 1 || *perMinute > bus.MaxSenderMessagesPerMinute {
			return 0, 0, InputErrorf(rateInput, "%s %d is outside 1-%d; leave it unset for no limit",
				rateInput, *perMinute, bus.MaxSenderMessagesPerMinute)
		}
		rate = *perMinute
	}
	if burst != nil {
		if *burst < 1 {
			return 0, 0, InputErrorf(burstInput, "%s %d is below 1; leave it unset for a burst of the rate", burstInput, *burst)
		}
		if perMinute == nil {
			return 0, 0, InputErrorf(burstInput, "%s is given without %s, and the listener refuses a burst with no rate when it boots",
				burstInput, rateInput)
		}
		size = *burst
	}
	return rate, size, nil
}

// CheckNotificationsRetention refuses a retention setting for the notification stream that the
// listener would refuse at boot, or that sets nothing. input is the caller's own path for the
// setting, as CheckConsumerNames takes it. "limits" and "interest" are taken exactly as written:
// case and surrounding whitespace count, since a component renders the value as one KEY=value
// argument. Every other value, the empty string included, is refused as an InputError naming
// input, since an operator who wants the listener's default leaves the setting unset. A value
// holding an nkey seed is refused first, naming input and never the value, since the refusal
// below quotes it.
func CheckNotificationsRetention(input, value string) error {
	if bus.HoldsSeed(value) {
		return InputErrorf(input, "%w", SeedRefusal(input))
	}
	if value == bus.NotificationsRetentionLimits || value == bus.NotificationsRetentionInterest {
		return nil
	}
	return InputErrorf(input, "%s %q must be %q or %q (%s); leave it unset for %s",
		input, value, bus.NotificationsRetentionLimits, bus.NotificationsRetentionInterest, bus.NotificationsRetentionEnvVar,
		bus.NotificationsRetentionLimits)
}

// Check refuses a config the listener cannot run on. Each refusal is an InputError.
//
// CheckMachineIDInMode owns the machine-id rule, in the config's own consumer-name mode
// (ConsumerNames), and CheckAllowedHosts the allowed-host rule.
// Port is always given, since a health check calls it. No value may hold a control
// character: a watchdog writes the environment, one variable per line, into a heredoc of a script
// that runs as root on the host, where a line break would end the heredoc and run what follows it.
// Nor may one hold an nkey seed (bus.HoldsSeed), which the environment would carry, in the
// container's inputs and the watchdog's env file; that refusal names the field and never quotes
// the value, and comes before any other refusal of that field. NATSReplicas and StreamMaxBytes
// are refused below 0, which is no count, and NATSReplicas above bus.MaxReplicas, which NATS
// refuses when the listener creates its stream. NotificationsRetention is "" or a value
// CheckNotificationsRetention takes. SenderMessagesPerMinute is refused below 0 and
// above bus.MaxSenderMessagesPerMinute, and SenderMessageBurst below 0 and above 0 with a rate of
// 0, each of which the listener refuses when it boots; CheckSenderLimit holds a component's own
// rule for the two inputs, which also refuses a 0 an operator gave. CheckBroker owns the broker
// check's rule, under core's own input names, so a component that renders those three under an
// input of its own calls it with its own prefix first. CheckConsumerNames owns the consumer-name
// rule, under core's own name, consumerNames, which a component checks under its own path first.
func (c ListenerConfig) Check() error {
	if bus.HoldsSeed(c.MachineID) {
		return InputErrorf("machineId", "%w", SeedRefusal("machineId"))
	}
	if err := CheckMachineIDInMode("machineId", c.MachineID, c.ConsumerNames); err != nil {
		return err
	}
	if c.Port < 1 || c.Port > 65535 {
		return InputErrorf("port", "port %d is outside 1-65535", c.Port)
	}
	if bus.HoldsSeed(c.ListenHost) {
		return InputErrorf("listenHost", "%w", SeedRefusal("listenHost"))
	}
	if strings.ContainsFunc(c.ListenHost, unicode.IsControl) {
		return InputErrorf("listenHost", "listenHost contains a control character: %q", c.ListenHost)
	}
	if err := CheckAllowedHosts("allowedHosts", c.AllowedHosts); err != nil {
		return err
	}
	if c.SOCKS5Proxy != "" {
		if err := bus.CheckSOCKS5Proxy(c.SOCKS5Proxy); err != nil {
			return InputErrorf("socks5Proxy", "%s %w", bus.SOCKS5ProxyEnvVar, err)
		}
	}
	if c.NATSReplicas < 0 || c.NATSReplicas > bus.MaxReplicas {
		return InputErrorf("natsReplicas", "natsReplicas %d is outside 0-%d", c.NATSReplicas, bus.MaxReplicas)
	}
	if c.StreamMaxBytes < 0 {
		return InputErrorf("streamMaxBytes", "streamMaxBytes %d is below 0", c.StreamMaxBytes)
	}
	if c.NotificationsRetention != "" {
		if err := CheckNotificationsRetention("notificationsRetention", c.NotificationsRetention); err != nil {
			return err
		}
	}
	if c.SenderMessagesPerMinute < 0 || c.SenderMessagesPerMinute > bus.MaxSenderMessagesPerMinute {
		return InputErrorf("senderMessagesPerMinute", "senderMessagesPerMinute %d is outside 0-%d",
			c.SenderMessagesPerMinute, bus.MaxSenderMessagesPerMinute)
	}
	if c.SenderMessageBurst < 0 {
		return InputErrorf("senderMessageBurst", "senderMessageBurst %d is below 0", c.SenderMessageBurst)
	}
	if c.SenderMessageBurst > 0 && c.SenderMessagesPerMinute == 0 {
		return InputErrorf("senderMessageBurst",
			"senderMessageBurst %d is set with no senderMessagesPerMinute, and the listener refuses a burst with no rate when it boots",
			c.SenderMessageBurst)
	}
	if err := CheckBroker("", c.AgentSecretsURL, c.AgentSecretsAudience, c.PublicURL); err != nil {
		return err
	}
	return CheckConsumerNames("consumerNames", c.ConsumerNames)
}

// Env returns the listener's non-secret environment, KEY=value, in a fixed order, for the config
// and the NATS servers natsURLs. It runs Check first, so no caller renders a config Check refuses;
// a component still runs Check before it registers anything, since Env runs only once the URLs
// are known.
//
// It then checks natsURLs: the listener refuses NATS_URLS blank (internal/config/config.go) and
// splits it on commas, so a URL holding a comma or nothing is refused here, by its index, and so is
// one holding a control character, for Check's reason, or an nkey seed anywhere in it, as a
// password in its userinfo would be. Each refusal is an InputError naming natsUrls, and none quotes
// the URL. ENVOY_ALLOW_REMOTE_NATS=1 is set exactly when a URL names a server bus.LocalNATSURL
// does not vouch for, since the listener refuses such a server without it. ENVOY_ALLOWED_HOSTS
// follows the ENVOY_LISTEN_HOST block, and only when the config lists a host, so a listener
// without one renders what it always rendered. ENVOY_NATS_REPLICAS then ENVOY_STREAM_MAX_BYTES
// follow, each only when its field is above 0, for that reason too, then
// ENVOY_NOTIFICATIONS_RETENTION, only when its field is set, and then the sender limit,
// bus.SenderMessagesPerMinuteEnvVar then bus.SenderMessageBurstEnvVar, each only when its field
// is above 0 too. aws/rendering's ListenerEnv sets no NATSReplicas here and writes its own
// ENVOY_NATS_REPLICAS after all of Env's variables, the sender limit's included. The broker check
// comes next, in brokerVars's order — ENVOY_AGENT_SECRETS_URL,
// ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE, ENVOY_PUBLIC_URL — and only on a config that sets it, then
// the host role, only on a host's listener, and EnvConsumerNames last, only on a config that sets
// it too, so a listener without any of them renders what it always rendered, byte for byte.
func (c ListenerConfig) Env(natsURLs []string) ([]string, error) {
	if err := c.Check(); err != nil {
		return nil, err
	}
	if len(natsURLs) == 0 {
		return nil, InputErrorf("natsUrls", "natsUrls needs at least one URL")
	}
	remote := false
	for i, u := range natsURLs {
		if bus.HoldsSeed(u) {
			return nil, InputErrorf("natsUrls", "%w", SeedRefusal(fmt.Sprintf("natsUrls[%d]", i)))
		}
		if strings.TrimSpace(u) == "" {
			return nil, InputErrorf("natsUrls", "natsUrls[%d] is empty", i)
		}
		if strings.Contains(u, ",") {
			return nil, InputErrorf("natsUrls", "natsUrls[%d] contains a comma, which separates URLs in NATS_URLS", i)
		}
		if strings.ContainsFunc(u, unicode.IsControl) {
			return nil, InputErrorf("natsUrls", "natsUrls[%d] contains a control character", i)
		}
		if !bus.LocalNATSURL(u) {
			remote = true
		}
	}
	env := []string{"PORT=" + strconv.Itoa(c.Port)}
	if c.ListenHost != "" {
		env = append(env, "ENVOY_LISTEN_HOST="+c.ListenHost)
	}
	if len(c.AllowedHosts) > 0 {
		env = append(env, "ENVOY_ALLOWED_HOSTS="+strings.Join(c.AllowedHosts, ","))
	}
	env = append(env,
		"ENVOY_MACHINE_ID="+c.MachineID,
		"NATS_URLS="+strings.Join(natsURLs, ","),
	)
	if remote {
		env = append(env, bus.AllowRemoteEnvVar+"=1")
	} else if c.SOCKS5Proxy != "" {
		return nil, InputErrorf("socks5Proxy", "socks5Proxy needs a remote natsUrls URL because %s is set only with %s=1",
			bus.SOCKS5ProxyEnvVar, bus.AllowRemoteEnvVar)
	}
	if c.SOCKS5Proxy != "" {
		env = append(env, bus.SOCKS5ProxyEnvVar+"="+c.SOCKS5Proxy)
	}
	if c.NATSReplicas > 0 {
		env = append(env, "ENVOY_NATS_REPLICAS="+strconv.Itoa(c.NATSReplicas))
	}
	if c.StreamMaxBytes > 0 {
		env = append(env, "ENVOY_STREAM_MAX_BYTES="+strconv.Itoa(c.StreamMaxBytes))
	}
	if c.NotificationsRetention != "" {
		env = append(env, bus.NotificationsRetentionEnvVar+"="+c.NotificationsRetention)
	}
	if c.SenderMessagesPerMinute > 0 {
		env = append(env, bus.SenderMessagesPerMinuteEnvVar+"="+strconv.Itoa(c.SenderMessagesPerMinute))
	}
	if c.SenderMessageBurst > 0 {
		env = append(env, bus.SenderMessageBurstEnvVar+"="+strconv.Itoa(c.SenderMessageBurst))
	}
	for i, value := range [3]string{c.AgentSecretsURL, c.AgentSecretsAudience, c.PublicURL} {
		if value != "" {
			env = append(env, brokerVars[i].variable+"="+value)
		}
	}
	if c.HostListener {
		env = append(env, bus.ListenerRoleEnvVar+"="+bus.ListenerRoleHost)
	}
	if c.ConsumerNames != "" {
		env = append(env, EnvConsumerNames+"="+c.ConsumerNames)
	}
	return env, nil
}
