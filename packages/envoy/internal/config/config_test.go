package config

import (
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

// listeningDescriptor opens a listening loopback socket and returns its descriptor number and
// address, for ENVOY_LISTEN_FD to name in this process.
func listeningDescriptor(t *testing.T) (string, *net.TCPAddr) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	file, err := listener.(*net.TCPListener).File()
	_ = listener.Close()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return strconv.Itoa(int(file.Fd())), listener.Addr().(*net.TCPAddr)
}

// With ENVOY_LISTEN_FD and neither ENVOY_LISTEN_HOST nor PORT given (empty is not given), the
// listener's address is the socket's own, not 127.0.0.1 on the default port.
func TestLoadTakesTheInheritedSocketsAddress(t *testing.T) {
	descriptor, addr := listeningDescriptor(t)
	t.Setenv("ENVOY_MACHINE_ID", "test-machine")
	t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
	t.Setenv("ENVOY_LISTEN_HOST", "")
	t.Setenv("PORT", "")
	t.Setenv("ENVOY_LISTEN_FD", descriptor)

	service, err := Load(9020)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if service.ListenSocket == nil || service.ListenAddress() != addr.String() {
		t.Fatalf("Load gave socket %v at %s, want the inherited socket at %s", service.ListenSocket, service.ListenAddress(), addr)
	}
}

// ENVOY_LISTEN_HOST and PORT, when given beside ENVOY_LISTEN_FD, must name the socket's address.
func TestLoadRefusesASettingThatIsNotTheInheritedSocketsAddress(t *testing.T) {
	descriptor, addr := listeningDescriptor(t)
	other := strconv.Itoa(addr.Port%65535 + 1)
	for _, test := range []struct{ name, host, port, refused string }{
		{name: "the socket's address", host: "127.0.0.1", port: strconv.Itoa(addr.Port), refused: ""},
		{name: "another host", host: "0.0.0.0", port: strconv.Itoa(addr.Port), refused: "ENVOY_LISTEN_HOST=0.0.0.0"},
		{name: "port 0", host: "127.0.0.1", port: "0", refused: "PORT=0"},
		{name: "another port", host: "127.0.0.1", port: other, refused: "PORT=" + other},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("ENVOY_MACHINE_ID", "test-machine")
			t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
			t.Setenv("ENVOY_LISTEN_HOST", test.host)
			t.Setenv("PORT", test.port)
			t.Setenv("ENVOY_LISTEN_FD", descriptor)

			_, err := Load(9020)
			if test.refused == "" {
				if err != nil {
					t.Fatalf("Load refused settings that name the socket: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.refused) || !strings.Contains(err.Error(), "ENVOY_LISTEN_FD="+descriptor) {
				t.Fatalf("Load error = %v, want a refusal naming %s and ENVOY_LISTEN_FD=%s", err, test.refused, descriptor)
			}
		})
	}
}

func TestLoadReadsAllowedHosts(t *testing.T) {
	t.Setenv("ENVOY_MACHINE_ID", "test-machine")
	t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
	t.Setenv("ENVOY_ALLOWED_HOSTS", " Hub.Internal.Example. , ,192.0.2.7,[2001:db8::1]")

	service, err := Load(9020)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []string{"hub.internal.example", "192.0.2.7", "2001:db8::1"}
	if !slices.Equal(service.AllowedHosts, want) {
		t.Fatalf("AllowedHosts = %q, want %q", service.AllowedHosts, want)
	}
}

func TestLoadLeavesAllowedHostsEmptyWhenUnset(t *testing.T) {
	t.Setenv("ENVOY_MACHINE_ID", "test-machine")
	t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
	t.Setenv("ENVOY_ALLOWED_HOSTS", "")

	service, err := Load(9020)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(service.AllowedHosts) != 0 {
		t.Fatalf("AllowedHosts = %q, want none", service.AllowedHosts)
	}
}

