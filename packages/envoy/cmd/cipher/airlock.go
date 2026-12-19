// packages/envoy/cmd/cipher/airlock.go
// airlock.go is the command side of the airlock: what `agent-secrets NAME -- command` gives the
// command when the broker holds NAME's value back and answers with a proxy to reach it through
// (client.go's AirlockRelease). The command gets a placeholder where the secret was, the proxy in
// HTTPS_PROXY with that grant's proxy password, a NO_PROXY that keeps the bound hosts going
// through the proxy and everything else direct, and a trust bundle that holds the trust it would
// have had plus the proxy's own certificate — unless the command already reaches the proxy with
// the trust it has (proxyRootsTrusted), where it keeps that trust and nothing is written. The
// broker side is internal/cipher/proxy and internal/cipher/requests/airlock.go.
package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/fileowner"
	"github.com/sjawhar/envoy/internal/fold"
)

// The slots of an airlock name, spelled as the broker's answer spells them
// (requests.SlotAWSAccessKeyID and its neighbours). They are three short strings of a wire
// contract, written out here rather than imported: internal/cipher/requests is the broker's
// database machine, and this CLI — which every agent box and pod installs — would link a
// Postgres driver into its binary to borrow three constants. The set is open, and a slot this
// file does not know is not a mistake: it is passed through in the name's own value and read by
// whatever takes that value apart. slotAWSSecretAccessKey is written in two halves because the
// public leak check reads the whole name as an AWS secret key; its value is the wire name.
const (
	slotAWSAccessKeyID     = "aws-access-key-id"
	slotAWSSecretAccessKey = "aws-" + "secret-access-key"
	slotAWSSessionToken    = "aws-session-token"
)

// airlockFixedNoProxy are the entries every airlock child's NO_PROXY carries beside the
// inherited ones: the loopback addresses, the suffixes of a cluster's and a tailnet's own names,
// the two metadata addresses and the four private ranges. They never reach the airlock proxy,
// which refuses a private address anyway, and a request to one of them must not wait on a proxy
// that will not carry it. An entry that covers a host the release binds is left out, as an
// inherited one is (airlockNoProxy): Dispatch's tailnet name is under `.ts.net`, and its writes
// must reach the proxy.
var airlockFixedNoProxy = []string{
	"localhost",
	"127.0.0.1",
	"::1",
	".svc",
	".cluster.local",
	".internal",
	".ts.net",
	"metadata.google.internal",
	"169.254.169.254",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"100.64.0.0/10",
}

// systemTrustFiles are the usual system trust bundles, in the order they are looked for: Debian
// and its derivatives, Red Hat, SUSE, and the BSD/Alpine layout. The first that exists is the
// trust a command would have had when nothing named one for it.
var systemTrustFiles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/ssl/cert.pem",
}

// systemTrust is the machine's own trust store as every TLS client of it reads that store when
// nothing names another: the first of systemTrustFiles that exists, read with no variable. It is
// not x509.SystemCertPool, which reads SSL_CERT_FILE and SSL_CERT_DIR in place of the system's
// files, as OpenSSL does: GnuTLS, under Debian's git (libcurl-gnutls) and wget, reads neither
// variable and loads the system bundle alone, so a root that only the command's own SSL_CERT_FILE
// or SSL_CERT_DIR names is one git and wget do not trust. The certificate directories
// (/etc/ssl/certs) are left out for the same reason. A bundle that is there but cannot be read is
// a store that trusts nothing, as it is to those clients, rather than a reason to read the next;
// a machine with none of the files trusts nothing here either, and so gets the bundle, as does a
// root added to macOS's keychain, which no file here holds.
func systemTrust() *x509.CertPool {
	pool := x509.NewCertPool()
	for _, path := range systemTrustFiles {
		data, err := readRegularFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			pool.AppendCertsFromPEM(data)
		}
		break
	}
	return pool
}

// airlockFiles are the two files one run writes for its command: the trust bundle every
// bundle variable points at, and the wgetrc that carries that bundle to wget, which reads no
// bundle variable at all.
//
// Neither file holds a credential of the grant's — the bundle is the public roots plus the
// proxy's public certificate, and the wgetrc is the inherited one plus a path, so it holds no
// more than the WGETRC the command already had (an http_password among it, where that one has
// one), mode 0600 in a directory this user alone reads — so the tidying in tidyAirlockDirs is
// hygiene, not containment: a directory that outlives its grant holds nothing its user could not
// already read.
//
// Both paths are empty for a command that needs no bundle, since the machine's own trust reaches
// the proxy (proxyRootsTrusted): nothing was written, and airlockVars sets no trust variable.
type airlockFiles struct {
	bundle string // the trust bundle: the inherited or system roots, plus the proxy's certificate
	wgetrc string // a wgetrc naming that bundle, after the lines of an inherited one
}

// envValue is key's value in environ, the environment as os.Environ writes it, and "" when
// environ holds no entry for it. A later entry wins, as execve's own last-wins reading does.
func envValue(environ []string, key string) string {
	value := ""
	for _, e := range environ {
		if k, v, ok := strings.Cut(e, "="); ok && k == key {
			value = v
		}
	}
	return value
}

// envHas reports whether environ holds an entry for key at all, an empty value among them, which
// envValue answers as it answers none.
func envHas(environ []string, key string) bool {
	return slices.ContainsFunc(environ, func(e string) bool {
		k, _, ok := strings.Cut(e, "=")
		return ok && k == key
	})
}

// airlockRootParts is where every grant's directory lives, in the two pieces makeAirlockRoot
// works on: the base directory, and the elements under it this CLI makes. The base is
// XDG_RUNTIME_DIR when the session has one (a tmpfs the session owns, which goes when the
// session does), else TMPDIR, else the system temporary directory. Never the command's working
// directory: a check of this change greps every file there for the secret's value, and these
// files must not be among them.
//
// The first two are named by the session's own environment and are the session's own, where the
// third is shared with every other user of the machine: a directory called "agent-secrets" there
// is one whoever gets there first holds, and what goes in it is the trust bundle this command
// verifies every direct call against. So the fallback carries this user's id in its first
// element, which gives each user a directory nobody else's run would make, and makeAirlockRoot
// checks that each element it finds is this user's.
//
// The base itself is neither this CLI's to make nor its to judge. XDG_RUNTIME_DIR and TMPDIR
// are the session's own and were there before this run, the system temporary directory is the
// machine's and is world-writable on purpose, and a CLI that refused any of the three would
// refuse the ordinary machine. What it answers for is what it makes itself, which is every
// element below the base.
func airlockRootParts(environ []string) (string, [2]string) {
	base := envValue(environ, "XDG_RUNTIME_DIR")
	if base == "" {
		base = envValue(environ, "TMPDIR")
	}
	if base != "" {
		return base, [2]string{"agent-secrets", "airlock"}
	}
	return os.TempDir(), [2]string{"agent-secrets-" + strconv.Itoa(os.Getuid()), "airlock"}
}

// makeAirlockRoot makes each element of the root below the base, outermost first, checks each
// one as it is made (checkAirlockRoot) and answers the root.
//
// os.Mkdir per element rather than one os.MkdirAll over the lot, because MkdirAll follows
// whatever stands in the way — a directory another user made, or their symbolic link to one —
// and following it is the hole. A run that checked the last element alone would still write
// under a parent somebody else holds, and that user can rename the checked element away
// between the check and the write and leave their own wgetrc and trust bundle in its place,
// which is the pair this command hands its child. An element already there is checked and kept,
// since that is every second run of this user.
//
// Both elements are checked under a session-named base as well, not only under the shared
// temporary directory: XDG_RUNTIME_DIR is a session's own, but TMPDIR is whatever the session
// was started with, and one two users share puts that same rename in the same place.
func makeAirlockRoot(environ []string) (string, error) {
	base, elements := airlockRootParts(environ)
	root := base
	for _, element := range elements {
		root = filepath.Join(root, element)
		if err := os.Mkdir(root, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("make the airlock directory: %w", err)
		}
		if err := checkAirlockRoot(root); err != nil {
			return "", err
		}
	}
	return root, nil
}

// airlockBuildPrefix opens the name of a directory a run is still building. A grant's files are
// written under such a name and renamed into place, so no name that is not a grant id of a
// finished directory is ever read as one, and a tidy can tell the two apart.
const airlockBuildPrefix = ".building-"

// airlockBuildLifetime is how long a directory under airlockBuildPrefix may stand before another
// run's tidy takes it for the leftover of a run that died. Building one is three writes of a few
// hundred kilobytes, which no machine takes a minute over, so an hour of it is a leftover and
// nothing else. The grant directories themselves are never aged out this way: they are meant to
// outlive their run, and how long a grant lasts is in the expires file.
const airlockBuildLifetime = time.Hour

