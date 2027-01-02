package probe

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	// NativeSessionSetting is the id of one more session, which the probe holds on the mail path that
	// the broker names for it; unset, it holds none.
	NativeSessionSetting = "ENVOY_PROBE_NATIVE_SESSION_ID"
	// NativeNATSURLsSetting names the NATS servers that this session alone dials, on the native path;
	// empty, it dials those of NATSURLsSetting there.
	NativeNATSURLsSetting = "NATIVE_NATS_URLS"
	// NativeRoleSetting is a role that this session claims at the role service once it is on the native path,
	// and to which it then sends; unset, it claims none.
	NativeRoleSetting = "ENVOY_PROBE_NATIVE_ROLE"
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
	ListenerURL  string
	NATSURLs     []string
	SessionID    string
	SenderID     string
	Role         string
	Interval     time.Duration
	ReceiptBound time.Duration
	MetricsAddr  string
	TokenFile    string

	NativeSessionID string
	NativeNATSURLs  []string
	NativeRole      string
}

func (s Settings) paths() []int {
	var served []int
	if s.SessionID != "" {
		served = append(served, directPath, rolePath)
	}
	if s.NativeSessionID != "" {
		served = append(served, nativeSessionPath)
	}
	if s.NativeRole != "" {
		served = append(served, nativeRolePath)
	}
	return served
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
	s.NativeSessionID = value(NativeSessionSetting)
	if s.NativeSessionID == "" || value(SessionSetting)+value(SenderSetting)+value(RoleSetting) != "" {
		if err := s.loadListenerSessions(required); err != nil {
			return Settings{}, err
		}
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
	nativeServers := value(NativeNATSURLsSetting)
	s.NativeNATSURLs = natsURLs(nativeServers)
	switch {
	case s.NativeSessionID == "" && nativeServers != "":
		return Settings{}, fmt.Errorf("%s is set and %s is not: only the session on the native path dials those servers, so name that session or leave them out", NativeNATSURLsSetting, NativeSessionSetting)
	case nativeServers != "" && len(s.NativeNATSURLs) == 0:
		return Settings{}, fmt.Errorf("%s is set and names no server: give the NATS URLs, comma separated, or leave it empty", NativeNATSURLsSetting)
	case s.NativeSessionID == "":
	case !native.ValidNativeSessionID(s.NativeSessionID):
		return Settings{}, fmt.Errorf("%s names no session of the native path: its id has at most %d letters, digits and the characters \"-\", \"_\", \"=\" and \"/\"", NativeSessionSetting, native.NativeSessionIDMaxBytes)
	case strings.Contains(s.NativeSessionID, "/"):
		return Settings{}, fmt.Errorf(`%s names no session that a consumer can be named for: it holds a "/", and the listener serves this session until it is on the native path`, NativeSessionSetting)
	case s.NativeSessionID == s.SessionID, s.NativeSessionID == s.SenderID:
		return Settings{}, fmt.Errorf("%s names the session of %s or of %s: each session holds one place in the probe, so this one is a third", NativeSessionSetting, SessionSetting, SenderSetting)
	case s.TokenFile != "":
		return Settings{}, fmt.Errorf("%s and %s are both set: the hub admits a session to the native path by a broker credential of its own, which a probe with a bearer file does not trade for, so unset one of them", NativeSessionSetting, TokenFileSetting)
	}
	if s.NativeRole = value(NativeRoleSetting); s.NativeRole == "" {
		return s, nil
	}
	if s.NativeSessionID == "" {
		return Settings{}, fmt.Errorf("%s is set and %s is not: only the session on the native path claims that role, so name that session or leave the role out", NativeRoleSetting, NativeSessionSetting)
	}
	key, err := roleKey(NativeRoleSetting, s.NativeRole)
	if err != nil {
		return Settings{}, err
	}
	if other, err := roleKey(RoleSetting, s.Role); err == nil && other == key {
		return Settings{}, fmt.Errorf("%s names the role of %s: two sessions of the probe would take it from each other, so this one is a role of its own", NativeRoleSetting, RoleSetting)
	}
	return s, nil
}

func (s *Settings) loadListenerSessions(required func(name string) (string, error)) (err error) {
	for _, id := range []struct {
		name   string
		target *string
	}{{SessionSetting, &s.SessionID}, {SenderSetting, &s.SenderID}} {
		if *id.target, err = required(id.name); err != nil {
			return err
		}
		if _, ok := bus.SessionConsumerName(*id.target); !ok {
			return fmt.Errorf(`%s names no session a consumer can be named for: it holds a ".", "*", ">", "/", "\" or whitespace`, id.name)
		}
	}
	if s.SenderID == s.SessionID {
		return fmt.Errorf("%s and %s name one session: a role message its holder sends is an echo the listener does not deliver, so the sender is a session of its own", SessionSetting, SenderSetting)
	}
	if s.Role, err = required(RoleSetting); err != nil {
		return err
	}
	_, err = roleKey(RoleSetting, s.Role)
	return err
}

func roleKey(setting, role string) (string, error) {
	claim, err := contracts.RoleClaimOf(role)
	if err != nil || !roles.Valid(claim.Role) {
		return "", fmt.Errorf("%s must name a role a claim can take: %s, after its project and a dot when it names one", setting, roles.PatternString)
	}
	return claim.Key, nil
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