// An entry that is no host is refused by its position in the list, never its text: a made-up
// credential in a URL's userinfo, pasted there, is the last row.
func TestLoadRefusesAllowedHostsWithAPortSchemeOrPath(t *testing.T) {
	const credential = "madeUpHostsUser0123:madeUpHostsPassword0123"
	for _, entry := range []string{"hub.internal.example:9020", "http://hub.internal.example", "hub.internal.example/v1", "[2001:db8::1]:9020", ".", "hub.internal.example]", "::1]", "-hub.internal.example", "hub_name", "*", "192.0.2.10:9020", "192.0.2.10:", "cafe:80", "dead.beef:443", "1:2", "[192.0.2.10]", "[cafe]", "[abc.def]", "cafe:9020", "a:b", "https://" + credential + "@hub.internal.example"} {
		t.Run(entry, func(t *testing.T) {
			t.Setenv("ENVOY_MACHINE_ID", "test-machine")
			t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
			t.Setenv("ENVOY_ALLOWED_HOSTS", "ok.internal.example, ,"+entry)

			_, err := Load(9020)
			if want := "invalid ENVOY_ALLOWED_HOSTS entry 3: want a host name or address with no port, scheme or path"; err == nil || err.Error() != want {
				t.Fatalf("Load error = %v, want %q", err, want)
			}
		})
	}
}

// loadWith runs Load with ENVOY_NATS_REPLICAS, ENVOY_STREAM_MAX_BYTES, ENVOY_SESSION_MAX_AGE,
// ENVOY_PROFILE_PORT, ENVOY_STREAM_CENSUS_LIST_INTERVAL, ENVOY_RELAY_LOG and ENVOY_LISTEN_HOST as
// values says: a variable values lacks is unset.
func loadWith(t *testing.T, values map[string]string) (Service, error) {
	t.Helper()
	t.Setenv("ENVOY_MACHINE_ID", "test-machine")
	t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
	for _, name := range []string{"ENVOY_NATS_REPLICAS", "ENVOY_STREAM_MAX_BYTES", "ENVOY_SESSION_MAX_AGE", ProfilePortEnvVar, StreamCensusListIntervalEnvVar, RelayLogEnvVar, "ENVOY_LISTEN_HOST"} {
		if value, ok := values[name]; ok {
			t.Setenv(name, value)
		} else {
			// fixtureenv.Unset leaves the variable unset for this test and has Go put the value
			// the process held back after it.
			fixtureenv.Unset(t, name)
		}
	}
	return Load(9020)
}

// Load reads ENVOY_NATS_REPLICAS, ENVOY_STREAM_MAX_BYTES and ENVOY_SESSION_MAX_AGE through
// bus.ParseNATSReplicas, bus.ParseStreamMaxBytes and bus.ParseSessionMaxAge (their own cases are
// in internal/bus): 1 copy, no byte limit and no maximum age when unset, and the values as set
// otherwise. An unset maximum age is 0, which leaves the session bucket's own age exactly as it
// is; a listener never writes an age it was not given.
func TestLoadReadsTheReplicaCountTheStreamByteLimitAndTheSessionMaxAge(t *testing.T) {
	for _, tc := range []struct {
		name     string
		values   map[string]string
		replicas int
		maxBytes int64
		maxAge   time.Duration
	}{
		{"unset", nil, 1, 0, 0},
		{
			"three with a limit and an age",
			map[string]string{"ENVOY_NATS_REPLICAS": " 3 ", "ENVOY_STREAM_MAX_BYTES": "10737418240", "ENVOY_SESSION_MAX_AGE": "90m"},
			3, 10 << 30, 90 * time.Minute,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, err := loadWith(t, tc.values)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if service.NATSReplicas != tc.replicas || service.StreamMaxBytes != tc.maxBytes || service.SessionMaxAge != tc.maxAge {
				t.Fatalf("NATSReplicas = %d, StreamMaxBytes = %d and SessionMaxAge = %s; want %d, %d and %s",
					service.NATSReplicas, service.StreamMaxBytes, service.SessionMaxAge, tc.replicas, tc.maxBytes, tc.maxAge)
			}
		})
	}
}

// ENVOY_PROFILE_PORT is the profile server's port on ENVOY_LISTEN_HOST, so a loopback listener's
// profile server stays on loopback and one on every interface is reached there too; 0 is a port
// the kernel chooses. Unset or empty is no profile server: the address is empty.
func TestLoadReadsTheProfilePortOnTheListenHost(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   string
	}{
		{"unset", nil, ""},
		{"empty", map[string]string{ProfilePortEnvVar: " "}, ""},
		{"the kernel's choice", map[string]string{ProfilePortEnvVar: "0"}, "127.0.0.1:0"},
		{"the cluster's port on every interface", map[string]string{ProfilePortEnvVar: " 6060 ", "ENVOY_LISTEN_HOST": "0.0.0.0"}, "0.0.0.0:6060"},
		{"the highest port", map[string]string{ProfilePortEnvVar: "65535"}, "127.0.0.1:65535"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, err := loadWith(t, tc.values)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if service.ProfileAddress != tc.want {
				t.Fatalf("ProfileAddress = %q, want %q", service.ProfileAddress, tc.want)
			}
		})
	}
}

