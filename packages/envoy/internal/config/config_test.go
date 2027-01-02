package config

import (
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/fixtureenv"
)

func TestLoadHoldsTheMachineIDToItsFixedDurableName(t *testing.T) {
	for _, test := range []struct {
		bytes int
		want  string
	}{
		{bytes: 246},
		{bytes: 247, want: "makes the durable name listener-<id> 256 bytes long, over NATS's 255-byte limit for a consumer name"},
	} {
		t.Run(fmt.Sprintf("id of %d bytes", test.bytes), func(t *testing.T) {
			machine := strings.Repeat("a", test.bytes)
			t.Setenv("ENVOY_MACHINE_ID", machine)
			t.Setenv("NATS_URLS", "nats://127.0.0.1:4222")
			service, err := Load(9020)
			if test.want == "" {
				if err != nil || service.MachineID != machine {
					t.Fatalf("Load with an id of %d bytes = %q, %v; want it started", test.bytes, service.MachineID, err)
				}
				return
			}
			if want := fmt.Sprintf("ENVOY_MACHINE_ID %q %s", machine, test.want); err == nil || err.Error() != want {
				t.Fatalf("Load with an id of %d bytes = %v; want %q", test.bytes, err, want)
			}
		})
	}
}

func TestProtectedConsumerListenerRefusesAReservedDurable(t *testing.T) {
	for _, id := range []string{"ci-repairs", "ci repairs", "ci-repairs-b"} {
		t.Run(id, func(t *testing.T) {
			settings := map[string]string{"ENVOY_MACHINE_ID": id, "NATS_URLS": "nats://127.0.0.1:4222"}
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
	for _, name := range []string{"ENVOY_NATS_REPLICAS", "ENVOY_STREAM_MAX_BYTES", "ENVOY_NOTIFICATIONS_RETENTION", ProfilePortEnvVar, "ENVOY_LISTEN_HOST"} {
		if value, ok := values[name]; ok {
			t.Setenv(name, value)
		} else {
			fixtureenv.Unset(t, name)
		}
	}
	return Load(9020)
}

func TestLoadReadsTheReplicaCountAndTheStreamByteLimit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		values   map[string]string
		replicas int
		maxBytes int64
	}{
		{"unset", nil, 1, 0},
		{
			"three with a limit",
			map[string]string{"ENVOY_NATS_REPLICAS": " 3 ", "ENVOY_STREAM_MAX_BYTES": "10737418240"},
			3, 10 << 30,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, err := loadWith(t, tc.values)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if service.NATSReplicas != tc.replicas || service.StreamMaxBytes != tc.maxBytes {
				t.Fatalf("NATSReplicas = %d and StreamMaxBytes = %d; want %d and %d",
					service.NATSReplicas, service.StreamMaxBytes, tc.replicas, tc.maxBytes)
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

func TestLoadFromUsesItsOwnProfilePort(t *testing.T) {
	t.Parallel()
	settings := map[string]string{
		"ENVOY_MACHINE_ID": "test-machine",
		"NATS_URLS":        "nats://127.0.0.1:4222",
		ProfilePortEnvVar:  "4321",
	}
	service, err := LoadFrom(9020, func(key string) (string, bool) {
		value, ok := settings[key]
		return value, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	if service.ProfileAddress != "127.0.0.1:4321" {
		t.Fatalf("LoadFrom profile address %q; want 127.0.0.1:4321", service.ProfileAddress)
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
