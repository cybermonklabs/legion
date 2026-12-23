package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/listenfd"
)

type Service struct {
	MachineID string
	NATSURLs  []string
	// NATSReplicas is ENVOY_NATS_REPLICAS (bus.ParseNATSReplicas): the deployment's replica count
	// for the stream and every bucket the listener opens, which the listener raises them to at
	// start and every keeper period after (bus.ConnectOwningStream).
	NATSReplicas int
	// StreamMaxBytes is ENVOY_STREAM_MAX_BYTES (bus.ParseStreamMaxBytes): the stream's byte limit,
	// or 0 when unset, which sets none and keeps a deployed one.
	StreamMaxBytes int64
	// InterestRetention is ENVOY_NOTIFICATIONS_RETENTION=interest: the session listener switches the
	// stream to interest retention once its retention durable exists (bus.WithInterestRetention).
	// limits, the default, leaves the deployed retention as it is.
	InterestRetention bool
	// NotificationsAllowMsgTTL enables expiry on the Limits stream without owning the off value.
	NotificationsAllowMsgTTL bool
	// SessionMaxAge is ENVOY_SESSION_MAX_AGE (bus.ParseSessionMaxAge): how long the session
	// bucket keeps a registration record, or 0 when unset, which leaves the deployed bucket's own
	// maximum age alone. The listener applies it at open and on every pass of its session reaper.
	// It is refused beside ENVOY_LISTENER_ROLE=host: applying it updates the bucket's stream, which
	// a host's listener may not.
	SessionMaxAge time.Duration
	// ListenHost and Port are the address the listener serves on: the inherited socket's own
	// address with ENVOY_LISTEN_FD, else the one main binds, from ENVOY_LISTEN_HOST (127.0.0.1 when
	// unset) and PORT (Load's default when unset). The API auth fence judges ListenHost, so what it
	// judges is what serves.
	ListenHost string
	Port       int
	// ListenSocket is the listening socket ENVOY_LISTEN_FD names, inspected but not yet adopted:
	// main serves on it in place of binding ListenAddress. Nil when the variable is unset.
	ListenSocket *listenfd.Socket
	// AllowedHosts are the ENVOY_ALLOWED_HOSTS names, each as HostName writes it, that an
	// unauthenticated listener serves /v1 to beside loopback.
	AllowedHosts []string
	// ConsumerNames is ENVOY_CONSUMER_NAMES (consumernames.ModeFromEnv): how the listener names
	// the session consumers it creates, read once here and never again; fixed when unset. A value
	// it does not know refuses the start.
	ConsumerNames consumernames.Mode
	// HostListener is ENVOY_LISTENER_ROLE=host (bus.ParseListenerRole): the listener of a host,
	// connecting as the NATS user its sessions share, which runs fixed names for good, reads no
	// cutover marker and owns no stream. The fresh naming mode and ENVOY_SESSION_MAX_AGE are
	// refused beside it.
	HostListener    bool
	EdgeDispatchURL string
}

func (s Service) ListenAddress() string {
	return net.JoinHostPort(s.ListenHost, strconv.Itoa(s.Port))
}