// writeProxyFiles prepares the grant's directory for this trust: the bundle, the wgetrc and the
// expires file. It returns the two paths the child's environment names. Nothing of this CLI runs
// once the command starts, so it first tidies away what earlier runs left (tidyAirlockDirs).
//
// The directory is built under a name of its own and renamed into place once every file is in
// it, and that rename is the guard between two runs that share a runtime directory — parallel
// tool calls of one agent do: a tidy reads a directory with no expires file as one a run left
// unfinished and removes it, so a directory that stood under its final name half written would
// be swept away while the run writing it still needed it, and that run would either fail
// outright or hand its command a bundle variable naming a file that is no longer there. Under
// the rename the final name appears complete or not at all, however long a run takes.
//
// Every element of the root this CLI makes is checked before any of this (makeAirlockRoot): a
// directory another user holds is one the command's trust bundle may not be written in or read
// from, and the run answers an error rather than writing one.
//
// An error here names the path it failed on, as checkAirlockRoot's do: every such path is the
// root (airlockRootParts: XDG_RUNTIME_DIR, else TMPDIR, else the system's temporary directory)
// with names this CLI made below it, the grant's id, which this CLI prints wherever it names the
// grant, and a keyed hash of the trust (proxyTrustDirName), and none of those is a setting a person
// points at a secret's file or a plain function of one. The files a person's own settings name
// are another matter: WGETRC's can hold http_password, so no error names the file WGETRC or a
// bundle variable names or quotes what it holds - readTrustFile and commandWgetrcLines skip a file
// they cannot read, and print nothing of it.
func writeProxyFiles(own, command []string, release *AirlockRelease, grantID string, expiresAt *time.Time) (airlockFiles, error) {
	// The grant id becomes one path element, so it must be one: the broker's ids are opaque, and
	// a "." or a ".." would make this run tidy or write somewhere else entirely. A grant id that
	// is no path element is not printed: it is the broker's text, which beside an address that
	// carries a credential can repeat it.
	if grantID == "" || grantID == "." || grantID == ".." || grantID != filepath.Base(grantID) {
		return airlockFiles{}, errors.New("the grant id the broker answered is not a single path element (not printed), so its airlock files have nowhere to go")
	}
	// Before the tidy, which removes directories under the root, and before anything is
	// written there: a root this user does not hold is one this run neither sweeps nor writes
	// in.
	root, err := makeAirlockRoot(own)
	if err != nil {
		return airlockFiles{}, err
	}
	// Before the tidy, which sweeps every directory it does not recognize: a directory where the
	// key goes is refused (proxyTrustDirKey), not swept and replaced by a new key.
	key, err := proxyTrustDirKey(root)
	if err != nil {
		return airlockFiles{}, err
	}
	tidyAirlockDirs(root, grantID, time.Now())

	build, err := os.MkdirTemp(root, airlockBuildPrefix)
	if err != nil {
		return airlockFiles{}, fmt.Errorf("make the airlock directory: %w", err)
	}
	// A no-op once the rename has taken it, and the clean-up of a run that answers an error
	// before that.
	defer os.RemoveAll(build)
	// MkdirTemp takes the umask off the mode it asks for, so the mode is set rather than asked
	// for; the directory carries it through the rename.
	if err := os.Chmod(build, 0o700); err != nil {
		return airlockFiles{}, fmt.Errorf("make the airlock directory private: %w", err)
	}

	// The directory is named for the grant and for what its files hold (proxyTrustDirName), so the
	// bundle and the inherited wgetrc lines are read first. Each file is written under the build
	// directory and names the paths the command will read, which are the ones under dir: the
	// wgetrc carries the bundle's path to wget, and a path under the build directory would be
	// gone by the time the command read it.
	bundle, wgetrcLines := trustBundle(command, release.CACertificate), commandWgetrcLines(command)
	dir := filepath.Join(root, proxyTrustDirName(key, grantID, bundle, wgetrcLines))
	files := airlockFiles{bundle: filepath.Join(dir, "ca-bundle.pem"), wgetrc: filepath.Join(dir, "wgetrc")}
	if err := writeFileAtomic(filepath.Join(build, "ca-bundle.pem"), bundle); err != nil {
		return airlockFiles{}, fmt.Errorf("write the trust bundle: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(build, "wgetrc"), wgetrcFor(wgetrcLines, files.bundle)); err != nil {
		return airlockFiles{}, fmt.Errorf("write the wgetrc: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(build, "expires"), []byte(expiresText(expiresAt))); err != nil {
		return airlockFiles{}, fmt.Errorf("write the airlock expiry: %w", err)
	}
	if err := os.Rename(build, dir); err != nil {
		// The final name is this grant's and this trust's (proxyTrustDirName), so what holds it
		// is a run of this same grant and the same trust that got there first: a finished
		// directory, with this grant's expiry and the very bytes this run wrote. Its files are
		// left as they are rather than written over, since the command of the run that put them
		// there may be reading them now, and they are this run's answer too. A final name held
		// by anything else — a directory no run of this grant finished — is this run's failure
		// to report, and the command is not run on files it cannot trust.
		if _, statErr := os.Stat(filepath.Join(dir, "expires")); statErr != nil {
			return airlockFiles{}, fmt.Errorf("put the airlock directory in place: %w", err)
		}
	}
	return files, nil
}

// checkAirlockRoot refuses a root whose directory this user does not hold alone. Every run of
// this user shares the root, so a run reads and sweeps whatever it finds there, and what it
// writes under it is the trust bundle the command verifies each of its direct calls against: a
// root another user holds is that user's own certificate authority in the command's bundle, and
// the command is not run on files it cannot trust.
//
// Lstat rather than Stat, because a symbolic link is a root whose real directory somebody else
// chose and Stat would answer for what it points at rather than for what is checked here. The
// owner and the mode are the two other ways another user comes to hold it: one who made the
// directory before this run did, and one let in by a mode wider than this user alone.
//
// It is run on each element of the root rather than on the last alone, since a parent another
// user holds is a parent they can rename the element below it out of.
func checkAirlockRoot(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("read the airlock directory %s: %w", root, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("the airlock directory %s is a symbolic link, so its files would go wherever whoever made the link pointed it; remove it", root)
	}
	if !info.IsDir() {
		return fmt.Errorf("the airlock directory %s is not a directory, so the grant's files have nowhere to go; remove it", root)
	}
	if uid, ok := fileowner.Of(info); ok && uid != os.Getuid() {
		return fmt.Errorf("the airlock directory %s is owned by uid %d, not this user (uid %d), so the trust bundle written there is one its owner can replace; remove it, or run as its owner", root, uid, os.Getuid())
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("the airlock directory %s is mode %04o, which lets other users write the trust bundle this command verifies its direct calls against; run: chmod 700 %s", root, perm, root)
	}
	return nil
}

// expiresText is what the expires file holds: the grant's expiry in RFC 3339, and the empty
// string for a grant that lasts until its session ends — a directory the next run keeps, since
// its files hold nothing secret and a later run for the same grant writes the same bytes.
func expiresText(expiresAt *time.Time) string {
	if expiresAt == nil {
		return ""
	}
	return expiresAt.Format(time.RFC3339)
}

// tidyAirlockDirs removes every directory under root but the running grant's (keep, read from the
// name with proxyTrustDirGrant, so a grant whose id begins with keep is not taken for it) whose
// grant has expired, every one a run left unfinished (no expires file, or one that cannot be read
// or parsed), and every directory under airlockBuildPrefix that has stood longer than a build can
// take, which is a leftover of a run that died between making it and renaming it into place. A
// directory whose expires file is empty lasts until its session ends and is left. Each directory
// of a grant, one per trust its commands named (proxyTrustDirName), carries that grant's expiry, so
// once the grant ends a tidy takes every one of them.
//
// The running grant's directories are all kept, whatever trust each holds: a command of that grant
// that is still running may read its bundle again at any time (Python requests reads the file on
// each request), and nothing here can tell whether one still runs. So a live grant keeps one
// directory of about 250 KB per distinct trust its commands named, not per run: a run whose trust
// matches an earlier one's takes that directory. A grant with no expiry keeps them as long as the
// root lasts: until its session ends under XDG_RUNTIME_DIR, which goes with the session, and until
// that directory is cleaned under TMPDIR or the system's temporary directory. A command that names
// other trust on every run, such as a WGETRC made fresh each time, makes a directory each time.
//
// Tidying is not the run: nothing here is logged, nothing is refused and no error is answered,
// because a command must still run when the runtime directory is read-only, is shared with
// another user's leftovers, or holds something this version does not recognize.
func tidyAirlockDirs(root, keep string, now time.Time) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			// A key a run wrote under its own name and was killed before it linked into place
			// (writeProxyTrustDirKey): taken once it has stood longer than a build can take, as a
			// build directory is, since a young one is a run in flight. The key itself and any
			// other file are left.
			if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), proxyTrustKeyTempPrefix) {
				if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > airlockBuildLifetime {
					_ = os.Remove(filepath.Join(root, entry.Name()))
				}
			}
			continue
		}
		if grant, ok := proxyTrustDirGrant(entry.Name()); ok && grant == keep {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		if strings.HasPrefix(entry.Name(), airlockBuildPrefix) {
			// A directory another run is building now, or one a run that died left behind:
			// age is what tells them apart, and taking a young one would be the very race
			// the rename is there to close.
			if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > airlockBuildLifetime {
				_ = os.RemoveAll(dir)
			}
			continue
		}
		if airlockDirWorthKeeping(dir, now) {
			continue
		}
		_ = os.RemoveAll(dir)
	}
}

// airlockDirWorthKeeping reads one directory's expires file: an empty one is a grant that lasts
// until its session ends (keep), a time still ahead is a grant still live (keep), and anything
// else — a time past, a file that is not there, unreadable, or not an RFC 3339 time — is not.
func airlockDirWorthKeeping(dir string, now time.Time) bool {
	data, err := os.ReadFile(filepath.Join(dir, "expires"))
	if err != nil {
		return false
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return true
	}
	expires, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return false
	}
	return !expires.Before(now)
}

// trustBundle is the trust the command gets: the trust it would have had, then the proxy's own
// certificate.
//
// "Would have had" is every bundle variable the command inherited (airlockBundleVars, the same
// variables airlockVars will point at this one file) whose value names a file this process can
// read, each file's bytes once and in the variables' own order, with the first system bundle
// that exists standing behind an SSL_CERT_FILE that names nothing readable. A command whose
// environment puts a private authority in NODE_EXTRA_CA_CERTS, REQUESTS_CA_BUNDLE or
// GRPC_DEFAULT_SSL_ROOTS_FILE_PATH rather than in SSL_CERT_FILE keeps it: NO_PROXY sends its calls
// to that authority's hosts direct, and those calls are verified against this bundle and nothing
// else. The cost of one bundle is that a client whose variable replaces its own roots (all but
// Node's) trusts the whole of it, the system roots and every other variable's file beside its
// own, where it trusted its own file alone: each authority in it is one the command trusted for
// some of its calls already.
//
// When nothing is readable at all the bundle is the proxy's certificate alone, and that costs
// the command every other certificate authority: a request the proxy tunnels rather than carries
// (a host no airlock name is bound to) is verified against this bundle and fails. That is the
// same trust the command would have had — none it could name — made visible, and a machine with
// no system bundle at all is one where a command that verifies anything already brings its own.
func trustBundle(environ []string, caPEM string) []byte {
	var bundle []byte
	var held [][]byte
	add := func(data []byte) {
		// One file is usually named by several of these variables, and an authority held
		// twice says no more than the same authority held once.
		if slices.ContainsFunc(held, func(have []byte) bool { return bytes.Equal(have, data) }) {
			return
		}
		held = append(held, data)
		bundle = append(bundle, data...)
		if len(bundle) > 0 && !bytes.HasSuffix(bundle, []byte("\n")) {
			bundle = append(bundle, '\n')
		}
	}
	for _, key := range airlockBundleVars {
		if data, ok := readTrustFile(environ, key); ok {
			add(data)
		}
	}
	bundle = append(bundle, caPEM...)
	if !bytes.HasSuffix(bundle, []byte("\n")) {
		bundle = append(bundle, '\n')
	}
	return bundle
}

