// Package singlenode is `envoy-infra single-node`, the two one-shot jobs of Envoy's one-machine
// setup (packages/envoy/deploy/compose/single-node.compose.yml) that need code, and the guard that
// starts the setup's Dispatch.
//
// `init`, the one container of the setup that runs as root, gives each of the setup's named
// volumes the setup's uid and mode 0700, since Docker makes a new volume owned by root. It writes
// each secret only where none is there: the auth callout's seeds, the seed of the hub's static user
// buckets (whose grant the topology service's does not widen to), the issuer's ES256 key and a
// password for each database user, each in the volume of the one service that reads it, mode
// 0600. A secret counts as there only where it parses, and each is written to a temporary file,
// synced, renamed and its directory synced, since a lost key or password does not come back. It
// renders the hub's configuration at each run (core.Authorization.ServerConfig, which
// `envoy-infra render nats-config` prints), so a later release's hub settings reach an installed
// machine. A run over what an earlier run wrote changes no byte.
//
// `database` (database.go) then makes the databases and the users and sets each password from its
// file, at each run.
//
// `dispatch-guard` (dispatch_guard.go) is the entrypoint of an installed Dispatch. Docker restarts
// that container after a reboot with no Compose and no host script, so the checks that every start
// needs run in the container: the settings, the mounts, the signing identity and the browser address
// that the installation records, the credentials, and the database's migrations against the image's.
// It starts Dispatch with DISPATCH_REQUIRE_KNOWN_SCHEMA=1, which keeps the last of them under the
// migration lock until Dispatch serves.
package singlenode

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/infra/buckets"
	"github.com/sjawhar/envoy/infra/core"
)

const usageText = `usage: envoy-infra single-node init --owner <uid>:<gid> --hub-config <dir> --callout-keys <dir>
           --buckets-seed <dir> --issuer-key <file> --superuser-database <dir> --broker-database <dir>
           --provision-database <dir> --role-service-database <dir> [--volume <dir>]...
       envoy-infra single-node database --address <postgres URL> --broker-database <dir>
           --provision-database <dir> --role-service-database <dir> [--wait <d>]
       envoy-infra single-node dispatch-guard record | check | serve | empty-database | new-identity
           [--state <file>]
  init writes each secret of the one-machine setup that is not there, or does not parse, and
    renders the hub's configuration; a secret an earlier run wrote keeps its bytes, and every
    file and volume gets its owner and mode again. Every file is mode 0600, owned by --owner,
    the setup's uid, and every directory a flag names, and each --volume, mode 0700.
  --hub-config gets rendered.conf, the hub's whole configuration (core.Authorization.ServerConfig,
    which envoy-infra render nats-config prints): the auth callout's public keys, the static user
    buckets, and JetStream's block; and nats.conf, which the hub runs: rendered.conf, with the
    monitor port bound to loopback inside the hub's container (` + monitorAddress + `).
  --callout-keys gets service.seed, issuer.seed and xkey.seed; --buckets-seed gets buckets.seed,
    the seed of the hub's user buckets (buckets.HubUser), which envoy-infra buckets create signs
    in as with exactly buckets.Grant() and which the callout does not judge; --issuer-key gets the
    token issuer's ES256 key (a PKCS #8 PEM P-256 key).
  --superuser-database gets password, Postgres's superuser password (POSTGRES_PASSWORD_FILE), and
    pgpass, the same password for the database job; --broker-database, --provision-database and
    --role-service-database each get pgpass, the password of the database user broker, of
    role_generation and of role_service.
  database signs in at --address, which names a password file (passfile=) and no password, and
    makes the databases broker and role_generation, the users broker, role_generation (the owner
    of role_generation, which makes the generation authority's tables) and role_service, and the
    NOLOGIN role role_generation_writer, which role_service is a member of; it sets each user's
    password from the pgpass of its directory, takes CONNECT and TEMPORARY on both databases from
    PUBLIC, gives each database's CONNECT to its users alone and sets synchronous_commit on for
    role_generation. A run over a made database changes nothing but a password its file changed.
    It tries to sign in for --wait (2m unless given) while Postgres does not answer.
  dispatch-guard runs in an installed Dispatch's container, whose settings and mounts it reads.
    record prints what single-node.sh keeps as the installation's record: a keyed digest of each
    setting and of the signing key, and each mount. check refuses a container that differs from
    the record --state names (/run/envoy/installation/guard.json unless given), an unapproved
    browser address, a missing credential, settings that envoy-dispatch config check refuses, and a
    database with a migration that the image does not hold. serve does the same and then runs
    envoy-dispatch in its place. empty-database refuses a database that holds a table, and
    new-identity writes a signing key into an empty data volume.
  Exit codes: 0 done; 1 a file could not be read or written, or a statement failed; 2 usage.
`

const monitorAddress = "127.0.0.1:8222"

const calloutServiceUser = "auth-service"

