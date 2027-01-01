package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolusers"
)

//go:embed legion-harness.service
var hostUnitTemplate string

// hostSystem is what setup-host asks of the machine beyond its files.
type hostSystem interface {
	Euid() int
	Account(ctx context.Context, name string) (toolusers.User, bool, error)
	AddServiceUser(ctx context.Context, name, home string) error
	Owner(path string) (uid, gid uint32, err error)
	Chown(path string, uid, gid uint32) error
	TrustedExecutable(path string) error
	Capabilities(path string) (string, error)
	SetCapabilities(path, caps string) error
	LoadToolUsers(ctx context.Context, path string, executorUID uint32) (map[string]toolusers.User, error)
	Systemctl(ctx context.Context, args ...string) error
}

type setupHostFlags struct {
	allow       []string
	credentials []string
	replace     []string
}

// hostSetup makes the host's users, directories, configuration and service (D30). Every path it
// names is under root, which is / except in tests.
type hostSetup struct {
	root    string
	sys     hostSystem
	out     io.Writer
	exe     string
	helper  hostBinary
	reaper  hostBinary
	changed bool
}

// hostBinary is a program setup-host installs from beside legion-harness, with the file
// capabilities it must carry ("" for none).
type hostBinary struct {
	source, path, caps string
}

const helperCapabilities = "cap_setgid,cap_setuid=ep"

var credentialName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

const hostTasksPerUser = 1024

func (s *hostSetup) run(ctx context.Context, flags setupHostFlags) error {
	if s.sys.Euid() != 0 {
		return errors.New("setup-host changes the host's users, files and services: run it as root, with sudo legion-harness setup-host")
	}
	allow, err := parseAllow(flags.allow)
	if err != nil {
		return err
	}
	credentials, err := parseCredentials(flags.credentials)
	if err != nil {
		return err
	}
	for _, name := range flags.replace {
		if _, ok := credentials[name]; !ok {
			return fmt.Errorf("--replace %s names no --credential", name)
		}
	}
	if err := s.sys.TrustedExecutable(s.exe); err != nil {
		return fmt.Errorf("the service would run %s: %w; install legion-harness where only root may write", s.exe, err)
	}
	executor, err := s.serviceUser(ctx)
	if err != nil {
		return err
	}
	for _, dir := range []struct {
		path     string
		mode     fs.FileMode
		uid, gid uint32
	}{
		{hostStateDir, 0o700, executor.UID, executor.GID},
		{hostStateDir + "/records", 0o700, executor.UID, executor.GID},
		{hostStateDir + "/output", 0o700, executor.UID, executor.GID},
		{filepath.Dir(hostConfigDir), 0o755, 0, 0},
		{hostConfigDir, 0o750, 0, executor.GID},
	} {
		if err := s.ensureDir(dir.path, dir.mode, dir.uid, dir.gid); err != nil {
			return err
		}
	}
	users, err := s.allowUsers(ctx, allow, executor)
	if err != nil {
		return err
	}
	if err := s.copyCredentials(credentials, flags.replace, executor.GID); err != nil {
		return err
	}
	if err := s.writeConfig(executor.GID); err != nil {
		return err
	}
	if err := s.installBinaries(executor.GID); err != nil {
		return err
	}
	return s.installUnit(ctx, len(users))
}

func parseAllow(entries []string) (map[string]string, error) {
	allow := map[string]string{}
	for _, entry := range entries {
		for _, item := range strings.Split(entry, ",") {
			user, person, ok := strings.Cut(item, "=")
			switch {
			case !ok || user == "" || strings.ContainsAny(user, ":/\x00\r\n \t"):
				return nil, fmt.Errorf("--allow %q must be <user>=<person's email>", item)
			case user == "root" || user == hostServiceUser:
				return nil, fmt.Errorf("--allow %s: tools never run as %s", item, user)
			case !event.Person(person).CanAct():
				return nil, fmt.Errorf("--allow %s: %q is not a lowercase email address", item, person)
			}
			if other, seen := allow[user]; seen && other != person {
				return nil, fmt.Errorf("--allow names %s for both %s and %s", user, other, person)
			}
			allow[user] = person
		}
	}
	return allow, nil
}

