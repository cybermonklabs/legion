package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hosttrust"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolusers"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

func init() {
	localSocket = socketForm{
		usage:    "; or, as the host's service, on unix:" + hostSocket + ", which names each connection by its peer",
		endpoint: hostSocketListen,
		serve:    listenHostSocket,
	}
}

// hostExecutorBinaries names the helper and the reaper the host service runs: the versioned ones
// setup-host installed where only root may write (D30). A --toolwrap or --toolreap of the caller's
// own choice is refused, since the service would then run a program a user could replace. So is
// --trust-read-only-unmapped: that opt-in is for a sandboxed test, and the service's reapers trust
// only what root owns.
func hostExecutorBinaries(toolwrapFlag, toolreapFlag string, trustReadOnlyUnmapped bool) (helper, reaper string, err error) {
	switch {
	case toolwrapFlag != "":
		return "", "", fmt.Errorf("--toolwrap is refused on a host: the service runs the helper setup-host installed at %s", toolwrap.HostHelperPath())
	case toolreapFlag != "":
		return "", "", fmt.Errorf("--toolreap is refused on a host: the service runs the reaper setup-host installed at %s", toolwrap.HostReaperPath())
	case trustReadOnlyUnmapped:
		return "", "", errors.New("--trust-read-only-unmapped is refused on a host: the service's reapers trust only what root owns")
	}
	return toolwrap.HostHelperPath(), toolwrap.HostReaperPath(), nil
}

// hostGateway is what the host's service tells its gateway about the local socket's peers.
type hostGateway struct {
	toolUsers  map[string]bool
	peers      map[uint32]gateway.PeerUser
	cgroupRoot string
}

// loadHostGateway reads the host's tool users and their people from the configuration only root
// may write, resolves each user through the trusted name service, and takes this process's
// cgroup as the root of the service's delegated subtree. It runs before the service moves itself
// into its own leaf.
func loadHostGateway(ctx context.Context) (hostGateway, error) {
	if err := hosttrust.CheckTree(hostConfigDir, 0); err != nil {
		return hostGateway{}, fmt.Errorf("the host's configuration %s: %w; only root may write it", hostConfigDir, err)
	}
	users, err := toolusers.Load(ctx, hostToolUsersFile, uint32(os.Getuid()))
	if err != nil {
		return hostGateway{}, err
	}
	people, err := readPeerUsers(hostPeerUsersFile)
	if err != nil {
		return hostGateway{}, err
	}
	peers, err := hostPeerUsers(users, people)
	if err != nil {
		return hostGateway{}, err
	}
	if len(peers) == 0 {
		return hostGateway{}, fmt.Errorf("%s lists no user: run sudo legion-harness setup-host --allow <user>=<email>", hostToolUsersFile)
	}
	root, err := gateway.SelfCgroup()
	if err != nil {
		return hostGateway{}, err
	}
	names := make(map[string]bool, len(users))
	for name := range users {
		names[name] = true
	}
	return hostGateway{toolUsers: names, peers: peers, cgroupRoot: root}, nil
}

// hostSocketListen reads a --listen of unix:PATH, which only the host's service uses: on its one
// socket, with its configuration from the one directory root owns, and with no token callers.
func hostSocketListen(listen, configPath string, hasCallers bool) (string, bool, error) {
	socket, local := strings.CutPrefix(listen, "unix:")
	switch {
	case !local:
		return "", false, nil
	case hasCallers:
		return "", true, errors.New("--caller is for a loopback --listen: the local socket names each connection by its peer")
	case socket != hostSocket:
		return "", true, fmt.Errorf("--listen %s: the host's service listens only on unix:%s", listen, hostSocket)
	case configPath != hostConfigFile:
		return "", true, fmt.Errorf("--listen unix:%s: the host's service reads its configuration only from --config %s", hostSocket, hostConfigFile)
	}
	return socket, true, nil
}

