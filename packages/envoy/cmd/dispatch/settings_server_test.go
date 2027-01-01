package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_INVOCATIONS": invocationDeclarationReachesTheDocument,
	"DISPATCH_ROLES": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_ROLES": "worker"}); boot.Roles.String() != "worker" {
			t.Errorf("DISPATCH_ROLES=worker: roles = %v", boot.Roles)
		}
		refusedWith(t, map[string]string{"DISPATCH_ROLES": "web", "DISPATCH_CONNECTION_BUDGET": "1000", "DISPATCH_CONNECTION_PROCESSES": "1"},
			`DISPATCH_ROLES: unknown role "web"`)
	},
	"DISPATCH_LISTEN_HOST": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_LISTEN_HOST": "[::1]"}); boot.ListenAddr != "[::1]:8766" {
			t.Errorf("ListenAddr = %q", boot.ListenAddr)
		}
		if boot := resolveWith(t, nil); boot.ListenAddr != ":8766" {
			t.Errorf("unset: ListenAddr = %q, want every interface", boot.ListenAddr)
		}
	},
	"DISPATCH_PORT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_PORT": "9123"}); boot.ListenAddr != ":9123" {
			t.Errorf("ListenAddr = %q", boot.ListenAddr)
		}
		refusedWith(t, map[string]string{"DISPATCH_PORT": "0"}, "DISPATCH_PORT")
	},
	"DISPATCH_LISTEN_FD": func(t *testing.T) {
		descriptor, address := listeningFD(t, "tcp4", "127.0.0.1:0")
		port := strconv.Itoa(address.Port)
		if boot := resolveWith(t, nil); boot.ListenSocket != nil || boot.ListenAddr != ":8766" {
			t.Errorf("unset: ListenSocket = %v, ListenAddr = %q; want no socket and :8766", boot.ListenSocket, boot.ListenAddr)
		}
		for _, value := range []string{"", " ", "\t\n"} {
			refusedWith(t, map[string]string{"DISPATCH_LISTEN_FD": value}, "DISPATCH_LISTEN_FD is set but empty")
		}
		for _, overrides := range []map[string]string{
			{"DISPATCH_LISTEN_FD": descriptor},
			{"DISPATCH_LISTEN_FD": " \t0" + descriptor + "\n"},
			{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_PORT": port},
			{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_LISTEN_HOST": " [127.0.0.1] ", "DISPATCH_PORT": " " + port + " "},
			{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_LISTEN_HOST": "", "DISPATCH_PORT": ""},
			{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_LISTEN_HOST": " ", "DISPATCH_PORT": " "},
		} {
			boot := resolveWith(t, overrides)
			if boot.ListenSocket == nil || boot.ListenAddr != address.String() || boot.ListenSocket.Addr().String() != address.String() {
				t.Errorf("%v: ListenAddr = %q, ListenSocket = %v; want the socket on %s", overrides, boot.ListenAddr, boot.ListenSocket, address)
			}
		}
		otherPort := strconv.Itoa(address.Port%65535 + 1)
		for name, value := range map[string]string{
			"DISPATCH_PORT":        otherPort,
			"DISPATCH_LISTEN_HOST": "127.0.0.2",
		} {
			_, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_LISTEN_FD": descriptor, name: value}))
			if err == nil || !strings.Contains(err.Error(), name+"="+value) || !strings.Contains(err.Error(), "DISPATCH_LISTEN_FD="+descriptor) {
				t.Errorf("%s=%s with the socket on %s: err = %v, want a refusal naming both", name, value, address, err)
			}
		}
		problems := settingProblems{logger: slog.New(slog.DiscardHandler)}
		collectBootConfig(bootEnvironment(map[string]string{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_PORT": "http", "DISPATCH_LISTEN_HOST": "127.0.0.2"}), &problems)
		named := map[string]string{}
		for _, problem := range problems.found {
			named[problem.Name] = problem.Class
		}
		if named["DISPATCH_PORT"] != "invalid" || named["DISPATCH_LISTEN_HOST"] != "conflict" {
			t.Errorf("DISPATCH_PORT=http beside DISPATCH_LISTEN_HOST=127.0.0.2 with the socket on %s: named %v, want DISPATCH_PORT invalid and DISPATCH_LISTEN_HOST conflict", address, named)
		}
		refusedWith(t, map[string]string{"DISPATCH_LISTEN_FD": descriptor, "DISPATCH_PORT": "0"}, `DISPATCH_PORT="0" (expected a port number 1-65535)`)
		notASocket, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		defer notASocket.Close()
		refusedWith(t, map[string]string{"DISPATCH_LISTEN_FD": strconv.Itoa(int(notASocket.Fd()))}, "DISPATCH_LISTEN_FD")
	},
	"DISPATCH_PPROF_PORT": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_PPROF_PORT": "6060"}); boot.PprofAddr != "127.0.0.1:6060" {
			t.Errorf("PprofAddr = %q, want 127.0.0.1:6060", boot.PprofAddr)
		}
		if boot := resolveWith(t, nil); boot.PprofAddr != "" {
			t.Errorf("unset: PprofAddr = %q, want none", boot.PprofAddr)
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_PPROF_PORT": "0"}); boot.PprofAddr != "127.0.0.1:0" {
			t.Errorf("0: PprofAddr = %q, want 127.0.0.1:0, a port the kernel chooses", boot.PprofAddr)
		}
		refusedWith(t, map[string]string{"DISPATCH_PPROF_PORT": "65536"}, "DISPATCH_PPROF_PORT")
	},
	"DISPATCH_SERVER_URL": func(t *testing.T) {
		if cfg, err := envoyJSON(t, map[string]string{"DISPATCH_SERVER_URL": "https://from-the-table.example"}); err != nil || cfg.Dispatch.ServerURL != "https://from-the-table.example" {
			t.Errorf("set: %+v, %v; want the variable over envoy.json", cfg, err)
		}
		if cfg, err := envoyJSON(t, nil); err != nil || cfg.Dispatch.ServerURL != "https://from-envoy-json.example" {
			t.Errorf("unset: %+v, %v; want envoy.json's", cfg, err)
		}
		if _, err := envoyJSON(t, map[string]string{"DISPATCH_SERVER_URL": ""}); err == nil || !strings.Contains(err.Error(), "DISPATCH_SERVER_URL") {
			t.Errorf("set but empty: err = %v, want a refusal naming DISPATCH_SERVER_URL", err)
		}
	},
	"DISPATCH_SERVED_ORIGINS": func(t *testing.T) {
		t.Parallel()
		servedOriginsReachTheirReaders(t)
	},
	"DISPATCH_FORMER_ORIGINS": func(t *testing.T) {
		t.Parallel()
		formerOriginsReachTheirReaders(t)
	},
	"DISPATCH_CONVERSATION_FRAME_ORIGINS": func(t *testing.T) {
		t.Parallel()
		conversationFrameOriginsReachTheRouter(t)
	},
	"DISPATCH_TRUSTED_PROXY_RANGES": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_TRUSTED_PROXY_RANGES": " 192.0.2.0/24 , 2001:db8:100::/48 "})
		const want = "[192.0.2.0/24 2001:db8:100::/48]"
		if got := fmt.Sprint(boot.TrustedProxyRanges); got != want {
			t.Errorf("TrustedProxyRanges = %s, want %s", got, want)
		}
		if got := fmt.Sprint(appContextOptions(boot, routes.AppContextOptions{}).TrustedProxyRanges); got != want {
			t.Errorf("appContextOptions hands the router TrustedProxyRanges %s, want %s", got, want)
		}
		if unset := resolveWith(t, map[string]string{"DISPATCH_TRUSTED_PROXY_RANGES": " "}); unset.TrustedProxyRanges != nil {
			t.Errorf("a value of whitespace: TrustedProxyRanges = %s, want none", unset.TrustedProxyRanges)
		}
		refusedWith(t, map[string]string{"DISPATCH_TRUSTED_PROXY_RANGES": "192.0.2.0/24,example.com"}, "DISPATCH_TRUSTED_PROXY_RANGES entry 2 of 2 must be a CIDR")
	},
	"DISPATCH_OWNER_PROXY_LEDGERS": func(t *testing.T) {
		const name = "DISPATCH_OWNER_PROXY_LEDGERS"
		boot := resolveWith(t, map[string]string{name: "ALICE=dispatch://TEST bob=dispatch://TEST-1/artifact/proxy-ledger"})
		want := map[string]string{"alice": "dispatch://TEST", "bob": "dispatch://TEST-1/artifact/proxy-ledger"}
		if !maps.Equal(boot.OwnerProxyLedgers, want) {
			t.Errorf("boot ledgers = %v, want %v", boot.OwnerProxyLedgers, want)
		}
		if got := appContextOptions(boot, routes.AppContextOptions{}).OwnerProxyLedgers; !maps.Equal(got, want) {
			t.Errorf("app context ledgers = %v, want %v", got, want)
		}
		unset := resolveWith(t, nil)
		if len(unset.OwnerProxyLedgers) != 0 {
			t.Errorf("unset boot ledgers = %v, want none", unset.OwnerProxyLedgers)
		}
		if got := appContextOptions(unset, routes.AppContextOptions{}).OwnerProxyLedgers; len(got) != 0 {
			t.Errorf("unset app context ledgers = %v, want none", got)
		}
		for _, value := range []string{"alice=https://example.com/ledger", "Alice=dispatch://TEST alice=dispatch://OTHER"} {
			refusedWith(t, map[string]string{name: value}, name)
		}
	},
	"XDG_CONFIG_HOME": func(t *testing.T) {
		configHome := filepath.Dir(filepath.Dir(writeFile(t, filepath.Join("legion", "envoy.json"),
			`{"envoy": {"natsUrls": ["nats://from-config-home:4222"]}, "dispatch": {"serverUrl": "https://from-config-home.example"}}`)))
		if cfg, err := envoyJSON(t, map[string]string{"XDG_CONFIG_HOME": configHome}); err != nil || cfg.Dispatch.ServerURL != "https://from-config-home.example" || !slices.Equal(cfg.Envoy.NatsURLs, []string{"nats://from-config-home:4222"}) {
			t.Errorf("set: %+v, %v; want %s/legion/envoy.json's", cfg, err, configHome)
		}
		for name, values := range map[string]map[string]string{"unset": nil, "set but empty": {"XDG_CONFIG_HOME": ""}} {
			if cfg, err := envoyJSON(t, values); err != nil || cfg.Dispatch.ServerURL != "https://from-envoy-json.example" {
				t.Errorf("%s: %+v, %v; want ~/.config/legion/envoy.json's", name, cfg, err)
			}
		}
		if _, err := envoyJSON(t, map[string]string{"XDG_CONFIG_HOME": "relative"}); err == nil || err.Error() != `XDG_CONFIG_HOME is "relative", which is not an absolute path` {
			t.Errorf("relative: err = %v, want a refusal naming XDG_CONFIG_HOME and its value", err)
		}
	},
})

func invocationDeclarationReachesTheDocument(t *testing.T) {
	for _, row := range []struct {
		name      string
		overrides map[string]string
		want      bool
	}{
		{name: "unset"},
		{name: "empty", overrides: map[string]string{"DISPATCH_INVOCATIONS": ""}},
		{name: "off", overrides: map[string]string{"DISPATCH_INVOCATIONS": "off"}},
		{name: "on", overrides: map[string]string{"DISPATCH_INVOCATIONS": "on"}, want: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot := resolveWith(t, row.overrides)
			response := httptest.NewRecorder()
			routerFor(t, boot, routes.AppContextOptions{}).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/openapi", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("GET /api/v2/openapi = %d: %s, want 200", response.Code, response.Body.String())
			}
			var document map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
				t.Fatal(err)
			}
			if declared, ok := document["x-dispatch-invocations"].(bool); !ok || declared != row.want {
				t.Errorf("x-dispatch-invocations = %v, want %t", document["x-dispatch-invocations"], row.want)
			}
		})
	}
	for _, invalid := range []string{"yes", "true", "1", "ON", " on ", " "} {
		refusedWith(t, map[string]string{"DISPATCH_INVOCATIONS": invalid}, "DISPATCH_INVOCATIONS")
	}
}

