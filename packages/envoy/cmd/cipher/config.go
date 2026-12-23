package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipherclient"
)

// clientConfigKeys are the settings the file takes. The machine identity's own settings are
// among them because `agent-secrets login`, and a sign-in's renewal, present the machine as the
// actor: without them a sign-in made in a shell could not renew in a unit.
var clientConfigKeys = []string{
	cipherclient.BrokerURLVar,
	cipherclient.SignInIssuerVar,
	cipherclient.SignInClientIDVar,
	cipherclient.SignInClientSecretFileVar,
	cipherclient.IdentityVar,
	cipherclient.MachineTokenFileVar,
	cipherclient.MachineAudienceVar,
	cipherclient.PoolAudienceVar,
	cipherclient.PoolAccountVar,
}

// clientConfig is what loadClientConfig read from the file, nil before it ran or where there is
// no file.
var clientConfig map[string]string

// passwdHome is the home directory the password database gives this process's user (os/user), ""
// where it gives none. A test replaces it.
var passwdHome = func() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.HomeDir
}

// homeGetenv is os.Getenv, except that HOME, where the environment gives none, is passwdHome.
// systemd starts a system unit that names no User= with no HOME, and the client's own files —
// this settings file, the sign-ins, the machine cache, the helper's unit — are still its user's:
// without this a root unit read no settings file and kept no machine session, so it traded and
// enrolled on every command, and read the sign-ins relative to its working directory.
func homeGetenv(name string) string {
	value := os.Getenv(name)
	if value == "" && name == "HOME" {
		return passwdHome()
	}
	return value
}

// clientConfigPath is $HOME/.config/agent-secrets/config (homeGetenv), or "" where neither the
// environment nor the password database gives a home.
func clientConfigPath() string {
	home := homeGetenv("HOME")
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "agent-secrets", "config")
}

// loadClientConfig reads the file into clientConfig, once per command (run). A file that is not
// there is no settings and no error; one that cannot be read, that is not a regular file, that
// another user than this one or root owns, that its group or others can write, or that holds a
// line the format does not take, is an error naming the file and the line. The file names the
// broker this machine proves its identity to, so it is held as OpenSSH holds a user's own
// configuration: whoever but its user (and root, who can change any file) could change it could
// point the machine at a broker of their own. Owning the file covers its directory too: a file
// someone else put in its place is theirs. A line that sets AGENT_SECRETS_RENEW_TEST_SECOND, a
// test's setting that only the environment gives (renewModel), is refused naming the setting; any
// other key the file does not take is refused without naming the key.
func loadClientConfig() error {
	clientConfig = nil
	path := clientConfigPath()
	if path == "" {
		return nil
	}
	named, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the settings file %s: %w", path, err)
	}
	if !named.Mode().IsRegular() {
		return fmt.Errorf("the settings file %s is not a regular file (%s); nothing was read from it", path, named.Mode().Type())
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("read the settings file %s: %w", path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("read the settings file %s: %w", path, err)
	}
	if !os.SameFile(named, info) || !info.Mode().IsRegular() {
		return fmt.Errorf("the settings file %s changed while it was opened; nothing was read from it", path)
	}
	if uid, ok := fileOwner(info); ok && uid != os.Getuid() && uid != 0 {
		return fmt.Errorf("the settings file %s is owned by uid %d, not by this user (uid %d), and it names the broker this machine proves its identity to; nothing in it was read: make it yours, or remove it",
			path, uid, os.Getuid())
	}
	if mode := info.Mode().Perm(); mode&0o022 != 0 {
		return fmt.Errorf("the settings file %s can be written by its group or by others (mode %04o), and it names the broker this machine proves its identity to; nothing in it was read: run chmod go-w %s",
			path, mode, path)
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return fmt.Errorf("read the settings file %s: %w", path, err)
	}
	settings := map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; scanner.Scan(); n++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		switch {
		case !ok:
			return fmt.Errorf("%s line %d is not KEY=value", path, n)
		case key == renewTestSecondVar:
			return fmt.Errorf("%s line %d sets %s, which is for tests alone and never allowed in the settings file; remove it", path, n, renewTestSecondVar)
		case !slices.Contains(clientConfigKeys, key):
			return fmt.Errorf("%s line %d sets a key this file does not take (not printed); it takes %s", path, n, strings.Join(clientConfigKeys, ", "))
		}
		settings[key] = strings.TrimSpace(value)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read the settings file %s: %w", path, err)
	}
	clientConfig = settings
	return nil
}

// clientGetenv is a setting as this client reads it: the environment's value when it is set and
// not empty, else the settings file's, else "". It reads like os.Getenv, so it is the getenv the
// cipherclient readers of these settings are handed.
func clientGetenv(name string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return clientConfig[name]
}
