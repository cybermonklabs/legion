// Package singlenode is `envoy-infra single-node`, the first step of Envoy's one-machine setup
// (packages/envoy/deploy/compose/single-node.compose.yml).
package singlenode

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nats-io/nkeys"
)

const usageText = `usage: envoy-infra single-node init --user <service>:<number> [--user ...] --passwd <file> --image-tag <tag> --stores-seed <dir> --hub-logins <dir>
  init makes the login with which the setup makes its hub's stores. Run it before the hub starts, at
  each start of the setup: a later run keeps that login.
  --user is the number that a service of the setup runs under. init makes nothing where --passwd, the
    machine's /etc/passwd, gives one of the numbers to a user of the machine. It sees no user that
    only a directory service knows.
  --image-tag is the release of the setup's listener. init refuses latest.
  --stores-seed gets stores.seed, the seed of that login, mode 0600 and owned by the number of the
    service stores. Where the file is there and holds no seed of a user, init ends with an error and
    changes nothing.
  --hub-logins gets logins.conf, which the hub's settings file includes. It names two users: the
    login above by its public key, and the one that every connection with no credential gets. Both
    may do everything. init writes the file again where its text differs from that.
  Exit codes: 0 done; 1 init refused the machine or the tag, or could not read or write a file; 2
    usage.
`

const (
	storesService = "stores"

	seedFile   = "stores.seed"
	loginsFile = "logins.conf"
)

// Command runs `envoy-infra single-node` with args, the words after "single-node", and returns its
// exit code.
func Command(args []string, stdout, stderr io.Writer) int {
	usage := func(problem string) int {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node: %s\n%s", problem, usageText)
		return 2
	}
	if len(args) == 0 {
		return usage("name a command: init")
	}
	if args[0] == "-h" || args[0] == "-help" || args[0] == "--help" {
		_, _ = io.WriteString(stderr, usageText)
		return 0
	}
	if args[0] != "init" {
		return usage(fmt.Sprintf("unknown command %q", args[0]))
	}
	flags := flag.NewFlagSet("init", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	services := users{}
	flags.Func("user", "", services.add)
	passwd := flags.String("passwd", "", "")
	tag := flags.String("image-tag", "", "")
	seedDir := flags.String("stores-seed", "", "")
	loginsDir := flags.String("hub-logins", "", "")
	switch err := flags.Parse(args[1:]); {
	case errors.Is(err, flag.ErrHelp):
		_, _ = io.WriteString(stderr, usageText)
		return 0
	case err != nil:
		return usage(err.Error())
	case flags.NArg() > 0:
		return usage(fmt.Sprintf("unexpected argument %q", flags.Arg(0)))
	case *passwd == "" || *tag == "" || *seedDir == "" || *loginsDir == "":
		return usage("--passwd, --image-tag, --stores-seed and --hub-logins are required")
	case services[storesService] == 0:
		return usage("--user names no number for " + storesService)
	}
	err := errors.Join(fixedRelease(*tag), services.free(*passwd))
	if err == nil {
		err = start(services[storesService], *seedDir, *loginsDir, stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node init: %v\n", err)
		return 1
	}
	return 0
}

func start(user int, seedDir, loginsDir string, log io.Writer) error {
	public, err := storesLogin(seedDir, user, log)
	if err != nil {
		return err
	}
	logins := filepath.Join(loginsDir, loginsFile)
	content := []byte(hubLogins(public))
	kept, err := os.ReadFile(logins)
	if err == nil && bytes.Equal(kept, content) {
		_, _ = fmt.Fprintf(log, "kept %s\n", logins)
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return write(logins, content, os.Geteuid(), 0o644, log)
}

func hubLogins(public string) string {
	return `authorization {
  users: [
    { user: anyone }
    { nkey: ` + public + ` }
  ]
}
no_auth_user: anyone
`
}

func storesLogin(dir string, user int, log io.Writer) (string, error) {
	path := filepath.Join(dir, seedFile)
	seed, err := os.ReadFile(path)
	lacking := errors.Is(err, fs.ErrNotExist)
	if lacking {
		seed, err = newSeed()
	}
	if err != nil {
		return "", err
	}
	public, err := publicKey(seed)
	if err != nil {
		return "", fmt.Errorf("%s: %w; for a new login, delete it, run init again and restart the hub", path, err)
	}
	if err := own(dir, user, 0o700); err != nil {
		return "", err
	}
	if lacking {
		return public, write(path, seed, user, 0o600, log)
	}
	_, _ = fmt.Fprintf(log, "kept %s\n", path)
	return public, own(path, user, 0o600)
}

func newSeed() ([]byte, error) {
	pair, err := nkeys.CreateUser()
	if err != nil {
		return nil, fmt.Errorf("make a key: %w", err)
	}
	return pair.Seed()
}

func publicKey(seed []byte) (string, error) {
	seed = bytes.TrimSpace(seed)
	prefix, _, err := nkeys.DecodeSeed(seed)
	if err != nil || prefix != nkeys.PrefixByteUser {
		return "", errors.New("holds no seed of a user")
	}
	pair, err := nkeys.FromSeed(seed)
	if err != nil {
		return "", errors.New("holds no seed of a user")
	}
	return pair.PublicKey()
}

func own(path string, user int, mode fs.FileMode) error {
	if err := os.Chown(path, user, -1); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func write(path string, content []byte, user int, mode fs.FileMode, log io.Writer) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temporary.Name()) }()
	_, err = temporary.Write(content)
	if err == nil {
		err = own(temporary.Name(), user, mode)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if err = errors.Join(err, temporary.Close()); err != nil {
		return err
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(log, "wrote %s\n", path)
	return nil
}
