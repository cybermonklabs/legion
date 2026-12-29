package config

import (
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/fixtureenv"
	"github.com/sjawhar/envoy/internal/bus"
)

func TestLoadReadsTheConsumerNamingMode(t *testing.T) {
	for _, test := range []struct {
		value   string
		want    consumernames.Mode
		refused bool
	}{
		{value: "", want: consumernames.ModeFixed},
		{value: "fixed", want: consumernames.ModeFixed},
		{value: "fresh", want: consumernames.ModeFresh},
		{value: "FRESH", refused: true},
		{value: "auto", refused: true},
		{value: " fresh", refused: true},
		{value: "fixed\n", refused: true},
	} {
		t.Run("value "+test.value, func(t *testing.T) {
			t.Setenv("ENVOY_MACHINE_ID", "test-machine")
			t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
			t.Setenv(consumernames.ModeEnvVar, test.value)
			service, err := Load(9020)
			if test.refused {
				if err == nil || !strings.Contains(err.Error(), consumernames.ModeEnvVar) || !strings.Contains(err.Error(), strconv.Quote(test.value)) {
					t.Fatalf("Load with %s=%q = %v; want a refusal naming the variable and the value", consumernames.ModeEnvVar, test.value, err)
				}
				return
			}
			if err != nil || service.ConsumerNames != test.want {
				t.Fatalf("Load with %s=%q = %q, %v; want %q", consumernames.ModeEnvVar, test.value, service.ConsumerNames, err, test.want)
			}
		})
	}
}

func TestLoadHoldsTheMachineIDToItsModesDurableName(t *testing.T) {
	const fixedTooLong = "makes the durable name listener-<id> 256 bytes long, over NATS's 255-byte limit for a consumer name"
	for _, test := range []struct {
		names string
		bytes int
		want  string
	}{
		{names: "", bytes: 246},
		{names: "fixed", bytes: 246},
		{names: "", bytes: 247, want: fixedTooLong},
		{names: "fixed", bytes: 247, want: fixedTooLong},
		{names: "fresh", bytes: 223},
		{names: "fresh", bytes: 224, want: "makes the fresh durable name listener-<id>~<22 characters> 256 bytes long in the fresh naming mode (ENVOY_CONSUMER_NAMES=fresh), over NATS's 255-byte limit for a consumer name"},
	} {
		t.Run(fmt.Sprintf("names %q id of %d bytes", test.names, test.bytes), func(t *testing.T) {
			machine := strings.Repeat("a", test.bytes)
			t.Setenv("ENVOY_MACHINE_ID", machine)
			t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
			if test.names == "" {
				fixtureenv.Unset(t, consumernames.ModeEnvVar)
			} else {
				t.Setenv(consumernames.ModeEnvVar, test.names)
			}
			service, err := Load(9020)
			if test.want == "" {
				if err != nil || service.MachineID != machine {
					t.Fatalf("Load with an id of %d bytes and %s=%q = %q, %v; want it started", test.bytes, consumernames.ModeEnvVar, test.names, service.MachineID, err)
				}
				return
			}
			if want := fmt.Sprintf("ENVOY_MACHINE_ID %q %s", machine, test.want); err == nil || err.Error() != want {
				t.Fatalf("Load with an id of %d bytes and %s=%q = %v; want %q", test.bytes, consumernames.ModeEnvVar, test.names, err, want)
			}
		})
	}
}

