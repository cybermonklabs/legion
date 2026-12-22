package leakguard

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// promisorAnswer is one answer a git gave to a read of the guard's, captured as
// testdata/promisor-answers/README says: the command, its standard input, what it wrote on its
// standard output and its standard error, and its exit status.
type promisorAnswer struct {
	argv                  []string
	stdin, stdout, stderr string
	exit                  int
}

// readPromisorAnswer reads the answer name, "<git>/<read>", from testdata/promisor-answers.
func readPromisorAnswer(t *testing.T, name string) promisorAnswer {
	t.Helper()
	read := func(file string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", "promisor-answers", name, file))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	exit, err := strconv.Atoi(strings.TrimSpace(read("exit")))
	if err != nil {
		t.Fatalf("answer %s's exit status: %v", name, err)
	}
	return promisorAnswer{
		argv:  strings.Split(strings.TrimSuffix(read("argv"), "\n"), "\n"),
		stdin: read("stdin"), stdout: read("stdout"), stderr: read("stderr"), exit: exit,
	}
}

// answeringGit writes into dir a git that answers as answers did. It answers the path of a log
// that gets the first line of each standard input the git is handed.
//
// An answer whose git wrote nothing and failed died at the first line it read. It answers every
// run of its argv whose first line is that line, since git answers each line before it reads the
// next. Every other answer answers only a run of its argv and its whole standard input. A run that
// no answer answers fails with exit 99.
func answeringGit(t *testing.T, dir string, answers ...promisorAnswer) (asked string) {
	t.Helper()
	files := t.TempDir()
	asked = filepath.Join(files, "asked")
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var died, whole strings.Builder
	for i, answer := range answers {
		at := filepath.Join(files, strconv.Itoa(i))
		write(at+".stdin", answer.stdin)
		write(at+".stdout", answer.stdout)
		write(at+".stderr", answer.stderr)
		reply := fmt.Sprintf("cat %s; cat %s >&2; exit %d", shQuote(at+".stdout"), shQuote(at+".stderr"), answer.exit)
		argv := shQuote(strings.Join(answer.argv[1:], " "))
		if answer.stdout == "" && answer.exit != 0 {
			first, _, _ := strings.Cut(answer.stdin, "\n")
			fmt.Fprintf(&died, "if [ \"$*\" = %s ] && [ \"$first\" = %s ]; then %s; fi\n", argv, shQuote(first), reply)
			continue
		}
		fmt.Fprintf(&whole, "if [ \"$*\" = %s ] && cmp -s \"$in\" %s; then rm -f \"$in\"; %s; fi\n", argv, shQuote(at+".stdin"), reply)
	}
	writeProgram(t, dir, "git", `IFS= read -r first || first=
printf '%s\n' "$first" >> `+shQuote(asked)+`
`+died.String()+`in=$(mktemp) || exit 99
{ [ -z "$first" ] || printf '%s\n' "$first"; cat; } > "$in"
`+whole.String()+`rm -f "$in"
echo "no captured answer answers git $*" >&2
exit 99
`)
	return asked
}

// askedLines are the first lines the answering git was handed (answeringGit), one a run.
func askedLines(t *testing.T, asked string) []string {
	t.Helper()
	data, err := os.ReadFile(asked)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// answeringGuard is a guard whose git answers as answers did (answeringGit), and the log of what
// that git was asked.
func answeringGuard(t *testing.T, answers ...promisorAnswer) (*Guard, string) {
	t.Helper()
	bin := t.TempDir()
	asked := answeringGit(t, bin, answers...)
	return New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), pathWith(bin))}), asked
}

// The prefetch lists the blobs a partial clone lacks (Guard.lackedObjects) from either answer that
// git gives its listing, which turns lazy fetch off (testdata/promisor-answers).
//
//   - git 2.47.3 answers "<id> missing" for each of the 17 blobs of prefetchPush's push, in one
//     run.
//   - git 2.43.0 dies at the first of them with `fatal: could not fetch <id> from promisor remote`.
//     So the listing asks again for the ids after it: here an id that no repository holds, which
//     that git answers "<id> missing".
func TestThePrefetchListsTheLackedBlobsFromEitherGitsAnswer(t *testing.T) {
	t.Parallel()
	later := readPromisorAnswer(t, "git-2.47.3/04-lackedObjects")
	earlier := readPromisorAnswer(t, "git-2.43.0/04-lackedObjects")
	unknown := readPromisorAnswer(t, "git-2.43.0/05-lackedObjects-unknown")
	blobs := strings.Fields(later.stdin)
	both := []string{strings.Fields(earlier.stdin)[0], strings.TrimSpace(unknown.stdin)}
	for _, tc := range []struct {
		name    string
		answers []promisorAnswer
		ids     []string
		// asked are the first lines of the listings git runs.
		asked []string
	}{
		{name: "git 2.47.3", answers: []promisorAnswer{later}, ids: blobs, asked: blobs[:1]},
		{name: "git 2.43.0", answers: []promisorAnswer{earlier, unknown}, ids: both, asked: both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			guard, asked := answeringGuard(t, tc.answers...)
			lacked, err := guard.lackedObjects(bound(t), t.TempDir(), tc.ids)
			if err != nil {
				t.Fatalf("the listing of %d blobs the clone lacks failed: %v", len(tc.ids), err)
			}
			if !slices.Equal(lacked, tc.ids) {
				t.Errorf("the listing answered the clone lacks\n%q\nwant every blob asked\n%q", lacked, tc.ids)
			}
			if got := askedLines(t, asked); !slices.Equal(got, tc.asked) {
				t.Errorf("the listing's gits were asked first for %q, want %q", got, tc.asked)
			}
		})
	}
}