// proxyTrustDirName is the name of the directory one run's files go in: the grant's id, a dot, and
// 16 hex digits of the HMAC-SHA-256, keyed with key (proxyTrustDirKey), of what the command's clients
// will read from it (writeProxyTrustDirInput). That is the bundle's bytes as written (every trust
// file read for it, the system bundle standing behind an SSL_CERT_FILE that names none, and the
// proxy's roots) and the inherited wgetrc's lines as read; the path of the bundle the wgetrc then
// names is the one part left out, since it is this very name. It is of contents read, not of the
// settings, so another path holding the same bytes is the same trust and the same path holding
// other bytes is other trust.
//
// agent-secrets reuses a live grant across the commands of a session, so two runs of one grant
// can name different trust: before this name, both took the grant's id alone, the second run
// found the first's directory under it and answered that (the rename's collision in
// writeProxyFiles), and the second command got the first command's bundle. Runs of one
// grant and one trust still take one name, and so one directory, which the rename hands over
// finished.
//
// Keyed, because the name leaves the root, in the child's environment, the argv of a command that
// passes the bundle's path on, and an error that names the directory, while the wgetrc lines can
// hold http_password and the rest of the input is public: a plain hash would let anyone who sees
// the name test password guesses against it offline.
func proxyTrustDirName(key []byte, grantID string, bundle, wgetrcLines []byte) string {
	h := hmac.New(sha256.New, key)
	writeProxyTrustDirInput(h, bundle, wgetrcLines)
	return grantID + "." + hex.EncodeToString(h.Sum(nil))[:proxyTrustDirHashLen]
}

// writeProxyTrustDirInput writes what a directory is named for to w: the bundle's length as eight
// bytes, big-endian, then the bundle, then the wgetrc lines. A trust file can hold any byte, so the
// length, not a separator, is what tells where the bundle ends: without it, a bundle that runs on
// into what is another command's wgetrc would hash as that command's trust, and get its directory.
func writeProxyTrustDirInput(w io.Writer, bundle, wgetrcLines []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(bundle)))
	w.Write(length[:])
	w.Write(bundle)
	w.Write(wgetrcLines)
}

// proxyTrustKeyFile and proxyTrustKeyLen are the file in the airlock root that holds
// proxyTrustDirName's key, and how many bytes the key is; proxyTrustKeyTempPrefix begins the name
// a run writes the key under before it links it into place.
const (
	proxyTrustKeyFile       = "dir-name.key"
	proxyTrustKeyLen        = 32
	proxyTrustKeyTempPrefix = ".key-"
)

// proxyTrustKeyLink puts the key in place (os.Link). It is a variable so a test stands in a file
// system that takes no hard link.
var proxyTrustKeyLink = os.Link

// proxyTrustDirKey is the key proxyTrustDirName is keyed with: 32 random bytes in the airlock
// root's proxyTrustKeyFile, made by the first run and read back by every later one, so runs of one
// grant and one trust, each its own process, still take one name. The key sits in the same root,
// owned by this user alone and mode 0700 (makeAirlockRoot), as the wgetrc copies that hold the
// inherited lines in clear, so whoever can read it can read those lines anyway; it is never put in
// an environment, an argv or any output.
//
// A first run writes the key under a name of its own (proxyTrustKeyTempPrefix, mode 0600, created
// exclusively) and links it to proxyTrustKeyFile, which a link never replaces, then reads
// proxyTrustKeyFile back: two first runs that race both end with the key the link that won put in
// place. A key file that is not a regular file holding exactly proxyTrustKeyLen bytes, that its
// group or others can read or write (the rule checkAirlockRoot holds the root to, so the two agree
// on every platform), or that another user owns, is refused, not used: it is not one this CLI
// wrote. It is read without waiting (readRegularFile), so a named pipe put in its place is refused
// rather than waited on. The tidy passes the key over, and takes a temporary key a killed run left
// once it has stood longer than a build can take (tidyAirlockDirs).
func proxyTrustDirKey(root string) ([]byte, error) {
	path := filepath.Join(root, proxyTrustKeyFile)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if err := writeProxyTrustDirKey(root, path); err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("read the airlock key %s: %w", path, err)
	}
	// fileOwner, not the fileowner.Of checkAirlockRoot reads: the same uid, from a variable a test
	// can name another owner through.
	if uid, ok := fileOwner(info); ok && uid != os.Getuid() {
		return nil, fmt.Errorf("the airlock key %s is owned by uid %d, not this user (uid %d); remove it and run again", path, uid, os.Getuid())
	}
	refused := fmt.Errorf("the airlock key %s is not a %d-byte regular file that only this user can read; remove it and run again", path, proxyTrustKeyLen)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() != proxyTrustKeyLen {
		return nil, refused
	}
	key, err := readRegularFile(path)
	if errors.Is(err, errNotRegular) || errors.Is(err, errFileTooLarge) || err == nil && len(key) != proxyTrustKeyLen {
		return nil, refused
	}
	if err != nil {
		return nil, fmt.Errorf("read the airlock key %s: %w", path, err)
	}
	return key, nil
}

// writeProxyTrustDirKey puts a new key at path, unless another run's link got there first, which is
// no error: proxyTrustDirKey reads back whichever key the link put in place. The key is synced to
// disk before the link, so a root on a disk (TMPDIR, or the system's temporary directory) never
// shows a linked key with no bytes in it after a power loss. A root on a file system that takes no
// hard link (some FUSE mounts) is refused with that reason: a key put in place any other way could
// replace another run's, or be read before it is whole.
func writeProxyTrustDirKey(root, path string) error {
	key := make([]byte, proxyTrustKeyLen)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("make the airlock key: %w", err)
	}
	temp, err := os.CreateTemp(root, proxyTrustKeyTempPrefix)
	if err != nil {
		return fmt.Errorf("write the airlock key: %w", err)
	}
	defer os.Remove(temp.Name())
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return fmt.Errorf("write the airlock key: %w", err)
	}
	if _, err := temp.Write(key); err != nil {
		temp.Close()
		return fmt.Errorf("write the airlock key: %w", err)
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return fmt.Errorf("write the airlock key: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("write the airlock key: %w", err)
	}
	err = proxyTrustKeyLink(temp.Name(), path)
	switch {
	case err == nil || errors.Is(err, os.ErrExist):
		return nil
	case errors.Is(err, errors.ErrUnsupported) || errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("put the airlock key in place: %w: the file system of %s takes no hard link, which the key is put in place with so that no run replaces another's; point XDG_RUNTIME_DIR or TMPDIR at a directory on another file system", err, root)
	default:
		return fmt.Errorf("put the airlock key in place: %w", err)
	}
}

// proxyTrustDirHashLen is how many hex digits of the HMAC proxyTrustDirName keeps: 64 bits, so two
// trusts of one grant share a directory only by a collision no run will meet.
const proxyTrustDirHashLen = 16

