package singlenode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var installedEnviron = []string{
	"PATH=/usr/bin", "HOSTNAME=first", "DATABASE_URL=postgres://dispatch:secret@db.example/dispatch",
	"DISPATCH_LISTEN_HOST=0.0.0.0", "DISPATCH_PORT=8766", "ENVOY_INSTALLATION_PUBLICATION=127.0.0.1:910",
}

func dataDirWithKey(t *testing.T, key string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "signing-key"), []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func measured(t *testing.T, environ []string, key string) guardState {
	t.Helper()
	state, err := measureInstallation(environ, map[string]guardMount{"/data": {Root: "/volumes/dispatch"}}, dataDirWithKey(t, key))
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestTheGuardRefusesAnInstallationThatIsNotTheRecordedOne(t *testing.T) {
	recorded := measured(t, installedEnviron, "first-key")
	recorded.HostPortFloor = 1024
	if err := recorded.refuses(measured(t, append([]string{"HOSTNAME=second"}, installedEnviron[2:]...), "first-key")); err != nil {
		t.Fatalf("the recorded installation in a new container was refused: %v", err)
	}
	moved := measured(t, installedEnviron, "first-key")
	moved.Mounts = map[string]guardMount{"/data": {Root: "/volumes/another"}}
	replaced := func(old, replacement string) []string {
		environ := slices.Clone(installedEnviron)
		environ[slices.Index(environ, old)] = replacement
		return environ
	}
	for name, test := range map[string]struct {
		actual guardState
		names  string
	}{
		"changed setting":     {measured(t, replaced("DATABASE_URL=postgres://dispatch:secret@db.example/dispatch", "DATABASE_URL=postgres://dispatch:secret@other.example/dispatch"), "first-key"), "DATABASE_URL"},
		"added setting":       {measured(t, append(slices.Clone(installedEnviron), "DISPATCH_DEV_SIGNIN=1"), "first-key"), "DISPATCH_DEV_SIGNIN"},
		"removed setting":     {measured(t, append(slices.Clone(installedEnviron[:2]), installedEnviron[3:]...), "first-key"), "DATABASE_URL"},
		"changed browser":     {measured(t, replaced("ENVOY_INSTALLATION_PUBLICATION=127.0.0.1:910", "ENVOY_INSTALLATION_PUBLICATION=0.0.0.0:910"), "first-key"), "0.0.0.0:910"},
		"another signing key": {measured(t, installedEnviron, "second-key"), "signing identity"},
		"another volume":      {moved, "/data"},
	} {
		t.Run(name, func(t *testing.T) {
			err := recorded.refuses(test.actual)
			if err == nil || !strings.Contains(err.Error(), test.names) {
				t.Fatalf("refused with %v, want a refusal that names %s", err, test.names)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Fatalf("the refusal quotes a setting's value: %v", err)
			}
		})
	}
}

func TestTheGuardHoldsTheBrowserToItsFloorOrItsApproval(t *testing.T) {
	for name, test := range map[string]struct {
		host     string
		port     int
		approved bool
		refused  bool
	}{
		"new low loopback":       {"127.0.0.1", 910, false, false},
		"new high loopback":      {"127.0.0.1", 8766, false, true},
		"new other address":      {"100.64.0.7", 910, false, true},
		"approved high loopback": {"127.0.0.1", 8766, true, false},
		"approved other address": {"100.64.0.7", 8766, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			state := guardState{BrowserHost: test.host, BrowserPort: test.port, BrowserApproved: test.approved, HostPortFloor: 1024}
			if err := state.refuses(state); (err != nil) != test.refused {
				t.Fatalf("refused with %v, want a refusal: %t", err, test.refused)
			}
		})
	}
}