// listenHostSocket serves the host's socket, mode 0666: the gateway, not the file mode, decides
// who may use it, so a person added later needs no new login (D30).
func listenHostSocket(ctx context.Context, g *gateway.Gateway, path string) error {
	if err := removeStaleSocket(path); err != nil {
		return err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer ln.Close()
	if err := os.Chmod(path, 0o666); err != nil {
		return fmt.Errorf("open %s to every user: %w", path, err)
	}
	return g.ServeUnix(ctx, ln)
}

// removeStaleSocket removes a socket a stopped service left at path, and refuses any other file.
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("inspect %s: %w", path, err)
	case info.Mode().Type() != fs.ModeSocket:
		return fmt.Errorf("%s is not a socket; remove it by hand if nothing needs it", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("replace the socket a stopped service left: %w", err)
	}
	return nil
}

// The host's fixed paths (D30). The service and the helper read configuration only from
// hostConfigDir, which root owns and only root may write.
const (
	hostConfigDir     = "/etc/legion/harness"
	hostConfigFile    = hostConfigDir + "/harness.yaml"
	hostToolUsersFile = hostConfigDir + "/tool-users.yaml"
	hostPeerUsersFile = hostConfigDir + "/peer-users.yaml"
	hostStateDir      = "/var/lib/legion-harness"
	hostSocketDir     = "/run/legion-harness"
	hostSocket        = hostSocketDir + "/acp.sock"
	hostServiceUser   = "legion-executor"
	hostUnitName      = "legion-harness.service"
	hostUnitPath      = "/etc/systemd/system/" + hostUnitName
)

// peerUsersFile is peer-users.yaml: for each tool user the helper may switch to (tool-users.yaml),
// the person whose authority that Unix account's connections to the local socket carry.
type peerUsersFile struct {
	People map[string]string `yaml:"people"`
}

// readPeerUsers reads peer-users.yaml, which must be a root-owned regular file that no one else
// may write, as the helper's tool-users.yaml must.
func readPeerUsers(path string) (map[string]string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open the peer users: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("read the peer users %s: %w", path, err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || stat.Uid != 0 || info.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("the peer users %s must be a regular file that root owns and only root may write", path)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read the peer users %s: %w", path, err)
	}
	people, err := parsePeerUsers(data)
	if err != nil {
		return nil, fmt.Errorf("the peer users %s: %w", path, err)
	}
	return people, nil
}

func parsePeerUsers(data []byte) (map[string]string, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var file peerUsersFile
	if err := dec.Decode(&file); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("more than one YAML document")
		}
		return nil, err
	}
	people := make(map[string]string, len(file.People))
	for name, person := range file.People {
		if !event.Person(person).CanAct() {
			return nil, fmt.Errorf("user %q maps to %q, which is not a lowercase email address", name, person)
		}
		people[name] = person
	}
	return people, nil
}

// hostPeerUsers joins the helper's resolved tool users with the service's person mapping into the
// gateway's peer table, keyed by the uid the name service gave each user. Every tool user needs a
// person, every mapped user must be a tool user, and no two users may share a uid or a person.
func hostPeerUsers(users map[string]toolusers.User, people map[string]string) (map[uint32]gateway.PeerUser, error) {
	peers := make(map[uint32]gateway.PeerUser, len(users))
	owners := make(map[string]string, len(users))
	for _, name := range slices.Sorted(maps.Keys(users)) {
		user := users[name]
		person, ok := people[name]
		if !ok {
			return nil, fmt.Errorf("tool user %q has no person in %s", name, hostPeerUsersFile)
		}
		if other, taken := peers[user.UID]; taken {
			return nil, fmt.Errorf("tool users %q and %q have the same uid %d", other.Name, name, user.UID)
		}
		if other, taken := owners[person]; taken {
			return nil, fmt.Errorf("tool users %q and %q both map to %s", other, name, person)
		}
		owners[person] = name
		peers[user.UID] = gateway.PeerUser{Name: name, Actor: event.Person(person)}
	}
	for _, name := range slices.Sorted(maps.Keys(people)) {
		if _, listed := users[name]; !listed {
			return nil, fmt.Errorf("%s maps user %q, which %s does not list", hostPeerUsersFile, name, hostToolUsersFile)
		}
	}
	return peers, nil
}