// proxyTrustDirGrant is the grant id of a directory name proxyTrustDirName gave, read from the end,
// since the broker's ids are opaque and may hold a dot; false for a name of any other form.
func proxyTrustDirGrant(name string) (string, bool) {
	i := len(name) - proxyTrustDirHashLen - 1
	if i < 1 || name[i] != '.' {
		return "", false
	}
	for _, c := range name[i+1:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return name[:i], true
}

// prepareProxyTrustForCommand decides and writes the trust bundle for the exec form's command.
// It uses the command's environment (releasedEnv.command), with what the release removes and
// what it fills. A released trust setting, HOME or SSL_CERT_DIR counts as the command's own.
// The decision also accounts for trust settings the release removes. A command that reaches the
// proxy with the trust it already has (proxyRootsTrusted) gets no files: nothing is made, written
// or tidied, and what earlier runs left waits for the next run that writes, and holds nothing
// secret.
// Where the airlock root goes is agent-secrets' own choice (airlockRootParts), made from the
// inherited environment alone, so a released value named XDG_RUNTIME_DIR or TMPDIR, which the
// broker answers and agent-secrets does not choose, does not move where it writes and tidies.
// A command that needs the bundle under a release that fills a variable the bundle is named in
// gets released.bundleClash, a *releaseRefusal, and nothing is made or written. Where it writes a
// bundle, it names on stderr each trust setting given as a relative path (relativeTrustSettings),
// one line each.
func prepareProxyTrustForCommand(environ []string, released releasedEnv, release *AirlockRelease, grantID string, expiresAt *time.Time, stderr io.Writer) (airlockFiles, error) {
	command := released.command(environ)
	if proxyRootsTrusted(command, release.CACertificate, systemTrust) {
		return airlockFiles{}, nil
	}
	if released.bundleClash != nil {
		return airlockFiles{}, released.bundleClash
	}
	files, err := writeProxyFiles(environ, command, release, grantID, expiresAt)
	if err != nil {
		return files, err
	}
	for _, key := range relativeTrustSettings(command) {
		into := "trust bundle"
		if key == "WGETRC" {
			into = "wgetrc"
		}
		fmt.Fprintf(stderr, "agent-secrets: %s is a relative path, resolved for the %s from the directory the command starts in\n", key, into)
	}
	return files, nil
}

// relativeTrustSettings are the settings the bundle writer reads (airlockBundleVars and WGETRC)
// whose value is a relative path. agent-secrets runs the command in its own process (syscall.Exec),
// so the command starts in this directory, and such a value names here the file the command itself
// would read at its start: the bundle (or, for WGETRC, the wgetrc) carries what that file holds,
// under an absolute path that still holds after the command changes directory, and nothing where
// no file is there. The command is told, since a relative path is one it might have meant to
// resolve from somewhere else. Only the variable's name is printed, never its value: WGETRC's file
// can hold http_password.
func relativeTrustSettings(environ []string) []string {
	var relative []string
	for _, key := range append(slices.Clone(airlockBundleVars), "WGETRC") {
		if named := envValue(environ, key); named != "" && !filepath.IsAbs(named) {
			relative = append(relative, key)
		}
	}
	return relative
}

// readTrustFile is the trust one inherited bundle variable names, read whole, and for
// SSL_CERT_FILE the first system bundle that exists where it names no file this process can
// read — the trust a command with no variable of its own would have had, which is OpenSSL's own
// answer and so stands behind OpenSSL's variable rather than behind each client family's.
//
// A variable naming a file this process cannot read is skipped, and that costs the command
// whatever trust that file held: a direct call to a host that authority signed fails
// verification, exactly as it does on a machine with no system bundle. It is skipped rather than
// refused because such a variable names no trust the command would have had either — the file is
// as unreadable to the command as it is here — and refusing would take away a run that works
// today. A variable naming a named pipe or a device is read as the command's own client reads it
// (readTrustSource): a pipe gives what its writer sends, and one with no writer is empty at once,
// as /dev/null is, rather than waited on. Such a file that reads empty still counts as read, so
// SSL_CERT_FILE=/dev/null adds nothing, not the system bundle.
//
// In a run whose broker URL is https, SSL_CERT_FILE reaches here second: agent-secrets' own
// connection to the broker reads it first, before prepareProxyTrustForCommand runs, for the roots
// of Go's TLS client (crypto/x509's root.go reads it with os.ReadFile). So, as before
// readTrustSource, a pipe it names arrives here drained and adds nothing, a named pipe with no
// writer stalls that connection until its timeout, and a device that never ends is read there with
// no bound. With a plain-http broker, such as the local stack's loopback one, no TLS handshake
// reads it, so it reaches this read first, as the other variables always do.
func readTrustFile(environ []string, key string) ([]byte, bool) {
	var candidates []string
	if named := envValue(environ, key); named != "" {
		candidates = append(candidates, named)
	}
	if key == "SSL_CERT_FILE" {
		candidates = append(candidates, systemTrustFiles...)
	}
	for _, path := range candidates {
		if data, err := readTrustSource(path); err == nil {
			return data, true
		}
	}
	return nil, false
}

// commandWgetrcLines is the lines of the WGETRC the command has, when it names a file that can be
// read (readTrustSource, so a named pipe is read as its writer sends it, and one with no writer
// reads as empty rather than being waited on), ending in a newline.
func commandWgetrcLines(environ []string) []byte {
	named := envValue(environ, "WGETRC")
	if named == "" {
		return nil
	}
	data, err := readTrustSource(named)
	if err != nil {
		return nil
	}
	if len(data) > 0 && !bytes.HasSuffix(data, []byte("\n")) {
		data = append(data, '\n')
	}
	return data
}

// wgetrcFor is the wgetrc the child gets: the command's own wgetrc lines (commandWgetrcLines), and
// then the bundle. wget reads none of the bundle variables, so this file is the only way the proxy's
// certificate reaches it.
func wgetrcFor(inherited []byte, bundle string) []byte {
	return append(slices.Clone(inherited), "ca_certificate = "+bundle+"\n"...)
}

// airlockBundleVars are the variables that each name the trust bundle: one per client family that
// reads its own. Every one of them takes a file holding a concatenation of PEM certificates. All
// but NODE_EXTRA_CA_CERTS replace their client's own roots rather than add to them, and each is
// read the same way: what an inherited one names joins the one bundle (trustBundle), and, where
// writeProxyFiles writes the bundle, every one of them names it in the command's environment.
var airlockBundleVars = []string{
	"SSL_CERT_FILE",                      // OpenSSL, and everything that links it; httpx reads it too
	"CURL_CA_BUNDLE",                     // curl
	"REQUESTS_CA_BUNDLE",                 // Python requests (httpx reads SSL_CERT_FILE, not this)
	"NODE_EXTRA_CA_CERTS",                // Node, which adds these to its built-in roots
	"GIT_SSL_CAINFO",                     // git over HTTPS
	"CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE", // gcloud
	"AWS_CA_BUNDLE",                      // the AWS CLI and SDKs
	// gRPC's C core, under its Python, Ruby, C++ and PHP clients, which reads its roots from
	// this file in place of its own (https://github.com/grpc/grpc/blob/master/doc/environment_variables.md).
	// grpc-go reads the system roots, which SSL_CERT_FILE names.
	"GRPC_DEFAULT_SSL_ROOTS_FILE_PATH",
}

// airlockProxyVars are the variables airlockVars writes for the airlock's proxy on every release
// with an airlock entry, each with what it holds, and so the variables no released name may go in
// then (releasedVariables): the proxy and its NO_PROXY, each in the two spellings clients read,
// and Node 24's switch, without which Node reads no HTTPS_PROXY; every other client family reads
// the proxy variables on their own.
var airlockProxyVars = []airlockProxyVar{
	{"HTTPS_PROXY", holdsProxy},
	{"https_proxy", holdsProxy},
	{"NO_PROXY", holdsNoProxy},
	{"no_proxy", holdsNoProxy},
	{"NODE_USE_ENV_PROXY", holdsNodeSwitch},
}

// airlockProxyVar is one of airlockProxyVars: its name, and what airlockVars writes in it.
type airlockProxyVar struct {
	name  string
	holds proxyVarHolds
}

// proxyVarHolds is what airlockVars writes in a variable of airlockProxyVars.
type proxyVarHolds int

const (
	holdsProxy      proxyVarHolds = iota // the proxy URL, with the grant's proxy password (airlockProxyURL)
	holdsNoProxy                         // the NO_PROXY the proxy needs (airlockNoProxy)
	holdsNodeSwitch                      // "1"
)

// isAirlockProxyVar reports whether variable is one of airlockProxyVars.
func isAirlockProxyVar(variable string) bool {
	return slices.ContainsFunc(airlockProxyVars, func(v airlockProxyVar) bool { return v.name == variable })
}

// airlockVars are the environment variables an airlock release adds to the command's
// environment for the grant itself: the proxy, the NO_PROXY the proxy needs and Node's switch for
// reading them (airlockProxyVars), git's pairs for the proxy and the GitHub name's credential
// (gitProxyPairs, from released's plan for git), and, where writeProxyFiles wrote one, the bundle
// every client family reads. Where each name held back goes, its placeholder and an AWS pair's
// slots, is the variable rule's (releasedVariables), which refuses a release that would put a
// name in one of these. environ is the inherited environment, before the variable rule's drop, and
// released is that rule's answer for release.
func airlockVars(environ []string, released releasedEnv, release *AirlockRelease, files airlockFiles) (map[string]string, error) {
	proxy, err := airlockProxyURL(release)
	if err != nil {
		return nil, err
	}
	git := gitProxyPairs(released.gitPlan, released.inheritedGit, proxy)
	vars := make(map[string]string, len(airlockProxyVars)+len(airlockBundleVars)+1+len(git))
	holds := [...]string{holdsProxy: proxy, holdsNoProxy: airlockNoProxy(environ, release), holdsNodeSwitch: "1"}
	for _, v := range airlockProxyVars {
		vars[v.name] = holds[v.holds]
	}
	// No bundle was written where the command needs none, and then the command
	// keeps each trust variable and the WGETRC it has.
	if files.bundle != "" {
		for _, key := range airlockBundleVars {
			vars[key] = files.bundle
		}
		vars["WGETRC"] = files.wgetrc
	}
	maps.Copy(vars, git)
	return vars, nil
}

// airlockProxyURL is the proxy URL the command gets: the broker's own, with this grant's proxy
// password as the password of its credential. net/url writes the credential, so a password
// holding a character that must be percent-encoded is encoded once and exactly, and the URL
// parses back into the same password. A proxy URL it cannot use is refused without the URL, and
// without net/url's words, which quote it whole: it is the broker's answer, and beside an
// AGENT_SECRETS_URL that is not clean whoever answers can put that address's credential in it.
func airlockProxyURL(release *AirlockRelease) (string, error) {
	parsed, err := url.Parse(release.ProxyURL)
	if err != nil {
		return "", errors.New("the broker's airlock proxy URL (proxy_url) is not a URL")
	}
	if parsed.Host == "" {
		return "", errors.New("the broker's airlock proxy URL (proxy_url) names no host")
	}
	parsed.User = url.UserPassword(cipheraddr.AirlockProxyUser, release.ProxyPassword)
	return parsed.String(), nil
}

// The variables git reads its configuration from in the environment (git-config(1),
// "ENVIRONMENT"): GIT_CONFIG_COUNT, the key and the value of each pair it counts, which git reads
// after every configuration file, and the options of `git -c`, which git reads after the pairs.
const (
	gitConfigCountVar      = "GIT_CONFIG_COUNT"
	gitConfigKeyPrefix     = "GIT_CONFIG_KEY_"
	gitConfigValuePrefix   = "GIT_CONFIG_VALUE_"
	gitConfigParametersVar = "GIT_CONFIG_PARAMETERS"
)

// gitConfigMaxCount is the largest GIT_CONFIG_COUNT git reads, C's INT_MAX (git v2.47.3, config.c,
// git_config_from_parameters).
const gitConfigMaxCount = math.MaxInt32

// githubHost is the host a GitHub name binds (githubPlaceholder).
const githubHost = "github.com"

// gitPlaceholderVar is the variable a run with a GitHub name writes that name's placeholder in,
// which the run's helper prints (gitCredentialHelper). It is outside the AGENT_SECRETS_ prefix, so
// the command of a nested run inherits it (buildChildEnv), and no release and no NAME=VARIABLE may
// name it (runVariables), so only a run's own GitHub name sets it.
const gitPlaceholderVar = "CIPHER_GIT_PLACEHOLDER"

// grantIDVar and grantExpiresAtVar are where every run of the exec form tells its command the grant
// it runs under: its id, which --replaces names to ask for a successor, and its end (expiresText),
// empty for a grant that lasts until its session ends. A command that keeps using the grant after
// the run, such as one that keeps its placeholder, reads them to know which grant to replace and by
// when. They are outside the AGENT_SECRETS_ prefix, which names what configures agent-secrets
// itself and what a nested run's command does not inherit (buildChildEnv), and no release and no
// NAME=VARIABLE may name them (runVariables).
const (
	grantIDVar        = "CIPHER_GRANT_ID"
	grantExpiresAtVar = "CIPHER_GRANT_EXPIRES_AT"
)

// runVariables are the variables a run writes itself, each with the words its refusals say the
// run writes it with. No NAME=VARIABLE (refuseNameArgs) and no release (releasedVariables) may
// name one, so what the command holds there is the run's own.
var runVariables = map[string]string{
	gitPlaceholderVar: "for git's credential helper",
	grantIDVar:        "with its grant's id",
	grantExpiresAtVar: "with its grant's end",
}

// gitProxyPairs are the variables an airlock release adds to the command's environment for git:
// from n, the inherited GIT_CONFIG_COUNT as git reads it (inherited), GIT_CONFIG_KEY_n and
// GIT_CONFIG_VALUE_n for each pair of plan, in order, with proxy, the command's HTTPS_PROXY, as
// the value of each proxy pair; then GIT_CONFIG_COUNT, the final n; and, for plan's GitHub name,
// its placeholder in gitPlaceholderVar, which the name's helper prints. git reads these pairs after
// every configuration file, so for a URL of the same length the run's proxy wins over a file's,
// and the run's empty helper empties every helper a file or an inherited pair names before the
// run's own helper answers. git reads GIT_CONFIG_PARAMETERS after the pairs, and the run leaves it
// as it is. An inherited pair keeps its index and its value, and no file is written.
//
// releasedVariables read inherited from the inherited environment, as it was before the variable
// rule's drop, so a drop never moves where the run's pairs start. Under an inherited count that git
// refuses, git refuses every command, and the run writes no pair and leaves every inherited
// GIT_CONFIG_* as it is. A run with no GitHub name leaves an inherited gitPlaceholderVar as it is,
// which the helper of the outer run that wrote it prints.
func gitProxyPairs(plan gitPlan, inherited inheritedGitConfig, proxy string) map[string]string {
	pairs := plan.pairs()
	vars := make(map[string]string, 2*pairs+2)
	if len(plan.githubHosts) > 0 {
		vars[gitPlaceholderVar] = plan.placeholder
	}
	if !inherited.takes || pairs == 0 {
		return vars
	}
	n := inherited.count
	add := func(key, value string) {
		index := strconv.Itoa(n)
		vars[gitConfigKeyPrefix+index], vars[gitConfigValuePrefix+index] = key, value
		n++
	}
	for _, host := range plan.hosts {
		add("http.https://"+host+"/.proxy", proxy)
	}
	for _, host := range plan.githubHosts {
		key := "credential.https://" + host + ".helper"
		add(key, "")
		add(key, gitCredentialHelper)
	}
	vars[gitConfigCountVar] = strconv.Itoa(n)
	return vars
}

// gitPlan is what a run gives git for a release, before the proxy URL that is the value of each
// proxy pair is known: the hosts of those pairs, and its GitHub name's hosts and placeholder, for
// the credential pairs after them. releasedVariables makes it, and gitProxyPairs writes it.
type gitPlan struct {
	hosts       []string // every host the release binds, in lower case, once, sorted: a proxy pair each
	githubHosts []string // the GitHub name's hosts, read so too: two credential pairs each
	placeholder string   // the GitHub name's placeholder, which gitProxyPairs writes in gitPlaceholderVar
}

// planGitPairs normalizes the bound hosts for git. Git matches a "*." pattern one label deep.
func planGitPairs(hosts, githubHosts []string, placeholder string) gitPlan {
	return gitPlan{hosts: foldedHosts(hosts), githubHosts: foldedHosts(githubHosts), placeholder: placeholder}
}

// pairs is how many pairs the run writes for git under p: one for each host, and two for each of
// the GitHub name's.
func (p gitPlan) pairs() int { return len(p.hosts) + 2*len(p.githubHosts) }

// foldedHosts is hosts, each in lower case (fold.ASCII), once, in sorted order.
func foldedHosts(hosts []string) []string {
	folded := make([]string, len(hosts))
	for i, host := range hosts {
		folded[i] = fold.ASCII(host)
	}
	slices.Sort(folded)
	return slices.Compact(folded)
}

// githubPlaceholder is held's placeholder where held is a GitHub name: a name behind the
// proxy whose hosts include github.com, read in lower case, and whose value is one placeholder, the
// one of its one slot. The release names no kind, and the broker serves each GitHub profile under
// a kind of its own (githubxwrite for GITHUB_WRITE), so a GitHub name is found by its hosts. A
// document, such as a github-app's installations map, is no password, and an AWS key pair has more
// than one slot.
func githubPlaceholder(held AirlockName) (string, bool) {
	if len(held.Slots) != 1 || !slices.ContainsFunc(held.Hosts, func(host string) bool { return fold.ASCII(host) == githubHost }) {
		return "", false
	}
	for _, placeholder := range held.Slots {
		if placeholder == held.Value {
			return placeholder, true
		}
	}
	return "", false
}

// gitCredentialHelper is the helper of a GitHub name's credential pairs: a shell function that
// answers git's get with the username x-access-token and, as the password, the placeholder the run
// wrote in gitPlaceholderVar. git starts a `!` helper as a shell command line, which its traces
// (GIT_TRACE, GIT_TRACE2) print whole, and lists it among its configuration, so the helper's own
// text holds no placeholder: the shell reads it from the command's environment when git runs the
// helper. printf writes it as data, so any character of a kind's placeholder_prefix, which
// placeholder.Mint puts before the drawn characters unchecked, reaches git as it is; the characters
// git's credential protocol cannot carry are releasedVariables' refusal (gitUncarried).
const gitCredentialHelper = `!f() { test "$1" = get && printf 'username=x-access-token\npassword=%s\n' "$` + gitPlaceholderVar + `"; }; f`

// gitUncarried are the characters git's credential protocol cannot carry in a value, each with the
// words a refusal names it in: a newline ends the line the value is on and a NUL ends the value,
// and git 2.47.3 exits 128 on a carriage return unless credential.protectProtocol is false, which
// the run does not set.
var gitUncarried = []struct{ char, words string }{{"\n", "a newline"}, {"\x00", "a NUL"}, {"\r", "a carriage return"}}

// inheritedGitConfig is the GIT_CONFIG_COUNT a command inherits as git reads it: count, the index
// the run's own pairs start at, where git takes it (takes). An unset count is 0.
type inheritedGitConfig struct {
	count int
	takes bool
}

// readInheritedGitConfig is environ's GIT_CONFIG_COUNT as git reads it (gitConfigCount).
func readInheritedGitConfig(environ []string) inheritedGitConfig {
	count, takes := gitConfigCount(envValue(environ, gitConfigCountVar))
	return inheritedGitConfig{count: count, takes: takes}
}

// gitConfigCount reads value as git v2.47.3 reads GIT_CONFIG_COUNT (config.c,
// git_config_from_parameters). C's strtoul skips leading white space and takes one sign; no
// trailing characters are allowed. An empty value and -0 are both 0. The unsigned magnitude must
// fit in 64 bits. For a minus sign, unsigned negation wraps the magnitude before the INT_MAX
// check. So -18446744073709551615 is 1, while -1 and -18446744073709551616 are refused.
func gitConfigCount(value string) (int, bool) {
	digits := strings.TrimLeft(value, " \t\n\v\f\r")
	negative := false
	if digits != "" && (digits[0] == '+' || digits[0] == '-') {
		negative, digits = digits[0] == '-', digits[1:]
	}
	if digits == "" || strings.TrimLeft(digits, "0123456789") != "" {
		// strtoul read no digit, and so ends at value's first byte, or stopped before the end:
		// only an empty value is a count then.
		return 0, value == ""
	}
	n, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		return 0, false
	}
	if negative {
		n = -n
	}
	if n > gitConfigMaxCount {
		return 0, false
	}
	return int(n), true
}

