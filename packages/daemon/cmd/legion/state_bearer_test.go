package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// stateReaderBearer is the operator bearer that the stand-in of TestStatePresentsTheOperatorBearer admits.
const stateReaderBearer = "operator-bearer-of-the-state-stand-in"

// bearerCheckingDaemon serves GET /legion/v1/state, as project's state, only to a request carrying
// bearer, and refuses every other with the daemon's 403, as the daemon's stateReader does.
func bearerCheckingDaemon(t *testing.T, project, bearer string) *httptest.Server {
	t.Helper()
	served := `{"daemon":{"project":"` + project + `","schemaVersion":6,"boots":1,"firstBootAt":"2026-09-23T00:00:00Z","startedAt":"2026-09-23T00:00:00Z"},"issues":{},"pendingStatusWrites":[]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/legion/v1/state" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+bearer {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"Invalid state read credential"}`))
			return
		}
		_, _ = w.Write([]byte(served))
	}))
	t.Cleanup(server.Close)
	return server
}

// serverPort is the port server answers on.
func serverPort(server *httptest.Server) string {
	return strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
}

// stateLegionYAML writes dir/legion.yaml, the one operator legion.yaml these tests read, naming port
// on 127.0.0.1 and the operator_token_file dir/operator-token, which holds bearer, and returns the
// legion.yaml's path.
func stateLegionYAML(t *testing.T, dir, port, bearer string) string {
	t.Helper()
	writePrivate(t, dir, "operator-token", bearer+"\n")
	return writePrivate(t, dir, "legion.yaml", "project: LEGION\nbind: 127.0.0.1\nport: "+port+
		"\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\nstate_dir: "+dir+"\noperator_token_file: ./operator-token\n")
}

// writePrivate writes contents to name in dir, readable by its owner alone, and returns its path.
func writePrivate(t *testing.T, dir, name, contents string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

// `legion state` presents the operator's bearer, which every state read needs
// (contract entry 20261130025255): the file --operator-token-file names, else the operator_token_file of
// the legion.yaml it reads the daemon's address from. A command that reads no legion.yaml and is
// given no file presents none, and the daemon's refusal is what it prints.
func TestStatePresentsTheOperatorBearer(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory.
	server := bearerCheckingDaemon(t, "LEGION", stateReaderBearer)
	port := serverPort(server)
	dir := t.TempDir()
	config := stateLegionYAML(t, dir, port, stateReaderBearer)
	tokenFile := filepath.Join(dir, "operator-token")

	for _, tc := range []struct {
		name   string
		pane   bool
		args   []string
		code   int
		stderr string
	}{
		{name: "legion.yaml's operator_token_file", args: []string{"--config", config}},
		{name: "--port with --operator-token-file", args: []string{"--port", port, "--operator-token-file", tokenFile}},
		{name: "a pane with --operator-token-file", pane: true, args: []string{"--operator-token-file", tokenFile}},
		{name: "a pane with no bearer", pane: true, code: 1, stderr: "answered 403: {\"error\":\"Invalid state read credential\"}"},
		{name: "--port with no bearer", args: []string{"--port", port}, code: 1, stderr: "answered 403: {\"error\":\"Invalid state read credential\"}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())

			if tc.pane {
				t.Setenv("LEGION_DAEMON_URL", server.URL)
			} else {
				t.Setenv("LEGION_DAEMON_URL", "")
				os.Unsetenv("LEGION_DAEMON_URL")
			}
			var out, errb bytes.Buffer
			code := run(context.Background(), append([]string{"legion", "state"}, tc.args...), &out, &errb)
			if code != tc.code || !strings.Contains(errb.String(), tc.stderr) {
				t.Fatalf("legion state %v = %d, stderr %q; want %d and %q", tc.args, code, errb.String(), tc.code, tc.stderr)
			}
			if code == 0 && !strings.HasPrefix(out.String(), "legion LEGION on ") {
				t.Fatalf("legion state %v printed %q, want the state's summary", tc.args, out.String())
			}
		})
	}
}

