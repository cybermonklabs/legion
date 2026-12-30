package singlenode

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
)

type initDirs struct {
	root, hubConfig, callout, bucketsSeed, issuerKey, superuser, broker, natsData, listenerToken string
}

func newInitDirs(t *testing.T) initDirs {
	t.Helper()
	root := t.TempDir()
	volume := func(name string) string {
		dir := filepath.Join(root, name)
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	return initDirs{
		root:          root,
		hubConfig:     volume("hub-config"),
		callout:       volume("callout-keys"),
		bucketsSeed:   volume("provision-seed"),
		issuerKey:     filepath.Join(volume("issuer-key"), "key.pem"),
		superuser:     volume("superuser-database"),
		broker:        volume("broker-database"),
		natsData:      volume("nats-data"),
		listenerToken: volume("listener-token"),
	}
}

func (d initDirs) args() []string {
	return []string{"init",
		"--owner", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--hub-config", d.hubConfig,
		"--callout-keys", d.callout,
		"--buckets-seed", d.bucketsSeed,
		"--issuer-key", d.issuerKey,
		"--superuser-database", d.superuser,
		"--broker-database", d.broker,
		"--volume", d.natsData,
		"--volume", d.listenerToken,
	}
}

func runInit(t *testing.T, args []string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := Command(args, &stdout, &stderr); code != 0 {
		t.Fatalf("init exited %d:\n%s%s", code, stdout.String(), stderr.String())
	}
	return stdout.String() + stderr.String()
}

type entry struct {
	mode     fs.FileMode
	uid, gid uint32
	digest   [32]byte
	modified time.Time
	inode    uint64
}

func snapshot(t *testing.T, root string) map[string]entry {
	t.Helper()
	tree := map[string]entry{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		stat := info.Sys().(*syscall.Stat_t)
		e := entry{mode: info.Mode(), uid: stat.Uid, gid: stat.Gid, inode: stat.Ino}
		if !d.IsDir() {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			e.digest, e.modified = sha256.Sum256(raw), info.ModTime()
		}
		tree[strings.TrimPrefix(path, root)] = e
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func publicOf(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := nkeys.FromSeed(bytes.TrimSpace(raw))
	if err != nil {
		t.Fatalf("%s holds no nkey seed: %v", path, err)
	}
	public, err := pair.PublicKey()
	if err != nil {
		t.Fatal(err)
	}
	return public
}

func mode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

var pgpassLine = regexp.MustCompile(`^\*:\*:([a-z_*]+):([a-z_]+):([0-9a-f]{64})\n$`)

func TestASecondRunOfInitChangesNoFile(t *testing.T) {
	d := newInitDirs(t)
	runInit(t, d.args())
	first := snapshot(t, d.root)
	runInit(t, d.args())
	second := snapshot(t, d.root)
	if len(first) != len(second) {
		t.Fatalf("the second run left %d entries where the first left %d", len(second), len(first))
	}
	for path, before := range first {
		if after, kept := second[path]; !kept || after != before {
			t.Errorf("the second run changed %s: %+v, then %+v", path, before, after)
		}
	}
}

func TestInitWritesEachSecretForItsOwnReaderAlone(t *testing.T) {
	d := newInitDirs(t)
	runInit(t, d.args())

	for _, private := range []string{
		filepath.Join(d.callout, "service.seed"), filepath.Join(d.callout, "issuer.seed"), filepath.Join(d.callout, "xkey.seed"), filepath.Join(d.bucketsSeed, "buckets.seed"),
		d.issuerKey, filepath.Join(d.hubConfig, "rendered.conf"), filepath.Join(d.hubConfig, "nats.conf"), filepath.Join(d.superuser, "password"), filepath.Join(d.superuser, "pgpass"),
		filepath.Join(d.broker, "pgpass"),
	} {
		if got := mode(t, private); got != 0o600 {
			t.Errorf("%s has mode %04o, want 0600", private, got)
		}
	}
	for _, dir := range []string{d.hubConfig, d.callout, d.bucketsSeed, filepath.Dir(d.issuerKey), d.superuser, d.broker, d.natsData, d.listenerToken} {
		if got := mode(t, dir); got != 0o700 {
			t.Errorf("the volume %s has mode %04o, want 0700", dir, got)
		}
	}

	passwords := map[string]string{}
	for _, want := range []struct{ dir, database, user string }{
		{d.superuser, "*", "postgres"},
		{d.broker, "broker", "broker"},
	} {
		raw := read(t, filepath.Join(want.dir, "pgpass"))
		match := pgpassLine.FindStringSubmatch(string(raw))
		if match == nil || match[1] != want.database || match[2] != want.user {
			t.Fatalf("%s/pgpass is %q, want *:*:%s:%s:<64 hex>", want.dir, raw, want.database, want.user)
		}
		passwords[match[3]] = want.user
	}
	if len(passwords) != 2 {
		t.Fatalf("the database users share a password: %v", passwords)
	}
	if superuser := strings.TrimSpace(string(read(t, filepath.Join(d.superuser, "password")))); passwords[superuser] != "postgres" {
		t.Fatalf("the superuser's password file holds %q, which its pgpass does not name", superuser)
	}

	block, _ := pem.Decode(read(t, d.issuerKey))
	if block == nil || block.Type != "PRIVATE KEY" {
		t.Fatal("the issuer's key is no PEM PRIVATE KEY")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if ecKey, ok := key.(*ecdsa.PrivateKey); err != nil || !ok || ecKey.Curve != elliptic.P256() {
		t.Fatalf("the issuer's key is %T (%v), want a P-256 key, which ES256 signs with", key, err)
	}

	if got := string(read(t, filepath.Join(d.hubConfig, "nats.conf"))); got != "include \"rendered.conf\"\nhttp: \"127.0.0.1:8222\"\n" {
		t.Errorf("the hub runs %q, want the rendered configuration with its monitor on loopback alone", got)
	}
	config := read(t, filepath.Join(d.hubConfig, "rendered.conf"))
	bucketsKey := publicOf(t, filepath.Join(d.bucketsSeed, "buckets.seed"))
	if !strings.HasPrefix(bucketsKey, "U") {
		t.Fatalf("buckets.seed is the seed of %s, want a user's", bucketsKey)
	}
	for _, want := range []string{
		`issuer: "` + publicOf(t, filepath.Join(d.callout, "issuer.seed")) + `"`,
		`xkey: "` + publicOf(t, filepath.Join(d.callout, "xkey.seed")) + `"`,
		`auth_users: ["` + publicOf(t, filepath.Join(d.callout, "service.seed")) + `", "` + bucketsKey + `"]`,
		"    # buckets\n",
		`"nkey": "` + bucketsKey + `"`,
		`"$JS.API.STREAM.CREATE.KV_envoy_sessions"`,
		`"_INBOX_envoy_buckets.>"`,
		"sync_interval: always",
	} {
		if !bytes.Contains(config, []byte(want)) {
			t.Errorf("the hub's configuration lacks %s:\n%s", want, config)
		}
	}
	for _, seed := range []string{filepath.Join(d.callout, "service.seed"), filepath.Join(d.callout, "issuer.seed"), filepath.Join(d.callout, "xkey.seed"), filepath.Join(d.bucketsSeed, "buckets.seed")} {
		if bytes.Contains(config, bytes.TrimSpace(read(t, seed))) {
			t.Fatalf("the hub's configuration holds the seed of %s", seed)
		}
	}
}

func TestASecretThatDoesNotParseIsWrittenAgainAndTheHubFollowsIt(t *testing.T) {
	d := newInitDirs(t)
	runInit(t, d.args())
	superuserPassword := read(t, filepath.Join(d.superuser, "password"))
	for path, broken := range map[string]string{
		filepath.Join(d.callout, "issuer.seed"):      "SUAM" + strings.Repeat("A", 54),
		filepath.Join(d.bucketsSeed, "buckets.seed"): "SAAM" + strings.Repeat("A", 54),
		d.issuerKey:                       string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{0}})),
		filepath.Join(d.broker, "pgpass"): "*:*:other:broker:" + strings.Repeat("0", 64) + "\n",
	} {
		if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(d.callout, "xkey.seed")); err != nil {
		t.Fatal(err)
	}
	runInit(t, d.args())

	for _, seed := range []string{filepath.Join(d.callout, "issuer.seed"), filepath.Join(d.callout, "xkey.seed"), filepath.Join(d.bucketsSeed, "buckets.seed")} {
		public := publicOf(t, seed)
		if !bytes.Contains(read(t, filepath.Join(d.hubConfig, "rendered.conf")), []byte(public)) {
			t.Errorf("the hub's configuration does not name the new %s's public key %s", seed, public)
		}
	}
	if _, err := parseIssuerKey(read(t, d.issuerKey)); err != nil {
		t.Errorf("the issuer's key that did not parse was not written again: %v", err)
	}
	if match := pgpassLine.FindStringSubmatch(string(read(t, filepath.Join(d.broker, "pgpass")))); match == nil || match[1] != "broker" || match[2] != "broker" {
		t.Errorf("%s/pgpass that did not parse was not written again for broker", d.broker)
	}
	if !bytes.Equal(read(t, filepath.Join(d.superuser, "password")), superuserPassword) {
		t.Error("a password that parsed was written again")
	}
	if err := os.WriteFile(filepath.Join(d.superuser, "password"), []byte("short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runInit(t, d.args())
	superuser := strings.TrimSpace(string(read(t, filepath.Join(d.superuser, "password"))))
	if !passwordShape.MatchString(superuser) || !bytes.Contains(read(t, filepath.Join(d.superuser, "pgpass")), []byte(superuser)) {
		t.Errorf("the superuser's password that did not parse was not written again, or its pgpass does not follow it")
	}
}

func TestAVolumeAnotherUserWroteBecomesTheSetupsWhole(t *testing.T) {
	root := t.TempDir()
	volume, outside := filepath.Join(root, "nats-data"), filepath.Join(root, "outside")
	stream := filepath.Join(volume, "jetstream", "$G", "streams", "ENVOY_NOTIFICATIONS", "msgs")
	for _, dir := range []string{stream, outside} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(stream, "1.blk"), filepath.Join(outside, "secret")} {
		if err := os.WriteFile(file, []byte("kept"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(volume, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	given := map[string]owner{}
	record := func(path string, uid, gid int) error {
		given[path] = owner{uid, gid}
		return nil
	}
	setupUser := owner{os.Getuid() + 1, os.Getgid() + 1}
	if err := ownTree(volume, setupUser, record); err != nil {
		t.Fatal(err)
	}
	want := map[string]owner{link: setupUser, filepath.Join(stream, "1.blk"): setupUser}
	for dir := stream; dir != root; dir = filepath.Dir(dir) {
		want[dir] = setupUser
	}
	if !maps.Equal(given, want) {
		t.Fatalf("the volume another user wrote gave %v to the setup's user, want %v: a link itself, and nothing it leads to", given, want)
	}

	clear(given)
	if err := ownTree(volume, owner{os.Getuid(), os.Getgid()}, record); err != nil || len(given) != 0 {
		t.Fatalf("a volume that is the setup's already had the owner of %v set again (%v), want none", given, err)
	}
	refused := errors.New("refused")
	err := ownTree(volume, setupUser, func(string, int, int) error { return refused })
	if !errors.Is(err, refused) || !strings.Contains(err.Error(), volume) {
		t.Fatalf("a volume whose owner could not be set answered %v, want the refusal, naming the path", err)
	}
	vanished := func(string, int, int) error { return fs.ErrNotExist }
	if err := ownTree(volume, setupUser, vanished); err != nil {
		t.Fatalf("a file that its service removed during the walk failed it: %v", err)
	}
}

func TestAScramVerifierIsTheOnePostgresStoresForItsPassword(t *testing.T) {
	const fromPostgres = "SCRAM-SHA-256$4096:VoUomdqenxLu3QJIChygHA==$P61vUEDhaUNWWGzgPEpsw5VAX5jz5h+/N9BozU1IEEo=:AW6udk/VQ8rYwolp8YF+XCb5W6pTwIVdzdHXud6T4EU="
	salt, err := base64.StdEncoding.DecodeString("VoUomdqenxLu3QJIChygHA==")
	if err != nil {
		t.Fatal(err)
	}
	got, err := scramVerifier("0123456789abcdef0123456789abcdef", salt)
	if err != nil {
		t.Fatal(err)
	}
	if got != fromPostgres {
		t.Fatalf("scramVerifier = %s, want PostgreSQL 18's %s", got, fromPostgres)
	}
}