// The read of what a push's destination holds (Guard.commitTips), which turns lazy fetch off,
// reads a tip the clone lacks as missing, from either git's answer (07-commitTips-lacked-blob). git
// 2.47.3 answers "<id> missing"; git 2.43.0 dies with `fatal: could not fetch <id> from promisor
// remote`.
func TestATipThePartialCloneLacksIsReadMissingFromEitherGitsAnswer(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"git-2.47.3/07-commitTips-lacked-blob", "git-2.43.0/07-commitTips-lacked-blob"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answer := readPromisorAnswer(t, name)
			tip := strings.Fields(answer.stdin)[0]
			guard, _ := answeringGuard(t, answer)
			not, objects, missing, err := guard.commitTips(bound(t), t.TempDir(), []string{tip}, fetchesNothing)
			if err != nil {
				t.Fatalf("the read of a tip the clone lacks failed: %v", err)
			}
			if not != "" || objects != nil || !slices.Equal(missing, []string{tip}) {
				t.Errorf("the read answered exclusions %q, objects %q and missing %q, want %s missing alone", not, objects, missing, tip)
			}
		})
	}
}

// A batch whose git dies for want of the blob it was asked answers that blob missing at once. This
// is git 2.43.0's answer under GIT_NO_LAZY_FETCH=1 (13-batch-lacked-blob), and the batch answers as
// git 2.47.3's does, then quotes what git wrote on its standard error. It does so also behind the
// tests' recording git (recordingGit), as in TestAPushUnderNoLazyFetchFetchesNothing. That program
// keeps git's standard output open after git has died, while it waits for the guard to close git's
// standard input, so the end of git's output never comes.
func TestABatchWhoseGitDiesLackingTheBlobAnswersItMissingAtOnce(t *testing.T) {
	t.Parallel()
	answer := readPromisorAnswer(t, "git-2.43.0/13-batch-lacked-blob")
	blob := strings.TrimSpace(answer.stdin)
	want := `git cat-file answered "` + blob + ` missing" for blob ` + blob +
		"\ngit cat-file wrote on its standard error: " + strings.TrimSpace(answer.stderr)
	for _, recorded := range []bool{false, true} {
		t.Run(fmt.Sprintf("recorded=%t", recorded), func(t *testing.T) {
			t.Parallel()
			bin := t.TempDir()
			answeringGit(t, bin, answer)
			if recorded {
				outer := t.TempDir()
				recordingGit(t, outer, filepath.Join(bin, "git"), filepath.Join(t.TempDir(), "calls"))
				bin = outer
			}
			guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), pathWith(bin))})
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			started := time.Now()
			batch, err := guard.startGit(ctx, t.TempDir(), "cat-file", "--batch")
			if err != nil {
				t.Fatal(err)
			}
			read := &blobBatch{gitBatch: batch}
			_, _, _, err = read.text(blob, 1<<20, false)
			err = read.close(err)
			if took := time.Since(started); took > 10*time.Second {
				t.Errorf("the read took %s, want it to end once git has died", took.Round(time.Millisecond))
			}
			if err == nil || err.Error() != want {
				t.Errorf("the read of a blob the clone lacks answered %v, want %q", err, want)
			}
		})
	}
}

// A git that dies for want of an object the clone lacks fails naming that object missing. Both
// gits die so in 12-fileLines-renamed, the listing of a commit whose rename detection reads two
// blobs the clone lacks.
func TestAGitThatDiesLackingAnObjectNamesItMissing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"git-2.47.3/12-fileLines-renamed", "git-2.43.0/12-fileLines-renamed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answer := readPromisorAnswer(t, name)
			guard, _ := answeringGuard(t, answer)
			_, err := guard.git(bound(t), t.TempDir(), answer.argv[1+len(gitPins):]...)
			said := strings.TrimSpace(answer.stderr)
			lacked := strings.Fields(said[strings.LastIndex(said, "\n")+1:])[4]
			want := "git diff-tree found " + lacked + " missing: " + said
			if err == nil || err.Error() != want {
				t.Errorf("the listing answered %v, want %q", err, want)
			}
		})
	}
}

// The type of a push's object (Guard.tagRecords) is read with lazy fetch off. An object the clone
// does not hold is answered missing, the answer that a listing of it gets from each git (as in
// TestThePrefetchListsTheLackedBlobsFromEitherGitsAnswer). git 2.47.3's `cat-file -t` of such an
// object exits 128 with `fatal: git cat-file: could not get object info` instead.
func TestThePushOfAnObjectTheCloneLacksIsAnsweredMissing(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	repo := filepath.Join(t.TempDir(), "repo")
	fixturegit.Isolated(t, home).Run(t.TempDir(), fixturegit.InitWorkTree(repo, "main")...)
	lacked := strings.TrimSpace(readPromisorAnswer(t, "git-2.47.3/05-lackedObjects-unknown").stdin)
	guard := New(Options{Env: fixtureenv.Isolated(home)})
	_, _, err := guard.tagRecords(bound(t), repo, lacked, map[string]bool{}, func(Record) error { return nil })
	if want := `git cat-file answered "` + lacked + ` missing" for object ` + lacked; err == nil || err.Error() != want {
		t.Errorf("the read of the type of an object the clone lacks answered %v, want %q", err, want)
	}
}
