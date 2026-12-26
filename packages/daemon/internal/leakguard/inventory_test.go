package leakguard

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const (
	nextTag          = "leak-check-v82"
	nextOptions      = "gh-value-options.json"
	theInventory     = leakguardtest.InventoryPath
	installInventory = ".install-files.txt"
)

const nextInventory = `home public-leak-check.sh
home public_leak_check.py
shared leak-check-tests.py
home README.md
home must-pass-lines.txt
shared revert-gate/run.py
home gitleaks.toml 69
shared gh-value-options.json 69 81
home gh-value-options.json 82
`

var nextHomeFiles = []string{"public-leak-check.sh", "public_leak_check.py", "README.md", "must-pass-lines.txt", "gitleaks.toml", nextOptions}

func nextCheck(launcher string) map[string]leakguardtest.Member {
	files := theCheck(launcher)
	files["gitleaks.toml"] = leakguardtest.Member{Body: "title = 'the next tag'\n", Mode: 0o644}
	files[nextOptions] = leakguardtest.Member{Body: `{"pr comment":["--body","--body-file"]}` + "\n", Mode: 0o644}
	return files
}

func homeDigest(t *testing.T, files map[string]leakguardtest.Member, names []string) string {
	t.Helper()
	var lines strings.Builder
	for _, name := range names {
		member, held := files[name]
		if !held {
			t.Fatalf("the fixture holds no %s to digest", name)
		}
		fmt.Fprintf(&lines, "%x  %s\n", sha256.Sum256([]byte(member.Body)), name)
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(lines.String())))
}

func needsOptionsBeside(record string) string {
	return `#!/bin/sh
beside="$(dirname "$0")/` + nextOptions + `"
if [ ! -f "$beside" ]; then
  echo "LEAK CHECK ERROR: $beside is missing, so the check could not start" >&2
  exit 2
fi
if [ "$1" = --help ]; then
  echo '# Usage: check-public-text FILE..., --commits REV..., --tree DIR, gh-guard ARGS, or REMOTE URL.'
  exit 1
fi
cat >/dev/null 2>&1
printf '%s %s\n' "$0" "$1" >>` + shellprefix.Literal(record) + `
exit 0
`
}

const refusesByOptionsBeside = `#!/bin/sh
beside="$(dirname "$0")/` + nextOptions + `"
if [ ! -f "$beside" ]; then
  echo "LEAK CHECK ERROR: $beside is missing, so the check could not start" >&2
  exit 2
fi
cat >/dev/null 2>&1
echo "LEAK CHECK: refusing this gh call under the value options $(cat "$beside")"
exit 3
`

func runsOf(t *testing.T, record string) []string {
	t.Helper()
	recorded, err := os.ReadFile(record)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(recorded), "\n"), "\n")
}

var aGhWrite = GhRequest{Args: []string{"pr", "comment", "1", "--body", "a body"}, Repo: "invented-org/invented-repo", Sent: &GhSent{}}