const hubHeader = "the one-machine setup's hub, rendered by envoy-infra single-node init from the auth callout's public keys"

var (
	passwordShape = regexp.MustCompile(`^[0-9a-f]{64}$`)
	pgpassShape   = regexp.MustCompile(`^\*:\*:([a-z_*]+):([a-z_]+):([0-9a-f]{64})\n$`)
)

// Command runs `envoy-infra single-node` with args, the words after "single-node", and returns
// its exit code.
func Command(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "dispatch-guard" {
		return dispatchGuardCommand(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "database" {
		return databaseCommand(args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "init" {
		_, _ = io.WriteString(stderr, usageText)
		if len(args) > 0 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
			return 0
		}
		return 2
	}
	fs := flag.NewFlagSet("envoy-infra single-node init", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var s setup
	var owner string
	fs.StringVar(&owner, "owner", "", "")
	fs.StringVar(&s.hubConfig, "hub-config", "", "")
	fs.StringVar(&s.callout, "callout-keys", "", "")
	fs.StringVar(&s.bucketsSeed, "buckets-seed", "", "")
	fs.StringVar(&s.issuerKey, "issuer-key", "", "")
	fs.StringVar(&s.superuser, "superuser-database", "", "")
	fs.StringVar(&s.broker, "broker-database", "", "")
	fs.StringVar(&s.provision, "provision-database", "", "")
	fs.StringVar(&s.roleService, "role-service-database", "", "")
	fs.Func("volume", "", func(dir string) error {
		if dir == "" {
			return errors.New("empty")
		}
		s.volumes = append(s.volumes, dir)
		return nil
	})
	usage := func(problem string) int {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node init: %s\n%s", problem, usageText)
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stderr, usageText)
			return 0
		}
		return usage(err.Error())
	}
	if fs.NArg() > 0 {
		return usage(fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	for _, required := range []string{s.hubConfig, s.callout, s.bucketsSeed, s.issuerKey, s.superuser, s.broker, s.provision, s.roleService} {
		if required == "" {
			return usage("every flag but --volume is required")
		}
	}
	var err error
	if s.owner, err = parseOwner(owner); err != nil {
		return usage("--owner: " + err.Error())
	}
	s.log = stdout
	if err := s.init(); err != nil {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node init: %v\n", err)
		return 1
	}
	return 0
}

type owner struct{ uid, gid int }

func parseOwner(value string) (owner, error) {
	uid, gid, found := strings.Cut(value, ":")
	u, uidErr := strconv.Atoi(uid)
	g, gidErr := strconv.Atoi(gid)
	if !found || uidErr != nil || gidErr != nil || u < 0 || g < 0 {
		return owner{}, fmt.Errorf("%q is not <uid>:<gid>, two numbers", value)
	}
	return owner{u, g}, nil
}

type setup struct {
	owner                                                                                 owner
	hubConfig, callout, bucketsSeed, issuerKey, superuser, broker, provision, roleService string
	volumes                                                                               []string
	log                                                                                   io.Writer
}

type databaseUser struct {
	dir, database, user string
}

func databaseUsers(broker, provision, roleService string) []databaseUser {
	return []databaseUser{
		{broker, brokerDatabase, brokerUser},
		{provision, authorityDatabase, provisionUser},
		{roleService, authorityDatabase, roleServiceUser},
	}
}

func (s setup) init() error {
	dirs := append([]string{s.hubConfig, s.callout, s.bucketsSeed, filepath.Dir(s.issuerKey), s.superuser, s.broker, s.provision, s.roleService}, s.volumes...)
	for _, dir := range dirs {
		if err := own(dir, s.owner, 0o700); err != nil {
			return err
		}
	}

	authorization := core.Authorization{
		Users: []core.User{{
			Name:      calloutServiceUser,
			Publish:   &core.Rules{Allow: []string{"$SYS._INBOX.>"}},
			Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
			HasSeed:   true,
		}},
		Callout: &core.AuthCallout{ServiceUser: calloutServiceUser},
	}
	var bucketsKey string
	for _, key := range []struct {
		dir, name string
		create    func() (nkeys.KeyPair, error)
		prefix    nkeys.PrefixByte
		public    *string
	}{
		{s.callout, "service.seed", nkeys.CreateUser, nkeys.PrefixByteUser, &authorization.Users[0].NKey},
		{s.callout, "issuer.seed", nkeys.CreateAccount, nkeys.PrefixByteAccount, &authorization.Callout.Issuer},
		{s.callout, "xkey.seed", nkeys.CreateCurveKeys, nkeys.PrefixByteCurve, &authorization.Callout.XKey},
		{s.bucketsSeed, "buckets.seed", nkeys.CreateUser, nkeys.PrefixByteUser, &bucketsKey},
	} {
		parse := func(raw []byte) (string, error) {
			prefix, _, err := nkeys.DecodeSeed(bytes.TrimSpace(raw))
			if err != nil || prefix != key.prefix {
				return "", errors.New("holds no seed of its kind")
			}
			pair, err := nkeys.FromSeed(bytes.TrimSpace(raw))
			if err != nil {
				return "", err
			}
			return pair.PublicKey()
		}
		public, err := s.secret(filepath.Join(key.dir, key.name), parse, func() ([]byte, error) {
			pair, err := key.create()
			if err != nil {
				return nil, err
			}
			return pair.Seed()
		})
		if err != nil {
			return err
		}
		*key.public = public
	}
	hubUser := buckets.HubUser(bucketsKey)
	hubUser.HasSeed = true
	authorization.Users = append(authorization.Users, hubUser)
	config, err := authorization.ServerConfig([]string{hubHeader})
	if err != nil {
		return err
	}
	if err := s.render(filepath.Join(s.hubConfig, "rendered.conf"), []byte(config)); err != nil {
		return err
	}
	if err := s.render(filepath.Join(s.hubConfig, "nats.conf"), []byte("include \"rendered.conf\"\nhttp: \""+monitorAddress+"\"\n")); err != nil {
		return err
	}

	if _, err := s.secret(s.issuerKey, parseIssuerKey, newIssuerKey); err != nil {
		return err
	}

	superuser, err := s.secret(filepath.Join(s.superuser, "password"), func(raw []byte) (string, error) {
		if !passwordShape.Match(bytes.TrimSuffix(raw, []byte("\n"))) {
			return "", errors.New("holds no password of 64 hex digits")
		}
		return string(bytes.TrimSuffix(raw, []byte("\n"))), nil
	}, func() ([]byte, error) { return []byte(newPassword() + "\n"), nil })
	if err != nil {
		return err
	}
	if err := s.render(filepath.Join(s.superuser, "pgpass"), []byte("*:*:*:"+superuserName+":"+superuser+"\n")); err != nil {
		return err
	}
	for _, u := range databaseUsers(s.broker, s.provision, s.roleService) {
		parse := func(raw []byte) (string, error) {
			match := pgpassShape.FindSubmatch(raw)
			if match == nil || string(match[1]) != u.database || string(match[2]) != u.user {
				return "", fmt.Errorf("is not *:*:%s:%s:<64 hex digits>", u.database, u.user)
			}
			return string(match[3]), nil
		}
		if _, err := s.secret(filepath.Join(u.dir, "pgpass"), parse, func() ([]byte, error) {
			return []byte("*:*:" + u.database + ":" + u.user + ":" + newPassword() + "\n"), nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func own(path string, o owner, mode fs.FileMode) error {
	if err := os.Lchown(path, o.uid, o.gid); err != nil {
		return fmt.Errorf("own %s: %w", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		return fmt.Errorf("own %s: %w", path, err)
	}
	return nil
}

func (s setup) secret(path string, parse func([]byte) (string, error), create func() ([]byte, error)) (string, error) {
	kept, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if err == nil {
		value, parseErr := parse(kept)
		if parseErr == nil {
			fmt.Fprintf(s.log, "kept %s\n", path)
			return value, own(path, s.owner, 0o600)
		}
		fmt.Fprintf(s.log, "%s does not parse (%v), so it is written again\n", path, parseErr)
	}
	content, err := create()
	if err != nil {
		return "", fmt.Errorf("make %s: %w", path, err)
	}
	value, err := parse(content)
	if err != nil {
		return "", fmt.Errorf("make %s: %w", path, err)
	}
	if err := place(path, content, s.owner); err != nil {
		return "", err
	}
	fmt.Fprintf(s.log, "wrote %s\n", path)
	return value, nil
}

func (s setup) render(path string, content []byte) error {
	kept, err := os.ReadFile(path)
	switch {
	case err == nil && bytes.Equal(kept, content):
		fmt.Fprintf(s.log, "kept %s\n", path)
		return own(path, s.owner, 0o600)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err := place(path, content, s.owner); err != nil {
		return err
	}
	fmt.Fprintf(s.log, "wrote %s\n", path)
	return nil
}

func place(path string, content []byte, o owner) error {
	dir := filepath.Dir(path)
	temporary, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	defer func() { _ = os.Remove(temporary.Name()) }()
	err = temporary.Chmod(0o600)
	if err == nil {
		err = temporary.Chown(o.uid, o.gid)
	}
	if err == nil {
		_, err = temporary.Write(content)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temporary.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	err = d.Sync()
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}

func parseIssuerKey(raw []byte) (string, error) {
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" {
		return "", errors.New("holds no PEM PRIVATE KEY block")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", err
	}
	if ecKey, ok := key.(*ecdsa.PrivateKey); !ok || ecKey.Curve != elliptic.P256() {
		return "", errors.New("holds no P-256 key")
	}
	return "", nil
}

func newIssuerKey() ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), nil
}

func newPassword() string {
	random := make([]byte, 32)
	_, _ = rand.Read(random)
	return hex.EncodeToString(random)
}