func TestARecordHoldsNoSettingsValue(t *testing.T) {
	raw, err := json.Marshal(measured(t, installedEnviron, "first-key"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("secret")) || bytes.Contains(raw, []byte("first-key")) {
		t.Fatalf("the record holds a secret: %s", raw)
	}
}

func TestTheGuardMeasuresEachMountItNeeds(t *testing.T) {
	root := t.TempDir()
	data, sockets := filepath.Join(root, "data"), filepath.Join(root, "sockets")
	for _, dir := range []string{data, sockets} {
		if err := os.Mkdir(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	environment := map[string]string{"DISPATCH_PROJECT_VISIBILITY_SOCKET": filepath.Join(sockets, "dispatch.sock")}
	mountinfo := filepath.Join(root, "mountinfo")
	measure := func(t *testing.T, dataOptions, dataFilesystem, socketRoot string) (map[string]guardMount, error) {
		t.Helper()
		lines := fmt.Sprintf("40 30 8:1 /volumes/old %s rw - ext4 /dev/sda1 rw\n41 30 8:1 /volumes/data %s %s - %s /dev/sda1 rw\n", data, data, dataOptions, dataFilesystem)
		if socketRoot != "" {
			lines += fmt.Sprintf("42 30 8:1 %s %s rw,relatime shared:1 - ext4 /dev/sda1 rw\n", socketRoot, sockets)
		}
		if err := os.WriteFile(mountinfo, []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		return measureMounts(environment, map[string]bool{data: false}, mountinfo)
	}

	mounts, err := measure(t, "rw,relatime", "ext4", `/srv/a\040state/sockets`)
	if err != nil {
		t.Fatal(err)
	}
	if mounts[data].Root != "/volumes/data" || mounts[sockets].Root != "/srv/a state/sockets" || mounts[data].Mode != 0o750 {
		t.Fatalf("measured %+v", mounts)
	}
	for name, test := range map[string]struct{ options, filesystem, sockets, names string }{
		"no mount":            {"rw", "ext4", "", sockets},
		"a read-only volume":  {"ro", "ext4", "/srv/sockets", data},
		"a volume on a tmpfs": {"rw", "tmpfs", "/srv/sockets", "tmpfs"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := measure(t, test.options, test.filesystem, test.sockets); err == nil || !strings.Contains(err.Error(), test.names) {
				t.Fatalf("refused with %v, want a refusal that names %s", err, test.names)
			}
		})
	}
	if err := os.Chmod(sockets, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, err := measure(t, "rw", "ext4", "/srv/sockets"); err == nil || !strings.Contains(err.Error(), sockets) {
		t.Fatalf("a socket directory that a group can write: %v", err)
	}
}

func TestDispatchGetsItsCredentialPathsAndTheKnownSchemaRule(t *testing.T) {
	environ := []string{"ENVOY_ACCOUNT_TOKEN_DIR=/run/envoy-listener", "ENVOY_ACCOUNT_TOKEN_FILE=", "NATS_SERVICE_TOKEN_FILE=/run/dispatch-nats/token",
		"ENVOY_INSTALLATION_STATE=/srv/state.json", "ENVOY_INSTALLATION_PUBLICATION=127.0.0.1:910", "DISPATCH_REQUIRE_KNOWN_SCHEMA=0"}
	child, err := dispatchEnvironment(environ)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"DISPATCH_REQUIRE_KNOWN_SCHEMA=1", "ENVOY_ACCOUNT_TOKEN_FILE=/run/envoy-listener/token", "NATS_SERVICE_TOKEN_FILE=/run/dispatch-nats/token"}
	if !slices.Equal(child, want) {
		t.Fatalf("Dispatch gets %v, want %v", child, want)
	}
	for name, refused := range map[string][]string{
		"no listener identity": environ[2:],
		"no NATS credential":   environ[:2],
		"both identities":      {"ENVOY_ACCOUNT_TOKEN_DIR=/a", "ENVOY_ACCOUNT_TOKEN_FILE=/b/token", "NATS_SERVICE_TOKEN_FILE=/c/token"},
	} {
		if _, err := dispatchEnvironment(refused); err == nil {
			t.Errorf("%s: Dispatch would start", name)
		}
	}
}

func TestAFreshIdentityIsWrittenOnceAndNeverOverOtherFiles(t *testing.T) {
	fresh := t.TempDir()
	for range 2 {
		if err := writeSigningKey(fresh); err != nil {
			t.Fatal(err)
		}
	}
	first := read(t, filepath.Join(fresh, "signing-key"))
	if err := writeSigningKey(fresh); err != nil || !bytes.Equal(first, read(t, filepath.Join(fresh, "signing-key"))) {
		t.Fatalf("a second run replaced the signing key: %v", err)
	}
	if len(first) != 43 || mode(t, filepath.Join(fresh, "signing-key")) != 0o600 {
		t.Fatalf("the signing key has %d characters and mode %o", len(first), mode(t, filepath.Join(fresh, "signing-key")))
	}
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "app.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSigningKey(other); err == nil {
		t.Fatal("a volume that holds an App and no signing key got a new identity")
	}
}

func TestADatabaseWithATableIsNotEmpty(t *testing.T) {
	conn := superuserConn(t)
	ctx := t.Context()
	name := testNames(t, conn).brokerDatabase
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+ident(name)); err != nil {
		t.Fatal(err)
	}
	address, err := url.Parse(os.Getenv("LEGION_TEST_PG_DSN"))
	if err != nil {
		t.Fatal("LEGION_TEST_PG_DSN is no URL")
	}
	address.Path = "/" + name
	if empty, err := databaseIsEmpty(ctx, address.String()); err != nil || !empty {
		t.Fatalf("a new database reads empty=%t, %v", empty, err)
	}
	inside, err := pgx.Connect(ctx, address.String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inside.Close(ctx) }()
	if _, err := inside.Exec(ctx, "CREATE TABLE schema_migrations (version bigint)"); err != nil {
		t.Fatal(err)
	}
	if empty, err := databaseIsEmpty(ctx, address.String()); err != nil || empty {
		t.Fatalf("a database with a table reads empty=%t, %v", empty, err)
	}
}
