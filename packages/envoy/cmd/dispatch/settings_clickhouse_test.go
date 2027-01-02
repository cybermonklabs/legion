package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

var clickHouseSettings = map[string]string{
	"DISPATCH_CLICKHOUSE_URL":         "http://clickhouse.example:8123/",
	"DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema",
}

func withClickHouse(overrides map[string]string) map[string]string {
	values := maps.Clone(clickHouseSettings)
	for name, value := range overrides {
		if value == "" {
			delete(values, name)
			continue
		}
		values[name] = value
	}
	return values
}

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_CLICKHOUSE_URL": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.ClickHouse.Enabled() {
			t.Errorf("no DISPATCH_CLICKHOUSE_URL: ClickHouse = %+v, want none", boot.ClickHouse)
		}
		if boot := resolveWith(t, withClickHouse(nil)); boot.ClickHouse.URL != "http://clickhouse.example:8123" {
			t.Errorf("DISPATCH_CLICKHOUSE_URL: URL = %q, want the URL with no trailing slash", boot.ClickHouse.URL)
		}
		for _, value := range []string{"clickhouse.example:8123", "ftp://clickhouse.example", "http://user:secret@clickhouse.example:8123"} {
			refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_URL": value}), "DISPATCH_CLICKHOUSE_URL")
		}
	},
	"DISPATCH_CLICKHOUSE_SCHEMA_USER": func(t *testing.T) {
		if boot := resolveWith(t, withClickHouse(nil)); boot.ClickHouse.Schema.User != "legion_schema" {
			t.Errorf("DISPATCH_CLICKHOUSE_SCHEMA_USER: user = %q, want legion_schema", boot.ClickHouse.Schema.User)
		}
		refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_USER": ""}), "DISPATCH_CLICKHOUSE_SCHEMA_USER is required")
		refusedWith(t, map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema"}, "read only beside DISPATCH_CLICKHOUSE_URL")
	},
	"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": func(t *testing.T) {
		if boot := resolveWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": "inline"})); boot.ClickHouse.Schema.Password != "inline" {
			t.Errorf("DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD: password = %q, want the value", boot.ClickHouse.Schema.Password)
		}
		path := filepath.Join(t.TempDir(), "password")
		if err := os.WriteFile(path, []byte("from-file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		boot := resolveWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": "inline", "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE": path}))
		if boot.ClickHouse.Schema.Password != "from-file" {
			t.Errorf("DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE: password = %q, want the file's trimmed text ahead of the bare variable", boot.ClickHouse.Schema.Password)
		}
		refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE": filepath.Join(t.TempDir(), "missing")}), "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE")
	},
	"DISPATCH_CLICKHOUSE_READ_USER": func(t *testing.T) {
		boot := resolveWith(t, withClickHouse(nil))
		if boot.ClickHouse.Reads() || boot.ClickHouse.Read != (eventstoreaccess.Login{}) {
			t.Errorf("no DISPATCH_CLICKHOUSE_READ_USER: Read = %+v, Reads() = %t, want no read login and no reads", boot.ClickHouse.Read, boot.ClickHouse.Reads())
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.Telemetry != nil {
			t.Error("no DISPATCH_CLICKHOUSE_READ_USER: the router was handed a reader, want none, so the board says telemetry is not configured")
		}
		boot = resolveWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_READ_USER": " legion_dispatch "}))
		if boot.ClickHouse.Read.User != "legion_dispatch" || !boot.ClickHouse.Reads() {
			t.Errorf("DISPATCH_CLICKHOUSE_READ_USER: Read = %+v, Reads() = %t, want user legion_dispatch and reads", boot.ClickHouse.Read, boot.ClickHouse.Reads())
		}
		if boot.ClickHouse.Schema.User != "legion_schema" {
			t.Errorf("DISPATCH_CLICKHOUSE_READ_USER: schema user = %q, want legion_schema, the migrations' login unchanged", boot.ClickHouse.Schema.User)
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.Telemetry == nil {
			t.Error("DISPATCH_CLICKHOUSE_READ_USER: the router was handed no reader")
		}
		path := filepath.Join(t.TempDir(), "user")
		if err := os.WriteFile(path, []byte("from-file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		boot = resolveWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_READ_USER": "inline", "DISPATCH_CLICKHOUSE_READ_USER_FILE": path}))
		if boot.ClickHouse.Read.User != "from-file" {
			t.Errorf("DISPATCH_CLICKHOUSE_READ_USER_FILE: user = %q, want the file's trimmed text ahead of the bare variable", boot.ClickHouse.Read.User)
		}
		refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_READ_USER_FILE": filepath.Join(t.TempDir(), "missing")}), "DISPATCH_CLICKHOUSE_READ_USER_FILE")
		refusedWith(t, map[string]string{"DISPATCH_CLICKHOUSE_READ_USER": "legion_dispatch"}, "DISPATCH_CLICKHOUSE_READ_USER is read only beside DISPATCH_CLICKHOUSE_URL")
		refusedWith(t, map[string]string{"DISPATCH_CLICKHOUSE_READ_USER_FILE": path}, "DISPATCH_CLICKHOUSE_READ_USER is read only beside DISPATCH_CLICKHOUSE_URL")
	},
	"DISPATCH_CLICKHOUSE_READ_PASSWORD": func(t *testing.T) {
		reading := map[string]string{"DISPATCH_CLICKHOUSE_READ_USER": "legion_dispatch", "DISPATCH_CLICKHOUSE_READ_PASSWORD": "inline"}
		if boot := resolveWith(t, withClickHouse(reading)); boot.ClickHouse.Read.Password != "inline" {
			t.Errorf("DISPATCH_CLICKHOUSE_READ_PASSWORD: password = %q, want the value", boot.ClickHouse.Read.Password)
		}
		if boot := resolveWith(t, withClickHouse(reading)); boot.ClickHouse.Schema.Password != "" {
			t.Errorf("DISPATCH_CLICKHOUSE_READ_PASSWORD: schema password = %q, want none: the read password is the read user's alone", boot.ClickHouse.Schema.Password)
		}
		path := filepath.Join(t.TempDir(), "password")
		if err := os.WriteFile(path, []byte("from-file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		boot := resolveWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_READ_USER": "legion_dispatch", "DISPATCH_CLICKHOUSE_READ_PASSWORD": "inline", "DISPATCH_CLICKHOUSE_READ_PASSWORD_FILE": path}))
		if boot.ClickHouse.Read.Password != "from-file" {
			t.Errorf("DISPATCH_CLICKHOUSE_READ_PASSWORD_FILE: password = %q, want the file's trimmed text ahead of the bare variable", boot.ClickHouse.Read.Password)
		}
		refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_READ_USER": "legion_dispatch", "DISPATCH_CLICKHOUSE_READ_PASSWORD_FILE": filepath.Join(t.TempDir(), "missing")}), "DISPATCH_CLICKHOUSE_READ_PASSWORD_FILE")
	},
	"DISPATCH_CLICKHOUSE_REPLICA_URLS": func(t *testing.T) {
		if boot := resolveWith(t, withClickHouse(nil)); boot.ClickHouse.ReplicaURLs != nil {
			t.Errorf("no DISPATCH_CLICKHOUSE_REPLICA_URLS: ReplicaURLs = %q, want none, so the check reads DISPATCH_CLICKHOUSE_URL alone", boot.ClickHouse.ReplicaURLs)
		}
		const copies = "http://clickhouse-0.clickhouse.example:8123/, https://clickhouse-1.clickhouse.example:8443"
		boot := resolveWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_REPLICA_URLS": copies}))
		if want := []string{"http://clickhouse-0.clickhouse.example:8123", "https://clickhouse-1.clickhouse.example:8443"}; !slices.Equal(boot.ClickHouse.ReplicaURLs, want) {
			t.Errorf("DISPATCH_CLICKHOUSE_REPLICA_URLS: ReplicaURLs = %q, want %q, in order and without trailing slashes", boot.ClickHouse.ReplicaURLs, want)
		}
		if boot.ClickHouse.URL != "http://clickhouse.example:8123" {
			t.Errorf("DISPATCH_CLICKHOUSE_REPLICA_URLS: URL = %q, want DISPATCH_CLICKHOUSE_URL's, which the migrations keep", boot.ClickHouse.URL)
		}
		for _, value := range []string{
			"clickhouse-0.example:8123",
			"http://clickhouse-0.example:8123,ftp://clickhouse-1.example",
			"http://user:secret@clickhouse-0.example:8123",
			"http://clickhouse-0.example:8123?user=x",
			"http://clickhouse-0.example:8123,,http://clickhouse-1.example:8123",
			"http://clickhouse-0.example:8123,http://clickhouse-0.example:8123/",
			"http://a.example,http://b.example,http://c.example,http://d.example,http://e.example,http://f.example,http://g.example,http://h.example,http://i.example",
		} {
			refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_REPLICA_URLS": value}), "DISPATCH_CLICKHOUSE_REPLICA_URLS")
		}
		refusedWith(t, map[string]string{"DISPATCH_CLICKHOUSE_REPLICA_URLS": "http://clickhouse-0.example:8123"}, "DISPATCH_CLICKHOUSE_REPLICA_URLS is read only beside DISPATCH_CLICKHOUSE_URL")
		refusedWith(t, map[string]string{"DISPATCH_ROLES": "api", "DISPATCH_CLICKHOUSE_URL": "http://clickhouse.example:8123", "DISPATCH_CLICKHOUSE_REPLICA_URLS": "http://clickhouse-0.example:8123"},
			"DISPATCH_CLICKHOUSE_REPLICA_URLS is read only beside DISPATCH_CLICKHOUSE_SCHEMA_USER")
	},
})

