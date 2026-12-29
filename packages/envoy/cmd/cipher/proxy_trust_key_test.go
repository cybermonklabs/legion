package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func unkeyedTrustDigest(environ []string, caPEM string) string {
	h := sha256.New()
	writeProxyTrustDirInput(h, trustBundle(environ, caPEM), commandWgetrcLines(environ), nil, nil)
	return hex.EncodeToString(h.Sum(nil))[:proxyTrustDirHashLen]
}

func TestProxyTrustDirNameLetsNoPrintedNameTestAPasswordGuess(t *testing.T) {
	t.Parallel()
	wgetrc, secrets := inheritedWgetrc(t)
	environ := []string{"XDG_RUNTIME_DIR=" + t.TempDir(), wgetrc}
	release := testRelease("AIRLOCK_ME", []string{"api.example.com"}, nil)
	if lines := commandWgetrcLines(environ); !bytes.Contains(lines, []byte(secrets[1])) {
		t.Fatalf("the inherited wgetrc lines %q do not hold the planted password, so nothing here tests a guess of it", lines)
	}
	plain := unkeyedTrustDigest(environ, release.CACertificate)

	var stderr strings.Builder
	files, err := prepareProxyTrustForCommand(environ, releasedEnv{}, release, "grant-one", nil, &stderr)
	if err != nil {
		t.Fatalf("prepareProxyTrustForCommand: %v", err)
	}
	if files.bundle == "" {
		t.Fatal("the run wrote no bundle, so it named no directory to check")
	}
	vars, err := airlockVars(environ, releasedOf(t, environ, nil, release), release, files)
	if err != nil {
		t.Fatalf("airlockVars: %v", err)
	}
	seen := map[string]string{"the directory name": filepath.Base(filepath.Dir(files.bundle)), "stderr": stderr.String()}
	for key, value := range vars {
		seen["the command's "+key] = value
	}
	for what, text := range seen {
		if strings.Contains(text, plain) {
			t.Errorf("%s holds %s, the plain SHA-256 of the trust, which a guess of the wgetrc's password can reproduce: %q", what, plain, text)
		}
	}
}