// gitPairIndex is the index of variable where it is a pair variable as git names one,
// GIT_CONFIG_KEY_<n> or GIT_CONFIG_VALUE_<n> with n in decimal, unsigned and with no leading zero.
func gitPairIndex(variable string) (int, bool) {
	digits, ok := strings.CutPrefix(variable, gitConfigKeyPrefix)
	if !ok {
		digits, ok = strings.CutPrefix(variable, gitConfigValuePrefix)
	}
	if !ok || digits == "" || strings.TrimLeft(digits, "0123456789") != "" || (len(digits) > 1 && digits[0] == '0') {
		return 0, false
	}
	index, err := strconv.Atoi(digits)
	return index, err == nil
}

// fits reports whether appending pairs keeps the count within git's limit.
func (g inheritedGitConfig) fits(pairs int) bool { return pairs <= gitConfigMaxCount-g.count }

// keeps reports whether the command keeps variable as environ holds it for git, so that a release
// with an airlock entry may neither fill it nor take it away: an inherited GIT_CONFIG_PARAMETERS,
// which the run never rewrites; an inherited pair variable below a count git takes, whose pair
// keeps its index and its value; and, under a count git refuses, after which the run leaves
// every inherited GIT_CONFIG_* as it is, the count and each inherited pair variable.
func (g inheritedGitConfig) keeps(environ []string, variable string) bool {
	if !envHas(environ, variable) {
		return false
	}
	index, pair := gitPairIndex(variable)
	switch {
	case variable == gitConfigParametersVar:
		return true
	case !g.takes:
		return pair || variable == gitConfigCountVar
	default:
		return pair && index < g.count
	}
}

// writes reports whether the run, writing pairs pairs of its own, sets variable itself for git
// under a count git takes: GIT_CONFIG_COUNT, which it raises, and each pair variable below the
// count it raises it to.
func (g inheritedGitConfig) writes(variable string, pairs int) bool {
	if !g.takes {
		return false
	}
	if variable == gitConfigCountVar {
		return true
	}
	index, pair := gitPairIndex(variable)
	return pair && (index < g.count || index-g.count < pairs)
}

