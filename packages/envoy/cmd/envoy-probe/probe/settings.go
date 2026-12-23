package probe

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
)

// The settings the probe reads from its environment (README.md). The hub's NATS credential and
// its reach are bus.Dial's own variables, and a broker session credential's are
// internal/cipherclient's; neither is read here.
const (
	ListenerURLSetting  = "ENVOY_PROBE_LISTENER_URL"
	NATSURLsSetting     = "NATS_URLS"
	SessionSetting      = "ENVOY_PROBE_SESSION_ID"
	RoleSetting         = "ENVOY_PROBE_ROLE"
	SenderSetting       = "ENVOY_PROBE_SENDER_ID"
	IntervalSetting     = "ENVOY_PROBE_INTERVAL"
	ReceiptBoundSetting = "ENVOY_PROBE_RECEIPT_BOUND"
	MetricsAddrSetting  = "ENVOY_PROBE_METRICS_ADDR"
	TokenFileSetting    = "ENVOY_PROBE_TOKEN_FILE"
	// ControlAddrSetting is the observation build's control server's loopback address; every
	// other build refuses it at its start (cmd/envoy-probe).
	ControlAddrSetting = "ENVOY_PROBE_CONTROL_ADDR"
)

// The defaults of the two durations: a send of each path every 15 s, so a stop of delivery fires
// its rule within 15 + 60 + a scrape and an evaluation, and a message overdue 60 s after its send.
const (
	DefaultInterval     = 15 * time.Second
	DefaultReceiptBound = 60 * time.Second
)

// Settings is what the probe runs with.
type Settings struct {
	// ListenerURL is the target listener's base URL, which serves /v1; NATSURLs its hub.
	ListenerURL string
	NATSURLs    []string
	// SessionID is the probe's own session, which holds Role and receives every probe message;
	// SenderID the second session of its own it sends them as.
	SessionID string
	SenderID  string
	Role      string
	// Interval is how often each path is sent; ReceiptBound how long after its send a message
	// with no receipt is overdue.
	Interval     time.Duration
	ReceiptBound time.Duration
	// MetricsAddr is where /metrics is served.
	MetricsAddr string
	// TokenFile is the file holding the bearer the listener admits, presented by both sessions;
	// empty presents a broker session credential for each session instead.
	TokenFile string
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
	for _, raw := range strings.Split(value(NATSURLsSetting), ",") {
		if raw = strings.TrimSpace(raw); raw != "" {
			s.NATSURLs = append(s.NATSURLs, raw)
		}
	}
	if len(s.NATSURLs) == 0 {
		return Settings{}, fmt.Errorf("%s is required: the hub's NATS URLs, comma separated", NATSURLsSetting)
	}
	for _, id := range []struct {
		name   string
		target *string
	}{{SessionSetting, &s.SessionID}, {SenderSetting, &s.SenderID}} {
		if *id.target, err = required(id.name); err != nil {
			return Settings{}, err
		}
		if _, ok := bus.SessionConsumerName(*id.target); !ok {
			return Settings{}, fmt.Errorf(`%s names no session a consumer can be named for: it holds a ".", "*", ">", "/", "\" or whitespace`, id.name)
		}
	}
	if s.SenderID == s.SessionID {
		return Settings{}, fmt.Errorf("%s and %s name one session: a role message its holder sends is an echo the listener does not deliver, so the sender is a session of its own", SessionSetting, SenderSetting)
	}
	if s.Role, err = required(RoleSetting); err != nil {
		return Settings{}, err
	}
	if claim, err := contracts.RoleClaimOf(s.Role); err != nil || !roles.Valid(claim.Role) {
		return Settings{}, fmt.Errorf("%s must name a role a claim can take: %s, after its project and a dot when it names one", RoleSetting, roles.PatternString)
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
	s.TokenFile = value(TokenFileSetting)
	return s, nil
}

// listenerURL is raw, the listener's base URL, without its trailing slashes, or a refusal of one
// that is no absolute http or https URL. The refusal names the setting, never the value, which
// can carry a credential in its userinfo.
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

// duration is raw as a positive duration, fallback when raw is empty.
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
