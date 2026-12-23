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

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// promisedBlob is the blob of prefetchPush's push that each answer of testdata/promisor-answers
// asks for first: one that the clone lacks and a pack from its promisor names.
const promisedBlob = "1fbc390ba5d0f7dc602d3a995f5424ff424eba07"

// promisorAnswer is one answer a git gave to a read of the guard's, captured as
// testdata/promisor-answers/README says: the command, its standard input, what it wrote on its
// standard output and its standard error, and its exit status.
type promisorAnswer struct {
	name                  string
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
		name:  name,
		argv:  strings.Split(strings.TrimSuffix(read("argv"), "\n"), "\n"),
		stdin: read("stdin"), stdout: read("stdout"), stderr: read("stderr"), exit: exit,
	}
}

// answeringGit writes into dir a git that answers as answers did. It answers the path of a log
// that gets the first line of each standard input the git is handed.
//
// The git answers only under LC_ALL=C, the locale the guard gives a read whose failure it reads
// (untranslated), since git writes the line the guard reads untranslated only there. An answer
// answers a run of its argv, compared argument by argument, whose first line of standard input is
// the answer's first line. An answer whose git wrote nothing and failed died at that line, since
// git answers each line before it reads the next: the git writes the answer's standard error and
// exits with its status. Every other answer is one line of standard output for each line of
// standard input, as cat-file writes them, and the git writes each line of it once it has read the
// line it answers, so a reader that waits for an answer before it asks again (blobBatch) is
// answered too; once its input has ended where the answer's did, it writes the answer's standard
// error and exits with its status. A run that no answer answers, or whose input then parts from
// the answer's, fails with exit 99.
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
	var serves strings.Builder
	for i, answer := range answers {
		at := filepath.Join(files, strconv.Itoa(i))
		write(at+".stdin", answer.stdin)
		write(at+".stdout", answer.stdout)
		write(at+".stderr", answer.stderr)
		lines := strings.Count(answer.stdin, "\n")
		var serve string
		switch {
		case answer.stdout == "" && answer.exit != 0:
		case answer.exit == 0 && lines > 0 && strings.HasSuffix(answer.stdin, "\n") &&
			strings.HasSuffix(answer.stdout, "\n") && strings.Count(answer.stdout, "\n") == lines:
			serve = fmt.Sprintf("serve %s %s; ", shQuote(at+".stdin"), shQuote(at+".stdout"))
		default:
			t.Fatalf("answer %s neither died writing nothing nor wrote a line for each line it was handed, so the stand-in git cannot serve it", answer.name)
		}
		first, _, _ := strings.Cut(answer.stdin, "\n")
		test := fmt.Sprintf(`[ "$#" -eq %d ]`, len(answer.argv)-1)
		for j, arg := range answer.argv[1:] {
			test += fmt.Sprintf(` && [ "${%d}" = %s ]`, j+1, shQuote(arg))
		}
		fmt.Fprintf(&serves, "if %s && [ \"$first\" = %s ]; then %scat %s >&2; exit %d; fi\n",
			test, shQuote(first), serve, shQuote(at+".stderr"), answer.exit)
	}
	writeProgram(t, dir, "git", `ended=
IFS= read -r first || ended=1
printf '%s\n' "$first" >> `+shQuote(asked)+`
if [ "${LC_ALL-}" != C ]; then
	echo "git ran under LC_ALL=${LC_ALL-}, where its captured answers were written under LC_ALL=C" >&2
	exit 99
fi
# serve IN OUT reads the rest of the standard input, its first line read already, against the lines
# of IN, and writes the line of OUT that answers each once it has read it.
serve() {
	exec 3<"$1" 4<"$2"
	line=$first
	while IFS= read -r want <&3; do
		if [ -n "$ended" ]; then
			echo "git's input ended where its captured answer was handed $want" >&2
			exit 99
		fi
		if [ "$line" != "$want" ]; then
			echo "git was handed $line where its captured answer was handed $want" >&2
			exit 99
		fi
		IFS= read -r answer <&4
		printf '%s\n' "$answer"
		IFS= read -r line || ended=1
	done
	if [ -z "$ended" ]; then
		echo "git was handed $line past the end of what its captured answer was handed" >&2
		exit 99
	fi
}
`+serves.String()+`echo "no captured answer answers git $*" >&2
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

// answeringGuard is a guard whose git answers as answers did (answeringGit), whose caller runs in a
// UTF-8 locale, so that the git answers only a read the guard runs untranslated, and the log of
// what that git was asked.
func answeringGuard(t *testing.T, answers ...promisorAnswer) (*Guard, string) {
	t.Helper()
	bin := t.TempDir()
	asked := answeringGit(t, bin, answers...)
	return New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "LC_ALL=C.UTF-8")}), asked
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
			guard, _ := answeringGuard(t, readPromisorAnswer(t, name))
			not, objects, missing, err := guard.commitTips(bound(t), t.TempDir(), []string{promisedBlob}, fetchesNothing)
			if err != nil {
				t.Fatalf("the read of a tip the clone lacks failed: %v", err)
			}
			if not != "" || objects != nil || !slices.Equal(missing, []string{promisedBlob}) {
				t.Errorf("the read answered exclusions %q, objects %q and missing %q, want %s missing alone", not, objects, missing, promisedBlob)
			}
		})
	}
}

// The file batch (blobBatch) answers a blob the clone lacks missing at once, from either git's
// answer under GIT_NO_LAZY_FETCH=1 (13-batch-lacked-blob). git 2.47.3 answers "<id> missing" and
// waits for the next question; git 2.43.0 dies for want of the blob, and the batch answers as git
// 2.47.3's does, then quotes what git wrote on its standard error. It does so also behind the
// tests' recording git (recordingGit), as in TestAPushUnderNoLazyFetchFetchesNothing. That program
// keeps git's standard output open after git has died, while it waits for the guard to close git's
// standard input, so the end of git's output never comes.
func TestABatchWhoseGitDiesLackingTheBlobAnswersItMissingAtOnce(t *testing.T) {
	t.Parallel()
	missing := `git cat-file answered "` + promisedBlob + ` missing" for blob ` + promisedBlob
	for _, tc := range []struct {
		name, want string
	}{
		{"git-2.47.3/13-batch-lacked-blob", missing},
		{"git-2.43.0/13-batch-lacked-blob", missing + "\ngit cat-file wrote on its standard error: " +
			"warning: lazy fetching disabled; some objects may not be available\n" +
			"fatal: could not fetch " + promisedBlob + " from promisor remote"},
	} {
		for _, recorded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/recorded=%t", tc.name, recorded), func(t *testing.T) {
				t.Parallel()
				bin := t.TempDir()
				answeringGit(t, bin, readPromisorAnswer(t, tc.name))
				if recorded {
					outer := t.TempDir()
					recordingGit(t, outer, filepath.Join(bin, "git"), filepath.Join(t.TempDir(), "calls"))
					bin = outer
				}
				guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), pathWith(bin), "LC_ALL=C.UTF-8")})
				ctx := testwait.Context(t)
				batch, err := guard.startGit(ctx, t.TempDir(), "cat-file", "--batch")
				if err != nil {
					t.Fatal(err)
				}
				read := &blobBatch{gitBatch: batch}
				_, _, _, err = read.text(promisedBlob, 1<<20, false)
				if ctx.Err() != nil {
					t.Errorf("the read ended only with its context (%v), want it to end once git has answered", context.Cause(ctx))
				}
				err = read.close(err)
				if err == nil || err.Error() != tc.want {
					t.Errorf("the read of a blob the clone lacks answered %v, want %q", err, tc.want)
				}
			})
		}
	}
}

// The listing of a commit's files (Guard.fileLines) whose git dies for want of a blob the clone
// lacks fails naming that blob missing. Both gits die so in 12-fileLines-renamed, the listing of a
// commit whose rename detection reads two blobs the clone lacks, a44a51a9… first.
func TestAGitThatDiesLackingAnObjectNamesItMissing(t *testing.T) {
	t.Parallel()
	const want = "git diff-tree found a44a51a9c34245cf3e93a883a73ddd444d011863 missing: " +
		"warning: lazy fetching disabled; some objects may not be available\n" +
		"fatal: could not fetch a44a51a9c34245cf3e93a883a73ddd444d011863 from promisor remote"
	for _, name := range []string{"git-2.47.3/12-fileLines-renamed", "git-2.43.0/12-fileLines-renamed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answer := readPromisorAnswer(t, name)
			// The commit listed is the answer's own: each git's repository committed it at its own
			// time.
			commit := answer.argv[len(answer.argv)-1]
			guard, _ := answeringGuard(t, answer)
			err := guard.fileLines(bound(t), t.TempDir(), "commit", commit, 1, func(Record) error { return nil })
			if err == nil || err.Error() != want {
				t.Errorf("the listing answered %v, want %q", err, want)
			}
		})
	}
}

// The type of a push's object (Guard.tagRecords) is read with lazy fetch off, and an object the
// clone lacks is answered missing from either git's answer to that read
// (20-tagRecords-lacked-blob): git 2.47.3 answers "<id> missing", and git 2.43.0 dies with `fatal:
// could not fetch <id> from promisor remote`. git 2.47.3's `cat-file -t` of such an object exits
// 128 with `fatal: git cat-file: could not get object info` instead.
func TestThePushOfAnObjectTheCloneLacksIsAnsweredMissing(t *testing.T) {
	t.Parallel()
	const want = `git cat-file answered "` + promisedBlob + ` missing" for object ` + promisedBlob
	for _, name := range []string{"git-2.47.3/20-tagRecords-lacked-blob", "git-2.43.0/20-tagRecords-lacked-blob"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			guard, _ := answeringGuard(t, readPromisorAnswer(t, name))
			_, _, err := guard.tagRecords(bound(t), t.TempDir(), promisedBlob, map[string]bool{}, func(Record) error { return nil })
			if err == nil || err.Error() != want {
				t.Errorf("the read of the type of an object the clone lacks answered %v, want %q", err, want)
			}
		})
	}
}