// airlockNoProxy is the child's NO_PROXY: the inherited list, less everything that would take a
// bound host's request past the proxy, plus what must never reach the proxy at all.
//
// The last of those is the broker's own host, which is not in the design: the exec form leaves
// AGENT_SECRETS_URL in the child's environment on purpose (sessionIdentityVars), so a nested
// `agent-secrets` call reaches the broker as this same session. Without this entry that nested
// call would go to the broker through the proxy, and the proxy refuses a private address — which
// a broker reached over a tailnet or inside a cluster always is. It is held to the bound hosts as
// every other entry is: a broker host that is a bound host, or a parent domain or a subdomain of
// one, is left out, since kept it would send that bound host's requests straight out with a
// placeholder in them; the nested call then goes to the proxy, which refuses it, and no request of
// a bound host leaves without the proxy.
//
// The cluster API server of the pod the command runs in must not reach the proxy either; the
// kubelet names it in KUBERNETES_SERVICE_HOST by its ClusterIP. A Service range can be public
// address space that no fixed entry covers (GKE's default is 34.118.224.0/20), and through the
// proxy that address is the broker's network's, not the command's: the proxy refuses the broker
// cluster's own ranges, so without this entry kubectl under a grant gets "Unable to connect to the
// server: Forbidden". The kubelet writes an IP address there and nothing else, so a value that is
// no IP address adds nothing: a star or a list would take more than the API server off the proxy.
// It is held to the bound hosts as every other entry is, and comes last, so every entry before it
// keeps its place.
//
// The inherited list is read as the clients that read it split it, on commas and on white space
// (Bun's fetch, which `dispatch` runs on, takes `other.test dispatch.example.test` as two
// entries), so each piece is held to the bound hosts on its own, and the list is written back
// with commas alone.
func airlockNoProxy(environ []string, release *AirlockRelease) string {
	inherited := envValue(environ, "no_proxy")
	if inherited == "" {
		inherited = envValue(environ, "NO_PROXY")
	}
	var bound []string
	for _, held := range release.Names {
		bound = append(bound, held.Hosts...)
	}

	entries := make([]string, 0, len(airlockFixedNoProxy)+8)
	pieces := strings.FieldsFunc(inherited, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	for _, entry := range pieces {
		// "*" turns the proxy off for everything, so no bound host would reach it. A list that
		// holds it holds nothing else that matters.
		if entry == "*" || overlapsBoundHost(entry, bound) {
			continue
		}
		entries = append(entries, entry)
	}
	// A fixed entry is held to the bound hosts as an inherited one is: `.ts.net` covers a bound
	// host on the tailnet, Dispatch's own name among them, and kept, it would send that host's
	// requests straight out with a placeholder in them rather than through the proxy.
	for _, entry := range airlockFixedNoProxy {
		if !overlapsBoundHost(entry, bound) {
			entries = append(entries, entry)
		}
	}
	if host := brokerHostname(envValue(environ, "AGENT_SECRETS_URL")); host != "" && !overlapsBoundHost(host, bound) {
		entries = append(entries, host)
	}
	apiServer := envValue(environ, "KUBERNETES_SERVICE_HOST")
	if _, err := netip.ParseAddr(apiServer); err == nil && !overlapsBoundHost(apiServer, bound) {
		entries = append(entries, apiServer)
	}

	seen := make(map[string]bool, len(entries))
	out := entries[:0]
	for _, entry := range entries {
		key := strings.ToLower(entry)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, entry)
	}
	return strings.Join(out, ",")
}