func parseCredentials(entries []string) (map[string]string, error) {
	credentials := map[string]string{}
	for _, entry := range entries {
		name, source, ok := strings.Cut(entry, "=")
		if !ok || source == "" || !credentialName.MatchString(name) {
			return nil, fmt.Errorf("--credential %q must be <name>=<file>, with a name of lowercase letters, digits, dots, dashes and underscores", entry)
		}
		switch hostConfigDir + "/" + name {
		case hostConfigFile, hostToolUsersFile, hostPeerUsersFile:
			return nil, fmt.Errorf("--credential %s would replace the harness's own %s", name, name)
		}
		if _, seen := credentials[name]; seen {
			return nil, fmt.Errorf("--credential names %s twice", name)
		}
		credentials[name] = source
	}
	return credentials, nil
}

func (s *hostSetup) path(p string) string { return filepath.Join(s.root, p) }

func (s *hostSetup) report(format string, args ...any) { fmt.Fprintf(s.out, format+"\n", args...) }

func (s *hostSetup) serviceUser(ctx context.Context) (toolusers.User, error) {
	user, found, err := s.sys.Account(ctx, hostServiceUser)
	if err != nil {
		return toolusers.User{}, fmt.Errorf("look up %s: %w", hostServiceUser, err)
	}
	if found {
		s.report("in place: user %s", hostServiceUser)
	} else {
		if err := s.sys.AddServiceUser(ctx, hostServiceUser, hostStateDir); err != nil {
			return toolusers.User{}, fmt.Errorf("create the user %s: %w", hostServiceUser, err)
		}
		if user, found, err = s.sys.Account(ctx, hostServiceUser); err != nil || !found {
			return toolusers.User{}, fmt.Errorf("look up %s after creating it: found %v, %v", hostServiceUser, found, err)
		}
		s.changed = true
		s.report("created: user %s", hostServiceUser)
	}
	if user.UID == 0 || user.GID == 0 {
		return toolusers.User{}, fmt.Errorf("%s has uid %d and gid %d; it must not be root", hostServiceUser, user.UID, user.GID)
	}
	return user, nil
}

func (s *hostSetup) ensureDir(p string, mode fs.FileMode, uid, gid uint32) error {
	full := s.path(p)
	info, err := os.Lstat(full)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.Mkdir(full, mode); err != nil {
			return fmt.Errorf("create %s: %w", p, err)
		}
		if err := s.own(full, mode, uid, gid); err != nil {
			return err
		}
		s.changed = true
		s.report("created: %s", p)
		return nil
	case err != nil:
		return fmt.Errorf("inspect %s: %w", p, err)
	case !info.IsDir():
		return fmt.Errorf("%s is not a directory", p)
	}
	updated, err := s.fixOwner(full, info.Mode().Perm(), mode, uid, gid)
	if err != nil {
		return err
	}
	if updated {
		s.report("updated: %s (owner %d:%d, mode %04o)", p, uid, gid, mode)
	} else {
		s.report("in place: %s", p)
	}
	return nil
}

func (s *hostSetup) own(full string, mode fs.FileMode, uid, gid uint32) error {
	if err := os.Chmod(full, mode); err != nil {
		return fmt.Errorf("set the mode of %s: %w", full, err)
	}
	if err := s.sys.Chown(full, uid, gid); err != nil {
		return fmt.Errorf("set the owner of %s: %w", full, err)
	}
	return nil
}

func (s *hostSetup) fixOwner(full string, have, mode fs.FileMode, uid, gid uint32) (bool, error) {
	haveUID, haveGID, err := s.sys.Owner(full)
	if err != nil {
		return false, fmt.Errorf("read the owner of %s: %w", full, err)
	}
	if have == mode && haveUID == uid && haveGID == gid {
		return false, nil
	}
	if err := s.own(full, mode, uid, gid); err != nil {
		return false, err
	}
	s.changed = true
	return true, nil
}