func TestProtectedConsumerListenerRefusesAReservedDurable(t *testing.T) {
	for _, mode := range []string{"fixed", "fresh"} {
		for _, id := range []string{"ci-repairs", "ci repairs", "ci-repairs-b"} {
			t.Run(mode+"/"+id, func(t *testing.T) {
				settings := map[string]string{
					"ENVOY_MACHINE_ID": id, "NATS_URLS": "nats://127.0.0.1:4222", consumernames.ModeEnvVar: mode,
				}
				cfg, err := LoadFrom(9020, func(key string) (string, bool) {
					value, ok := settings[key]
					return value, ok
				})
				if id == "ci-repairs-b" {
					if err != nil || cfg.MachineID != id {
						t.Fatalf("a distinct durable was refused: %v", err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "ENVOY_MACHINE_ID") || !strings.Contains(err.Error(), "listener-ci-repairs") {
					t.Fatalf("a reserved durable was accepted or its refusal named neither setting nor durable: %v", err)
				}
			})
		}
	}
}

func TestLoadReadsTheListenerRole(t *testing.T) {
	for _, test := range []struct {
		role, names, maxAge string
		host                bool
		refused             []string
	}{
		{role: "", host: false},
		{role: "host", host: true},
		{role: "host", names: "fixed", host: true},
		{role: "", names: "fresh", host: false},
		{role: "", maxAge: "24h", host: false},
		{role: "Host", refused: []string{"ENVOY_LISTENER_ROLE", `"Host"`}},
		{role: "hub", refused: []string{"ENVOY_LISTENER_ROLE", `"hub"`}},
		{role: " host", refused: []string{"ENVOY_LISTENER_ROLE", `" host"`}},
		{role: "host\n", refused: []string{"ENVOY_LISTENER_ROLE", `"host\n"`}},
		{role: " ", refused: []string{"ENVOY_LISTENER_ROLE", `" "`}},
		{role: "host", names: "fresh", refused: []string{"ENVOY_LISTENER_ROLE=host", consumernames.ModeEnvVar + "=fresh"}},
		{role: "host", maxAge: "24h", refused: []string{"ENVOY_LISTENER_ROLE=host", bus.SessionMaxAgeEnvVar + "=24h"}},
	} {
		t.Run(fmt.Sprintf("role %q names %q max age %q", test.role, test.names, test.maxAge), func(t *testing.T) {
			t.Setenv("ENVOY_MACHINE_ID", "test-machine")
			t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
			t.Setenv("ENVOY_LISTENER_ROLE", test.role)
			t.Setenv(consumernames.ModeEnvVar, test.names)
			t.Setenv(bus.SessionMaxAgeEnvVar, test.maxAge)
			service, err := Load(9020)
			if test.refused != nil {
				if err == nil {
					t.Fatalf("Load = %+v; want a refusal naming %v", service, test.refused)
				}
				for _, part := range test.refused {
					if !strings.Contains(err.Error(), part) {
						t.Fatalf("Load's refusal %q does not name %s", err, part)
					}
				}
				return
			}
			if err != nil || service.HostListener != test.host {
				t.Fatalf("Load = host listener %v, %v; want %v", service.HostListener, err, test.host)
			}
		})
	}
}

// ENVOY_NO_SESSION_CONSUMER_GRANT says the listener's NATS user holds no session-consumer grant:
// true is that, unset, empty and false are not, and any other value refuses the start, naming the
// variable and the value, since a misspelt true would leave the listener sending refused calls.
// That user holds no read of the selection bucket either, so the listener runs fixed names for good:
// the fresh naming mode is refused beside the setting, naming both variables, as beside a host's
// listener (Service.NoSelectionRead). An edge listener's grant (natsgrant.Edge) holds the calls the
// setting says its user does not, so edge mode is refused beside it, naming both variables.
func TestLoadReadsTheNoSessionConsumerGrantSetting(t *testing.T) {
	for _, test := range []struct {
		value, names, edge string
		set                bool
		refused            []string
	}{
		{value: ""},
		{value: "false"},
		{value: "true", set: true},
		{value: "true", names: "fixed", set: true},
		{value: "", names: "fresh"},
		{value: "false", edge: "PRIV"},
		{value: "True", refused: []string{"ENVOY_NO_SESSION_CONSUMER_GRANT", `"True"`}},
		{value: "1", refused: []string{"ENVOY_NO_SESSION_CONSUMER_GRANT", `"1"`}},
		{value: " true", refused: []string{"ENVOY_NO_SESSION_CONSUMER_GRANT", `" true"`}},
		{value: "true", names: "fresh", refused: []string{"ENVOY_NO_SESSION_CONSUMER_GRANT=true", consumernames.ModeEnvVar + "=fresh"}},
		{value: "true", edge: "PRIV", refused: []string{"ENVOY_NO_SESSION_CONSUMER_GRANT=true", EdgeProjectsEnvVar + "=PRIV"}},
	} {
		t.Run(fmt.Sprintf("%q names %q edge %q", test.value, test.names, test.edge), func(t *testing.T) {
			t.Setenv("ENVOY_MACHINE_ID", "test-machine")
			t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
			t.Setenv("ENVOY_NO_SESSION_CONSUMER_GRANT", test.value)
			t.Setenv(consumernames.ModeEnvVar, test.names)
			t.Setenv(EdgeProjectsEnvVar, test.edge)
			service, err := Load(9020)
			if test.refused != nil {
				if err == nil {
					t.Fatalf("Load = %+v; want a refusal naming %v", service, test.refused)
				}
				for _, part := range test.refused {
					if !strings.Contains(err.Error(), part) {
						t.Fatalf("Load's refusal %q does not name %s", err, part)
					}
				}
				return
			}
			if err != nil || service.NoSessionConsumerGrant != test.set {
				t.Fatalf("Load = no session-consumer grant %v, %v; want %v", service.NoSessionConsumerGrant, err, test.set)
			}
		})
	}
}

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

func loadWith(t *testing.T, values map[string]string) (Service, error) {
	t.Helper()
	t.Setenv("ENVOY_MACHINE_ID", "test-machine")
	t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
	for _, name := range []string{"ENVOY_NATS_REPLICAS", "ENVOY_STREAM_MAX_BYTES", "ENVOY_SESSION_MAX_AGE", "ENVOY_NOTIFICATIONS_RETENTION", ProfilePortEnvVar, RelayLogEnvVar, "ENVOY_SUSPENDED_ROSTER", "ENVOY_MARK_OWNERS", "ENVOY_LISTEN_HOST"} {
		if value, ok := values[name]; ok {
			t.Setenv(name, value)
		} else {
			fixtureenv.Unset(t, name)
		}
	}
	return Load(9020)
}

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

func TestLoadFromUsesItsOwnProfilePortAndRelayLogSettings(t *testing.T) {
	t.Parallel()
	settings := map[string]string{
		"ENVOY_MACHINE_ID": "test-machine",
		"NATS_URLS":        "nats://127.0.0.1:4222",
		ProfilePortEnvVar:  "4321",
		RelayLogEnvVar:     "1",
	}
	service, err := LoadFrom(9020, func(key string) (string, bool) {
		value, ok := settings[key]
		return value, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	if service.ProfileAddress != "127.0.0.1:4321" || !service.RelayLog {
		t.Fatalf("LoadFrom profile address %q, relay log %t; want 127.0.0.1:4321 and true", service.ProfileAddress, service.RelayLog)
	}
}

func TestLoadNotificationRetention(t *testing.T) {
	for _, tc := range []struct {
		value    string
		interest bool
		invalid  bool
	}{
		{"", false, false},
		{"limits", false, false},
		{"interest", true, false},
		{"other", false, true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			service, err := loadWith(t, map[string]string{"ENVOY_NOTIFICATIONS_RETENTION": tc.value})
			if (err != nil) != tc.invalid {
				t.Fatalf("Load(%q): %v", tc.value, err)
			}
			if !tc.invalid && service.InterestRetention != tc.interest {
				t.Fatalf("interest = %v, want %v", service.InterestRetention, tc.interest)
			}
		})
	}
}

func TestLoadRefusesASettingItsParserRefuses(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{"ENVOY_NATS_REPLICAS", "6"},
		{"ENVOY_STREAM_MAX_BYTES", "10GB"},
		{"ENVOY_SESSION_MAX_AGE", "90"},
		{ProfilePortEnvVar, "65536"},
		{ProfilePortEnvVar, "-1"},
		{ProfilePortEnvVar, "not-a-port"},
		{ProfilePortEnvVar, "127.0.0.1:6060"},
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

// ENVOY_SUSPENDED_ROSTER is 1 for a listener that lists standing suspension marks when Dispatch
// asks, and unset or empty for one that does not. Any other value refuses the start, as Dispatch
// refuses it, so a value meant as on never runs as off.
func TestASuspendedRosterSettingOutsideItsValuesRefusesStart(t *testing.T) {
	// Not parallel: loadWith changes the process environment with t.Setenv.
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   bool
	}{
		{"unset", nil, false},
		{"empty", map[string]string{"ENVOY_SUSPENDED_ROSTER": ""}, false},
		{"on", map[string]string{"ENVOY_SUSPENDED_ROSTER": "1"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, err := loadWith(t, tc.values)
			if err != nil || service.SuspendedRoster != tc.want {
				t.Fatalf("Load = SuspendedRoster %t, error %v; want %t and no error", service.SuspendedRoster, err, tc.want)
			}
		})
	}
	for _, value := range []string{"true", "on", "yes", "0", "off", " 1", "1 ", "2"} {
		t.Run("ENVOY_SUSPENDED_ROSTER="+value, func(t *testing.T) {
			_, err := loadWith(t, map[string]string{"ENVOY_SUSPENDED_ROSTER": value})
			if want := fmt.Sprintf("invalid ENVOY_SUSPENDED_ROSTER %q", value); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Load error = %v, want a refusal naming ENVOY_SUSPENDED_ROSTER and %q", err, value)
			}
		})
	}
}

func TestLoadRefusesInvalidMarkOwners(t *testing.T) {
	for _, value := range []string{"legion,,theorem-session", "legion,legion", "legion.*"} {
		t.Run(value, func(t *testing.T) {
			_, err := loadWith(t, map[string]string{"ENVOY_MARK_OWNERS": value})
			if err == nil || !strings.Contains(err.Error(), "ENVOY_MARK_OWNERS") {
				t.Fatalf("Load error = %v, want a refusal naming ENVOY_MARK_OWNERS", err)
			}
		})
	}
}

func TestLoadReadsMarkOwners(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   []string
	}{
		{name: "unset"},
		{name: "empty", values: map[string]string{"ENVOY_MARK_OWNERS": ""}},
		{name: "two owners", values: map[string]string{"ENVOY_MARK_OWNERS": "legion,theorem-session"}, want: []string{"legion", "theorem-session"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, err := loadWith(t, tc.values)
			if err != nil || len(service.MarkOwners) != len(tc.want) {
				t.Fatalf("Load = MarkOwners %v, error %v, want owners %v and no error", service.MarkOwners, err, tc.want)
			}
			for _, owner := range tc.want {
				if !service.MarkOwners.Has(owner) {
					t.Errorf("MarkOwners %v does not include %q", service.MarkOwners, owner)
				}
			}
		})
	}
}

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