// The bearer `legion state` presents is the operator_token_file of the legion.yaml it read the
// daemon's address from, and of no other: given --config, that file's, though ./legion.yaml, the
// file it reads without --config, names another daemon and another bearer; given none,
// ./legion.yaml's. Each stand-in admits its own file's bearer alone, so a bearer read from the
// other file is refused whichever daemon the address names.
func TestStateReadsItsBearerFromTheLegionYAMLItReadsTheAddressFrom(t *testing.T) {
	// Not parallel: it unsets an environment variable of the whole process; it changes the whole process's working directory.
	t.Setenv("LEGION_DAEMON_URL", "")
	os.Unsetenv("LEGION_DAEMON_URL")
	const givenBearer, defaultBearer = "bearer-of-the-given-legion-yaml", "bearer-of-the-default-legion-yaml"
	givenDir, defaultDir := t.TempDir(), t.TempDir()
	given := stateLegionYAML(t, givenDir, serverPort(bearerCheckingDaemon(t, "GIVEN", givenBearer)), givenBearer)
	stateLegionYAML(t, defaultDir, serverPort(bearerCheckingDaemon(t, "DEFAULT", defaultBearer)), defaultBearer)
	t.Chdir(defaultDir)

	for _, tc := range []struct {
		name    string
		args    []string
		project string
	}{
		{name: "--config names a legion.yaml other than ./legion.yaml", args: []string{"--config", given}, project: "GIVEN"},
		{name: "no --config reads ./legion.yaml", project: "DEFAULT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			code := run(context.Background(), append([]string{"legion", "state"}, tc.args...), &out, &errb)
			if code != 0 || !strings.HasPrefix(out.String(), "legion "+tc.project+" on ") {
				t.Fatalf("legion state %v = %d, stdout %q, stderr %q; want 0 and the state of %s, read with its own legion.yaml's bearer",
					tc.args, code, out.String(), errb.String(), tc.project)
			}
		})
	}
}

// `legion project save-workspaces` reads the daemon's state as `legion state` does, with the
// operator's bearer: --operator-token-file's, or else the operator_token_file of the legion.yaml it
// reads. The stand-in daemon (saveFixture's) serves a project that is not paused only to that
// bearer, so a run that read the state stops at the not-paused refusal, before any pod; one that
// presented no bearer stops at the daemon's 403.
func TestProjectSaveWorkspacesReadsTheStateWithTheOperatorBearer(t *testing.T) {
	// Not parallel: it unsets an environment variable of the whole process; it changes the whole process's working directory.
	t.Setenv("LEGION_DAEMON_URL", "")
	os.Unsetenv("LEGION_DAEMON_URL")
	daemon, err := url.Parse(newSaveFixture(t).daemon(false))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	config := stateLegionYAML(t, dir, daemon.Port(), saveBearer)
	tokenFile := filepath.Join(dir, "operator-token")
	t.Chdir(t.TempDir())

	const notPaused, refused = "project WIDGETS is not paused", "/legion/v1/state answered 403: "
	for _, tc := range []struct {
		name, says string
		args       []string
	}{
		{name: "--operator-token-file", args: []string{"--port", daemon.Port(), "--operator-token-file", tokenFile}, says: notPaused},
		{name: "the operator_token_file of --config", args: []string{"--config", config}, says: notPaused},
		{name: "--port alone presents no bearer", args: []string{"--port", daemon.Port()}, says: refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			args := append([]string{"legion", "project", "save-workspaces", "--work-dir", t.TempDir()}, tc.args...)
			code := run(context.Background(), args, &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), tc.says) {
				t.Fatalf("legion project save-workspaces %v = %d, stderr %q; want 1 and %q", tc.args, code, errb.String(), tc.says)
			}
			if strings.Contains(errb.String(), saveBearer) {
				t.Fatalf("the run's stderr %q prints the bearer", errb.String())
			}
		})
	}
}