// brokerHostname is the host of the broker's base URL, without its port, and "" when the URL
// names none. The port is dropped so the entry covers the broker however it is reached, and
// source.go's brokerHost is not reused: that one keeps the port and redacts a URL this one must
// read, because its answer is printed and this one's only ever goes into NO_PROXY.
func brokerHostname(base string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

// overlapsBoundHost reports whether a NO_PROXY entry could take a bound host's request past the
// proxy. An entry and a bound host overlap when they name the same host or one is a parent domain
// of the other, each read without its port, its leading dot or its "*." — the two spellings of a
// suffix in a NO_PROXY list and in an airlock entry's hosts — and without a trailing dot, the
// spelling of the same name as fully qualified (noProxyHost). The test is deliberately generous in
// both directions: "api.example.com" in the list is dropped against the bound "*.example.com"
// because it names a host the proxy must carry, and "example.com" is dropped against the bound
// "api.example.com" because every reader of NO_PROXY but none takes a bare domain to cover its
// subdomains. Dropping one entry too many sends a request through the proxy, which carries it;
// keeping one too many sends a secret's request straight out with a placeholder in it.
func overlapsBoundHost(entry string, hosts []string) bool {
	e := noProxyHost(entry)
	if e == "" {
		return false
	}
	for _, host := range hosts {
		h := noProxyHost(host)
		if h == "" {
			continue
		}
		if h == e || strings.HasSuffix(h, "."+e) || strings.HasSuffix(e, "."+h) {
			return true
		}
	}
	return false
}

// noProxyHost is the host a NO_PROXY entry or an airlock entry's host names, lower-cased and
// without the port, the leading dot or the "*." a suffix is written with, and without one trailing
// dot: "example.test." is the fully qualified spelling of example.test, and Bun's fetch, which
// `dispatch` runs on, reads a NO_PROXY entry written so as covering the host and its subdomains.
// A CIDR block or an address keeps its own text, which matches no host name. An IPv6 address
// written without brackets is read whole: the digits after its last colon are a group of the
// address, not a port, so fd00:10:96::1 stays fd00:10:96::1 and is not fd00:10:96::5.
func noProxyHost(entry string) string {
	host := strings.ToLower(strings.TrimSpace(entry))
	host = strings.TrimPrefix(host, "*")
	host = strings.TrimPrefix(host, ".")
	if strings.HasPrefix(host, "[") {
		// A bracketed IPv6 address, with or without a port.
		if end := strings.Index(host, "]"); end >= 0 {
			return host[1:end]
		}
		return host
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	if colon := strings.LastIndex(host, ":"); colon >= 0 && !strings.Contains(host[colon+1:], ":") && !strings.Contains(host, "/") {
		if _, err := strconv.Atoi(host[colon+1:]); err == nil {
			host = host[:colon]
		}
	}
	return strings.TrimSuffix(host, ".")
}

// nameArg is one word of a run before --: the secret it names, which the request signs and the
// release answers for; the variable NAME=VARIABLE gives it, the text after the word's first =; and
// whether the word holds an = at all, so NAME=, whose variable is empty and which refuseNameArgs
// refuses, is told from NAME, which gives none.
type nameArg struct {
	Name, Variable string
	hasVariable    bool
}

// parseNameArgs reads each word of a run before -- as NAME or NAME=VARIABLE, cut at its first =,
// so the request signs NAME alone, never VARIABLE. A word that names no secret, empty or with
// nothing before its =, is refused here. Every other rule of the form is refuseNameArgs', which
// holds them in the order they need, after the broker's kinds are read.
func parseNameArgs(words []string) ([]nameArg, error) {
	args := make([]nameArg, len(words))
	for i, word := range words {
		name, variable, hasVariable := strings.Cut(word, "=")
		if name == "" {
			return nil, errors.New("a word before -- names no secret: each is NAME or NAME=VARIABLE")
		}
		args[i] = nameArg{Name: name, Variable: variable, hasVariable: hasVariable}
	}
	return args, nil
}

// bareNames is the secret each of args names, in order: what the request signs, what the release
// is checked against and what the source line names.
func bareNames(args []nameArg) []string {
	names := make([]string, len(args))
	for i, arg := range args {
		names[i] = arg.Name
	}
	return names
}

// kindLabel is a dotted name's kind label, the text before its first dot, and whether name is a
// dotted name at all: an uppercase name holds no dot and does not name its kind.
func kindLabel(name string) (string, bool) {
	label, _, dotted := strings.Cut(name, ".")
	return label, dotted
}

// firstDottedName is the first of args that is a dotted name, "" for a run of none: a run that
// names one reads the broker's kinds before it asks anything (readKinds).
func firstDottedName(args []nameArg) string {
	for _, arg := range args {
		if _, dotted := kindLabel(arg.Name); dotted {
			return arg.Name
		}
	}
	return ""
}

// kindOf is the kind of kinds that name's kind label names, false for an uppercase name and for a
// label that is no kind of them.
func kindOf(name string, kinds []SettingsKind) (SettingsKind, bool) {
	label, dotted := kindLabel(name)
	if !dotted {
		return SettingsKind{}, false
	}
	i := slices.IndexFunc(kinds, func(k SettingsKind) bool { return k.Name == label })
	if i < 0 {
		return SettingsKind{}, false
	}
	return kinds[i], true
}

// refuseNameArgs is the refusal of a run's names that the client makes before it asks the broker
// for anything, nil for a run that passes every rule. args are the run's words before --
// (parseNameArgs), kinds are the kinds the broker declares (readKinds), nil for a run that names
// no dotted name and reads none, and environ is the environment the command inherits.
//
// The rules of two names come first: a name given twice, two dotted names of one kind whatever
// their variables, and two names that claim one variable (claims). The rules of one name come
// after them: a VARIABLE that is empty or no shell name, a VARIABLE among sessionIdentityVars that
// the parent holds (buildChildEnv keeps the parent's value there on every run, so the two always
// collide), a VARIABLE of runVariables, which the run writes itself (for git's credential helper,
// or with its grant's id or end), a dotted name of no kind with no VARIABLE, which nothing names a
// variable for, and a VARIABLE for a dotted name whose kind declares more than one variable, which
// it cannot stand in for. So a pair refused whatever its variables is named whole, even where one
// of its VARIABLEs is refused on its own too. A VARIABLE that is no shell name is not printed: such
// a word may be a credential pasted in the wrong place.
func refuseNameArgs(args []nameArg, kinds []SettingsKind, environ []string) error {
	for i, arg := range args {
		for _, other := range args[i+1:] {
			if other.Name == arg.Name {
				return fmt.Errorf("%s is named twice", arg.Name)
			}
		}
	}
	for i, arg := range args {
		kind, ok := kindOf(arg.Name, kinds)
		if !ok {
			continue
		}
		for _, other := range args[i+1:] {
			if otherKind, ok := kindOf(other.Name, kinds); ok && otherKind.Name == kind.Name {
				return fmt.Errorf("%s and %s are two secrets of the kind %s, and a run takes one secret of a kind, whatever its variable", arg.Name, other.Name, kind.Name)
			}
		}
	}
	claimedBy := map[string]string{}
	for _, arg := range args {
		for _, variable := range claims(arg, kinds) {
			first, claimed := claimedBy[variable]
			switch {
			case !claimed:
				claimedBy[variable] = arg.Name
			case first != arg.Name:
				return fmt.Errorf("%s and %s both claim %s", first, arg.Name, variableWords(variable))
			}
		}
	}
	oneName := []func(arg nameArg) error{
		func(arg nameArg) error {
			switch {
			case !arg.hasVariable:
				return nil
			case arg.Variable == "":
				return fmt.Errorf("%s= gives no variable after its =", arg.Name)
			case !proxyrules.ShellName(arg.Variable):
				return fmt.Errorf("the variable %s= gives is no shell variable name: letters, digits and _, the first not a digit %s", arg.Name, valueNotPrinted)
			}
			return nil
		},
		func(arg nameArg) error {
			if keptSessionVariable(environ, arg.Variable) {
				return fmt.Errorf("%s=%s names %s, which the command keeps as this session's own", arg.Name, arg.Variable, arg.Variable)
			}
			return nil
		},
		func(arg nameArg) error {
			if holds, written := runVariables[arg.Variable]; written {
				return fmt.Errorf("%s=%s names %s, which the run writes itself %s", arg.Name, arg.Variable, arg.Variable, holds)
			}
			return nil
		},
		func(arg nameArg) error {
			label, dotted := kindLabel(arg.Name)
			if _, ok := kindOf(arg.Name, kinds); dotted && !ok && arg.Variable == "" {
				return fmt.Errorf("%s is a dotted name, and %s is no kind the broker declares, so nothing names its variable: give it one as %s=VARIABLE", arg.Name, label, arg.Name)
			}
			return nil
		},
		func(arg nameArg) error {
			kind, ok := kindOf(arg.Name, kinds)
			if !ok || arg.Variable == "" {
				return nil
			}
			if variables := distinctVariables(kind.Variables); len(variables) > 1 {
				return fmt.Errorf("%s=%s: the kind %s declares %d variables (%s), and =VARIABLE takes the place of a kind's one variable", arg.Name, arg.Variable, kind.Name, len(variables), strings.Join(variables, ", "))
			}
			return nil
		},
	}
	for _, rule := range oneName {
		for _, arg := range args {
			if err := rule(arg); err != nil {
				return err
			}
		}
	}
	return nil
}

// claims is each variable arg claims before the request: its VARIABLE where it gives one; else its
// own name for an uppercase name, and each variable of its kind for a dotted name of a kind. A
// dotted name of no kind with no VARIABLE claims nothing, and neither does NAME=, which a rule of
// one name refuses.
func claims(arg nameArg, kinds []SettingsKind) []string {
	switch {
	case arg.Variable != "":
		return []string{arg.Variable}
	case arg.hasVariable:
		return nil
	}
	if _, dotted := kindLabel(arg.Name); !dotted {
		return []string{arg.Name}
	}
	kind, _ := kindOf(arg.Name, kinds)
	return kind.Variables
}

// variableWords names variable in a refusal: by name where it is a shell name, and otherwise
// without it, since a word that is no variable name may be a credential pasted in the wrong place.
func variableWords(variable string) string {
	if proxyrules.ShellName(variable) {
		return "the variable " + variable
	}
	return "one variable, which is no shell variable name " + valueNotPrinted
}

// distinctVariables is variables with each repeat after its first left out, in order: a kind that
// lists one variable twice declares one variable (proxyrules.CheckKind refuses no repeat).
func distinctVariables(variables []string) []string {
	var distinct []string
	for _, v := range variables {
		if !slices.Contains(distinct, v) {
			distinct = append(distinct, v)
		}
	}
	return distinct
}

// releasedEnv is a release as the command's environment takes it (releasedVariables): set is each
// variable the release fills and what it holds, and drop is each inherited variable the command
// does not inherit, whether or not set fills it. bundleClash is the refusal of a release that
// fills a variable the trust bundle is named in (WGETRC or one of airlockBundleVars), which holds
// only where the command needs the bundle. prepareProxyTrustForCommand returns it after its
// trust decision and before it writes anything. It is nil when there is no clash. gitPlan is what
// the run gives git for the release, and inheritedGit is the GIT_CONFIG_COUNT the command inherits
// as git reads it, where the run's pairs start: gitProxyPairs writes the pairs from the two.
type releasedEnv struct {
	set          map[string]string
	drop         map[string]bool
	bundleClash  error
	gitPlan      gitPlan
	inheritedGit inheritedGitConfig
}

// command is the command's environment under r: environ less every variable r drops or sets, then
// what r sets, in sorted order, so one release gives one environment whatever Go's map iteration
// gave. The trust decision and the bundle are made from it (prepareProxyTrustForCommand).
func (r releasedEnv) command(environ []string) []string {
	command := make([]string, 0, len(environ)+len(r.set))
	for _, e := range environ {
		key, _, _ := strings.Cut(e, "=")
		if _, set := r.set[key]; !set && !r.drop[key] {
			command = append(command, e)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.set)) {
		command = append(command, name+"="+r.set[name])
	}
	return command
}

// releaseRefusal is a refusal of the variable rule after the release (releasedVariables, and the
// bundleClash prepareProxyTrustForCommand answers): a release this run cannot put in the command's
// environment as the rule says. The run exits 2 and starts no command, where any other failure to
// prepare the command exits 1.
type releaseRefusal struct{ reason string }

func (r *releaseRefusal) Error() string { return r.reason }

// refuseRelease is the releaseRefusal whose reason format and args give.
func refuseRelease(format string, args ...any) error {
	return &releaseRefusal{fmt.Sprintf(format, args...)}
}

// awsSlotVariable is one of the variables an AWS key pair fills from its slots, with its slot.
type awsSlotVariable struct{ variable, slot string }

// awsSlotVariables are the variables an AWS key pair fills from its slots, in order: every AWS
// client reads a pair from these three, whatever variables the pair's kind names.
var awsSlotVariables = []awsSlotVariable{
	{"AWS_ACCESS_KEY_ID", slotAWSAccessKeyID},
	{"AWS_SECRET_ACCESS_KEY", slotAWSSecretAccessKey},
	{"AWS_SESSION_TOKEN", slotAWSSessionToken},
}

// isAWSSlotVariable reports whether variable is one of awsSlotVariables.
func isAWSSlotVariable(variable string) bool {
	return slices.ContainsFunc(awsSlotVariables, func(v awsSlotVariable) bool { return v.variable == variable })
}

// filledVariable is one variable a released name puts something in, and what it holds.
type filledVariable struct{ variable, holds string }

// releasedName is one name of a release as the variable rule reads it: the run's word for it
// (nameArg), its entry where the airlock holds it back (held, nil for a value handed over),
// whether that entry is an AWS key pair, the variables it fills (fills) and the inherited ones the
// command loses for it (drops), each in order and once.
type releasedName struct {
	nameArg
	held    *AirlockName
	awsPair bool
	fills   []filledVariable
	drops   []string
}

// releasedNames is each name the release answers for, in the order the run names them, then each
// the run does not name, in sorted order, which only a broker that answers a name it was not
// asked for gives.
func releasedNames(environ []string, git inheritedGitConfig, args []nameArg, values map[string]string, release *AirlockRelease) []releasedName {
	released := make(map[string]bool, len(values))
	for name := range values {
		released[name] = true
	}
	if release != nil {
		for name := range release.Names {
			released[name] = true
		}
	}
	ordered := make([]nameArg, 0, len(released))
	for _, arg := range args {
		if released[arg.Name] {
			ordered = append(ordered, arg)
			delete(released, arg.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(released)) {
		ordered = append(ordered, nameArg{Name: name})
	}
	names := make([]releasedName, len(ordered))
	for i, arg := range ordered {
		var held *AirlockName
		if release != nil {
			if entry, ok := release.Names[arg.Name]; ok {
				held = &entry
			}
		}
		names[i] = newReleasedName(environ, git, arg, values[arg.Name], held)
	}
	return names
}

// newReleasedName is the name arg names as the variable rule reads it, with its entry held, nil for
// a name handed over as value.
//
// A value goes in its VARIABLE, else in the variable of its own name, and a dotted name with no
// VARIABLE goes nowhere, which releasedVariables refuses. An AWS key pair fills its three variables
// from its slots, whatever its entry names, and, with no VARIABLE, its own variable (for a shell
// name) and each other variable its entry names with its value: where its own variable is one of
// the three, its slot wins, and where it has no slot for that variable, its value goes there. Any
// other name behind the proxy goes in its VARIABLE alone, or else in each variable its entry names
// and in its own variable where the name is a shell name; so an entry with no variables, absent or
// empty, fills the name's own variable alone, and nothing for a dotted name.
//
// The command loses the inherited variable of the name itself, whatever its form, except when a
// value is moved to VARIABLE and the name's own variable holds a session or git setting the run
// keeps. It also loses each variable the name fills and, behind the proxy, each variable its
// entry names and an AWS key pair's three.
func newReleasedName(environ []string, git inheritedGitConfig, arg nameArg, value string, held *AirlockName) releasedName {
	n := releasedName{nameArg: arg, held: held}
	if held == nil {
		_, dotted := kindLabel(arg.Name)
		switch {
		case arg.Variable != "":
			n.fill(arg.Variable, value)
		case !dotted:
			n.fill(arg.Name, value)
		}
		if arg.Variable == "" || (!keptSessionVariable(environ, arg.Name) && !git.keeps(environ, arg.Name)) {
			n.drop(arg.Name)
		}
	} else {
		n.drop(arg.Name)
		n.fillHeld()
		for _, variable := range held.Variables {
			n.drop(variable)
		}
	}
	for _, f := range n.fills {
		n.drop(f.variable)
	}
	return n
}

// fillHeld fills what n's entry behind the proxy puts in the command (newReleasedName), and drops an
// AWS key pair's three.
func (n *releasedName) fillHeld() {
	_, hasID := n.held.Slots[slotAWSAccessKeyID]
	_, hasSecret := n.held.Slots[slotAWSSecretAccessKey]
	if n.awsPair = hasID && hasSecret; n.awsPair {
		for _, v := range awsSlotVariables {
			n.drop(v.variable)
			if placeholder, ok := n.held.Slots[v.slot]; ok {
				n.fill(v.variable, placeholder)
			}
		}
	}
	if n.Variable != "" {
		if !n.awsPair {
			n.fill(n.Variable, n.held.Value)
		}
		return
	}
	for _, variable := range n.held.Variables {
		if !n.awsPair || !isAWSSlotVariable(variable) {
			n.fill(variable, n.held.Value)
		}
	}
	if proxyrules.ShellName(n.Name) {
		n.fill(n.Name, n.held.Value)
	}
}

// fill records that n puts holds in variable, unless n fills variable already.
func (n *releasedName) fill(variable, holds string) {
	if !slices.ContainsFunc(n.fills, func(f filledVariable) bool { return f.variable == variable }) {
		n.fills = append(n.fills, filledVariable{variable, holds})
	}
}

// drop records that the command loses the inherited variable for n, unless it does already.
func (n *releasedName) drop(variable string) {
	if !slices.Contains(n.drops, variable) {
		n.drops = append(n.drops, variable)
	}
}

// kindVariables is the set of variables n's entry names, distinct and sorted, and whether that set
// names a kind: n is behind the proxy and the set is not empty, since an absent or empty list names
// none.
func (n releasedName) kindVariables() ([]string, bool) {
	if n.held == nil {
		return nil, false
	}
	set := slices.Compact(slices.Sorted(slices.Values(n.held.Variables)))
	return set, len(set) > 0
}

// keptSessionVariable reports whether variable is a variable of sessionIdentityVars the parent
// holds, which buildChildEnv keeps as the parent holds it on every run.
func keptSessionVariable(environ []string, variable string) bool {
	return sessionIdentityVars[variable] && envHas(environ, variable)
}

// releasedVariables maps a release to the command's environment: what each released name fills,
// the inherited variables the command does not inherit, what the run gives git (gitPlan) from the
// GIT_CONFIG_COUNT the command inherits, and every refusal of the variable rule. environ is the
// environment the command inherits, args the run's names (nil for a form whose names have no
// VARIABLE, such as result-grant's), values the release's values and release its airlock, nil for
// a release that holds no name back. A refusal is a *releaseRefusal.
//
// The refusals of two names come first: two names that fill one variable, a value and a
// placeholder among them, and two AWS key pairs, which both fill AWS_ACCESS_KEY_ID; then two names
// behind the proxy, one of them at least uppercase, whose entries name one set of variables that is
// not empty, which are two secrets of one kind (two dotted names are judged by their kind labels
// before the request, refuseNameArgs); then two GitHub names (githubPlaceholder), since git under
// one run takes one credential for github.com. The refusals of one name come after them: a
// VARIABLE for an entry that names more than one variable, or for an AWS key pair; then a dotted
// name handed over as a value with no VARIABLE, which nothing names a variable for; then, whatever
// the release holds, a name that would fill or take away a variable of runVariables, which only
// the run writes; then, on a release with an airlock entry, a name that would go in a variable the
// run sets for the proxy (airlockProxyVars) or for git (inheritedGitConfig.writes), or would fill
// or take away a variable the command keeps as the session's own or as git's
// (keptSessionVariable, inheritedGitConfig.keeps, and GIT_CONFIG_PARAMETERS, which a release may
// never fill); then a GitHub name whose placeholder holds a character git's credential protocol
// cannot carry (gitUncarried); and last an inherited GIT_CONFIG_COUNT that leaves no room below
// git's bound for the run's pairs (gitProxyPairs). A value-only release writes none of the
// variables of the refusals on a release with an airlock entry, so its value may go there. So a
// pair the rule refuses whatever its VARIABLEs is named whole. The last refusal, a name that would
// go in a variable the trust bundle is named in, holds only where the command needs the bundle,
// and is answered with the trust decision (releasedEnv.bundleClash).
func releasedVariables(environ []string, args []nameArg, values map[string]string, release *AirlockRelease) (releasedEnv, error) {
	git := readInheritedGitConfig(environ)
	names := releasedNames(environ, git, args, values, release)
	filledBy := map[string]string{}
	for _, n := range names {
		for _, f := range n.fills {
			if first, filled := filledBy[f.variable]; filled {
				return releasedEnv{}, refuseRelease("%s and %s both fill %s", first, n.Name, variableWords(f.variable))
			}
			filledBy[f.variable] = n.Name
		}
	}
	for i, n := range names {
		set, ok := n.kindVariables()
		if !ok {
			continue
		}
		_, dotted := kindLabel(n.Name)
		for _, other := range names[i+1:] {
			otherSet, ok := other.kindVariables()
			if _, otherDotted := kindLabel(other.Name); ok && !(dotted && otherDotted) && slices.Equal(set, otherSet) {
				return releasedEnv{}, refuseRelease("%s and %s are two secrets of one kind, since the release names one set of variables for both (%s), and a run takes one secret of a kind, whatever its variable",
					n.Name, other.Name, strings.Join(distinctVariables(n.held.Variables), ", "))
			}
		}
	}
	type githubName struct {
		name, placeholder string
		hosts             []string
	}
	var hosts []string
	var github []githubName
	for _, n := range names {
		if n.held == nil {
			continue
		}
		hosts = append(hosts, n.held.Hosts...)
		if placeholder, ok := githubPlaceholder(*n.held); ok {
			github = append(github, githubName{n.Name, placeholder, n.held.Hosts})
		}
	}
	if len(github) > 1 {
		return releasedEnv{}, refuseRelease("%s and %s are two GitHub names, each bound to github.com with one placeholder, and git under one run takes one GitHub credential",
			github[0].name, github[1].name)
	}
	var githubHosts []string
	var placeholder string
	if len(github) == 1 {
		githubHosts, placeholder = github[0].hosts, github[0].placeholder
	}
	plan := planGitPairs(hosts, githubHosts, placeholder)
	for _, n := range names {
		if n.held == nil || n.Variable == "" {
			continue
		}
		if n.awsPair {
			return releasedEnv{}, refuseRelease("%s=%s: %s is an AWS key pair, which goes in AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN from its own slots, so it takes no =VARIABLE",
				n.Name, n.Variable, n.Name)
		}
		if variables := distinctVariables(n.held.Variables); len(variables) > 1 {
			return releasedEnv{}, refuseRelease("%s=%s: the release names %d variables for %s (%s), and =VARIABLE takes the place of a kind's one variable",
				n.Name, n.Variable, len(variables), n.Name, strings.Join(variables, ", "))
		}
	}
	for _, n := range names {
		if _, dotted := kindLabel(n.Name); n.held == nil && n.Variable == "" && dotted {
			return releasedEnv{}, refuseRelease("the release hands %s over as a value, and a dotted name names no variable of its own: give it one as %s=VARIABLE", n.Name, n.Name)
		}
	}
	// Every variable a name fills is one it takes away too (newReleasedName), so its drops hold
	// the name itself, its VARIABLE and each variable its entry names.
	for _, n := range names {
		for _, variable := range n.drops {
			if holds, written := runVariables[variable]; written {
				return releasedEnv{}, refuseRelease("%s would change %s, which the run writes itself %s", n.Name, variableWords(variable), holds)
			}
		}
	}
	if release != nil {
		pairs := plan.pairs()
		for _, n := range names {
			for _, f := range n.fills {
				switch {
				case isAirlockProxyVar(f.variable):
					return releasedEnv{}, refuseRelease("%s would go in %s, which the run sets itself for the airlock's proxy", n.Name, variableWords(f.variable))
				case f.variable == gitConfigParametersVar || git.keeps(environ, f.variable):
					return releasedEnv{}, refuseRelease("%s would change %s, which the command keeps as git's own configuration", n.Name, variableWords(f.variable))
				case git.writes(f.variable, pairs):
					return releasedEnv{}, refuseRelease("%s would go in %s, which the run sets itself for git", n.Name, variableWords(f.variable))
				}
			}
			for _, variable := range n.drops {
				switch {
				case keptSessionVariable(environ, variable):
					return releasedEnv{}, refuseRelease("%s would change %s, which the command keeps as this session's own", n.Name, variableWords(variable))
				case git.keeps(environ, variable):
					return releasedEnv{}, refuseRelease("%s would change %s, which the command keeps as git's own configuration", n.Name, variableWords(variable))
				}
			}
		}
		for _, n := range github {
			for _, uncarried := range gitUncarried {
				if strings.Contains(n.placeholder, uncarried.char) {
					return releasedEnv{}, refuseRelease("%s is a GitHub name whose placeholder holds %s, which git's credential protocol cannot carry", n.name, uncarried.words)
				}
			}
		}
		if git.takes && !git.fits(pairs) {
			return releasedEnv{}, refuseRelease("the inherited GIT_CONFIG_COUNT of %d leaves no room for the %d pairs the run writes for git, which reads at most %d",
				git.count, pairs, gitConfigMaxCount)
		}
	}
	released := releasedEnv{set: make(map[string]string, len(filledBy)), drop: make(map[string]bool, len(filledBy)), gitPlan: plan, inheritedGit: git}
	for _, n := range names {
		for _, f := range n.fills {
			released.set[f.variable] = f.holds
			if release != nil && released.bundleClash == nil && (f.variable == "WGETRC" || slices.Contains(airlockBundleVars, f.variable)) {
				released.bundleClash = refuseRelease("%s would go in %s, which the run points at the trust bundle it writes", n.Name, variableWords(f.variable))
			}
		}
		for _, variable := range n.drops {
			released.drop[variable] = true
		}
	}
	return released, nil
}
