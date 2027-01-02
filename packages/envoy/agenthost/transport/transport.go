// Package transport selects the transport that receives an agent host's session messages.
package transport

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/internal/buildversion"
	brokerwire "github.com/sjawhar/envoy/internal/cipherclient"
)

// Kind is the selected inbound transport.
type Kind string

const (
	Relay  Kind = "relay"
	Today  Kind = "today"
	Native Kind = "native"
)

// ErrInboundOff indicates that the session explicitly disabled inbound delivery.
var ErrInboundOff = errors.New("Envoy inbound is off")

// NativeCapabilities lists the host and native library capabilities required to request the native path.
type NativeCapabilities struct {
	DurableRecords            bool
	ConfirmsDurableWrites     bool
	RemovalRequestsAndReports bool
	LibraryAdmitsAgents       bool
	LibrarySessionMailR7ToR11 bool
	LibraryRoleMail           bool
	ListenerSocket            bool
	TakesBackQueued           bool
}

// Config supplies resolved settings and the broker client for one terminal session.
type Config struct {
	Settings     envoysettings.Settings
	Session      string
	Broker       *cipherclient.Client
	Credential   *cipherclient.Config
	Lookup       func(string) (string, bool)
	Build        string
	Native       NativeCapabilities
	Registration abi.Registration
	Sink         abi.Sink
	Store        abi.Store
	Replaces     []string
	FixedRole    string
}

// TodayServers resolves the environment override for today's hub servers.
func (c Config) TodayServers() []string {
	if c.Lookup != nil {
		value, _ := c.Lookup("ENVOY_NATS_URL")
		var urls []string
		for entry := range strings.SplitSeq(value, ",") {
			if url := strings.TrimSpace(entry); url != "" {
				urls = append(urls, url)
			}
		}
		if len(urls) != 0 {
			return urls
		}
	}
	return c.Settings.NatsURLs
}

// Factory creates an unstarted receiver for one session.
type Factory func(Config) (abi.Inbound, error)

// Registry lists the receiver constructors linked into a build. Its zero value is empty.
type Registry struct {
	mu        sync.RWMutex
	factories map[Kind]Factory
}

var linked Registry

// Register adds a constructor to the command's build during package initialization.
func Register(kind Kind, makeInbound Factory) { linked.Register(kind, makeInbound) }

// Paths reports the paths the broker can offer this host and build.
func Paths(cfg Config) []string { return linked.Paths(cfg) }

// SessionBroker constructs the session's client with the path offer of the linked build.
func SessionBroker(cfg Config) (*cipherclient.Client, error) { return linked.SessionBroker(cfg) }

// SessionBroker constructs a broker client where the host supplies its credential configuration.
func (r *Registry) SessionBroker(cfg Config) (*cipherclient.Client, error) {
	if cfg.Broker != nil || cfg.Credential == nil {
		return cfg.Broker, nil
	}
	credential := *cfg.Credential
	credential.Session = cfg.Session
	credential.Paths = r.Paths(cfg)
	credential.Replaces = cfg.Replaces
	return cipherclient.New(credential)
}

// Select checks the settings and a broker answer against the linked transports.
func Select(cfg Config, answer *cipherclient.Token) (Kind, error) { return linked.Select(cfg, answer) }

// New creates one session's controller from the configured transports and the first broker answer.
func New(cfg Config, answer *cipherclient.Token) (*Controller, error) { return linked.New(cfg, answer) }

// Register adds a factory for one kind. Register each kind once.
func (r *Registry) Register(kind Kind, makeInbound Factory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.factories == nil {
		r.factories = make(map[Kind]Factory)
	}
	if _, exists := r.factories[kind]; exists || makeInbound == nil {
		panic("invalid agent-host transport registration for " + string(kind))
	}
	r.factories[kind] = makeInbound
}

func (r *Registry) factory(kind Kind) Factory {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.factories[kind]
}

