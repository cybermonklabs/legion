package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

var clickHouseSettings = map[string]string{
	"DISPATCH_CLICKHOUSE_URL":         "http://clickhouse.example:8123/",
	"DISPATCH_CLICKHOUSE_SCHEMA_USER": "legion_schema",
}

var clickHouseProjectsSettings = map[string]string{
	"DISPATCH_CLICKHOUSE_URL":           "http://clickhouse.example:8123/",
	"DISPATCH_CLICKHOUSE_PROJECTS_USER": "legion_projects",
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
	"DISPATCH_CLICKHOUSE_PROJECTS_USER": func(t *testing.T) {
		if boot := resolveWith(t, withClickHouse(nil)); boot.ClickHouse.ProjectsOnly {
			t.Errorf("no DISPATCH_CLICKHOUSE_PROJECTS_USER: ClickHouse = %+v, want a worker that applies the migrations", boot.ClickHouse)
		}
		if boot := resolveWith(t, clickHouseProjectsSettings); boot.ClickHouse.Schema.User != "legion_projects" || !boot.ClickHouse.ProjectsOnly {
			t.Errorf("DISPATCH_CLICKHOUSE_PROJECTS_USER: ClickHouse = %+v, want user legion_projects for the list of projects alone", boot.ClickHouse)
		}
		refusedWith(t, map[string]string{"DISPATCH_CLICKHOUSE_PROJECTS_USER": "legion_projects"}, "DISPATCH_CLICKHOUSE_PROJECTS_USER is read only beside DISPATCH_CLICKHOUSE_URL")
	},
	"DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD": func(t *testing.T) {
		if boot := resolveWith(t, withOverrides(clickHouseProjectsSettings, map[string]string{"DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD": "inline"})); boot.ClickHouse.Schema.Password != "inline" {
			t.Errorf("DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD: password = %q, want the value", boot.ClickHouse.Schema.Password)
		}
		if boot := resolveWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD": "inline"})); boot.ClickHouse.Schema.Password != "" {
			t.Errorf("DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD beside the schema user: password = %q, want none: it is the projects user's alone", boot.ClickHouse.Schema.Password)
		}
		if boot := resolveWith(t, withOverrides(clickHouseProjectsSettings, map[string]string{"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": "inline"})); boot.ClickHouse.Schema.Password != "" {
			t.Errorf("DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD beside the projects user: password = %q, want none: it is the schema user's alone", boot.ClickHouse.Schema.Password)
		}
	},
	"DISPATCH_CLICKHOUSE_PUBLIC_REPOSITORIES": func(t *testing.T) {
		for _, login := range []map[string]string{clickHouseSettings, clickHouseProjectsSettings} {
			if boot := resolveWith(t, login); len(boot.ClickHousePublicRepositories) != 0 {
				t.Errorf("no DISPATCH_CLICKHOUSE_PUBLIC_REPOSITORIES: the public repositories are %q, want none", boot.ClickHousePublicRepositories)
			}
			boot := resolveWith(t, withOverrides(login, map[string]string{"DISPATCH_CLICKHOUSE_PUBLIC_REPOSITORIES": " Acme/Shared.git, acme/.github,acme/shared "}))
			if want := []string{"acme/shared", "acme/.github"}; !slices.Equal(boot.ClickHousePublicRepositories, want) {
				t.Errorf("DISPATCH_CLICKHOUSE_PUBLIC_REPOSITORIES: the public repositories are %q, want %q", boot.ClickHousePublicRepositories, want)
			}
		}
		for _, value := range []string{"shared", "acme/", "/shared", "acme/shared/more", "acme/shared,", "acme/shared,,acme/other", "acme/shared repo", "acme/shared#12"} {
			refusedWith(t, withClickHouse(map[string]string{"DISPATCH_CLICKHOUSE_PUBLIC_REPOSITORIES": value}), "DISPATCH_CLICKHOUSE_PUBLIC_REPOSITORIES")
		}
	},
	"DISPATCH_CLICKHOUSE_READ_USER": func(t *testing.T) {
		boot := resolveWith(t, withClickHouse(nil))
		if boot.ClickHouse.Reads() || boot.ClickHouse.Read != (telemetry.Login{}) {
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
				refusedWith(t, env, "or set DISPATCH_CLICKHOUSE_PROJECTS_USER")
			} else {
				boot := resolveWith(t, env)
				if !boot.ClickHouse.Enabled() || boot.ClickHouse.Reads() || boot.ClickHouse.Schema != (telemetry.Login{}) {
					t.Errorf("URL alone: ClickHouse = %+v, want enabled without either login", boot.ClickHouse)
				}
				env["DISPATCH_CLICKHOUSE_READ_USER"] = "legion_dispatch"
				env["DISPATCH_CLICKHOUSE_READ_PASSWORD"] = "<example-read-password>"
				boot = resolveWith(t, env)
				if !boot.ClickHouse.Reads() || boot.ClickHouse.Read != (telemetry.Login{User: "legion_dispatch", Password: "<example-read-password>"}) {
					t.Errorf("read login without schema login: ClickHouse = %+v", boot.ClickHouse)
				}
			}
			env["DISPATCH_CLICKHOUSE_SCHEMA_USER"] = "legion_schema"
			env["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"] = "<example-schema-password>"
			boot := resolveWith(t, env)
			if boot.ClickHouse.Schema != (telemetry.Login{User: "legion_schema", Password: "<example-schema-password>"}) || boot.ClickHouse.ProjectsOnly {
				t.Errorf("schema login: ClickHouse = %+v, want the supplied login for every role, and its migrations", boot.ClickHouse)
			}
			env["DISPATCH_CLICKHOUSE_PROJECTS_USER"] = "legion_projects"
			refusedWith(t, env, "DISPATCH_CLICKHOUSE_SCHEMA_USER and DISPATCH_CLICKHOUSE_PROJECTS_USER are both set")
			delete(env, "DISPATCH_CLICKHOUSE_PROJECTS_USER")
			env["DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE"] = filepath.Join(t.TempDir(), "missing")
			refusedWith(t, env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE")
			delete(env, "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD_FILE")
			delete(env, "DISPATCH_CLICKHOUSE_URL")
			refusedWith(t, env, "DISPATCH_CLICKHOUSE_SCHEMA_USER is read only beside DISPATCH_CLICKHOUSE_URL")
			delete(env, "DISPATCH_CLICKHOUSE_SCHEMA_USER")
			env["DISPATCH_CLICKHOUSE_READ_USER"] = "legion_dispatch"
			refusedWith(t, env, "DISPATCH_CLICKHOUSE_READ_USER is read only beside DISPATCH_CLICKHOUSE_URL")
		})
		t.Run(row.name+" with the login that keeps the list of projects", func(t *testing.T) {
			env := map[string]string{
				"DISPATCH_ROLES":                        row.roles,
				"DISPATCH_CLICKHOUSE_URL":               "http://clickhouse.example:8123",
				"DISPATCH_CLICKHOUSE_PROJECTS_USER":     "legion_projects",
				"DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD": "<example-projects-password>",
			}
			boot := resolveWith(t, env)
			if boot.ClickHouse.Schema != (telemetry.Login{User: "legion_projects", Password: "<example-projects-password>"}) || !boot.ClickHouse.ProjectsOnly {
				t.Errorf("projects login: ClickHouse = %+v, want the supplied login for every role, and no migration", boot.ClickHouse)
			}
			env["DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD_FILE"] = filepath.Join(t.TempDir(), "missing")
			refusedWith(t, env, "DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD_FILE")
			delete(env, "DISPATCH_CLICKHOUSE_PROJECTS_PASSWORD_FILE")
			delete(env, "DISPATCH_CLICKHOUSE_URL")
			refusedWith(t, env, "DISPATCH_CLICKHOUSE_PROJECTS_USER is read only beside DISPATCH_CLICKHOUSE_URL")
		})
	}
}