func TestClickHouseSchemaLoginIsRequiredOnlyForWorker(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, roles string
		required    bool
	}{
		{"api", "api", false},
		{"rooms", "rooms", false},
		{"worker", "worker", true},
		{"api and rooms", "api,rooms", false},
		{"api and worker", "api,worker", true},
		{"rooms and worker", "rooms,worker", true},
		{"all", "all", true},
		{"unset", "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{
				"DISPATCH_ROLES":          row.roles,
				"DISPATCH_CLICKHOUSE_URL": "http://clickhouse.example:8123",
			}
			if row.required {
				refusedWith(t, env, "DISPATCH_CLICKHOUSE_SCHEMA_USER is required")
			} else {
				boot := resolveWith(t, env)
				if !boot.ClickHouse.Enabled() || boot.ClickHouse.Reads() || boot.ClickHouse.Schema != (eventstoreaccess.Login{}) {
					t.Errorf("URL alone: ClickHouse = %+v, want enabled without either login", boot.ClickHouse)
				}
				env["DISPATCH_CLICKHOUSE_READ_USER"] = "legion_dispatch"
				env["DISPATCH_CLICKHOUSE_READ_PASSWORD"] = "<example-read-password>"
				boot = resolveWith(t, env)
				if !boot.ClickHouse.Reads() || boot.ClickHouse.Read != (eventstoreaccess.Login{User: "legion_dispatch", Password: "<example-read-password>"}) {
					t.Errorf("read login without schema login: ClickHouse = %+v", boot.ClickHouse)
				}
			}
			env["DISPATCH_CLICKHOUSE_SCHEMA_USER"] = "legion_schema"
			env["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"] = "<example-schema-password>"
			boot := resolveWith(t, env)
			if boot.ClickHouse.Schema != (eventstoreaccess.Login{User: "legion_schema", Password: "<example-schema-password>"}) {
				t.Errorf("schema login: ClickHouse = %+v, want the supplied login for every role", boot.ClickHouse)
			}
			env["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE"] = filepath.Join(t.TempDir(), "missing")
			refusedWith(t, env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE")
			delete(env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE")
			delete(env, "DISPATCH_CLICKHOUSE_URL")
			refusedWith(t, env, "DISPATCH_CLICKHOUSE_SCHEMA_USER is read only beside DISPATCH_CLICKHOUSE_URL")
			delete(env, "DISPATCH_CLICKHOUSE_SCHEMA_USER")
			env["DISPATCH_CLICKHOUSE_READ_USER"] = "legion_dispatch"
			refusedWith(t, env, "DISPATCH_CLICKHOUSE_READ_USER is read only beside DISPATCH_CLICKHOUSE_URL")
		})
	}
}
