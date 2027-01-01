package core

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsurl"
)

const DefaultListenerPort = 9020

const EnvNATSSeed = bus.NkeySeedEnvVar

type ListenerConfig struct {
	MachineID               string
	Port                    int
	ListenHost              string
	SOCKS5Proxy             string
	AllowedHosts            []string
	NATSReplicas            int
	StreamMaxBytes          int
	NotificationsRetention  string
	SenderMessagesPerMinute int
	SenderMessageBurst      int
	AgentSecretsURL         string
	AgentSecretsAudience    string
	PublicURL               string
	StreamsOperatorMade     bool
	HostListener            bool
	ConsumerNames           string
	SourceCheck             bool
}

func TailnetHostName(hostname, tailnetDNSName string) string {
	return hostname + "." + tailnetDNSName
}

var (
	hostEntry = regexp.MustCompile(`^(\[[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*\]|[0-9A-Fa-f:.]+|[A-Za-z0-9.-]+)$`)
	dnsName   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)
)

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

var brokerVars = [3]struct{ input, variable string }{
	{"agentSecretsUrl", "ENVOY_AGENT_SECRETS_URL"},
	{"agentSecretsAudience", "ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE"},
	{"publicUrl", "ENVOY_PUBLIC_URL"},
}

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

func (c ListenerConfig) Check() error {
	if bus.HoldsSeed(c.MachineID) {
		return InputErrorf("machineId", "%w", SeedRefusal("machineId"))
	}
	if err := CheckMachineID("machineId", c.MachineID); err != nil {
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

func checkNATSURLs(input, setting string, urls []string) error {
	for i, u := range urls {
		if bus.HoldsSeed(u) {
			return InputErrorf(input, "%w", SeedRefusal(fmt.Sprintf("%s[%d]", input, i)))
		}
		if strings.TrimSpace(u) == "" {
			return InputErrorf(input, "%s[%d] is empty", input, i)
		}
		if strings.Contains(u, ",") {
			return InputErrorf(input, "%s[%d] contains a comma, which separates URLs in %s", input, i, setting)
		}
		if strings.ContainsFunc(u, unicode.IsControl) {
			return InputErrorf(input, "%s[%d] contains a control character", input, i)
		}
	}
	return nil
}

// DispatchNativeNATSURLs is the value of EnvDispatchNativeNATSURLs for a component's nativeNatsUrls, and empty
// where that input is. It refuses a list that Dispatch would refuse at its start, and a server of the
// container's own.
func DispatchNativeNATSURLs(urls []string) (string, error) {
	const input = "nativeNatsUrls"
	if err := checkNATSURLs(input, EnvDispatchNativeNATSURLs, urls); err != nil {
		return "", err
	}
	for i, u := range urls {
		if bus.LocalNATSURL(u) {
			return "", InputErrorf(input, "%s[%d] names a local NATS server, which Dispatch's container would look for in itself", input, i)
		}
	}
	if _, position, why := natsurl.Check(urls); why != "" {
		return "", InputErrorf(input, "%s[%d] cannot be read: %s", input, position-1, why)
	}
	return strings.Join(urls, ","), nil
}

func (c ListenerConfig) Env(natsURLs []string) ([]string, error) {
	if err := c.Check(); err != nil {
		return nil, err
	}
	if len(natsURLs) == 0 {
		return nil, InputErrorf("natsUrls", "natsUrls needs at least one URL")
	}
	if err := checkNATSURLs("natsUrls", EnvNATSURLs, natsURLs); err != nil {
		return nil, err
	}
	remote := slices.ContainsFunc(natsURLs, func(u string) bool { return !bus.LocalNATSURL(u) })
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
	if c.StreamsOperatorMade {
		env = append(env, bus.StreamsOperatorMadeEnvVar+"=1")
	}
	if c.HostListener {
		env = append(env, bus.ListenerRoleEnvVar+"="+bus.ListenerRoleHost)
	}
	if c.ConsumerNames != "" {
		env = append(env, EnvConsumerNames+"="+c.ConsumerNames)
	}
	if c.SourceCheck {
		env = append(env, "ENVOY_LISTENER_SOURCE_CHECK=true")
	}
	return env, nil
}