// writeFile puts data at p with the mode and owner, through a file beside it that check may read
// first; it changes nothing when p already holds data with that mode and owner.
func (s *hostSetup) writeFile(p string, data []byte, mode fs.FileMode, uid, gid uint32, check func(string) error) (string, error) {
	full := s.path(p)
	old, err := os.ReadFile(full)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read %s: %w", p, err)
	}
	if err == nil && bytes.Equal(old, data) {
		info, err := os.Lstat(full)
		if err != nil {
			return "", fmt.Errorf("inspect %s: %w", p, err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%s is not a regular file", p)
		}
		updated, err := s.fixOwner(full, info.Mode().Perm(), mode, uid, gid)
		if err != nil || !updated {
			return "in place", err
		}
		return "updated", nil
	}
	state := "created"
	if old != nil {
		state = "updated"
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), "."+filepath.Base(full)+".")
	if err != nil {
		return "", fmt.Errorf("write %s: %w", p, err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write %s: %w", p, err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("write %s: %w", p, err)
	}
	if err := s.own(tmp.Name(), mode, uid, gid); err != nil {
		return "", err
	}
	if check != nil {
		if err := check(tmp.Name()); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp.Name(), full); err != nil {
		return "", fmt.Errorf("write %s: %w", p, err)
	}
	s.changed = true
	return state, nil
}

type toolUsersList struct {
	Users []string `yaml:"users"`
}