func TestProxyTrustDirNameTellsTheBundleFromTheWgetrc(t *testing.T) {
	t.Parallel()
	key := bytes.Repeat([]byte{0x5a}, proxyTrustKeyLen)
	for _, pair := range [][2][2]string{
		{{"ab", "c"}, {"a", "bc"}},
		{{"a", "b\x00c"}, {"a\x00b", "c"}},
	} {
		first := proxyTrustDirName(key, "grant-one", []byte(pair[0][0]), []byte(pair[0][1]), nil, nil)
		if other := proxyTrustDirName(key, "grant-one", []byte(pair[1][0]), []byte(pair[1][1]), nil, nil); other == first {
			t.Errorf("the bundle %q with the wgetrc %q and the bundle %q with the wgetrc %q both take %s", pair[0][0], pair[0][1], pair[1][0], pair[1][1], first)
		}
		if again := proxyTrustDirName(key, "grant-one", []byte(pair[0][0]), []byte(pair[0][1]), nil, nil); again != first {
			t.Errorf("the same trust took %s and then %s", first, again)
		}
	}
	type files struct {
		wgetrc             string
		curlrc, proxyRoots []byte
	}
	for _, pair := range [][2]files{
		{{"a", nil, nil}, {"a", []byte{}, []byte{}}},
		{{"ab", nil, nil}, {"a", []byte("b"), []byte{}}},
		{{"a\x01b", nil, nil}, {"a", []byte("b"), []byte{}}},
		{{"a", []byte("b"), []byte("root one")}, {"a", []byte("b"), []byte("root two")}},
		{{"a", []byte("bc"), []byte("d")}, {"a", []byte("b"), []byte("cd")}},
	} {
		first := proxyTrustDirName(key, "grant-one", []byte("a bundle"), []byte(pair[0].wgetrc), pair[0].curlrc, pair[0].proxyRoots)
		if other := proxyTrustDirName(key, "grant-one", []byte("a bundle"), []byte(pair[1].wgetrc), pair[1].curlrc, pair[1].proxyRoots); other == first {
			t.Errorf("the wgetrc %q, curlrc %q and roots %q and the wgetrc %q, curlrc %q and roots %q both take %s",
				pair[0].wgetrc, pair[0].curlrc, pair[0].proxyRoots, pair[1].wgetrc, pair[1].curlrc, pair[1].proxyRoots, first)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestProxyTrustDirKeyIsTheKeyItsRootHolds(t *testing.T) {
	t.Parallel()
	release := testRelease("AIRLOCK_ME", nil, nil)
	planted := bytes.Repeat([]byte{0x5a}, proxyTrustKeyLen)
	runtimeDir := t.TempDir()
	environ := []string{"XDG_RUNTIME_DIR=" + runtimeDir}
	root := filepath.Join(runtimeDir, "agent-secrets", "airlock")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, proxyTrustKeyFile), planted, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, environ []string) airlockFiles {
		t.Helper()
		files, err := prepareAirlock(environ, release, "grant-one", nil)
		if err != nil {
			t.Fatalf("prepareAirlock: %v", err)
		}
		return files
	}

	first := run(t, environ)
	want := proxyTrustDirName(planted, "grant-one", trustBundle(environ, release.CACertificate), commandWgetrcLines(environ), nil, nil)
	if got := filepath.Base(filepath.Dir(first.bundle)); got != want {
		t.Errorf("the directory is %s, want %s, the name the root's key gives this trust", got, want)
	}
	direct, err := prepareProxyTrustForCommand(environ, releasedEnv{tlsProxy: "airlock.example:8443"}, release, "grant-one", nil, io.Discard)
	if err != nil {
		t.Fatalf("prepareProxyTrustForCommand: %v", err)
	}
	written := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read what the run wrote: %v", err)
		}
		return data
	}
	wgetrcLines := bytes.TrimSuffix(written(direct.wgetrc), []byte("ca_certificate = "+direct.bundle+"\n"))
	curlrcForm := bytes.ReplaceAll(written(direct.curlrc), []byte(`"`+direct.proxyRoots+`"`), []byte(`""`))
	curlrcForm = bytes.ReplaceAll(curlrcForm, []byte(`"`+direct.proxyCAPath+`"`), []byte(`""`))
	wantDirect := proxyTrustDirName(planted, "grant-one", written(direct.bundle), wgetrcLines, curlrcForm, written(direct.proxyRoots))
	if got := filepath.Base(filepath.Dir(direct.bundle)); got != wantDirect {
		t.Errorf("the TLS port's directory is %s, want %s, the name the root's key gives the files the run wrote there", got, wantDirect)
	}
	if second := run(t, environ); filepath.Dir(second.bundle) != filepath.Dir(first.bundle) {
		t.Errorf("a second run of the same trust got %s, want the first run's directory %s", filepath.Dir(second.bundle), filepath.Dir(first.bundle))
	}
	if data, err := os.ReadFile(filepath.Join(root, proxyTrustKeyFile)); err != nil || !bytes.Equal(data, planted) {
		t.Errorf("the root's key changed or went (read error %v)", err)
	}

	otherDir := t.TempDir()
	other := []string{"XDG_RUNTIME_DIR=" + otherDir}
	made := run(t, other)
	keyPath := filepath.Join(otherDir, "agent-secrets", "airlock", proxyTrustKeyFile)
	info, err := os.Lstat(keyPath)
	if err != nil {
		t.Fatalf("a root with no key got none: %v", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() != proxyTrustKeyLen {
		t.Errorf("the key made is %v of %d bytes, want a %d-byte regular file only this user can read", info.Mode(), info.Size(), proxyTrustKeyLen)
	}
	if filepath.Base(filepath.Dir(made.bundle)) == want {
		t.Errorf("a root with a key of its own named the same trust %s, as the planted key does", want)
	}
	if again := run(t, other); filepath.Dir(again.bundle) != filepath.Dir(made.bundle) {
		t.Errorf("a second run under the root that made its key got %s, want %s", filepath.Dir(again.bundle), filepath.Dir(made.bundle))
	}
}

func TestProxyTrustDirKeyRefusesAKeyItDidNotWrite(t *testing.T) {
	t.Parallel()
	good := bytes.Repeat([]byte{0x5a}, proxyTrustKeyLen)
	elsewhere := writeLoginFile(t, "key", string(good))
	for _, row := range []struct {
		name    string
		plant   func(t *testing.T, path string)
		refused bool
	}{
		{"readable by others", writeKey(good, 0o644), true},
		{"31 bytes", writeKey(good[:proxyTrustKeyLen-1], 0o600), true},
		{"33 bytes", writeKey(append(bytes.Clone(good), 0x5a), 0o600), true},
		{"a directory", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"a symbolic link to a good key", func(t *testing.T, path string) {
			if err := os.Symlink(elsewhere, path); err != nil {
				t.Skipf("no symbolic link here: %v", err)
			}
		}, true},
		{"control: 32 bytes of mode 0600", writeKey(good, 0o600), false},
		{"control: 32 bytes of mode 0400", writeKey(good, 0o400), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			runtimeDir := t.TempDir()
			root := filepath.Join(runtimeDir, "agent-secrets", "airlock")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, proxyTrustKeyFile)
			row.plant(t, path)
			before, _ := os.Lstat(path)

			_, err := prepareAirlock([]string{"XDG_RUNTIME_DIR=" + runtimeDir}, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
			if !row.refused {
				if err != nil {
					t.Fatalf("prepareAirlock refused a key this CLI could have written: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("prepareAirlock used a key this CLI did not write")
			}
			if !strings.Contains(err.Error(), "the airlock key "+path) {
				t.Errorf("the refusal %q does not name the key %s", err, path)
			}
			entries, _ := os.ReadDir(root)
			for _, entry := range entries {
				if _, ok := proxyTrustDirGrant(entry.Name()); ok {
					t.Errorf("the refused run made the grant directory %s", entry.Name())
				}
			}
			if after, err := os.Lstat(path); err != nil || after.Mode() != before.Mode() || after.Size() != before.Size() {
				t.Errorf("the refused key changed or went (stat error %v)", err)
			}
		})
	}
}

func writeKey(data []byte, perm os.FileMode) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := testexec.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, perm); err != nil {
			t.Fatal(err)
		}
	}
}

