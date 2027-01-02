package probe

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The settings the probe reads from its environment (README.md). The hub's reach is bus.Dial's own
// variables, and a broker session credential's are internal/cipherclient's; neither is read here.
const (
	ListenerURLSetting  = "ENVOY_PROBE_LISTENER_URL"
	NATSURLsSetting     = "NATS_URLS"
	SenderSetting       = "ENVOY_PROBE_SENDER_ID"
	IntervalSetting     = "ENVOY_PROBE_INTERVAL"
	ReceiptBoundSetting = "ENVOY_PROBE_RECEIPT_BOUND"
	MetricsAddrSetting  = "ENVOY_PROBE_METRICS_ADDR"
	// NativeSessionSetting is the id of the session that the probe holds on the native path and sends
	// its messages to.
	NativeSessionSetting = "ENVOY_PROBE_NATIVE_SESSION_ID"
	// NativeNATSURLsSetting names the NATS servers that this session dials; empty, it dials those of
	// NATSURLsSetting.
	NativeNATSURLsSetting = "NATIVE_NATS_URLS"
	// ControlAddrSetting is the observation build's control server's loopback address; every
	// other build refuses it at its start (cmd/envoy-probe).
	ControlAddrSetting = "ENVOY_PROBE_CONTROL_ADDR"
)

// The defaults of the two durations: a send every 15 s, so a stop of delivery fires its rule within
// 15 + 60 + a scrape and an evaluation, and a message overdue 60 s after its send.
const (
	DefaultInterval     = 15 * time.Second
	DefaultReceiptBound = 60 * time.Second
)

// Settings is what the probe runs with.
type Settings struct {
	ListenerURL  string
	NATSURLs     []string
	SenderID     string
	Interval     time.Duration
	ReceiptBound time.Duration
	MetricsAddr  string

	NativeSessionID string
	NativeNATSURLs  []string
}

// LoadSettings reads the probe's settings from getenv, refusing each one that is missing or
// unusable, naming it.
func LoadSettings(getenv func(string) string) (Settings, error) {
	value := func(name string) string { return strings.TrimSpace(getenv(name)) }
	required := func(name string) (string, error) {
		if v := value(name); v != "" {
			return v, nil
		}
		return "", fmt.Errorf("%s is required", name)
	}
	var s Settings
	var err error
	if s.ListenerURL, err = listenerURL(value(ListenerURLSetting)); err != nil {
		return Settings{}, err
	}
	if s.NATSURLs = natsURLs(value(NATSURLsSetting)); len(s.NATSURLs) == 0 {
		return Settings{}, fmt.Errorf("%s is required: the hub's NATS URLs, comma separated", NATSURLsSetting)
	}
	if s.SenderID, err = required(SenderSetting); err != nil {
		return Settings{}, err
	}
	if s.NativeSessionID, err = required(NativeSessionSetting); err != nil {
		return Settings{}, err
	}
	if s.Interval, err = duration(value(IntervalSetting), IntervalSetting, DefaultInterval); err != nil {
		return Settings{}, err
	}
	if s.ReceiptBound, err = duration(value(ReceiptBoundSetting), ReceiptBoundSetting, DefaultReceiptBound); err != nil {
		return Settings{}, err
	}
	if s.MetricsAddr, err = required(MetricsAddrSetting); err != nil {
		return Settings{}, err
	}
	nativeServers := value(NativeNATSURLsSetting)
	s.NativeNATSURLs = natsURLs(nativeServers)
	switch {
	case nativeServers != "" && len(s.NativeNATSURLs) == 0:
		return Settings{}, fmt.Errorf("%s is set and names no server: give the NATS URLs, comma separated, or leave it empty", NativeNATSURLsSetting)
	case !native.ValidNativeSessionID(s.NativeSessionID):
		return Settings{}, fmt.Errorf("%s names no session of the native path: its id has at most %d letters, digits and the characters \"-\", \"_\", \"=\" and \"/\"", NativeSessionSetting, native.NativeSessionIDMaxBytes)
	case s.NativeSessionID == s.SenderID:
		return Settings{}, fmt.Errorf("%s and %s name one session: the probe sends as a session of its own to the one that it holds", NativeSessionSetting, SenderSetting)
	}
	return s, nil
}

func natsURLs(raw string) []string {
	var servers []string
	for _, server := range strings.Split(raw, ",") {
		if server = strings.TrimSpace(server); server != "" {
			servers = append(servers, server)
		}
	}
	return servers
}

func listenerURL(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("%s is required: the target listener's base URL", ListenerURLSetting)
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.ForceQuery || parsed.RawQuery != "" || strings.Contains(raw, "#") {
		return "", fmt.Errorf("%s is no absolute http or https URL with no query or fragment", ListenerURLSetting)
	}
	return strings.TrimRight(raw, "/"), nil
}

func duration(raw, name string, fallback time.Duration) (time.Duration, error) {
	if raw == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s=%q is no positive duration", name, raw)
	}
	return d, nil
}