// Load reads the listener's configuration from its environment, with defaultPort the port when
// PORT is unset. With ENVOY_LISTEN_FD it inspects the inherited socket that names, and
// ENVOY_LISTEN_HOST and PORT, each only when set, must name the socket's address: no default stands
// in for one that is unset, and PORT=0 names no socket. It only inspects the socket; main adopts
// it. It refuses an ENVOY_MACHINE_ID whose NATS names another id can give, or NATS refuses, by the
// rule of the naming mode ENVOY_CONSUMER_NAMES sets (bus.CheckListenerMachineIDInMode), so it reads
// ENVOY_CONSUMER_NAMES before it checks the id.
func Load(defaultPort int) (Service, error) {
	machine := strings.TrimSpace(os.Getenv("ENVOY_MACHINE_ID"))
	if machine == "" {
		return Service{}, fmt.Errorf("ENVOY_MACHINE_ID is required")
	}
	consumerNames, err := consumernames.ModeFromEnv()
	if err != nil {
		return Service{}, err
	}
	if err := bus.CheckListenerMachineIDInMode(machine, consumerNames); err != nil {
		return Service{}, fmt.Errorf("ENVOY_MACHINE_ID %q %w", machine, err)
	}
	raw := strings.TrimSpace(os.Getenv("NATS_URLS"))
	if raw == "" {
		return Service{}, fmt.Errorf("NATS_URLS is required")
	}
	urls := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' })
	for i, item := range urls {
		urls[i] = strings.TrimSpace(item)
	}
	port := defaultPort
	portValue := strings.TrimSpace(os.Getenv("PORT"))
	if portValue != "" {
		next, err := strconv.Atoi(portValue)
		if err != nil {
			return Service{}, fmt.Errorf("invalid PORT: %w", err)
		}
		port = next
	}
	hostValue := strings.TrimSpace(os.Getenv("ENVOY_LISTEN_HOST"))
	listenHost := hostValue
	if listenHost == "" {
		listenHost = "127.0.0.1"
	}
	var listenSocket *listenfd.Socket
	if descriptor, set := os.LookupEnv("ENVOY_LISTEN_FD"); set {
		socket, err := listenfd.Inspect("ENVOY_LISTEN_FD", descriptor)
		if err != nil {
			return Service{}, err
		}
		// An empty value is unset here, as above: an empty ENVOY_LISTEN_HOST means 127.0.0.1, not
		// every interface.
		if err := socket.CheckAgainst(
			listenfd.Setting{Name: "ENVOY_LISTEN_HOST", Value: hostValue, Set: hostValue != ""},
			listenfd.Setting{Name: "PORT", Value: portValue, Set: portValue != ""},
		); err != nil {
			return Service{}, err
		}
		listenHost, port, listenSocket = socket.Addr().IP.String(), socket.Addr().Port, &socket
	}
	replicas, err := bus.ParseNATSReplicas(os.Getenv(bus.ReplicasEnvVar))
	if err != nil {
		return Service{}, err
	}
	streamMaxBytes, err := bus.ParseStreamMaxBytes(os.Getenv(bus.StreamMaxBytesEnvVar))
	if err != nil {
		return Service{}, err
	}
	interestRetention, err := bus.ParseNotificationsRetention(os.Getenv(bus.NotificationsRetentionEnvVar))
	if err != nil {
		return Service{}, err
	}
	allowMsgTTL, err := bus.ParseNotificationsAllowMsgTTL(os.Getenv(bus.NotificationsAllowMsgTTLEnvVar))
	if err != nil {
		return Service{}, err
	}
	sessionMaxAge, err := bus.ParseSessionMaxAge(os.Getenv(bus.SessionMaxAgeEnvVar))
	if err != nil {
		return Service{}, err
	}
	allowedHosts, err := parseAllowedHosts(os.Getenv("ENVOY_ALLOWED_HOSTS"))
	if err != nil {
		return Service{}, err
	}
	hostListener, err := bus.ParseListenerRole(os.Getenv(bus.ListenerRoleEnvVar))
	if err != nil {
		return Service{}, err
	}
	if hostListener && consumerNames == consumernames.ModeFresh {
		return Service{}, fmt.Errorf("%s=%s with %s=%s: a host's listener runs fixed names for good, since the NATS user its sessions share holds no selection bucket and no fresh name",
			bus.ListenerRoleEnvVar, bus.ListenerRoleHost, consumernames.ModeEnvVar, consumernames.ModeFresh)
	}
	if hostListener && sessionMaxAge > 0 {
		return Service{}, fmt.Errorf("%s=%s with %s=%s: a host's listener owns no stream, so it may not set the session bucket's maximum age; it adopts the age the bucket carries, which a listener of a user of its own sets",
			bus.ListenerRoleEnvVar, bus.ListenerRoleHost, bus.SessionMaxAgeEnvVar, os.Getenv(bus.SessionMaxAgeEnvVar))
	}
	if _, set := os.LookupEnv(EdgeProjectsEnvVar); set {
		return Service{}, fmt.Errorf("%s is no longer supported; unset it and use %s", EdgeProjectsEnvVar, EdgeDispatchURLEnvVar)
	}
	edgeURL := strings.TrimSpace(os.Getenv(EdgeDispatchURLEnvVar))
	if edgeURL != "" {
		dispatch, err := url.Parse(edgeURL)
		if err != nil || (dispatch.Scheme != "http" && dispatch.Scheme != "https") ||
			dispatch.Hostname() == "" || dispatch.User != nil || dispatch.ForceQuery || dispatch.RawQuery != "" || dispatch.Fragment != "" {
			return Service{}, fmt.Errorf("%s must be an HTTP or HTTPS base URL without credentials, query, or fragment", EdgeDispatchURLEnvVar)
		}
		if dispatch.Scheme == "http" {
			host := dispatch.Hostname()
			switch {
			case host == "localhost", net.ParseIP(host).IsLoopback():
			case HostName(dispatch.Host) == "localhost":
				// Go's HTTP transport bypasses proxies for the exact name localhost.
				port := dispatch.Port()
				dispatch.Host = "localhost"
				if port != "" {
					dispatch.Host = net.JoinHostPort(dispatch.Host, port)
				}
				edgeURL = dispatch.String()
			default:
				return Service{}, fmt.Errorf("%s must use HTTPS unless the host is localhost or a loopback IP address", EdgeDispatchURLEnvVar)
			}
		}
	}
	if allowMsgTTL && (hostListener || edgeURL != "") {
		return Service{}, fmt.Errorf("%s=true requires a shared stream-owning listener", bus.NotificationsAllowMsgTTLEnvVar)
	}
	if allowMsgTTL && interestRetention {
		return Service{}, fmt.Errorf("%s=true requires Limits retention; unset %s or set it to limits", bus.NotificationsAllowMsgTTLEnvVar, bus.NotificationsRetentionEnvVar)
	}
	return Service{
		AllowedHosts:             allowedHosts,
		MachineID:                machine,
		NATSURLs:                 urls,
		NATSReplicas:             replicas,
		StreamMaxBytes:           streamMaxBytes,
		InterestRetention:        interestRetention,
		NotificationsAllowMsgTTL: allowMsgTTL,
		SessionMaxAge:            sessionMaxAge,
		ListenHost:               listenHost,
		Port:                     port,
		ListenSocket:             listenSocket,
		ConsumerNames:            consumerNames,
		HostListener:             hostListener,
		EdgeDispatchURL:          edgeURL,
	}, nil
}