// Given both --config and --operator-token-file, a state read presents the flag's bearer, not the
// operator_token_file of the legion.yaml (connectStateReader). Each stand-in daemon admits only the
// flag's bearer, and the legion.yaml names it with an operator_token_file holding another, so a
// command that let the legion.yaml's file win would be refused 403.
func TestTheOperatorTokenFileFlagWinsOverTheLegionYAMLs(t *testing.T) {
	// Not parallel: it unsets an environment variable of the whole process; it changes the whole process's working directory.
	t.Setenv("LEGION_DAEMON_URL", "")
	os.Unsetenv("LEGION_DAEMON_URL")
	const flagBearer, configBearer = "bearer-of-the-flag", "bearer-of-the-legion-yaml"
	flagFile := writePrivate(t, t.TempDir(), "flag-token", flagBearer+"\n")
	stateConfig := stateLegionYAML(t, t.TempDir(), serverPort(bearerCheckingDaemon(t, "FLAG", flagBearer)), configBearer)

	saveDaemon, err := url.Parse(newSaveFixture(t).daemon(false))
	if err != nil {
		t.Fatal(err)
	}
	saveConfig := stateLegionYAML(t, t.TempDir(), saveDaemon.Port(), configBearer)
	saveFlagFile := writePrivate(t, t.TempDir(), "flag-token", saveBearer+"\n")
	t.Chdir(t.TempDir())

	t.Run("legion state", func(t *testing.T) {
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"legion", "state", "--config", stateConfig, "--operator-token-file", flagFile}, &out, &errb)
		if code != 0 || !strings.HasPrefix(out.String(), "legion FLAG on ") {
			t.Fatalf("legion state = %d, stdout %q, stderr %q; want 0 and the state read with the flag's bearer", code, out.String(), errb.String())
		}
	})
	t.Run("legion project save-workspaces", func(t *testing.T) {
		var out, errb bytes.Buffer
		args := []string{"legion", "project", "save-workspaces", "--work-dir", t.TempDir(), "--config", saveConfig, "--operator-token-file", saveFlagFile}
		code := run(context.Background(), args, &out, &errb)
		if code != 1 || !strings.Contains(errb.String(), "project WIDGETS is not paused") {
			t.Fatalf("legion project save-workspaces = %d, stderr %q; want 1 and the not-paused refusal of a state read with the flag's bearer", code, errb.String())
		}
	})
}