var _ = declareSettingReaderCases(func() map[string]func(t *testing.T) {
	cases := map[string]func(t *testing.T){}
	for _, row := range poolSizeFields {
		cases[row.setting] = func(t *testing.T) {
			boot := resolveWith(t, map[string]string{row.setting: "89"})
			if n := *row.field(&boot.PoolSizes); n == nil || *n != 89 {
				t.Errorf("%s did not reach its pool size", row.setting)
			}
		}
	}
	return cases
}())

var poolSizeFields = [...]struct {
	setting string
	field   func(*store.PoolSizes) **int
}{
	{"DISPATCH_POOL_SIZE_SHARED", func(s *store.PoolSizes) **int { return &s.Shared }},
	{"DISPATCH_POOL_SIZE_ROOMS", func(s *store.PoolSizes) **int { return &s.Rooms }},
	{"DISPATCH_POOL_SIZE_ROOM_APPENDS", func(s *store.PoolSizes) **int { return &s.RoomAppends }},
	{"DISPATCH_POOL_SIZE_COMPACTION", func(s *store.PoolSizes) **int { return &s.Compaction }},
	{"DISPATCH_POOL_SIZE_EVENT_HORIZON", func(s *store.PoolSizes) **int { return &s.EventHorizon }},
	{"DISPATCH_POOL_SIZE_OUTBOX", func(s *store.PoolSizes) **int { return &s.Outbox }},
	{"DISPATCH_POOL_SIZE_TEXT_TREES", func(s *store.PoolSizes) **int { return &s.TextTrees }},
	{"DISPATCH_POOL_SIZE_LEASES", func(s *store.PoolSizes) **int { return &s.Leases }},
}