func TestATagWhoseInventoryNamesAnotherHomeFileRunsItsCheckWithThatFile(t *testing.T) {
	t.Parallel()
	record := filepath.Join(t.TempDir(), "runs")
	files := nextCheck(needsOptionsBeside(record))
	want := homeDigest(t, files, nextHomeFiles)
	raw := leakguardtest.TaggedTarball(t, files, nextInventory)
	fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, _ string) { _, _ = w.Write(raw) })
	var mints atomic.Int32
	served, err := sourceOver(fake.url, &mints).Get(bound(t), nextTag)
	if err != nil {
		t.Fatalf("the daemon's read of %s: %v", nextTag, err)
	}
	if served.ManifestSHA256 != want {
		t.Fatalf("the daemon read %s under the manifest digest %s, want %s, the digest of the home files its %s names for it: %q",
			nextTag, served.ManifestSHA256, want, theInventory, nextHomeFiles)
	}
	env := append(fixtureenv.Isolated(t.TempDir()), TagVariable+"="+nextTag, CheckerVar+"="+want)
	installed := func(t *testing.T) (string, string) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "leak-check")
		if _, err := install(t, dir, nextTag, served.Body); err != nil {
			t.Fatalf("the launcher's install of %s: %v", nextTag, err)
		}
		return dir, filepath.Join(dir, checkName)
	}

	t.Run("the guard's private copy holds the home files the inventory names and nothing else", func(t *testing.T) {
		dir, check := installed(t)
		if got, err := Installed(env, dir); err != nil || got != check {
			t.Fatalf("Installed under the inventory's digest = %q, %v; want the check at %s", got, err, check)
		}
		run, err := New(Options{Check: check, Env: env, PrivateCopyBase: t.TempDir()}).sharedCheck(WhatGhCall)
		if err != nil {
			t.Fatalf("the guard's copy of %s: %v", nextTag, err)
		}
		defer run.remove()
		if got, want := slices.Sorted(slices.Values(entriesOf(t, run.dir))), slices.Sorted(slices.Values(nextHomeFiles)); !slices.Equal(got, want) {
			t.Fatalf("the private copy holds %q, want the home files of %s alone, %q", got, nextTag, want)
		}
		for _, name := range nextHomeFiles {
			if body, err := os.ReadFile(filepath.Join(run.dir, name)); err != nil || string(body) != files[name].Body {
				t.Errorf("the private copy's %s = %q, %v; want the bytes the tag holds, %q", name, body, err, files[name].Body)
			}
		}
	})

	t.Run("the gh guard runs the check from that copy and the check finishes", func(t *testing.T) {
		_, check := installed(t)
		private := t.TempDir()
		before := len(runsOf(t, record))
		answer, err := New(Options{Check: check, Env: env, PrivateCopyBase: private}).GhCall(bound(t), aGhWrite)
		if err != nil {
			t.Fatalf("the gh call under %s = %v, want it cleared by the check run from the guard's private copy", nextTag, err)
		}
		if answer.Read != GhReadNoRules {
			t.Errorf("the gh call's read is %v, want %v: no rule file is named", answer.Read, GhReadNoRules)
		}
		runs := runsOf(t, record)[before:]
		if len(runs) != 1 {
			t.Fatalf("the check ran %d times for the call (%q), want once", len(runs), runs)
		}
		path, mode, _ := strings.Cut(runs[0], " ")
		if filepath.Base(path) != checkName || filepath.Dir(filepath.Dir(path)) != private || mode != "gh-guard" {
			t.Fatalf("the check ran as %q, want %s gh-guard from a copy under the guard's private base %s", runs[0], checkName, private)
		}
	})

	refused := func(t *testing.T, dir, check, says string) {
		t.Helper()
		_, err := Installed(env, dir)
		if failed := setupFailure(t, err); failed.What != installWhat || !strings.Contains(failed.Why, says) {
			t.Errorf("Installed = %v, want the install refused, saying %q", err, says)
		}
		before := len(runsOf(t, record))
		_, err = New(Options{Check: check, Env: env, PrivateCopyBase: t.TempDir()}).GhCall(bound(t), aGhWrite)
		if failed := setupFailure(t, err); failed.Why != whyOtherCheck || !strings.Contains(failed.Error(), says) {
			t.Errorf("the gh call = %v, want it refused as %q, saying %q", err, whyOtherCheck, says)
		}
		if runs := runsOf(t, record)[before:]; len(runs) != 0 {
			t.Errorf("the check ran %q for a refused install, want it never run", runs)
		}
	}

	t.Run("an install that lacks a home file its inventory names is refused naming the file", func(t *testing.T) {
		dir, check := installed(t)
		if err := os.Remove(filepath.Join(dir, nextOptions)); err != nil {
			t.Fatal(err)
		}
		refused(t, dir, check, nextOptions+": ")
	})

	t.Run("an install whose inventory is gone is refused naming the inventory", func(t *testing.T) {
		dir, check := installed(t)
		if err := os.Remove(filepath.Join(dir, installInventory)); err != nil {
			t.Fatalf("the install holds no %s, the copy of its tag's %s: %v", installInventory, theInventory, err)
		}
		refused(t, dir, check, installInventory+", the install's copy of its tag's "+theInventory+": the install holds none")
	})

	t.Run("an install whose inventory drops a home file is refused", func(t *testing.T) {
		dir, check := installed(t)
		shorter := strings.Replace(nextInventory, "home "+nextOptions+" 82\n", "", 1)
		if err := os.WriteFile(filepath.Join(dir, installInventory), []byte(shorter), 0o644); err != nil {
			t.Fatal(err)
		}
		refused(t, dir, check, "has the manifest digest ")
	})
}

