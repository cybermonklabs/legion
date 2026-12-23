package leakguard

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// gitRun runs c, a git whose argv c already holds, and captures its standard error separately,
// writing it to c.stderr too where the caller set that, which reads it once git has ended
// (gitBatch). It passes standard output to stdout as git writes it (Guard.readOutput) where stdout
// is not nil, and answers it whole otherwise; where the caller sets c.stdout instead, standard
// output goes to c.stdout as git writes it, and gitRun then answers none of it (blobBatch). A git
// that exits nonzero is named by its command (gitCommand), which skips git's own options and pins,
// and one that died lacking an object (diedLacking) names that object missing, as git 2.45's
// batches answer it, where git wrote that line untranslated (untranslated).
func (g *Guard) gitRun(ctx context.Context, c child, stdout func(io.Reader) error) (string, error) {
	var stderr bytes.Buffer
	if c.stderr == nil {
		c.stderr = &stderr
	} else {
		c.stderr = io.MultiWriter(&stderr, c.stderr)
	}
	var status int
	var out string
	var err error
	if stdout == nil {
		status, out, err = g.run(ctx, c)
	} else {
		status, err = g.readOutput(ctx, c, stdout)
	}
	if err != nil {
		return "", procgroup.Said(err, gitSaid(stderr.String()))
	}
	if status != 0 {
		what := "git " + gitCommand(c.argv[1:])
		if lacked, ok := diedLacking(stderr.String()); status == 128 && ok {
			return "", fmt.Errorf("%s found %s missing: %s", what, lacked, gitSaid(stderr.String()))
		}
		return "", gitExited(what, status, stderr.String())
	}
	return out, nil
}

// gitCommand is the command args give git: the first argument that is no option of git's own,
// stepping over each -c and the setting after it.
func gitCommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-c":
			i++
		case !strings.HasPrefix(args[i], "-"):
			return args[i]
		}
	}
	return ""
}

// gitExited is the failure of a git, what ("git cat-file"), that exited status, quoting stderr,
// git's own account of the failure, as gitSaid quotes it.
func gitExited(what string, status int, stderr string) error {
	return fmt.Errorf("%s exited %d: %s", what, status, gitSaid(stderr))
}

// gitErrorBytes is the most of git's standard error a failure of Guard.git quotes: git says why it
// failed in a line or a few, and a failure that wrote more is cut there rather than carried whole
// into the setup failure a role reads.
const gitErrorBytes = 4096

// gitSaid is what a failure of Guard.git quotes of the standard error git wrote: trimmed and, past
// gitErrorBytes, its last gitErrorBytes bytes, after the count of the bytes left out before them.
// The end is what is kept because git writes its `fatal:` line last, after any warnings. git can
// quote a remote's URL, a token in its userinfo or its query, so the end is cut by redact.Tail,
// which reads the whole of it through the URL rule first: a cut made first could start inside that
// userinfo or query and leave a part of it where the rule no longer finds it. The cut moves forward
// to the start of a character, looking at most utf8.UTFMax bytes ahead and staying put where none
// starts there, so a valid character is never split and an invalid run cannot take the whole
// quote.
func gitSaid(stderr string) string {
	said, cut := redact.Tail(strings.TrimSpace(stderr), gitErrorBytes)
	if cut == 0 {
		return said
	}
	return fmt.Sprintf("(%d bytes left out) …%s", cut, said)
}

// untranslated is the locale of a git whose failure the guard reads for promisorLacked's line: under
// the C locale gettext reads no other locale variable, LANGUAGE included, so git writes that line
// untranslated. Only the reads that can die with it in a partial clone run under it: the batch
// checks (Guard.batchCheck), the batches (Guard.startGit), the walk of a push's commits
// (Guard.commits), the read of a tag (Guard.tagRecords) and the listing of a commit's or a tree's
// files (Guard.fileLines). A git that resolves a revision the push names keeps the caller's
// locale, which is the one git's push resolves a source in: git matches a `^{/regex}` by
// LC_CTYPE, so the reread of a push's sources (Guard.gitPushSource) reads a source as the push
// does only in that locale.
var untranslated = []string{"LC_ALL=C"}

// promisorLacked is the line a git dies with where a read needs an object the clone lacks that a
// pack from its promisor remote names, and git fetches nothing for it (promisor-remote.c's
// promisor_remote_get_direct): every git under GIT_NO_LAZY_FETCH in a read that cannot answer
// missing, as rename detection, and every git whose lazy fetch of the object failed. Under
// GIT_NO_LAZY_FETCH, Ubuntu's git 1:2.43.0-1ubuntu7.4, which has v2.43.4's check of that variable,
// dies so in cat-file's batches too, where git 2.45 and later answer "<id> missing"
// (testdata/promisor-answers). The shared leak check reads the same line
// (public_leak_check.py's PROMISOR_NAMED_MISSING_RE).
var promisorLacked = regexp.MustCompile(`(?m)^fatal: could not fetch ([0-9a-f]{40}(?:[0-9a-f]{24})?) from promisor remote$`)

// diedLacking is the object stderr, a git's standard error, says the git died lacking, and whether
// it says so of one object alone: one promisorLacked line.
func diedLacking(stderr string) (id string, ok bool) {
	lines := promisorLacked.FindAllStringSubmatch(stderr, 2)
	if len(lines) != 1 {
		return "", false
	}
	return lines[0][1], true
}

// batchCheck runs git cat-file --batch-check=<format> in dir under env, which turns lazy fetch off
// (fetchesNothing), on lines, each a line of its standard input whose first word is an object id.
// It answers what git 2.45 and later write for them, "<id> missing" for an object the clone lacks
// among them. git 2.43.0 under GIT_NO_LAZY_FETCH dies at the first such object that a pack from
// the promisor names (promisorLacked), having answered each line before it: that object is
// answered missing and the lines after it are asked again, as the shared leak check's
// held_commits asks them. Any other failure is git's.
func (g *Guard) batchCheck(ctx context.Context, dir string, env []string, format string, lines []string) (string, error) {
	env = slices.Concat(env, untranslated)
	var answers strings.Builder
	for len(lines) > 0 {
		var stderr strings.Builder
		status, out, err := g.run(ctx, child{
			argv:   gitArgv("cat-file", "--batch-check="+format),
			dir:    dir,
			env:    env,
			stdin:  strings.NewReader(strings.Join(lines, "\n") + "\n"),
			stderr: &stderr,
		})
		if err != nil {
			return "", procgroup.Said(err, gitSaid(stderr.String()))
		}
		answers.WriteString(out)
		if status == 0 {
			break
		}
		answered := strings.Count(out, "\n")
		// Each answer ends with a newline, so output that does not end with one was cut short.
		if status != 128 || answered >= len(lines) || out != "" && !strings.HasSuffix(out, "\n") {
			return "", gitExited("git cat-file", status, stderr.String())
		}
		id, _, _ := strings.Cut(lines[answered], " ")
		if lacked, ok := diedLacking(stderr.String()); !ok || lacked != id {
			return "", gitExited("git cat-file", status, stderr.String())
		}
		answers.WriteString(id + " missing\n")
		lines = lines[answered+1:]
	}
	return answers.String(), nil
}