// allowUsers adds each --allow user to the helper's tool-users.yaml and its person to the
// service's peer-users.yaml. A user's person never changes here; nor does a user leave.
func (s *hostSetup) allowUsers(ctx context.Context, allow map[string]string, executor toolusers.User) (map[string]toolusers.User, error) {
	var listed toolUsersList
	if err := readYAML(s.path(hostToolUsersFile), &listed); err != nil {
		return nil, err
	}
	people := map[string]string{}
	if data, err := os.ReadFile(s.path(hostPeerUsersFile)); err == nil {
		if people, err = parsePeerUsers(data); err != nil {
			return nil, fmt.Errorf("%s: %w", hostPeerUsersFile, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", hostPeerUsersFile, err)
	}
	names := map[string]bool{}
	for _, name := range listed.Users {
		names[name] = true
	}
	for _, user := range slices.Sorted(maps.Keys(allow)) {
		if person, mapped := people[user]; mapped && person != allow[user] {
			return nil, fmt.Errorf("--allow %s=%s: %s already gives %s the authority of %s; edit it by hand to change that", user, allow[user], hostPeerUsersFile, user, person)
		}
		names[user] = true
		people[user] = allow[user]
	}
	if len(names) == 0 {
		return nil, errors.New("no user may run tools yet: name one with --allow <user>=<person's email>")
	}
	toolData, err := yaml.Marshal(toolUsersList{Users: slices.Sorted(maps.Keys(names))})
	if err != nil {
		return nil, err
	}
	peerData, err := yaml.Marshal(peerUsersFile{People: people})
	if err != nil {
		return nil, err
	}
	var users map[string]toolusers.User
	check := func(tmp string) error {
		resolved, err := s.sys.LoadToolUsers(ctx, tmp, executor.UID)
		if err != nil {
			return err
		}
		if _, err := hostPeerUsers(resolved, people); err != nil {
			return err
		}
		users = resolved
		return nil
	}
	state, err := s.writeFile(hostToolUsersFile, toolData, 0o640, 0, executor.GID, check)
	if err != nil {
		return nil, err
	}
	s.report("%s: %s (%s)", state, hostToolUsersFile, strings.Join(slices.Sorted(maps.Keys(names)), ", "))
	if users == nil {
		if err := check(s.path(hostToolUsersFile)); err != nil {
			return nil, err
		}
	}
	state, err = s.writeFile(hostPeerUsersFile, peerData, 0o640, 0, executor.GID, nil)
	if err != nil {
		return nil, err
	}
	s.report("%s: %s", state, hostPeerUsersFile)
	return users, nil
}

func readYAML(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

// copyCredentials copies each --credential file into the configuration directory. It never moves
// or removes the original, and it overwrites a different file only when --replace names it.
func (s *hostSetup) copyCredentials(credentials map[string]string, replace []string, gid uint32) error {
	for _, name := range slices.Sorted(maps.Keys(credentials)) {
		data, err := os.ReadFile(credentials[name])
		if err != nil {
			return fmt.Errorf("--credential %s: %w", name, err)
		}
		target := hostConfigDir + "/" + name
		old, err := os.ReadFile(s.path(target))
		if err == nil && !bytes.Equal(old, data) && !slices.Contains(replace, name) {
			return fmt.Errorf("%s already holds another %s: keep it, or pass --replace %s to overwrite it", target, name, name)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("read %s: %w", target, err)
		}
		state, err := s.writeFile(target, data, 0o640, 0, gid, nil)
		if err != nil {
			return err
		}
		s.report("%s: %s (from %s)", state, target, credentials[name])
	}
	return nil
}

// writeConfig writes the service's harness.yaml once. A later run leaves it as root edited it.
func (s *hostSetup) writeConfig(gid uint32) error {
	if _, err := os.Lstat(s.path(hostConfigFile)); err == nil {
		s.report("in place: %s", hostConfigFile)
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect %s: %w", hostConfigFile, err)
	}
	config := map[string]any{"record_dir": hostStateDir + "/records", "output_dir": hostStateDir + "/output"}
	if _, err := os.Lstat(s.path(hostConfigDir + "/db")); err == nil {
		config["postgres_dsn_file"] = hostConfigDir + "/db"
	}
	data, err := yaml.Marshal(map[string]any{"harness": config})
	if err != nil {
		return err
	}
	state, err := s.writeFile(hostConfigFile, data, 0o640, 0, gid, nil)
	if err != nil {
		return err
	}
	s.report("%s: %s", state, hostConfigFile)
	return nil
}

// installBinaries copies the helper and the reaper from beside legion-harness to their versioned
// paths. A new file has no capabilities, and chown clears them, so they are set after the write.
func (s *hostSetup) installBinaries(gid uint32) error {
	dir := filepath.Dir(s.helper.path)
	if err := os.MkdirAll(s.path(filepath.Dir(dir)), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(dir), err)
	}
	if err := s.ensureDir(dir, 0o755, 0, 0); err != nil {
		return err
	}
	for _, b := range []struct {
		hostBinary
		mode fs.FileMode
		gid  uint32
	}{{s.helper, 0o750, gid}, {s.reaper, 0o755, 0}} {
		if err := s.sys.TrustedExecutable(b.source); err != nil {
			return fmt.Errorf("setup-host would install %s: %w", b.source, err)
		}
		data, err := os.ReadFile(b.source)
		if err != nil {
			return fmt.Errorf("read %s: %w", b.source, err)
		}
		state, err := s.writeFile(b.path, data, b.mode, 0, b.gid, nil)
		if err != nil {
			return err
		}
		full := s.path(b.path)
		have, err := s.sys.Capabilities(full)
		if err != nil {
			return fmt.Errorf("read the capabilities of %s: %w", b.path, err)
		}
		if have != b.caps {
			if err := s.sys.SetCapabilities(full, b.caps); err != nil {
				return fmt.Errorf("set the capabilities of %s: %w", b.path, err)
			}
			s.changed = true
			if state == "in place" {
				state = "updated"
			}
		}
		s.report("%s: %s", state, b.path)
	}
	return nil
}

func (s *hostSetup) installUnit(ctx context.Context, users int) error {
	unit, err := renderHostUnit(s.exe, users)
	if err != nil {
		return err
	}
	state, err := s.writeFile(hostUnitPath, unit, 0o644, 0, 0, nil)
	if err != nil {
		return err
	}
	s.report("%s: %s", state, hostUnitPath)
	if state != "in place" {
		if err := s.sys.Systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
	}
	if err := s.sys.Systemctl(ctx, "enable", hostUnitName); err != nil {
		return err
	}
	if s.changed {
		if err := s.sys.Systemctl(ctx, "restart", hostUnitName); err != nil {
			return err
		}
		s.report("restarted: %s", hostUnitName)
		return nil
	}
	if err := s.sys.Systemctl(ctx, "start", hostUnitName); err != nil {
		return err
	}
	s.report("in place: %s is enabled and running", hostUnitName)
	return nil
}

func renderHostUnit(exe string, users int) ([]byte, error) {
	tmpl, err := template.New(hostUnitName).Option("missingkey=error").Parse(hostUnitTemplate)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	err = tmpl.Execute(&b, map[string]any{
		"User": hostServiceUser, "Executable": exe, "Config": hostConfigFile, "Socket": hostSocket,
		"RuntimeDirectory": filepath.Base(hostSocketDir), "TasksMax": hostTasksPerUser * users,
	})
	return b.Bytes(), err
}