func TestTheGuardRunsTheCheckWithEveryHomeFileItsInstallsInventoryNames(t *testing.T) {
	t.Parallel()
	installAt := func(t *testing.T, launcher string) (string, []string) {
		t.Helper()
		files := nextCheck(launcher)
		dir := filepath.Join(t.TempDir(), "leak-check")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, member := range files {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := testexec.WriteFile(filepath.Join(dir, name), []byte(member.Body), os.FileMode(member.Mode)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, installInventory), []byte(nextInventory), 0o644); err != nil {
			t.Fatal(err)
		}
		env := append(fixtureenv.Isolated(t.TempDir()), TagVariable+"="+nextTag, CheckerVar+"="+homeDigest(t, files, nextHomeFiles))
		return filepath.Join(dir, checkName), env
	}

	t.Run("a check that needs the file beside it clears the call", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "runs")
		check, env := installAt(t, needsOptionsBeside(record))
		private := t.TempDir()
		if _, err := New(Options{Check: check, Env: env, PrivateCopyBase: private}).GhCall(bound(t), aGhWrite); err != nil {
			t.Fatalf("the gh call = %v, want it cleared by the check run with %s beside it", err, nextOptions)
		}
		runs := runsOf(t, record)
		if len(runs) != 1 || !strings.HasPrefix(runs[0], private+string(filepath.Separator)) {
			t.Fatalf("the check ran as %q, want once from a copy under the guard's private base %s", runs, private)
		}
	})

	t.Run("a check's refusal that reads the file beside it refuses the call", func(t *testing.T) {
		check, env := installAt(t, refusesByOptionsBeside)
		_, err := New(Options{Check: check, Env: env, PrivateCopyBase: t.TempDir()}).GhCall(bound(t), aGhWrite)
		refusedBy := refusal(t, err)
		want := "LEAK CHECK: refusing this gh call under the value options " + strings.TrimSuffix(nextCheck("")[nextOptions].Body, "\n")
		if refusedBy.By != bySharedCheck || !slices.Equal(refusedBy.Lines, []string{want}) {
			t.Fatalf("the refusal is by %q with %q, want the shared check's, %q", refusedBy.By, refusedBy.Lines, want)
		}
	})
}

