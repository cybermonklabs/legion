// Package singlenode is `envoy-infra single-node`, the first step of Envoy's one-machine setup
// (packages/envoy/deploy/compose/single-node.compose.yml).
package singlenode

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const usageText = `usage: envoy-infra single-node init --user <service>:<number> [--user ...] --passwd <file> --image-tag <tag> --stores-seed <dir> --login-keys <dir> --hub-logins <dir> [--directory <service>:<dir> ...]
  init makes the keys of the setup's hub, and the file that tells the hub who gets in. Run it before
  the hub starts, at each start of the setup: a later run keeps the keys.
  --user is the number that a service of the setup runs under. init makes nothing where --passwd, the
    machine's /etc/passwd, gives one of the numbers to a user of the machine. It sees no user that
    only a directory service knows.
  --image-tag is the release of the setup's listener. init refuses latest.
  --stores-seed gets stores.seed, the seed of the login with which the setup makes its hub's stores,
    mode 0600 and owned by the number of the service stores.
  --login-keys gets login.seed, issuer.seed and xkey.seed, the keys of the program that answers each
    sign-in at the hub, mode 0600 and owned by the number of the service login, and hub-keys, their
    public keys in the form of ENVOY_LOGIN_HUB_KEYS.
    Where one of these four seed files is there and holds no seed of its kind, init ends with an error
    and changes nothing.
  --hub-logins gets logins.conf, which the hub's settings file includes. With it the hub asks the
    service login about each sign-in, but for those of login itself and of stores, and it takes no
    connection without a credential. init writes the file again where its text differs from that.
  --directory is a directory that a service keeps its files in. init gives it to the service's
    number, mode 0755, and changes nothing that it holds.
  Exit codes: 0 done; 1 init refused the machine or the tag, or could not read or write a file; 2
    usage.
`

const (
	storesService = "stores"
	loginService  = "login"

	hubKeysFile = "hub-keys"
	loginsFile  = "logins.conf"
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
	keysDir := flags.String("login-keys", "", "")
	loginsDir := flags.String("hub-logins", "", "")
	var directories []directory
	flags.Func("directory", "", func(value string) error {
		service, path, _ := strings.Cut(value, ":")
		if service == "" || path == "" {
			return fmt.Errorf("%q is not <service>:<dir>", value)
		}
		directories = append(directories, directory{service, path})
		return nil
	})
	switch err := flags.Parse(args[1:]); {
	case errors.Is(err, flag.ErrHelp):
		_, _ = io.WriteString(stderr, usageText)
		return 0
	case err != nil:
		return usage(err.Error())
	case flags.NArg() > 0:
		return usage(fmt.Sprintf("unexpected argument %q", flags.Arg(0)))
	case *passwd == "" || *tag == "" || *seedDir == "" || *keysDir == "" || *loginsDir == "":
		return usage("--passwd, --image-tag, --stores-seed, --login-keys and --hub-logins are required")
	}
	for _, kept := range append([]directory{{storesService, *seedDir}, {loginService, *keysDir}}, directories...) {
		if services[kept.service] == 0 {
			return usage("--user names no number for " + kept.service)
		}
	}
	err := errors.Join(fixedRelease(*tag), services.free(*passwd))
	if err == nil {
		err = start(services, *seedDir, *keysDir, *loginsDir, directories, stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node init: %v\n", err)
		return 1
	}
	return 0
}

type directory struct{ service, path string }

func start(services users, seedDir, keysDir, loginsDir string, directories []directory, log io.Writer) error {
	stores, login := services[storesService], services[loginService]
	storesKey := keyFile{kind: userKey, path: filepath.Join(seedDir, "stores.seed"), user: stores}
	loginKey := keyFile{kind: userKey, path: filepath.Join(keysDir, "login.seed"), user: login}
	issuer := keyFile{kind: accountKey, path: filepath.Join(keysDir, "issuer.seed"), user: login}
	xkey := keyFile{kind: curveKey, path: filepath.Join(keysDir, "xkey.seed"), user: login}
	files := []*keyFile{&storesKey, &loginKey, &issuer, &xkey}
	for _, file := range files {
		if err := file.open(); err != nil {
			return err
		}
	}
	keys := hubKeys{login: loginKey.public, issuer: issuer.public, xkey: xkey.public, stores: storesKey.public}
	logins, err := keys.authorization()
	if err != nil {
		return err
	}
	for _, kept := range directories {
		if err := own(kept.path, services[kept.service], 0o755); err != nil {
			return err
		}
	}
	for _, file := range files {
		if err := file.save(log); err != nil {
			return err
		}
	}
	return errors.Join(
		replace(filepath.Join(keysDir, hubKeysFile), keys.text(), login, 0o600, log),
		replace(filepath.Join(loginsDir, loginsFile), logins, os.Geteuid(), 0o644, log),
	)
}

func replace(path, text string, user int, mode fs.FileMode, log io.Writer) error {
	kept, err := os.ReadFile(path)
	if err == nil && string(kept) == text {
		_, _ = fmt.Fprintf(log, "kept %s\n", path)
		return own(path, user, mode)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return write(path, []byte(text), user, mode, log)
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
