package config

import (
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/listenfd"
)

type Service struct {
	MachineID                string
	NATSURLs                 []string
	NATSReplicas             int
	StreamMaxBytes           int64
	InterestRetention        bool
	NotificationsAllowMsgTTL bool
	ListenHost               string
	Port                     int
	ListenSocket             *listenfd.Socket
	AllowedHosts             []string
	ProfileAddress           string
	SourceCheck              bool
}

func (s Service) ListenAddress() string {
	return net.JoinHostPort(s.ListenHost, strconv.Itoa(s.Port))
}

func Load(defaultPort int) (Service, error) {
	return LoadFrom(defaultPort, os.LookupEnv)
}

// LoadFrom parses the listener configuration supplied by lookupEnv. An absent
// setting and a setting with an empty value can have different meanings.
func LoadFrom(defaultPort int, lookupEnv func(string) (string, bool)) (Service, error) {
	getenv := func(key string) string {
		value, _ := lookupEnv(key)
		return value
	}
	machine := strings.TrimSpace(getenv("ENVOY_MACHINE_ID"))
	if machine == "" {
		return Service{}, fmt.Errorf("ENVOY_MACHINE_ID is required")
	}
	if err := bus.CheckListenerMachineID(machine); err != nil {
		return Service{}, fmt.Errorf("ENVOY_MACHINE_ID %q %w", machine, err)
	}
	raw := strings.TrimSpace(getenv("NATS_URLS"))
	if raw == "" {
		return Service{}, fmt.Errorf("NATS_URLS is required")
	}
	urls := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' })
	for i, item := range urls {
		urls[i] = strings.TrimSpace(item)
	}
	port := defaultPort
	portValue := strings.TrimSpace(getenv("PORT"))
	if portValue != "" {
		next, err := strconv.Atoi(portValue)
		if err != nil {
			return Service{}, fmt.Errorf("invalid PORT: %w", err)
		}
		port = next
	}
	hostValue := strings.TrimSpace(getenv("ENVOY_LISTEN_HOST"))
	listenHost := hostValue
	if listenHost == "" {
		listenHost = "127.0.0.1"
	}
	var listenSocket *listenfd.Socket
	if descriptor, set := lookupEnv("ENVOY_LISTEN_FD"); set {
		socket, err := listenfd.Inspect("ENVOY_LISTEN_FD", descriptor)
		if err != nil {
			return Service{}, err
		}
		if err := socket.CheckAgainst(
			listenfd.Setting{Name: "ENVOY_LISTEN_HOST", Value: hostValue, Set: hostValue != ""},
			listenfd.Setting{Name: "PORT", Value: portValue, Set: portValue != ""},
		); err != nil {
			return Service{}, err
		}
		listenHost, port, listenSocket = socket.Addr().IP.String(), socket.Addr().Port, &socket
	}
	replicas, err := bus.ParseNATSReplicas(getenv(bus.ReplicasEnvVar))
	if err != nil {
		return Service{}, err
	}
	streamMaxBytes, err := bus.ParseStreamMaxBytes(getenv(bus.StreamMaxBytesEnvVar))
	if err != nil {
		return Service{}, err
	}
	interestRetention, err := bus.ParseNotificationsRetention(getenv(bus.NotificationsRetentionEnvVar))
	if err != nil {
		return Service{}, err
	}
	allowMsgTTL, err := bus.ParseNotificationsAllowMsgTTL(getenv(bus.NotificationsAllowMsgTTLEnvVar))
	if err != nil {
		return Service{}, err
	}
	allowedHosts, err := parseAllowedHosts(getenv("ENVOY_ALLOWED_HOSTS"))
	if err != nil {
		return Service{}, err
	}
	if allowMsgTTL && interestRetention {
		return Service{}, fmt.Errorf("%s=true requires Limits retention; unset %s or set it to limits", bus.NotificationsAllowMsgTTLEnvVar, bus.NotificationsRetentionEnvVar)
	}
	profileAddress, err := parseProfilePort(getenv(ProfilePortEnvVar), listenHost)
	if err != nil {
		return Service{}, err
	}
	sourceCheck, err := parseSourceCheck(getenv(SourceCheckEnvVar))
	if err != nil {
		return Service{}, err
	}
	return Service{
		AllowedHosts:             allowedHosts,
		MachineID:                machine,
		NATSURLs:                 urls,
		NATSReplicas:             replicas,
		StreamMaxBytes:           streamMaxBytes,
		InterestRetention:        interestRetention,
		NotificationsAllowMsgTTL: allowMsgTTL,
		ListenHost:               listenHost,
		Port:                     port,
		ListenSocket:             listenSocket,
		ProfileAddress:           profileAddress,
		SourceCheck:              sourceCheck,
	}, nil
}

var hostEntry = regexp.MustCompile(`^(\[[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*\]|[0-9A-Fa-f:.]+|[A-Za-z0-9.-]+)$`)

var dnsName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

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

func HostName(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return strings.TrimSuffix(fold.ASCII(host), ".")
}

// ProfilePortEnvVar names the port of the listener's profile server (Service.ProfileAddress).
// The server answers 404 to /debug/pprof/symbol, which the index page still names: that handler reads a request of any size and holds its whole answer in memory.
// Without that route, go tool pprof reads each profile in its default format, which carries the function names; a profile in the text format (?debug=1) shows no function names where go tool pprof has no copy of the program.
// The server limits a request's body to 1 KiB, which no route needs: the other handlers read a request's form, and without the limit they hold tens of megabytes of it in memory, and a larger file in the temporary directory, for as long as the profile runs.
const ProfilePortEnvVar = "ENVOY_PROFILE_PORT"

func parseProfilePort(raw, host string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	port, err := strconv.ParseUint(raw, 10, 16)
	if err != nil {
		return "", fmt.Errorf("invalid %s %q: want a port from 0 to 65535", ProfilePortEnvVar, raw)
	}
	return net.JoinHostPort(host, strconv.FormatUint(port, 10)), nil
}

// SourceCheckEnvVar turns on the listener's publisher-source and stored-topic checks.
const SourceCheckEnvVar = "ENVOY_LISTENER_SOURCE_CHECK"

func parseSourceCheck(raw string) (bool, error) {
	switch raw {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, fmt.Errorf("invalid %s %q: want true, false, or unset", SourceCheckEnvVar, raw)
	}
}