// refusingDaemon is a daemon that answers every request with the state read's 403, each request
// recorded (serveRecorded), so a test can tell no request from a request that presented no bearer.
func refusingDaemon(t *testing.T) *recordingDaemon {
	t.Helper()
	return serveRecorded(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"Invalid state read credential"}`))
	}))
}

// A state read fails closed, for `legion state` and `legion project save-workspaces` alike
// (connectStateReader). A legion.yaml whose operator_token_file cannot be read stops the command
// before any request, rather than reading with no bearer. A daemon found through LEGION_DAEMON_URL
// or --port is read with no bearer, though ./legion.yaml names one: that file did not name the
// daemon. A refused --operator-token-file (one its group can read) stops the command before any
// request, rather than falling back to the legion.yaml's bearer. No row prints a bearer.
func TestAStateReadFailsClosed(t *testing.T) {
	// Not parallel: it sets and unsets an environment variable of the whole process; it changes the whole process's working directory.
	const configBearer, flagBearer = "bearer-of-the-legion-yaml-1c9e", "bearer-of-the-refused-flag-file-7d2a"
	for _, command := range []struct {
		name string
		args func(t *testing.T) []string
	}{
		{name: "legion state", args: func(*testing.T) []string { return []string{"legion", "state"} }},
		{name: "legion project save-workspaces", args: func(t *testing.T) []string {
			return []string{"legion", "project", "save-workspaces", "--work-dir", t.TempDir()}
		}},
	} {
		t.Run(command.name, func(t *testing.T) {
			t.Run("the legion.yaml's operator_token_file cannot be read", func(t *testing.T) {
				t.Setenv("LEGION_DAEMON_URL", "")
				os.Unsetenv("LEGION_DAEMON_URL")
				t.Chdir(t.TempDir())
				daemon := refusingDaemon(t)
				dir := t.TempDir()
				config := stateLegionYAML(t, dir, strconv.Itoa(daemon.port), configBearer)
				if err := os.Remove(filepath.Join(dir, "operator-token")); err != nil {
					t.Fatal(err)
				}
				var out, errb bytes.Buffer
				code := run(context.Background(), append(command.args(t), "--config", config), &out, &errb)
				if got := daemon.requests(); code != 1 || len(got) != 0 || !strings.Contains(errb.String(), "operator_token_file") {
					t.Fatalf("%s = %d, stderr %q, %d requests reached the daemon; want 1, a refusal naming operator_token_file, and no request", command.name, code, errb.String(), len(got))
				}
			})

			for _, found := range []struct {
				name string
				pane bool
			}{{name: "a daemon LEGION_DAEMON_URL names", pane: true}, {name: "a daemon --port names"}} {
				t.Run(found.name+" is read with no bearer, though ./legion.yaml names one", func(t *testing.T) {
					daemon, decoy := refusingDaemon(t), refusingDaemon(t)
					cwd := t.TempDir()
					stateLegionYAML(t, cwd, strconv.Itoa(decoy.port), configBearer)
					t.Chdir(cwd)
					args := command.args(t)
					if found.pane {
						t.Setenv("LEGION_DAEMON_URL", daemon.url)
					} else {
						t.Setenv("LEGION_DAEMON_URL", "")
						os.Unsetenv("LEGION_DAEMON_URL")
						args = append(args, "--port", strconv.Itoa(daemon.port))
					}
					var out, errb bytes.Buffer
					code := run(context.Background(), args, &out, &errb)
					got := daemon.requests()
					if code != 1 || len(got) == 0 || len(decoy.requests()) != 0 {
						t.Fatalf("%s = %d, stderr %q, %d requests reached the daemon and %d ./legion.yaml's; want 1, and a read of the named daemon alone", command.name, code, errb.String(), len(got), len(decoy.requests()))
					}
					for _, request := range got {
						if request.authorization != "" {
							t.Fatalf("%s presented Authorization %q to a daemon ./legion.yaml did not name; want none", command.name, request.authorization)
						}
					}
					if strings.Contains(errb.String(), configBearer) {
						t.Fatalf("%s printed the bearer: %q", command.name, errb.String())
					}
				})
			}

			t.Run("a refused --operator-token-file does not fall back to the legion.yaml's bearer", func(t *testing.T) {
				t.Setenv("LEGION_DAEMON_URL", "")
				os.Unsetenv("LEGION_DAEMON_URL")
				t.Chdir(t.TempDir())
				daemon := refusingDaemon(t)
				config := stateLegionYAML(t, t.TempDir(), strconv.Itoa(daemon.port), configBearer)
				flagFile := filepath.Join(t.TempDir(), "flag-token")
				if err := os.WriteFile(flagFile, []byte(flagBearer+"\n"), 0o640); err != nil {
					t.Fatal(err)
				}
				var out, errb bytes.Buffer
				code := run(context.Background(), append(command.args(t), "--config", config, "--operator-token-file", flagFile), &out, &errb)
				if got := daemon.requests(); code != 1 || len(got) != 0 || !strings.Contains(errb.String(), "--operator-token-file") {
					t.Fatalf("%s = %d, stderr %q, %d requests reached the daemon; want 1, a refusal naming --operator-token-file, and no request", command.name, code, errb.String(), len(got))
				}
				if strings.Contains(errb.String(), flagBearer) || strings.Contains(errb.String(), configBearer) {
					t.Fatalf("%s printed a bearer: %q", command.name, errb.String())
				}
			})
		})
	}
}