// hostEntry is an ENVOY_ALLOWED_HOSTS entry's shape: a name or an IPv4 address, or an IPv6
// address with or without its brackets, and never a port, a scheme or a path.
var hostEntry = regexp.MustCompile(`^(\[[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*\]|[0-9A-Fa-f:.]+|[A-Za-z0-9.-]+)$`)

// dnsName is a host name HostName has normalized: dot-separated labels of letters, digits and
// inner hyphens.
var dnsName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

// parseAllowedHosts reads ENVOY_ALLOWED_HOSTS: comma-separated host names or addresses, blank
// entries skipped. An entry that is not a host name or an IP address (one carrying a port, a
// scheme, a path or a stray bracket) is refused naming its position in the list, never its text,
// which can be a credential or a URL holding one pasted there, since a Host is compared by its
// name alone.
//
// CheckAllowedHosts in github.com/sjawhar/envoy/infra/core carries this rule by hand on the
// plugin's side, so a component is refused before it deploys a listener that would not boot, and
// it is deliberately stricter: it applies the shape rule to the entry as written, so it refuses a
// padded or an empty entry this function trims or skips, because it renders the list comma-joined
// into the unit's docker run argument. Every entry refused here is refused there too, and
// packages/envoy/infra/core/allowed_hosts_agreement_test.go runs the same entries through both
// rules and pins that asymmetry.
func parseAllowedHosts(raw string) ([]string, error) {
	var hosts []string
	for index, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		_, _, withPort := net.SplitHostPort(entry)
		name := HostName(entry)
		if withPort == nil || !hostEntry.MatchString(entry) || (net.ParseIP(name) == nil && !dnsName.MatchString(name)) {
			return nil, fmt.Errorf("invalid ENVOY_ALLOWED_HOSTS entry %d: want a host name or address with no port, scheme or path", index+1)
		}
		hosts = append(hosts, name)
	}
	return hosts, nil
}

// HostName is a Host header's or a host entry's name as the listener compares it: the port
// stripped, the brackets taken off an IPv6 address, ASCII letters lower-cased (fold.ASCII), and one
// trailing dot dropped, since DNS reads "name." as "name". Only ASCII is folded, as DNS folds it,
// so no non-ASCII letter (U+0130 lower-cases to "i") can spell an allowed name.
func HostName(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return strings.TrimSuffix(fold.ASCII(host), ".")
}

const (
	EdgeProjectsEnvVar    = "ENVOY_EDGE_PROJECTS"
	EdgeDispatchURLEnvVar = "ENVOY_EDGE_DISPATCH_URL"
)
