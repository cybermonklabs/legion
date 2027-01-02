package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolusers"
)

func TestTheHostServiceRunsOnlyTheInstalledBinaries(t *testing.T) {
	t.Parallel()
	helper, reaper, err := hostExecutorBinaries("", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if helper != "/usr/local/libexec/legion/legion-toolwrap-p1" || reaper != "/usr/local/libexec/legion/legion-toolreap-p1" {
		t.Fatalf("host binaries = %q, %q; want the versioned ones setup-host installs", helper, reaper)
	}
	if _, _, err := hostExecutorBinaries("/home/alice/legion-toolwrap", "", false); err == nil || !strings.Contains(err.Error(), "--toolwrap is refused on a host") {
		t.Fatalf("a --toolwrap of the caller's choice = %v; want the refusal", err)
	}
	if _, _, err := hostExecutorBinaries("", "/home/alice/legion-toolreap", false); err == nil || !strings.Contains(err.Error(), "--toolreap is refused on a host") {
		t.Fatalf("a --toolreap of the caller's choice = %v; want the refusal", err)
	}
	// The opt-in that lets a sandboxed test's reapers launch beneath directories an unmapped id
	// owns is never the host service's: there every directory on the way to a tool is root's.
	if _, _, err := hostExecutorBinaries("", "", true); err == nil || !strings.Contains(err.Error(), "--trust-read-only-unmapped is refused on a host") {
		t.Fatalf("--trust-read-only-unmapped on a host = %v; want the refusal", err)
	}
}

func TestHostPeerUsersJoinTheToolUsersAndTheirPeople(t *testing.T) {
	t.Parallel()
	users := map[string]toolusers.User{"alice": {Name: "alice", UID: 3000}, "bob": {Name: "bob", UID: 3001}}
	people := map[string]string{"alice": "alice@example.com", "bob": "bob@example.com"}
	peers, err := hostPeerUsers(users, people)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uint32]gateway.PeerUser{
		3000: {Name: "alice", Actor: event.Person("alice@example.com")},
		3001: {Name: "bob", Actor: event.Person("bob@example.com")},
	}
	if len(peers) != len(want) || peers[3000] != want[3000] || peers[3001] != want[3001] {
		t.Fatalf("peers = %+v, want %+v", peers, want)
	}
	for name, tc := range map[string]struct {
		users  map[string]toolusers.User
		people map[string]string
		want   string
	}{
		"a tool user with no person": {users, map[string]string{"alice": "alice@example.com"}, `"bob" has no person`},
		"a person for an unlisted user": {
			map[string]toolusers.User{"alice": users["alice"]},
			people, `"bob"`,
		},
		"two users on one uid": {
			map[string]toolusers.User{"alice": users["alice"], "bob": {Name: "bob", UID: 3000}},
			people, "same uid 3000",
		},
		"two users for one person": {users, map[string]string{"alice": "alice@example.com", "bob": "alice@example.com"}, "both map to alice@example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := hostPeerUsers(tc.users, tc.people); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("hostPeerUsers = %v; want an error naming %s", err, tc.want)
			}
		})
	}
}

func TestPeerUsersFileNeedsPeopleOnly(t *testing.T) {
	t.Parallel()
	people, err := parsePeerUsers([]byte("people:\n  alice: alice@example.com\n"))
	if err != nil || len(people) != 1 || people["alice"] != "alice@example.com" {
		t.Fatalf("people = %v, %v", people, err)
	}
	for name, text := range map[string]string{
		"an unknown key":        "people: {}\nusers: [alice]\n",
		"not an email":          "people:\n  alice: Alice\n",
		"an uppercase email":    "people:\n  alice: Alice@example.com\n",
		"a second document":     "people: {}\n---\npeople: {}\n",
		"a session for a user":  "people:\n  alice: session:0198c0de-0000-7000-8000-000000000000\n",
		"a service for a user":  "people:\n  alice: service:daemon\n",
		"a list instead of map": "people: [alice]\n",
	} {
		t.Run(name, func(t *testing.T) {
			if people, err := parsePeerUsers([]byte(text)); err == nil {
				t.Fatalf("%s was accepted: %v", name, people)
			}
		})
	}
}

// A peer-users file the service would read from a user's reach is refused: here the test's own
// user owns it, as a person who could rewrite it would.
func TestPeerUsersFileMustBeRoots(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("root owns every file it writes")
	}
	path := filepath.Join(t.TempDir(), "peer-users.yaml")
	if err := os.WriteFile(path, []byte("people:\n  alice: alice@example.com\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := readPeerUsers(path); err == nil || !strings.Contains(err.Error(), "root owns") {
		t.Fatalf("a file the user owns was read: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link.yaml")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readPeerUsers(link); err == nil {
		t.Fatal("a symbolic link was followed")
	}
}

func TestTheHostSocketIsOnlyTheServices(t *testing.T) {
	t.Parallel()
	if socket, local, err := hostSocketListen("unix:"+hostSocket, hostConfigFile, false); err != nil || !local || socket != hostSocket {
		t.Fatalf("the service's own listen = %q, %v, %v", socket, local, err)
	}
	if _, local, err := hostSocketListen("127.0.0.1:0", "", true); err != nil || local {
		t.Fatalf("a loopback listen = %v, %v; want it left to the token rules", local, err)
	}
	for name, tc := range map[string]struct {
		listen, config string
		callers        bool
		want           string
	}{
		"another socket":          {"unix:/tmp/acp.sock", hostConfigFile, false, "listens only on unix:" + hostSocket},
		"a configuration of mine": {"unix:" + hostSocket, "/home/alice/harness.yaml", false, "only from --config " + hostConfigFile},
		"no configuration":        {"unix:" + hostSocket, "", false, "only from --config " + hostConfigFile},
		"token callers":           {"unix:" + hostSocket, hostConfigFile, true, "--caller is for a loopback --listen"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, local, err := hostSocketListen(tc.listen, tc.config, tc.callers); !local || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("hostSocketListen = %v, %v; want a refusal naming %s", local, err, tc.want)
			}
		})
	}
}

func TestAStaleSocketIsReplacedAndNothingElse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "acp.sock")
	if err := removeStaleSocket(path); err != nil {
		t.Fatalf("no socket yet: %v", err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	_ = ln.Close()
	if err := removeStaleSocket(path); err != nil {
		t.Fatalf("a stale socket was kept: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("the stale socket is still there: %v", err)
	}
	if err := os.WriteFile(path, []byte("someone's file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeStaleSocket(path); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("a regular file at the socket's path = %v; want a refusal", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "someone's file" {
		t.Fatalf("the file was touched: %q, %v", data, err)
	}
}
