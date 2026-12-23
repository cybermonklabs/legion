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

var untranslated = []string{"LC_ALL=C"}

var promisorLacked = regexp.MustCompile(`(?m)^fatal: could not fetch ([0-9a-f]{40}(?:[0-9a-f]{24})?) from promisor remote$`)

func diedLacking(stderr string) (id string, ok bool) {
	lines := promisorLacked.FindAllStringSubmatch(stderr, 2)
	if len(lines) != 1 {
		return "", false
	}
	return lines[0][1], true
}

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