// ENVOY_STREAM_CENSUS_LIST_INTERVAL is how often the stream census reads the stream's consumer
// list: 5 minutes when it is unset or empty, and the Go duration it holds otherwise.
func TestLoadReadsTheStreamCensusListInterval(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   time.Duration
	}{
		{"unset", nil, 5 * time.Minute},
		{"empty", map[string]string{StreamCensusListIntervalEnvVar: " "}, 5 * time.Minute},
		{"a minute and a half", map[string]string{StreamCensusListIntervalEnvVar: " 90s "}, 90 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, err := loadWith(t, tc.values)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if service.StreamCensusListInterval != tc.want {
				t.Fatalf("StreamCensusListInterval = %s, want %s", service.StreamCensusListInterval, tc.want)
			}
		})
	}
}

// Load refuses a replica count, a byte limit, a session maximum age, a profile port or a census
// list interval its parser refuses, naming the variable and the value.
func TestLoadRefusesASettingItsParserRefuses(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"ENVOY_NATS_REPLICAS", "6"},
		{"ENVOY_STREAM_MAX_BYTES", "10GB"},
		{"ENVOY_SESSION_MAX_AGE", "90"},
		{ProfilePortEnvVar, "65536"},
		{ProfilePortEnvVar, "-1"},
		{ProfilePortEnvVar, "not-a-port"},
		{ProfilePortEnvVar, "127.0.0.1:6060"},
		{StreamCensusListIntervalEnvVar, "0s"},
		{StreamCensusListIntervalEnvVar, "-5m"},
		{StreamCensusListIntervalEnvVar, "5"},
		{StreamCensusListIntervalEnvVar, "five minutes"},
	} {
		t.Run(tc.name+"="+tc.value, func(t *testing.T) {
			_, err := loadWith(t, map[string]string{tc.name: tc.value})
			if want := fmt.Sprintf("invalid %s %q", tc.name, tc.value); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Load error = %v, want a refusal naming %s and %q", err, tc.name, tc.value)
			}
		})
	}
}

// ENVOY_RELAY_LOG is 1 for the relay log records and unset, empty or 0 for none, the default; any
// other value refuses the start, naming the variable and the value.
func TestARelayLogSettingOutsideItsValuesRefusesStart(t *testing.T) {
	// Not parallel: loadWith changes the process environment with t.Setenv.
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   bool
	}{
		{"unset", nil, false},
		{"empty", map[string]string{RelayLogEnvVar: ""}, false},
		{"off", map[string]string{RelayLogEnvVar: "0"}, false},
		{"on", map[string]string{RelayLogEnvVar: " 1 "}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, err := loadWith(t, tc.values)
			if err != nil || service.RelayLog != tc.want {
				t.Fatalf("Load = RelayLog %t, error %v; want %t and no error", service.RelayLog, err, tc.want)
			}
		})
	}
	for _, value := range []string{"true", "yes", "on", "2", "-1", "01", "1,0"} {
		t.Run(RelayLogEnvVar+"="+value, func(t *testing.T) {
			_, err := loadWith(t, map[string]string{RelayLogEnvVar: value})
			if want := fmt.Sprintf("invalid %s %q", RelayLogEnvVar, value); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Load error = %v, want a refusal naming %s and %q", err, RelayLogEnvVar, value)
			}
		})
	}
}

