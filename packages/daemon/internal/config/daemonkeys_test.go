package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The file with no key of the daemon's own in it: its database URL comes from the environment
// and each App's key from a command, so the file itself holds nothing a pane user must not read.
const noKeyOfItsOwnFile = `project: DEMO
state_dir: /var/lib/legion
dispatch_url: http://127.0.0.1:8080
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
projects:
  DEMO: {}
gates:
  design: root-issues
github_apps:
  implement:
    app_id: "1"
    private_key_command: /opt/legion/implement-key
  review:
    app_id: "2"
    private_key_command: /opt/legion/review-key
nats_urls: [nats://127.0.0.1:4222]
`

// Every file the daemon reads a key of its own from, which a boot under a pane user asks that
// user whether it can read: the configuration file where the file itself holds the database URL
// or an App key, each of the daemon's own NATS files, the operator bearer, the database
// connection's password file and client key — each the first of the three places libpq reads it
// from — and the daemon's own environment through /proc.
//
// A path that is no regular file the daemon itself reads is in no answer: a secret pasted where
// a path goes is never asked about, which is what keeps it out of the argv of the sudo the probe
// runs, and a file the host does not have is no key.
func TestDaemonKeyFilesNamesEachKeyTheDaemonRead(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".postgresql"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Each file stands for one the daemon reads; none holds anything, since no caller reads one.
	write := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	daemonSeed, daemonSeedVariable := write("daemon.nk"), write("daemon-variable.nk")
	serviceToken, serviceTokenVariable := write("service.jwt"), write("service-variable.jwt")
	operator := write("operator-token")
	passfile, pgpassfile, ownPgpass := write("dsn pgpass"), write("variable-pgpass"), filepath.Join(home, ".pgpass")
	clientKey, pgsslkey, ownClientKey := write("dsn.key"), write("variable.key"), filepath.Join(home, ".postgresql", "postgresql.key")
	for _, path := range []string{ownPgpass, ownClientKey} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The three shapes that name no file the daemon reads: a password written where a path goes,
	// a directory, and a path nobody wrote.
	const plantedUserinfo = "hunter2"
	missing := filepath.Join(dir, "nobody-wrote-this")

	url := func(query string) string { return "postgres://legion@db.internal.example:5432/legion?" + query }
	loaded := func(body string, environ map[string]string) Config {
		t.Helper()
		path := filepath.Join(t.TempDir(), "legion.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadForValidation(path, func(name string) string { return environ[name] })
		if err != nil {
			t.Fatalf("load the configuration: %v", err)
		}
		return cfg
	}

	for _, tc := range []struct {
		name    string
		cfg     Config
		environ map[string]string
		want    []string
	}{
		{name: "the configuration file holds the database URL and the App keys",
			cfg: loaded(minimalFile, nil), want: []string{"the configuration file"}},
		{name: "the configuration file holds no key of the daemon's own",
			cfg:     loaded(noKeyOfItsOwnFile, map[string]string{"LEGION_POSTGRES_DSN": url("sslmode=disable")}),
			environ: map[string]string{"LEGION_POSTGRES_DSN": url("sslmode=disable")}},
		{name: "every NATS file the daemon reads its own credential from",
			cfg: Config{NatsDaemonNkeySeedFile: daemonSeed, NatsDaemonServiceTokenFile: serviceToken},
			environ: map[string]string{
				"NATS_DAEMON_NKEY_SEED_FILE": daemonSeedVariable, "NATS_DAEMON_SERVICE_TOKEN_FILE": serviceTokenVariable},
			want: []string{"nats_daemon_nkey_seed_file", "NATS_DAEMON_NKEY_SEED_FILE", "nats_daemon_service_token_file", "NATS_DAEMON_SERVICE_TOKEN_FILE"}},
		{name: "the operator bearer's file", cfg: Config{OperatorTokenFile: operator}, want: []string{"operator_token_file"}},
		{name: "the password file the URL names, over the variable and the default",
			cfg:     Config{PostgresDSN: url("passfile=" + strings.ReplaceAll(passfile, " ", "%20"))},
			environ: map[string]string{"PGPASSFILE": pgpassfile, "HOME": home},
			want:    []string{"postgres_dsn's passfile", "the daemon user's ~/.postgresql/postgresql.key"}},
		{name: "the password file a keyword DSN names",
			cfg:  Config{PostgresDSN: "host=db.internal.example user=legion passfile='" + passfile + "'"},
			want: []string{"postgres_dsn's passfile"}},
		// libpq and pgx read the last of a repeated keyword, so the file this daemon's connection
		// reads is the last passfile's; a reader that took the first would name the planted
		// password, which is no file, and the daemon would ask the pane user about nothing.
		{name: "the password file the last of two passfile keywords names",
			cfg:  Config{PostgresDSN: "host=db.internal.example passfile=" + plantedUserinfo + " passfile='" + passfile + "'"},
			want: []string{"postgres_dsn's passfile"}},
		{name: "the password file the variable names, over the default",
			cfg:     Config{PostgresDSN: url("sslmode=disable")},
			environ: map[string]string{"PGPASSFILE": pgpassfile, "HOME": home},
			want:    []string{"PGPASSFILE", "the daemon user's ~/.postgresql/postgresql.key"}},
		{name: "the daemon user's own password file",
			cfg:     Config{PostgresDSN: url("sslmode=disable")},
			environ: map[string]string{"HOME": home},
			want:    []string{"the daemon user's ~/.pgpass", "the daemon user's ~/.postgresql/postgresql.key"}},
		{name: "the client key the URL names, over the variable",
			cfg:     Config{PostgresDSN: url("sslkey=" + clientKey)},
			environ: map[string]string{"PGSSLKEY": pgsslkey},
			want:    []string{"postgres_dsn's sslkey"}},
		{name: "the client key the variable names",
			cfg:     Config{PostgresDSN: url("sslmode=verify-full")},
			environ: map[string]string{"PGSSLKEY": pgsslkey},
			want:    []string{"PGSSLKEY"}},
		{name: "a setting that names no file the daemon reads",
			cfg:     Config{PostgresDSN: url("passfile=" + plantedUserinfo), OperatorTokenFile: missing},
			environ: map[string]string{"PGSSLKEY": dir, "HOME": filepath.Join(dir, "nobody-lives-here")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := DaemonKeyFiles(tc.cfg, func(name string) (string, bool) {
				value, set := tc.environ[name]
				return value, set
			})
			var settings []string
			for _, key := range keys {
				if strings.HasPrefix(key.Path, "/proc/") {
					continue
				}
				settings = append(settings, key.Setting)
				if key.Path == "" || strings.Contains(key.Path, plantedUserinfo) {
					t.Errorf("the key %s names %q, which is no file this daemon read", key.Setting, key.Path)
				}
			}
			slices.Sort(settings)
			want := slices.Sorted(slices.Values(tc.want))
			if !slices.Equal(settings, want) {
				t.Errorf("DaemonKeyFiles named %q, want %q", settings, want)
			}
			// The daemon's own environment is a key of every deployment: it holds whatever the
			// operator exported into the daemon's shell, the database URL among it.
			own := fmt.Sprintf("/proc/%d/environ", os.Getpid())
			if !slices.ContainsFunc(keys, func(key KeyFile) bool { return key.Path == own }) {
				t.Errorf("DaemonKeyFiles named %+v, want %s among them", keys, own)
			}
		})
	}
}
