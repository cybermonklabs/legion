package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"syscall"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolusers"
)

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