// ENVOY_EDGE_PROJECTS is the projects an edge listener serves, read as a broker token's own list
// is: commas or white space between project keys, sorted, each once; unset or empty is every
// other listener, which serves none. A list a token could never carry is refused naming the
// variable, so a misspelt edge stays down rather than serving a project it was not meant to.
func TestEdgeProjectsAreReadSortedAndRefusedNamingTheVariable(t *testing.T) {
	t.Setenv("ENVOY_MACHINE_ID", "test-machine")
	t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
	load := func(value string) (Service, error) {
		t.Setenv("ENVOY_EDGE_PROJECTS", value)
		return Load(9020)
	}
	for _, tc := range []struct {
		value string
		want  []string
	}{
		{"", nil},
		{"PRIV", []string{"PRIV"}},
		{"PRIV, INFRA", []string{"INFRA", "PRIV"}},
		{"OEDGE PRIV", []string{"OEDGE", "PRIV"}},
	} {
		service, err := load(tc.value)
		if err != nil || !slices.Equal(service.EdgeProjects, tc.want) {
			t.Errorf("ENVOY_EDGE_PROJECTS=%q: EdgeProjects %q, error %v; want %q", tc.value, service.EdgeProjects, err, tc.want)
		}
	}
	for _, value := range []string{"priv", "PRIV,PRIV", "PRIV,_", "P"} {
		if _, err := load(value); err == nil || !strings.Contains(err.Error(), "ENVOY_EDGE_PROJECTS") {
			t.Errorf("ENVOY_EDGE_PROJECTS=%q: error %v, want a refusal naming ENVOY_EDGE_PROJECTS", value, err)
		}
	}
	fixtureenv.Unset(t, "ENVOY_EDGE_PROJECTS")
	if service, err := Load(9020); err != nil || service.EdgeProjects != nil {
		t.Errorf("ENVOY_EDGE_PROJECTS unset: EdgeProjects %q, error %v; want none", service.EdgeProjects, err)
	}
}

// ENVOY_EDGE_PROJECTS set to anything but the empty string that names no project - a lone comma,
// commas and white space, white space alone - is a misspelt edge setting, and it refuses the start
// naming the variable rather than starting a listener with no edge rules. The empty string stays a
// listener that is no edge.
func TestAnEdgeProjectsValueNamingNoProjectIsRefused(t *testing.T) {
	t.Setenv("ENVOY_MACHINE_ID", "test-machine")
	t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
	for _, value := range []string{",", " , ", ",,", "  "} {
		t.Setenv("ENVOY_EDGE_PROJECTS", value)
		if service, err := Load(9020); err == nil || !strings.Contains(err.Error(), "ENVOY_EDGE_PROJECTS") {
			t.Errorf("ENVOY_EDGE_PROJECTS=%q: EdgeProjects %q, error %v; want a refusal naming ENVOY_EDGE_PROJECTS", value, service.EdgeProjects, err)
		}
	}
	t.Setenv("ENVOY_EDGE_PROJECTS", "")
	if service, err := Load(9020); err != nil || service.EdgeProjects != nil {
		t.Errorf("ENVOY_EDGE_PROJECTS empty: EdgeProjects %q, error %v; want none and no error", service.EdgeProjects, err)
	}
}

func TestHostName(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:9020":            "127.0.0.1",
		"[::1]:9020":                "::1",
		"[::1]":                     "::1",
		"LocalHost.":                "localhost",
		"Hub.Internal.Example":      "hub.internal.example",
		"hub.\u0130nternal.example": "hub.\u0130nternal.example",
		"":                          "",
	}
	for in, want := range cases {
		if got := HostName(in); got != want {
			t.Errorf("HostName(%q) = %q, want %q", in, got, want)
		}
	}
}

// ENVOY_EDGE_PROJECTS holds at most 16 project keys, as a broker token's list does: a seventeenth
// refuses the start naming the variable, and sixteen start it.
func TestEdgeProjectsRefuseMoreKeysThanATokenCarries(t *testing.T) {
	keys := []string{"AA", "AB", "AC", "AD", "AE", "AF", "AG", "AH", "AI", "AJ", "AK", "AL", "AM", "AN", "AO", "AP", "AQ"}
	t.Setenv(EdgeProjectsEnvVar, strings.Join(keys, ","))
	if _, err := loadWith(t, nil); err == nil || !strings.Contains(err.Error(), EdgeProjectsEnvVar) {
		t.Fatalf("seventeen keys: error %v, want a refusal naming %s", err, EdgeProjectsEnvVar)
	}
	t.Setenv(EdgeProjectsEnvVar, strings.Join(keys[:16], ","))
	service, err := loadWith(t, nil)
	if err != nil || len(service.EdgeProjects) != 16 {
		t.Fatalf("sixteen keys: EdgeProjects %q, error %v; want all sixteen", service.EdgeProjects, err)
	}
}