// Paths returns the path request for this settings and capability combination.
func (r *Registry) Paths(cfg Config) []string {
	if r.nativeUnavailable(cfg) == "" {
		return []string{"legacy", "native"}
	}
	return []string{"legacy"}
}

func (r *Registry) nativeUnavailable(cfg Config) string {
	caps := cfg.Native
	switch {
	case cfg.Settings.Inbound == "listener" || caps.ListenerSocket:
		return "this host receives messages on the listener's socket"
	case r.factory(Native) == nil || !caps.LibraryAdmitsAgents || !caps.LibrarySessionMailR7ToR11 || !caps.LibraryRoleMail:
		return "this build does not carry the native mail library that admits agent programs"
	case !caps.DurableRecords || !caps.ConfirmsDurableWrites:
		return "this host cannot confirm durable writes of its message records"
	case !caps.RemovalRequestsAndReports:
		return "this build cannot request and report subscription removals"
	case !caps.TakesBackQueued:
		return "this host cannot take back a queued message"
	case len(cfg.Settings.NativeNatsURLs) == 0:
		return "no native server is set in envoy.nativeNatsUrls or ENVOY_NATIVE_NATS_URL"
	default:
		return ""
	}
}

func (r *Registry) legacy(cfg Config) (Kind, error) {
	setting, source := cfg.Settings.Inbound, cfg.Settings.InboundSource
	if source == "" {
		source = "Envoy inbound"
	}
	var kind Kind
	switch {
	case setting == "" && cfg.Settings.InboundSource == "":
		if r.factory(Today) != nil {
			return Today, nil
		}
		kind = Relay
	case setting == "listener":
		kind = Relay
	case setting == "nats":
		kind = Today
	case setting == "off":
		return "", fmt.Errorf("%s: %w", source, ErrInboundOff)
	default:
		return "", fmt.Errorf("%s must be one of nats, listener and off", source)
	}
	if r.factory(kind) == nil {
		return "", fmt.Errorf("%s selects %s, which this agent-host build does not carry", source, kind)
	}
	if setting == "listener" && (len(cfg.TodayServers()) != 0 || len(cfg.Settings.NativeNatsURLs) != 0) {
		return "", fmt.Errorf("%s selects listener and a NATS server is set: configure one of the two", source)
	}
	return kind, nil
}

// Select resolves the configured legacy transport and honors a usable broker path answer.
func (r *Registry) Select(cfg Config, answer *cipherclient.Token) (Kind, error) {
	legacy, err := r.legacy(cfg)
	if err != nil {
		return "", err
	}
	if answer == nil || (answer.Path == "" && answer.PathProblem == "") || answer.Path == "legacy" {
		return legacy, nil
	}
	if answer.Path != "native" {
		return "", errors.New("the broker's token answer does not name this session's delivery path")
	}
	if why := r.nativeUnavailable(cfg); why != "" {
		return "", fmt.Errorf("the broker selected native: %s", why)
	}
	if answer.PathProblem != "" && answer.PathProblem != brokerwire.PathAnotherList {
		return "", errors.New("the broker's token answer does not admit this session to native delivery")
	}
	if _, err := answer.Authority(); err != nil {
		return "", errors.New("the broker's token answer does not state what this session may see on the native path")
	}
	return Native, nil
}

// New prepares the first inbound before the session is started.
func (r *Registry) New(cfg Config, answer *cipherclient.Token) (*Controller, error) {
	kind, err := r.Select(cfg, answer)
	if err != nil {
		return nil, err
	}
	if cfg.Build == "" {
		cfg.Build = buildversion.String()
	}
	inbound, err := r.open(cfg, kind)
	if err != nil {
		return nil, err
	}
	return &Controller{registry: r, cfg: cfg, active: &receiver{kind: kind, inbound: inbound}, frames: make(chan abi.Frame)}, nil
}

func (r *Registry) open(cfg Config, kind Kind) (abi.Inbound, error) {
	inbound, err := r.factory(kind)(cfg)
	if err != nil {
		return nil, fmt.Errorf("%s inbound: %w", kind, err)
	}
	return inbound, nil
}