func TestADeploymentNamingTheFixedListsDigestForATagWithAnotherHomeFileIsRefusedBeforeTheCheckRuns(t *testing.T) {
	t.Parallel()
	record := filepath.Join(t.TempDir(), "runs")
	files := nextCheck(needsOptionsBeside(record))
	fixed := homeDigest(t, files, nextHomeFiles[:5])
	raw := leakguardtest.TaggedTarball(t, files, nextInventory)
	body, manifest, err := PackTarballManifest(nextTag, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("pack %s: %v", nextTag, err)
	}
	if manifest == fixed {
		t.Fatalf("the daemon read %s under %s, the digest of the five files before %s: a deployment that names it would run a copy without %s",
			nextTag, manifest, nextOptions, nextOptions)
	}
	dir := filepath.Join(t.TempDir(), "leak-check")
	if _, err := install(t, dir, nextTag, body); err != nil {
		t.Fatalf("the launcher's install of %s: %v", nextTag, err)
	}
	env := append(fixtureenv.Isolated(t.TempDir()), TagVariable+"="+nextTag, CheckerVar+"="+fixed)
	if _, err := Installed(env, dir); err == nil {
		t.Error("Installed accepted the digest of the files before " + nextOptions + ", want the install refused")
	}
	_, err = New(Options{Check: filepath.Join(dir, checkName), Env: env, PrivateCopyBase: t.TempDir()}).GhCall(bound(t), aGhWrite)
	if failed := setupFailure(t, err); failed.Why != whyOtherCheck {
		t.Fatalf("the gh call = %v, want it refused as %q before the check runs", err, whyOtherCheck)
	}
	if runs := runsOf(t, record); len(runs) != 0 {
		t.Errorf("the check ran %q, want it never run", runs)
	}
}

func TestThePackDigestsTheHomeFilesItsTagsInventoryNames(t *testing.T) {
	t.Parallel()
	files := nextCheck(answersItsHelp)
	files["legacy-notes.txt"] = leakguardtest.Member{Body: "notes the checks from 69 to 81 read\n", Mode: 0o644}
	published := "# rows: home|shared NAME [FROM [TO]]\n\n" + strings.Replace(nextInventory, "home README.md\n", "home\tREADME.md\n", 1)
	bounded := strings.Replace(nextInventory, "home gitleaks.toml 69\n", "home gitleaks.toml 69\nhome legacy-notes.txt 69 81\n", 1)
	withNotes := []string{"public-leak-check.sh", "public_leak_check.py", "README.md", "must-pass-lines.txt", "gitleaks.toml", "legacy-notes.txt"}
	for _, tc := range []struct {
		name, tag, inventory string
		names                []string
		fixed                bool
	}{
		{"before the first FROM", "leak-check-v68", published, nextHomeFiles[:4], true},
		{"at the first FROM", "leak-check-v69", published, nextHomeFiles[:5], true},
		{"before a later FROM", "leak-check-v81", published, nextHomeFiles[:5], true},
		{"at a later FROM", nextTag, published, nextHomeFiles, false},
		{"before a home row's FROM", "leak-check-v68", bounded, nextHomeFiles[:4], true},
		{"at a home row's TO", "leak-check-v81", bounded, withNotes, false},
		{"past a home row's TO", nextTag, bounded, nextHomeFiles, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, digest, err := PackTarballManifest(tc.tag, bytes.NewReader(leakguardtest.TaggedTarball(t, files, tc.inventory)))
			if err != nil {
				t.Fatalf("pack %s: %v", tc.tag, err)
			}
			if want := homeDigest(t, files, tc.names); digest != want {
				t.Fatalf("the digest of %s is %s, want %s, the digest of %q", tc.tag, digest, want, tc.names)
			}
			if tc.fixed {
				fixed, err := Manifest(tc.tag, func(name string) ([]byte, error) {
					member, held := files[name]
					if !held {
						return nil, os.ErrNotExist
					}
					return []byte(member.Body), nil
				})
				if err != nil || fixed != digest {
					t.Errorf("the digest of %s is %s, and of its fixed list %s (%v): want the digest a deployment already names", tc.tag, digest, fixed, err)
				}
			}
			members := membersOf(t, body)
			want := append(slices.Collect(maps.Keys(files)), installInventory)
			if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
				t.Fatalf("the pack holds %q, want the directory's own files and %s, %q", got, installInventory, want)
			}
			if got := members[installInventory]; got.typeflag != tar.TypeReg || got.body != tc.inventory {
				t.Errorf("the pack's %s is (type %q, %q), want a regular file of the tag's %s, %q", installInventory, got.typeflag, got.body, theInventory, tc.inventory)
			}
		})
	}
}