// TestProxyTrustDirKeyRefusesAKeyAnotherUserOwns: the root is this user's alone, so a key file
// another user owns is one this CLI did not write, and it is refused with its path and its owner;
// the control, the same file owned by this user, is used. The owner is one a test cannot make,
// so fileOwner stands it in for the key file alone.
//
//nolint:paralleltest // swaps fileOwner
func TestProxyTrustDirKeyRefusesAKeyAnotherUserOwns(t *testing.T) {
	stranger := os.Getuid() + 4242
	for _, row := range []struct {
		name    string
		owner   int
		refused bool
	}{
		{"owned by another user", stranger, true},
		{"control: owned by this user", os.Getuid(), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			runtimeDir := t.TempDir()
			root := filepath.Join(runtimeDir, "agent-secrets", "airlock")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, proxyTrustKeyFile)
			writeKey(bytes.Repeat([]byte{0x5a}, proxyTrustKeyLen), 0o600)(t, path)
			original := fileOwner
			fileOwner = func(info os.FileInfo) (int, bool) {
				if info.Name() == proxyTrustKeyFile {
					return row.owner, true
				}
				return original(info)
			}
			t.Cleanup(func() { fileOwner = original })

			_, err := prepareAirlock([]string{"XDG_RUNTIME_DIR=" + runtimeDir}, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
			if !row.refused {
				if err != nil {
					t.Fatalf("prepareAirlock refused a key this user owns: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("prepareAirlock used a key another user owns")
			}
			if want := fmt.Sprintf("uid %d", stranger); !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal %q does not name the key %s and its owner (%s)", err, path, want)
			}
		})
	}
}

// TestProxyTrustDirKeyNamesTheReasonWhereTheRootTakesNoHardLink: the key is put in place with a hard
// link, which never replaces a key another run put there first. A root on a file system that takes
// no hard link (some FUSE mounts answer EPERM or ENOTSUP) gets a refusal that names the root, the
// reason and the way out, and leaves no key, no temporary key and no grant directory behind.
// proxyTrustKeyLink stands the file system in.
//
//nolint:paralleltest // swaps proxyTrustKeyLink
func TestProxyTrustDirKeyNamesTheReasonWhereTheRootTakesNoHardLink(t *testing.T) {
	for _, row := range []struct {
		name string
		err  error
	}{
		{"not supported", errors.ErrUnsupported},
		{"not permitted", fs.ErrPermission},
	} {
		t.Run(row.name, func(t *testing.T) {
			original := proxyTrustKeyLink
			proxyTrustKeyLink = func(oldname, newname string) error {
				return &os.LinkError{Op: "link", Old: oldname, New: newname, Err: row.err}
			}
			t.Cleanup(func() { proxyTrustKeyLink = original })
			runtimeDir := t.TempDir()
			root := filepath.Join(runtimeDir, "agent-secrets", "airlock")

			_, err := prepareAirlock([]string{"XDG_RUNTIME_DIR=" + runtimeDir}, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
			if err == nil {
				t.Fatal("prepareAirlock answered files with no key in place")
			}
			for _, want := range []string{root, "hard link", "XDG_RUNTIME_DIR", "TMPDIR"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal %q does not name %q", err, want)
				}
			}
			entries, _ := os.ReadDir(root)
			for _, entry := range entries {
				t.Errorf("the refused run left %s in the root", entry.Name())
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTidyAirlockDirsSweepsAKeyLeftOverByAKilledRun(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Now()
	long := now.Add(-2 * airlockBuildLifetime)
	plant := func(name string, at time.Time) string {
		t.Helper()
		path := filepath.Join(root, name)
		writeKey(bytes.Repeat([]byte{0x5a}, proxyTrustKeyLen), 0o600)(t, path)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		return path
	}
	left := plant(proxyTrustKeyTempPrefix+"123", long)
	young := plant(proxyTrustKeyTempPrefix+"456", now)
	key := plant(proxyTrustKeyFile, long)
	other := plant("something-else", long)

	tidyAirlockDirs(root, "grant-one", now)

	if _, err := os.Lstat(left); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the temporary key a killed run left is still there (stat error %v)", err)
	}
	for _, path := range []string{young, key, other} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s is gone, want it kept: %v", filepath.Base(path), err)
		}
	}
}
