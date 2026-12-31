package leakguard

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
)

func pushOf(t *testing.T, held, added map[string]string, edit func(t *testing.T, repo string)) (repo, base, head, destination string) {
	t.Helper()
	home, root := t.TempDir(), t.TempDir()
	repo = filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", repo)
	files := map[string]string{"README.md": "one\n"}
	maps.Copy(files, held)
	base = commitFiles(t, fixture, repo, files, "the commit the destination holds")
	if edit != nil {
		edit(t, repo)
	}
	head = commitFiles(t, fixture, repo, added, "the commit the push adds")
	return repo, base, head, destinationAt(t, fixture, repo, base+":refs/heads/main")
}

func TestAFileIsBinaryByItsOwnContentAlone(t *testing.T) {
	t.Parallel()
	const named = "the runner answers at " + leakguardtest.RulesHost + "\n"
	refused := []string{"notes.lock: " + leakguardtest.RulesHostClass}
	for _, tc := range []struct {
		name         string
		held, added  map[string]string
		config       map[string]string
		numstatBound int
		env          []string
		want         []string
	}{
		{
			name:  "a file the commit's .gitattributes marks -diff",
			added: map[string]string{".gitattributes": "notes.lock -diff\n", "notes.lock": named},
			want:  refused,
		},
		{
			name:  "a file the commit's .gitattributes marks binary",
			added: map[string]string{".gitattributes": "notes.lock binary\n", "notes.lock": named},
			want:  refused,
		},
		{
			name:  "a file with a zero byte, in a commit of one parent",
			added: map[string]string{"notes.lock": "\x00\n" + named},
		},
		{
			name:  "a line added to a file whose zero byte the commit does not add",
			held:  map[string]string{"notes.lock": "\x00\n"},
			added: map[string]string{"notes.lock": "\x00\n" + named},
		},
		{
			name:  "a line the commit keeps in a file with a zero byte the parent holds, whose path .gitattributes sets diff on",
			held:  map[string]string{".gitattributes": "notes.lock diff\n", "notes.lock": "\x00\n" + named},
			added: map[string]string{"notes.lock": "\x00\n" + named + "a line of ordinary prose\n"},
		},
		{
			name:  "a line naming the host added to a file with a zero byte the parent holds, whose path .gitattributes sets diff on",
			held:  map[string]string{".gitattributes": "notes.lock diff\n", "notes.lock": "\x00\n" + named},
			added: map[string]string{"notes.lock": "\x00\n" + named + "a second line names " + leakguardtest.RulesHost + "\n"},
			want:  refused,
		},
		{
			name:  "a line the parent's binary file holds too, in the text file that replaces it",
			held:  map[string]string{"notes.lock": "\x00\n" + named},
			added: map[string]string{"notes.lock": named + "a line of ordinary prose\n"},
			want:  refused,
		},
		{
			name:  "a line added to a file the destination holds, which .gitattributes marks -diff",
			held:  map[string]string{".gitattributes": "notes.lock -diff\n", "notes.lock": "a line of ordinary prose\n"},
			added: map[string]string{"notes.lock": "a line of ordinary prose\n" + named},
			want:  refused,
		},
		{
			name:  "a line added to a file the destination holds, which .gitattributes marks binary",
			held:  map[string]string{".gitattributes": "notes.lock binary\n", "notes.lock": "a line of ordinary prose\n"},
			added: map[string]string{"notes.lock": "a line of ordinary prose\n" + named},
			want:  refused,
		},
		{
			name:  "a file whose first zero byte is at 300, inside its first 8000 bytes",
			added: map[string]string{"notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
		},
		{
			name:  "a file whose first zero byte is at 8000, past its first 8000 bytes",
			added: map[string]string{"notes.lock": named + strings.Repeat("a", 8000-len(named)) + "\x00\n"},
			want:  refused,
		},
		{
			name:  "a file whose first zero byte is at 300, whose path .gitattributes sets diff on",
			added: map[string]string{".gitattributes": "notes.lock diff\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			want:  refused,
		},
		{
			name:  "a file whose first zero byte is at 300, whose path .gitattributes names a diff driver on",
			added: map[string]string{".gitattributes": "notes.lock diff=foo\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
		},
		{
			name:   "a file whose first zero byte is at 300, whose path .gitattributes names a diff driver on whose diff.foo.binary is false",
			added:  map[string]string{".gitattributes": "notes.lock diff=foo\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			config: map[string]string{"diff.foo.binary": "false"},
			want:   refused,
		},
		{
			name:   "a file whose first zero byte is at 300, whose path .gitattributes names a diff driver on whose diff.foo.binary is true",
			added:  map[string]string{".gitattributes": "notes.lock diff=foo\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			config: map[string]string{"diff.foo.binary": "true"},
		},
		{
			name:   "a file whose first zero byte is at 300, with no attribute, where diff.default.binary is false",
			added:  map[string]string{"notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			config: map[string]string{"diff.default.binary": "false"},
			want:   refused,
		},
		{
			name:   "a file whose first zero byte is at 300, whose path .gitattributes names a driver git does not define, where diff.default.binary is false",
			added:  map[string]string{".gitattributes": "notes.lock diff=foo\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			config: map[string]string{"diff.default.binary": "false"},
			want:   refused,
		},
		{
			name:   "a file whose first zero byte is at 300, whose path .gitattributes names a diff driver on whose diff.foo.binary is auto",
			added:  map[string]string{".gitattributes": "notes.lock diff=foo\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			config: map[string]string{"diff.foo.binary": "auto"},
		},
		{
			name:   "a file whose first zero byte is at 300, whose path .gitattributes names a diff driver on whose diff.foo.binary is auto, where diff.default.binary is false",
			added:  map[string]string{".gitattributes": "notes.lock diff=foo\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			config: map[string]string{"diff.foo.binary": "auto", "diff.default.binary": "false"},
		},
		{
			name:   "a file whose first zero byte is at 300, whose path .gitattributes names a diff driver on with only a funcname key, where diff.default.binary is false",
			added:  map[string]string{".gitattributes": "notes.lock diff=foo\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			config: map[string]string{"diff.foo.funcname": "^x", "diff.default.binary": "false"},
		},
		{
			name:   "a file whose first zero byte is at 300, whose path .gitattributes names the built-in driver python on, where diff.default.binary is false",
			added:  map[string]string{".gitattributes": "notes.lock diff=python\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			config: map[string]string{"diff.default.binary": "false"},
		},
		{
			name:   "a file whose first zero byte is at 300, which .gitattributes marks -diff, where diff.unset.binary is false",
			added:  map[string]string{".gitattributes": "notes.lock -diff\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			config: map[string]string{"diff.unset.binary": "false"},
		},
		{
			name: "more files with a zero byte than one numstat call takes, the last naming the host",
			added: map[string]string{".gitattributes": "*.lock diff\n", "a.lock": "\x00a\n", "b.lock": "\x00b\n",
				"c.bin": "\x00\n" + named, "d.lock": "\x00\n" + named},
			numstatBound: 1,
			want:         []string{"d.lock: " + leakguardtest.RulesHostClass},
		},
		{
			name:  "a file whose first zero byte is at 300, whose path .gitattributes sets diff on, under GIT_GLOB_PATHSPECS=1",
			added: map[string]string{".gitattributes": "notes.lock diff\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			env:   []string{"GIT_GLOB_PATHSPECS=1"},
			want:  refused,
		},
		{
			name:  "a file whose first zero byte is at 300, with no attribute, under GIT_GLOB_PATHSPECS=1",
			added: map[string]string{"notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			env:   []string{"GIT_GLOB_PATHSPECS=1"},
		},
		{
			name:  "a file whose first zero byte is at 300, whose path .gitattributes sets diff on, under GIT_ICASE_PATHSPECS=1",
			added: map[string]string{".gitattributes": "notes.lock diff\n", "notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			env:   []string{"GIT_ICASE_PATHSPECS=1"},
			want:  refused,
		},
		{
			name:  "a file whose first zero byte is at 300, with no attribute, under GIT_ICASE_PATHSPECS=1",
			added: map[string]string{"notes.lock": named + strings.Repeat("a", 300-len(named)) + "\x00\n"},
			env:   []string{"GIT_ICASE_PATHSPECS=1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			repo, base, head, destination := pushOf(t, tc.held, tc.added, nil)
			for _, key := range slices.Sorted(maps.Keys(tc.config)) {
				fixturegit.Isolated(t, t.TempDir()).Run(repo, "git", "config", key, tc.config[key])
			}
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, tc.env...)
			if tc.numstatBound > 0 {
				guard.numstatBound = tc.numstatBound
			}
			wantReport(t, guard.Push(bound(t), mainPush(repo, base, head, "origin", destination)), tc.want...)
		})
	}
}

func TestARootCommitOfEitherObjectFormatIsReadAgainstItsEmptyTree(t *testing.T) {
	t.Parallel()
	for format, digits := range map[string]int{"sha1": 40, "sha256": 64} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			repo, destination := filepath.Join(root, "repo"), filepath.Join(root, "destination.git")
			fixture := fixturegit.Isolated(t, t.TempDir())
			fixture.Run(root, "git", "init", "--quiet", "--object-format="+format, "--initial-branch=main", repo)
			fixture.Run(root, "git", "init", "--quiet", "--bare", "--object-format="+format, "--initial-branch=main", destination)
			noAutoMaintenance(fixture, "git", repo)
			noAutoMaintenance(fixture, "git", destination)
			head := commitFiles(t, fixture, repo, map[string]string{"notes.lock": "the runner answers at " + leakguardtest.RulesHost + "\n"}, "a root commit")
			if len(head) != digits {
				t.Fatalf("HEAD is %s, want %d digits", head, digits)
			}
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
			wantReport(t, guard.Push(bound(t), mainPush(repo, strings.Repeat("0", digits), head, "origin", destination)), "notes.lock: "+leakguardtest.RulesHostClass)
		})
	}
}

func blobRecord(t *testing.T) (path, record string) {
	t.Helper()
	bin := t.TempDir()
	record = filepath.Join(t.TempDir(), "blobs")
	writeProgram(t, bin, "git", `git=`+shQuote(fixturegit.CompiledGit(t))+` record=`+shQuote(record)+`
case " $* " in
*" cat-file --batch "*)
  while IFS= read -r id; do printf '%s\n' "$id" >>"$record"; printf '%s\n' "$id"; done | "$git" "$@"
  exit ;;
esac
exec "$git" "$@"
`)
	return pathWith(bin), record
}

func asked(t *testing.T, record string) []string {
	t.Helper()
	blobs, err := os.ReadFile(record)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Fields(string(blobs))
}

func TestACommitsFileAboveTheBoundRefusesThePush(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("a line of ordinary prose\n", 4)
	const named = "the runner answers at " + leakguardtest.RulesHost + "\n"
	const line = "at " + leakguardtest.RulesHost
	atBound := line + strings.Repeat(" ", 63-len(line)) + "\n"
	const failed = "LEAK CHECK SETUP ERROR: the push to origin: what the push adds could not be read: "
	over := func(path string, size int) string {
		return fmt.Sprintf("'s file %s is %d bytes, more than the 64 bytes a commit's file is read up to", path, size)
	}
	ofTheCommit := func(path string, size int) func(commit string) string {
		return func(commit string) string { return failed + "commit " + short(commit) + over(path, size) }
	}
	ofItsParent := func(commit string) string {
		return failed + "the parent of commit " + short(commit) + over("big.md", 100)
	}
	for _, tc := range []struct {
		name        string
		held, added map[string]string
		edit        func(t *testing.T, repo string)
		failure     func(commit string) string
		want        []string
		readsNoFile bool
		noNumstat   bool
	}{
		{
			name:  "a binary file above the bound, which the commit changes beside a text file",
			held:  map[string]string{"big.bin": "\x00" + big, "notes.md": "one\n"},
			added: map[string]string{"big.bin": "\x00" + big + named, "notes.md": "one\ntwo\n"},
		},
		{
			name: "a text file above the bound, renamed whole",
			held: map[string]string{"big.md": big + named},
			edit: func(t *testing.T, repo string) {
				if err := os.Rename(filepath.Join(repo, "big.md"), filepath.Join(repo, "moved.md")); err != nil {
					t.Fatal(err)
				}
			},
			readsNoFile: true,
		},
		{
			name: "a text file above the bound whose mode the commit changes",
			held: map[string]string{"big.md": big + named},
			edit: func(t *testing.T, repo string) {
				if err := os.Chmod(filepath.Join(repo, "big.md"), 0o700); err != nil {
					t.Fatal(err)
				}
			},
			readsNoFile: true,
		},
		{
			name:    "a text file above the bound",
			added:   map[string]string{"big.md": big},
			failure: ofTheCommit("big.md", 100),
		},
		{
			name:    "the parent's text file above the bound, which the commit's is compared with",
			held:    map[string]string{"big.md": big},
			added:   map[string]string{"big.md": "a line of the commit\n"},
			failure: ofItsParent,
		},
		{
			name:    "the commit's text file above the bound, which the parent's file it is compared with is not",
			held:    map[string]string{"big.md": "a line of the parent\n"},
			added:   map[string]string{"big.md": big},
			failure: ofTheCommit("big.md", 100),
		},
		{
			name:    "a file with a zero byte above the bound, whose path .gitattributes sets diff on",
			added:   map[string]string{".gitattributes": "big.lock diff\n", "big.lock": "\x00" + big},
			failure: ofTheCommit("big.lock", 101),
		},
		{
			name:      "a text file with no zero byte above the bound, beside a file with one, where numstat fails",
			added:     map[string]string{".gitattributes": "a.lock diff\n", "a.lock": "\x00a line of the commit\n", "big.md": big},
			failure:   ofTheCommit("big.md", 100),
			noNumstat: true,
		},
		{
			name:  "a text file at the bound",
			added: map[string]string{"edge.md": atBound},
			want:  []string{"edge.md: " + leakguardtest.RulesHostClass},
		},
		{
			name:  "a binary file and a text file the commit changes",
			held:  map[string]string{"image.bin": "\x00one\n", "notes.md": "one\n"},
			added: map[string]string{"image.bin": "\x00two\n" + named, "notes.md": "one\n" + named},
			want:  []string{"notes.md: " + leakguardtest.RulesHostClass},
		},
		{
			name:  "a text file in place of a binary one",
			held:  map[string]string{"notes.lock": "\x00one\n"},
			added: map[string]string{"notes.lock": named},
			want:  []string{"notes.lock: " + leakguardtest.RulesHostClass},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, base, head, destination := pushOf(t, tc.held, tc.added, tc.edit)
			path, record := blobRecord(t)
			if tc.noNumstat {
				bin := t.TempDir()
				writeProgram(t, bin, "git", `case " $* " in
*" --numstat "*) echo 'fatal: the stand-in numstat ran' >&2; exit 128 ;;
esac
exec `+shQuote(fixturegit.CompiledGit(t))+` "$@"
`)
				path = pathWith(bin)
			}
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, path)
			guard.blobBound = 64
			err := guard.Push(bound(t), mainPush(repo, base, head, "origin", destination))
			if read := asked(t, record); tc.readsNoFile && !slices.Equal(read, []string{head}) {
				t.Errorf("the guard asked cat-file for %q, want the commit's object alone, %q", read, head)
			}
			if tc.failure != nil {
				if got, want := setupFailure(t, err).Error(), tc.failure(head); got != want {
					t.Errorf("the setup failure is %q, want %q", got, want)
				}
				return
			}
			wantReport(t, err, tc.want...)
		})
	}
}

func TestABlobCatFileDoesNotAnswerRefusesNamingTheCommitAndThePath(t *testing.T) {
	t.Parallel()
	const named = "the runner answers at " + leakguardtest.RulesHost + "\n"
	const failed = "LEAK CHECK SETUP ERROR: the push to origin: what the push adds could not be read: "
	read := func(t *testing.T, repo, base, head, destination string, extra ...string) string {
		t.Helper()
		guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, extra...)
		return setupFailure(t, guard.Push(bound(t), mainPush(repo, base, head, "origin", destination))).Error()
	}
	t.Run("the parent's blob, which the repository lacks", func(t *testing.T) {
		repo, base, head, destination := pushOf(t,
			map[string]string{"notes.md": "a line of the parent\n"},
			map[string]string{"notes.md": "a line of the parent\n" + named}, nil)
		lacked := fixturegit.Isolated(t, t.TempDir()).Run(repo, "git", "rev-parse", head+"^:notes.md")
		remove(t, filepath.Join(repo, ".git", "objects", lacked[:2], lacked[2:]))
		want := failed + "the parent of commit " + short(head) + `'s file notes.md could not be read: git cat-file answered "` + lacked + ` missing" for blob ` + lacked
		if got := read(t, repo, base, head, destination); got != want {
			t.Errorf("the setup failure is %q, want %q", got, want)
		}
	})
	t.Run("a cat-file that fails without answering", func(t *testing.T) {
		repo, base, head, destination := pushOf(t, nil, map[string]string{"notes.md": named}, nil)
		bin := t.TempDir()
		git := shQuote(fixturegit.CompiledGit(t))
		writeProgram(t, bin, "git", `case " $* " in
*" cat-file --batch "*)
  IFS= read -r id || exit 0
  if [ "$(`+git+` cat-file -t "$id")" = blob ]; then echo 'fatal: the stand-in cat-file failed' >&2; exit 128; fi
  { printf '%s\n' "$id"; cat; } | exec `+git+` "$@" ;;
esac
exec `+git+` "$@"
`)
		want := failed + "commit " + short(head) + "'s file notes.md could not be read: git cat-file exited 128: fatal: the stand-in cat-file failed"
		if got := read(t, repo, base, head, destination, pathWith(bin)); got != want {
			t.Errorf("the setup failure is %q, want %q", got, want)
		}
	})
	t.Run("a missing blob whose cat-file writes on its standard error", func(t *testing.T) {
		repo, base, head, destination := pushOf(t,
			map[string]string{"notes.md": "a line of the parent\n"},
			map[string]string{"notes.md": "a line of the parent\n" + named}, nil)
		lacked := fixturegit.Isolated(t, t.TempDir()).Run(repo, "git", "rev-parse", head+"^:notes.md")
		remove(t, filepath.Join(repo, ".git", "objects", lacked[:2], lacked[2:]))
		bin := t.TempDir()
		writeProgram(t, bin, "git", `case " $* " in
*" cat-file --batch "*) echo 'error: the stand-in fetch failed' >&2 ;;
esac
exec `+shQuote(fixturegit.CompiledGit(t))+` "$@"
`)
		want := failed + "the parent of commit " + short(head) + `'s file notes.md could not be read: git cat-file answered "` + lacked + ` missing" for blob ` + lacked +
			"\ngit cat-file wrote on its standard error: error: the stand-in fetch failed"
		if got := read(t, repo, base, head, destination, pathWith(bin)); got != want {
			t.Errorf("the setup failure is %q, want %q", got, want)
		}
	})
}

func TestAFailedNumstatRefusesNamedByGitsCommand(t *testing.T) {
	t.Parallel()
	const named = "the runner answers at " + leakguardtest.RulesHost + "\n"
	const failed = "LEAK CHECK SETUP ERROR: the push to origin: what the push adds could not be read: "
	repo, base, head, destination := pushOf(t, nil,
		map[string]string{".gitattributes": "notes.lock diff\n", "notes.lock": "\x00\n" + named}, nil)
	bin := t.TempDir()
	writeProgram(t, bin, "git", `case " $* " in
*" --numstat "*) echo 'fatal: the stand-in numstat failed' >&2; exit 128 ;;
esac
exec `+shQuote(fixturegit.CompiledGit(t))+` "$@"
`)
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, pathWith(bin))
	want := failed + "git diff-tree --numstat of commit " + short(head) + ": git diff-tree exited 128: fatal: the stand-in numstat failed"
	if got := setupFailure(t, guard.Push(bound(t), mainPush(repo, base, head, "origin", destination))).Error(); got != want {
		t.Errorf("the setup failure is %q, want %q", got, want)
	}
}

func TestAFileNoLineCanBeTakenFromIsNotAskedFor(t *testing.T) {
	t.Parallel()
	const named = "the runner answers at " + leakguardtest.RulesHost + "\n"
	repo, base, head, destination := pushOf(t,
		map[string]string{"notes.lock": "a line of the parent\n"},
		map[string]string{"notes.lock": "\x00a line of the parent\n" + named}, nil)
	fixture := fixturegit.Isolated(t, t.TempDir())
	lacked := fixture.Run(repo, "git", "rev-parse", head+"^:notes.lock")
	remove(t, filepath.Join(repo, ".git", "objects", lacked[:2], lacked[2:]))
	if _, err := fixture.Try(repo, "git", "cat-file", "-e", lacked); err == nil {
		t.Fatalf("the repository still has the parent's notes.lock, %s, so this test proves nothing", lacked)
	}
	want := []string{head, fixture.Run(repo, "git", "rev-parse", head+":notes.lock")}
	path, record := blobRecord(t)
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, path)
	if err := guard.Push(bound(t), mainPush(repo, base, head, "origin", destination)); err != nil {
		t.Fatalf("the push = %v, want it passed", err)
	}
	if read := asked(t, record); !slices.Equal(read, want) {
		t.Errorf("the guard asked cat-file for %q, want the commit's object, then its own notes.lock alone, %q", read, want)
	}
}

func TestAFilesRecordsCarryItsPath(t *testing.T) {
	t.Parallel()
	home, root := t.TempDir(), t.TempDir()
	repo := filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", repo)
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tree := func() string {
		t.Helper()
		fixture.Run(repo, "git", "add", "-A")
		return fixture.Run(repo, "git", "write-tree")
	}
	write("README.md", "one\ntwo\nthree\nfour\n")
	base := fixture.Run(repo, "git", "commit-tree", tree(), "-m", "the base")
	write("README.md", "one\nthe second\nthree\nfour\nfive\n")
	write("new.md", "first\n\nthird\n")
	edit := fixture.Run(repo, "git", "commit-tree", tree(), "-p", base, "-m", "an edit")
	remove(t, filepath.Join(repo, "new.md"))
	write("README.md", "one\ntwo\nthree\nfour\n")
	write("image.bin", "\x00one\n")
	binaries := fixture.Run(repo, "git", "commit-tree", tree(), "-p", base, "-m", "a binary file")
	write("image.bin", "\x00two\nthree\n")
	if err := os.Rename(filepath.Join(repo, "README.md"), filepath.Join(repo, "NOTES.md")); err != nil {
		t.Fatal(err)
	}
	write("NOTES.md", "one\ntwo\nthree\nfour\nfive\n")
	mixed := fixture.Run(repo, "git", "commit-tree", tree(), "-p", binaries, "-m", "a rename beside a binary file")
	fixture.Run(repo, "git", "read-tree", base)
	fixture.Run(repo, "git", "update-index", "--add", "--cacheinfo", "160000,"+base+",vendor/lib")
	submodule := fixture.Run(repo, "git", "commit-tree", fixture.Run(repo, "git", "write-tree"), "-p", base, "-m", "a submodule")

	file := func(path string) Record { return Record{Label: path, Text: path, Path: path} }
	line := func(path, text string, at int) Record {
		return Record{Label: path, Text: text, Path: path, FirstLine: at}
	}
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
	for _, tc := range []struct {
		name   string
		commit string
		want   []Record
	}{
		{
			name:   "a commit of one parent",
			commit: edit,
			want: []Record{
				line("README.md", "the second", 2),
				line("README.md", "five", 5),
				file("new.md"),
				line("new.md", "first", 1),
				line("new.md", "third", 3),
			},
		},
		{
			name:   "a commit of one parent that changes a binary file beside a rename",
			commit: mixed,
			want:   []Record{file("NOTES.md"), line("NOTES.md", "five", 5)},
		},
		{
			name:   "a commit of one parent that adds a submodule",
			commit: submodule,
			want:   []Record{file("vendor/lib")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := bound(t)
			started, err := guard.startGit(ctx, repo, "cat-file", "--batch")
			if err != nil {
				t.Fatal(err)
			}
			batch := &blobBatch{gitBatch: started}
			var records []Record
			err = guard.commitRecords(ctx, repo, tc.commit, batch, func(record Record) error {
				records = append(records, record)
				return nil
			})
			if err := batch.close(err); err != nil {
				t.Fatalf("read the commit: %v", err)
			}
			commit := "commit " + short(tc.commit)
			for i, label := range []string{commit + " author", commit + " committer", commit + " message"} {
				if i >= len(records) || records[i].Label != label {
					t.Fatalf("the records are %+v, want the identities and the message first", records)
				}
			}
			if files := records[3:]; !slices.Equal(files, tc.want) {
				t.Errorf("the records of files are %+v, want %+v", files, tc.want)
			}
		})
	}
}

func TestACommitsLinesAreReadFromItsBlobs(t *testing.T) {
	t.Parallel()
	const named = "the runner answers at " + leakguardtest.RulesHost + "\n"
	const prose = "one line of ordinary prose\ntwo lines of ordinary prose\nthree lines of ordinary prose\n" +
		"four lines of ordinary prose\nfive lines of ordinary prose\n"
	long := strings.Repeat("a long line of nothing ", 192<<10/23) + leakguardtest.RulesHost
	for _, tc := range []struct {
		name        string
		held, added map[string]string
		edit        func(t *testing.T, repo string)
		renames     []string
		want        []string
	}{
		{
			name:  "a line the parent's file holds elsewhere",
			held:  map[string]string{"notes.md": named + "a line of ordinary prose\n"},
			added: map[string]string{"notes.md": named + "a line of ordinary prose\n" + named},
		},
		{
			name:  "the same line added to a file whose parent's file does not hold it",
			held:  map[string]string{"notes.md": named, "other.md": "a line of ordinary prose\n"},
			added: map[string]string{"other.md": "a line of ordinary prose\n" + named},
			want:  []string{"other.md: " + leakguardtest.RulesHostClass},
		},
		{
			name: "a pure rename c -> a beside a changed rename a/x -> q",
			held: map[string]string{"c": "a file renamed whole\n", "a/x": prose},
			edit: func(t *testing.T, repo string) {
				at := func(name string) string { return filepath.Join(repo, name) }
				if err := os.Rename(at("a/x"), at("q")); err != nil {
					t.Fatal(err)
				}
				remove(t, at("a"))
				if err := os.Rename(at("c"), at("a")); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(at("q"), []byte(prose+named), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			renames: []string{"c -> a", "a/x -> q"},
			want:    []string{"q: " + leakguardtest.RulesHostClass},
		},
		{
			name:  "a line of the parent's file longer than the reader's buffer",
			held:  map[string]string{"long.md": long + "\n"},
			added: map[string]string{"long.md": long + "\na line of ordinary prose\n"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, base, head, destination := pushOf(t, tc.held, tc.added, tc.edit)
			if tc.renames != nil {
				listed := fixturegit.Isolated(t, t.TempDir()).Run(repo, "git", "diff-tree", "-r", "-M", "--no-commit-id", "--name-status", head)
				var found []string
				for _, entry := range strings.Split(listed, "\n") {
					if fields := strings.Split(entry, "\t"); len(fields) == 3 && strings.HasPrefix(fields[0], "R") {
						found = append(found, fields[1]+" -> "+fields[2])
					}
				}
				if !slices.Equal(found, tc.renames) {
					t.Fatalf("git finds the renames %q in the commit, want %q, so this case proves nothing of them", found, tc.renames)
				}
			}
			guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public)
			wantReport(t, guard.Push(bound(t), mainPush(repo, base, head, "origin", destination)), tc.want...)
		})
	}
}

const movedFiles = 12500

func TestACommitThatMovesThousandsOfFilesIsReadForItsLine(t *testing.T) {
	t.Parallel()
	home, root := t.TempDir(), t.TempDir()
	repo := filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", repo)
	blob := func(name, content string) string {
		t.Helper()
		file := filepath.Join(root, name)
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return fixture.Run(repo, "git", "hash-object", "-w", file)
	}
	moved := blob("moved", "a line of ordinary prose\n")
	notes := blob("notes", "one\n")
	named := blob("named", "one\nthe runner answers at "+leakguardtest.RulesHost+"\n")
	tree := func(dir, notesAt string) string {
		t.Helper()
		var entries strings.Builder
		for i := range movedFiles {
			fmt.Fprintf(&entries, "100644 %s\t%s/an-invented-component-%05d.ts\n", moved, dir, i)
		}
		fmt.Fprintf(&entries, "100644 %s\tnotes.md\n", notesAt)
		scratch := t.TempDir()
		listed := filepath.Join(scratch, "entries")
		if err := os.WriteFile(listed, []byte(entries.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		index := fixture.With("GIT_INDEX_FILE=" + filepath.Join(scratch, "index"))
		index.Run(repo, "sh", "-c", `git update-index --index-info <"$1"`, "_", listed)
		return index.Run(repo, "git", "write-tree")
	}
	base := fixture.Run(repo, "git", "commit-tree", tree("packages/an-invented-package/src", notes), "-m", "the commit the destination holds")
	head := fixture.Run(repo, "git", "commit-tree", tree("packages/an-invented-package/lib", named), "-p", base, "-m", "a move of every file")
	destination := destinationAt(t, fixture, repo, base+":refs/heads/main")
	path, record := blobRecord(t)
	guard := guardWith(t, leakguardtest.Write(t, t.TempDir(), passes), Public, path)
	err := guard.Push(bound(t), mainPush(repo, base, head, "origin", destination))
	wantReport(t, err, "notes.md: "+leakguardtest.RulesHostClass)
	if read, want := asked(t, record), []string{head, named, notes}; !slices.Equal(read, want) {
		t.Errorf("the guard asked cat-file for %d objects, %.80q, want the commit's object, then notes.md's two blobs, the commit's and then its parent's, %q", len(read), read, want)
	}
}