func TestATagFromV60WithoutItsInventoryIsRefused(t *testing.T) {
	t.Parallel()
	files := nextCheck(answersItsHelp)
	raw := leakguardtest.GitHubTarball(t, files)
	_, digest, err := PackTarballManifest("leak-check-v59", bytes.NewReader(raw))
	if want := homeDigest(t, files, nextHomeFiles[:4]); err != nil || digest != want {
		t.Fatalf("pack leak-check-v59 without %s = %s, %v; want %s, the digest of the fixed list", theInventory, digest, err, want)
	}
	for _, tag := range []string{"leak-check-v60", "leak-check-v81", nextTag} {
		body, manifest, err := PackTarballManifest(tag, bytes.NewReader(raw))
		if want := "holds no " + theInventory + ", which every tag from leak-check-v60 carries"; err == nil || err.Error() != want {
			t.Errorf("pack %s without %s = %v, want %q", tag, theInventory, err, want)
		}
		if body != nil || manifest != "" {
			t.Errorf("a refused pack of %s answered %d bytes and the digest %q, want neither", tag, len(body), manifest)
		}
	}
}

func TestATagWhoseInventoryNamesAFileItsDirectoryLacksIsRefused(t *testing.T) {
	t.Parallel()
	files := nextCheck(answersItsHelp)
	delete(files, nextOptions)
	raw := leakguardtest.TaggedTarball(t, files, nextInventory)
	const want = "holds a leak-check directory without a file of its manifest: " + nextOptions + ": file does not exist"
	body, manifest, err := PackTarballManifest(nextTag, bytes.NewReader(raw))
	if err == nil || err.Error() != want {
		t.Fatalf("pack = %v, want %q", err, want)
	}
	if body != nil || manifest != "" {
		t.Errorf("a refused pack answered %d bytes and the digest %q, want neither", len(body), manifest)
	}
	fake := serveCheck(t, func(w http.ResponseWriter, _ *http.Request, _ string) { _, _ = w.Write(raw) })
	var mints atomic.Int32
	_, err = sourceOver(fake.url, &mints).Get(bound(t), nextTag)
	if err == nil || !strings.Contains(err.Error(), want) || TransientRead(err) {
		t.Fatalf("the daemon's read = %v, want it refused, not as GitHub's trouble, saying %q", err, want)
	}
}