func TestResolveBootConfigReadsEachPoolSizeAndRefusesOneThatIsNoCount(t *testing.T) {
	t.Parallel()
	unset := resolveWith(t, nil)
	for _, row := range poolSizeFields {
		t.Run(row.setting, func(t *testing.T) {
			if got := *row.field(&unset.PoolSizes); got != nil {
				t.Errorf("unset = %d, want no override", *got)
			}
			boot := resolveWith(t, map[string]string{row.setting: "81"})
			for _, field := range poolSizeFields {
				got := *field.field(&boot.PoolSizes)
				if field.setting == row.setting {
					if got == nil || *got != 81 {
						t.Errorf("%s=81 did not configure its pool's size", row.setting)
					}
				} else if got != nil {
					t.Errorf("%s=81 also set %s to %d", row.setting, field.setting, *got)
				}
			}
			for _, invalid := range []string{"", "-1", "1.5", "x"} {
				refusedWith(t, map[string]string{row.setting: invalid}, row.setting)
			}
		})
	}
}

func TestAPoolSizeIsRefusedOnlyBelowItsFloorForTheProcesssRoles(t *testing.T) {
	t.Parallel()
	rooms := resolveWith(t, map[string]string{"DISPATCH_ROLES": "rooms", "DISPATCH_POOL_SIZE_LEASES": "0"})
	if err := rooms.PoolSizes.Check(rooms.Roles); err != nil {
		t.Errorf("rooms with DISPATCH_POOL_SIZE_LEASES=0: %v, want its lease pool's floor of 0 to admit it", err)
	}
	budgeted := resolveWith(t, map[string]string{"DISPATCH_ROLES": "rooms", "DISPATCH_POOL_SIZE_LEASES": "0",
		"DISPATCH_CONNECTION_BUDGET": "1000", "DISPATCH_CONNECTION_PROCESSES": "1"})
	if got, want := budgeted.ConnectionBudget.ConnectionsPerProcess, store.ConnectionsFor(rooms.Roles, store.PoolSizes{}); got != want {
		t.Errorf("rooms with DISPATCH_POOL_SIZE_LEASES=0 checked a demand of %d, want %d", got, want)
	}

	const refusal = "DISPATCH_POOL_SIZE_COMPACTION: pool compaction size 0 is below its floor of 1"
	refusedWith(t, map[string]string{"DISPATCH_ROLES": "worker", "DISPATCH_POOL_SIZE_COMPACTION": "0"}, refusal)
	refusedWith(t, map[string]string{"DISPATCH_ROLES": "worker", "DISPATCH_POOL_SIZE_COMPACTION": "0",
		"DISPATCH_CONNECTION_BUDGET": "1000", "DISPATCH_CONNECTION_PROCESSES": "1"}, refusal)
	refusedWith(t, map[string]string{"DISPATCH_ROLES": "api", "DISPATCH_POOL_SIZE_OUTBOX": "2"},
		"DISPATCH_POOL_SIZE_OUTBOX: pool is outside the process's roles: pool outbox is not open for roles api")
	refusedWith(t, map[string]string{"DISPATCH_ROLES": "api", "DISPATCH_POOL_SIZE_LEASES": "3"},
		"DISPATCH_POOL_SIZE_LEASES: pool is outside the process's roles: pool lease has no caller for roles api")

	for _, env := range []map[string]string{
		{"DISPATCH_ROLES": "worker", "DISPATCH_POOL_SIZE_SHARED": "8"},
		{"DISPATCH_POOL_SIZE_SHARED": "8"},
	} {
		for _, words := range []string{"DISPATCH_POOL_SIZE_SHARED: pool shared size 8 is below its floor of 9", "background index builds", "9 or more", "unset it"} {
			refusedWith(t, env, words)
		}
	}
	resolveWith(t, map[string]string{"DISPATCH_ROLES": "worker", "DISPATCH_POOL_SIZE_SHARED": "9"})
	resolveWith(t, map[string]string{"DISPATCH_ROLES": "api,rooms", "DISPATCH_POOL_SIZE_SHARED": "3"})
}
