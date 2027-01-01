package config

import (
	"fmt"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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
	SessionMaxAge            time.Duration
	CopiedBucketRepair       bus.CopiedBucketRepair
	ListenHost               string
	Port                     int
	ListenSocket             *listenfd.Socket
	AllowedHosts             []string
	ConsumerNames            consumernames.Mode
	HostListener             bool
	NoSessionConsumerGrant   bool
	EdgeProjects             []string
	ProfileAddress           string
	RelayLog                 bool
	SourceCheck              bool
}

func (s Service) ListenAddress() string {
	return net.JoinHostPort(s.ListenHost, strconv.Itoa(s.Port))
}

// NoSelectionRead names the setting that says the listener's NATS user holds no read of the
// session consumers' selection bucket (consumernames.SessionBucket), and is empty where none does:
// a host's listener (HostListener), whose user is the one its sessions share, and a listener whose
// user holds no session-consumer grant (NoSessionConsumerGrant). Such a listener runs fixed names
// for good and reads no cutover marker (cmd/listener's guardFixedNaming), and Load refuses the
// fresh naming mode beside it.
func (s Service) NoSelectionRead() string {
	switch {
	case s.HostListener:
		return bus.ListenerRoleEnvVar + "=" + bus.ListenerRoleHost
	case s.NoSessionConsumerGrant:
		return bus.NoSessionConsumerGrantEnvVar + "=true"
	}
	return ""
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
	consumerNames, err := consumernames.ParseMode(getenv(consumernames.ModeEnvVar))
	if err != nil {
		return Service{}, err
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
	sessionMaxAgeValue := getenv(bus.SessionMaxAgeEnvVar)
	sessionMaxAge, err := bus.ParseSessionMaxAge(sessionMaxAgeValue)
	if err != nil {
		return Service{}, err
	}
	copiedBucketRepair, err := bus.ParseCopiedBucketRepair(getenv(bus.CopiedBucketRepairEnvVar))
	if err != nil {
		return Service{}, err
	}
	allowedHosts, err := parseAllowedHosts(getenv("ENVOY_ALLOWED_HOSTS"))
	if err != nil {
		return Service{}, err
	}
	hostListener, err := bus.ParseListenerRole(getenv(bus.ListenerRoleEnvVar))
	if err != nil {
		return Service{}, err
	}
	noSessionConsumerGrant, err := bus.ParseNoSessionConsumerGrant(getenv(bus.NoSessionConsumerGrantEnvVar))
	if err != nil {
		return Service{}, err
	}
	if hostListener && sessionMaxAge > 0 {
		return Service{}, fmt.Errorf("%s=%s with %s=%s: a host's listener owns no stream, so it may not set the session bucket's maximum age; it adopts the age the bucket carries, which a listener of a user of its own sets",
			bus.ListenerRoleEnvVar, bus.ListenerRoleHost, bus.SessionMaxAgeEnvVar, sessionMaxAgeValue)
	}
	edgeProjects, err := parseEdgeProjects(getenv(EdgeProjectsEnvVar))
	if err != nil {
		return Service{}, err
	}
	if allowMsgTTL && (hostListener || len(edgeProjects) != 0) {
		return Service{}, fmt.Errorf("%s=true requires a shared stream-owning listener", bus.NotificationsAllowMsgTTLEnvVar)
	}
	if allowMsgTTL && interestRetention {
		return Service{}, fmt.Errorf("%s=true requires Limits retention; unset %s or set it to limits", bus.NotificationsAllowMsgTTLEnvVar, bus.NotificationsRetentionEnvVar)
	}
	profileAddress, err := parseProfilePort(getenv(ProfilePortEnvVar), listenHost)
	if err != nil {
		return Service{}, err
	}
	relayLog, err := parseRelayLog(getenv(RelayLogEnvVar))
	if err != nil {
		return Service{}, err
	}
	sourceCheck, err := parseSourceCheck(getenv(SourceCheckEnvVar))
	if err != nil {
		return Service{}, err
	}
	service := Service{
		AllowedHosts:             allowedHosts,
		MachineID:                machine,
		NATSURLs:                 urls,
		NATSReplicas:             replicas,
		StreamMaxBytes:           streamMaxBytes,
		InterestRetention:        interestRetention,
		NotificationsAllowMsgTTL: allowMsgTTL,
		SessionMaxAge:            sessionMaxAge,
		CopiedBucketRepair:       copiedBucketRepair,
		ListenHost:               listenHost,
		Port:                     port,
		ListenSocket:             listenSocket,
		ConsumerNames:            consumerNames,
		HostListener:             hostListener,
		NoSessionConsumerGrant:   noSessionConsumerGrant,
		EdgeProjects:             edgeProjects,
		ProfileAddress:           profileAddress,
		RelayLog:                 relayLog,
		SourceCheck:              sourceCheck,
	}
	if setting := service.NoSelectionRead(); setting != "" && consumerNames == consumernames.ModeFresh {
		return Service{}, fmt.Errorf("%s with %s=%s: the listener's NATS user holds no selection bucket and no fresh name, so the listener runs fixed names for good",
			setting, consumernames.ModeEnvVar, consumernames.ModeFresh)
	}
	if service.NoSessionConsumerGrant && len(edgeProjects) != 0 {
		return Service{}, fmt.Errorf("%s=true with %s=%s: an edge listener's NATS grant (natsgrant.Edge) holds the session consumers' calls and the read of their selection bucket",
			bus.NoSessionConsumerGrantEnvVar, EdgeProjectsEnvVar, getenv(EdgeProjectsEnvVar))
	}
	return service, nil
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

// RelayLogEnvVar names the setting that turns on the listener's relay log records
// (Service.RelayLog).
const RelayLogEnvVar = "ENVOY_RELAY_LOG"

func parseRelayLog(raw string) (bool, error) {
	switch strings.TrimSpace(raw) {
	case "", "0":
		return false, nil
	case "1":
		return true, nil
	}
	return false, fmt.Errorf("invalid %s %q: want 1 to write the relay log records, or 0 or unset for none", RelayLogEnvVar, raw)
}

const EdgeProjectsEnvVar = "ENVOY_EDGE_PROJECTS"

func parseEdgeProjects(raw string) ([]string, error) {
	projects, err := oauthwire.ParseProjects(strings.ReplaceAll(raw, ",", " "))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EdgeProjectsEnvVar, err)
	}
	if raw != "" && len(projects) == 0 {
		return nil, fmt.Errorf("%s=%q names no project: set it to the project keys the edge listener serves, or to the empty string for a listener that is no edge", EdgeProjectsEnvVar, raw)
	}
	return projects, nil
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