func TestThePackRefusesAnInventoryItCannotRead(t *testing.T) {
	t.Parallel()
	cannotRead := "holds a " + theInventory + " that cannot be read for " + nextTag + ": "
	written := func(t *testing.T, extra func(add func(header *tar.Header, body string))) []byte {
		var raw bytes.Buffer
		zipped := gzip.NewWriter(&raw)
		archive := tar.NewWriter(zipped)
		add := func(header *tar.Header, body string) {
			header.Name, header.Size = leakguardtest.TarballPrefix+header.Name, int64(len(body))
			if err := archive.WriteHeader(header); err != nil {
				t.Fatal(err)
			}
			if _, err := archive.Write([]byte(body)); err != nil {
				t.Fatal(err)
			}
		}
		files := nextCheck(answersItsHelp)
		for _, name := range slices.Sorted(maps.Keys(files)) {
			add(&tar.Header{Name: checkDirectory + "/" + name, Typeflag: tar.TypeReg, Mode: 0o644}, files[name].Body)
		}
		extra(add)
		for _, closer := range []interface{ Close() error }{archive, zipped} {
			if err := closer.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return raw.Bytes()
	}
	listed := func(inventory string) func(t *testing.T) []byte {
		return func(t *testing.T) []byte { return leakguardtest.TaggedTarball(t, nextCheck(answersItsHelp), inventory) }
	}
	for _, tc := range []struct {
		name string
		raw  func(t *testing.T) []byte
		want string
	}{
		{
			name: "a home row whose version is no number",
			raw:  listed(strings.Replace(nextInventory, "home gitleaks.toml 69", "home gitleaks.toml v69", 1)),
			want: cannotRead + `its line 7, "home gitleaks.toml v69", is no row of the shape home|shared NAME [FROM [TO]]`,
		},
		{
			name: "a shared row of five fields",
			raw:  listed(strings.Replace(nextInventory, "shared revert-gate/run.py", "shared revert-gate/run.py 0 69 70", 1)),
			want: cannotRead + `its line 6, "shared revert-gate/run.py 0 69 70", is no row of the shape home|shared NAME [FROM [TO]]`,
		},
		{
			name: "a home row with no name",
			raw:  listed(nextInventory + "home\n"),
			want: cannotRead + `its line 10, "home", is no row of the shape home|shared NAME [FROM [TO]]`,
		},
		{
			name: "a home file named twice",
			raw:  listed(nextInventory + "home README.md 70\n"),
			want: cannotRead + `its line 10 names the home file "README.md" a second time`,
		},
		{
			name: "a home file outside the install's directory",
			raw:  listed(nextInventory + "home ../escaped.sh\n"),
			want: cannotRead + `its line 10 names the home file "../escaped.sh", which is no plain file name`,
		},
		{
			name: "a home file in a directory",
			raw:  listed(nextInventory + "home " + theNested + " 82\n"),
			want: cannotRead + `its line 10 names the home file "` + theNested + `", which is no plain file name`,
		},
		{
			name: "no launcher among the home files",
			raw:  listed(strings.Replace(nextInventory, "home public-leak-check.sh\n", "", 1)),
			want: cannotRead + "it names no public-leak-check.sh among its home files",
		},
		{
			name: "the inventory twice",
			raw: func(t *testing.T) []byte {
				return written(t, func(add func(*tar.Header, string)) {
					add(&tar.Header{Name: theInventory, Typeflag: tar.TypeReg, Mode: 0o644}, nextInventory)
					add(&tar.Header{Name: theInventory, Typeflag: tar.TypeReg, Mode: 0o644}, nextInventory+"home "+theNested+"\n")
				})
			},
			want: "holds " + theInventory + " more than once",
		},
		{
			name: "an inventory past the read limit",
			raw:  listed(nextInventory + strings.Repeat("#", manifestFileLimit)),
			want: "holds a " + theInventory + " over the 8 MiB read limit",
		},
		{
			name: "an inventory that is a symbolic link",
			raw: func(t *testing.T) []byte {
				return written(t, func(add func(*tar.Header, string)) {
					add(&tar.Header{Name: theInventory, Typeflag: tar.TypeSymlink, Linkname: "../../leak-check/README.md", Mode: 0o777}, "")
				})
			},
			want: `holds the member "` + leakguardtest.TarballPrefix + theInventory + `", which is no regular file`,
		},
		{
			name: "an inventory that is a directory",
			raw: func(t *testing.T) []byte {
				return written(t, func(add func(*tar.Header, string)) {
					add(&tar.Header{Name: theInventory + "/", Typeflag: tar.TypeDir, Mode: 0o755}, "")
				})
			},
			want: `holds the member "` + leakguardtest.TarballPrefix + theInventory + `/", which is no regular file`,
		},
		{
			name: "a file of the directory under the name the install keeps for the inventory",
			raw: func(t *testing.T) []byte {
				files := nextCheck(answersItsHelp)
				files[installInventory] = leakguardtest.Member{Body: nextInventory, Mode: 0o644}
				return leakguardtest.TaggedTarball(t, files, nextInventory)
			},
			want: `holds the member "` + leakguardtest.TarballPrefix + checkDirectory + "/" + installInventory + `", whose name the install keeps for the tag's ` + theInventory,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, manifest, err := PackTarballManifest(nextTag, bytes.NewReader(tc.raw(t)))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("pack = %v, want %q", err, tc.want)
			}
			if body != nil || manifest != "" {
				t.Errorf("a refused pack answered %d bytes and the digest %q, want neither", len(body), manifest)
			}
		})
	}
}
