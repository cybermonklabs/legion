package collect

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// pairBound is the most pairs of pull requests of one repository a collection merges; past it a
// pair is a missing input with the reason raw.GitPairBoundReason, so a repository of many
// overlapping stretches cannot make a collection run for ever.
const pairBound = 20000

// gitMergeObjects is the directory, in the clone beside its objects, under which each merge
// makes the directory it writes its merged trees and blobs into. A merge removes its own
// directory as it ends and this parent only where it is empty: the collections of several
// windows read one clone, and a merge of another of them may be writing into a directory of its
// own under it. So the clone is left as the collections found it once the last merge ends.
const gitMergeObjects = "sim-merge-objects"

// gitClone is one clone a collection reads: its directory, the guard every command runs under,
// the seam a test reads each command line from, and the directories git keeps its own files in,
// which the first merge reads.
type gitClone struct {
	dir     string
	guard   *gitGuard
	onGit   func(argv []string)
	gitDir  string
	objects string
}

// command is git args in the clone, as every command of a collection is run: with no transport at
// all (protocol.allow=never on the command line and an empty GIT_ALLOW_PROTOCOL in the
// environment, which git reads ahead of every configuration of a repository's own and of the
// collection's parent environment), with lazy fetching off (GIT_NO_LAZY_FETCH=1), never asking
// for a credential on a terminal, never collecting garbage or running maintenance of its own, in
// the C locale, and standing in the clone's own directory, so neither the process's own directory
// nor its configuration can name another repository. The command line is told to the seam first.
func (c *gitClone) command(args ...string) *exec.Cmd {
	argv := append([]string{
		"git", "-c", "protocol.allow=never", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-C", c.dir,
	}, args...)
	if c.onGit != nil {
		c.onGit(slices.Clone(argv))
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")
	return cmd
}

// read runs one of the clone's reads.
func (c *gitClone) read(ctx context.Context, stdin []byte, args ...string) gitRun {
	return c.guard.run(ctx, c.command(args...), gitReadTime, stdin, false)
}

// where reads the clone's git directory and its object directory once: a clone with a working
// tree keeps both under .git, and a bare one in the directory itself.
func (c *gitClone) where(ctx context.Context) error {
	if c.gitDir != "" && c.objects != "" {
		return nil
	}
	for _, asked := range []struct {
		args []string
		into *string
	}{
		{args: []string{"rev-parse", "--absolute-git-dir"}, into: &c.gitDir},
		{args: []string{"rev-parse", "--git-path", "objects"}, into: &c.objects},
	} {
		run := c.read(ctx, nil, asked.args...)
		where := strings.TrimSpace(string(run.stdout))
		if !run.ok() || where == "" {
			return fmt.Errorf("collect: `git %s` in %s exited %d: %s", strings.Join(asked.args, " "), c.dir, run.code,
				stderrSummary(run.stderr))
		}
		if !filepath.IsAbs(where) {
			where = filepath.Join(c.dir, where)
		}
		*asked.into = where
	}
	return nil
}

// merge runs git merge-tree args in the clone, with stdin where it is not nil, and leaves
// nothing of its own in the clone: GIT_OBJECT_DIRECTORY names a directory of the merge's own,
// which git writes the merged trees and blobs into, and GIT_ALTERNATE_OBJECT_DIRECTORIES the
// clone's own objects, which it reads the commits from. That directory sits under the clone's
// git directory, never its working tree, and is removed once the command ends, however it
// ended, with the directory holding it where this merge is the last of the clone
// (gitMergeObjects). The guard's time is that of one merge: a merge-tree reading its merges
// from stdin writes the record of each as it makes it, so its time runs from the last record it
// wrote.
func (c *gitClone) merge(ctx context.Context, stdin []byte, args ...string) gitRun {
	if err := c.where(ctx); err != nil {
		return gitRun{code: -1, err: err}
	}
	merges := filepath.Join(c.gitDir, gitMergeObjects)
	objects, err := mergeObjectsDir(merges)
	if err != nil {
		return gitRun{code: -1, err: err}
	}
	defer func() {
		_ = os.RemoveAll(objects)
		// The parent goes where no merge beside this one holds a directory under it: os.Remove
		// refuses a directory that holds anything, which is a merge still writing.
		_ = os.Remove(merges)
	}()
	cmd := c.command(append([]string{"merge-tree"}, args...)...)
	cmd.Env = append(cmd.Env, "GIT_OBJECT_DIRECTORY="+objects, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+gitAlternate(c.objects))
	return c.guard.run(ctx, cmd, gitMergeTime, stdin, stdin != nil)
}

// mergeDirTries bounds how many times a merge makes its directory under gitMergeObjects: the
// directory holding it can go between the two makes, as the last merge of another collection
// reading the clone ends (gitClone.merge), and each try after that makes it again.
const mergeDirTries = 5

// mergeObjectsDir makes the directory one merge writes its objects into, under merges, which it
// makes where it is missing: again, up to mergeDirTries times, where merges went before the
// merge's own directory was made in it.
func mergeObjectsDir(merges string) (string, error) {
	for try := 1; ; try++ {
		if err := os.MkdirAll(merges, 0o755); err != nil {
			return "", err
		}
		objects, err := os.MkdirTemp(merges, "")
		if err == nil || !errors.Is(err, fs.ErrNotExist) || try == mergeDirTries {
			return objects, err
		}
	}
}

// gitAlternate is dir as the one entry of GIT_ALTERNATE_OBJECT_DIRECTORIES, which git splits on
// ':': dir itself, but where it holds a ':' or a '"' or begins with white space, dir quoted as
// git reads an entry that begins with a double quote (git help git).
func gitAlternate(dir string) string {
	if !strings.ContainsAny(dir, ":\"") && strings.TrimLeft(dir, " \t") == dir {
		return dir
	}
	quoted := strings.Builder{}
	quoted.WriteByte('"')
	for _, b := range []byte(dir) {
		switch {
		case b == '\\' || b == '"':
			quoted.WriteByte('\\')
			quoted.WriteByte(b)
		case b < 0x20 || b == 0x7f:
			fmt.Fprintf(&quoted, "\\%03o", b)
		default:
			quoted.WriteByte(b)
		}
	}
	quoted.WriteByte('"')
	return quoted.String()
}

// present is each commit of shas the clone holds, read with lazy fetching off, so the asking
// fetches nothing (git cat-file --batch-check). A check the clone does not answer leaves every
// commit of it unheld.
func (c *gitClone) present(ctx context.Context, shas []string) map[string]bool {
	held := make(map[string]bool, len(shas))
	if len(shas) == 0 {
		return held
	}
	run := c.read(ctx, []byte(strings.Join(shas, "\n")+"\n"), "cat-file", "--batch-check")
	if !run.ok() {
		return held
	}
	for _, line := range strings.Split(strings.TrimSpace(string(run.stdout)), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "commit" {
			held[fields[0]] = true
		}
	}
	return held
}

// partial says whether the clone was made without its file contents (`git clone
// --filter=blob:none`): one that holds the commits and the trees of the refs it fetched and
// fetches a blob from its promisor remote as a command reads one. git marks such a clone by
// the remote it fetches from, as `remote.<name>.promisor`, a boolean read as git reads one (true,
// yes, on, a number other than 0, or the key with no value), and older git by
// `extensions.partialclone`, which names that remote. A collection's own git fetches nothing
// (GIT_NO_LAZY_FETCH), so each merge in such a clone whose two sides touch one file is a git
// error until the blobs it reads are fetched (GitWants).
func (c *gitClone) partial(ctx context.Context) (bool, error) {
	named, err := c.configValues(ctx, `^extensions\.partialclone$`)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(named, func(value string) bool { return value != "" }) {
		return true, nil
	}
	promisors, err := c.configValues(ctx, `^remote\..*\.promisor$`, "--type=bool")
	if err != nil {
		return false, err
	}
	return slices.Contains(promisors, "true"), nil
}

// configValues is the value of each key of the clone's configuration the pattern matches, as
// `git config --get-regexp` gives it under the options given.
func (c *gitClone) configValues(ctx context.Context, pattern string, options ...string) ([]string, error) {
	run := c.read(ctx, nil, append(append([]string{"config"}, options...), "--get-regexp", pattern)...)
	// git config --get-regexp exits 1 where no key matches, which is no failure.
	if !run.ok() && (run.err != nil || run.killed != "" || run.code != 1) {
		return nil, fmt.Errorf("collect: `git config --get-regexp` in %s exited %d: %s", c.dir, run.code,
			stderrSummary(run.stderr))
	}
	var values []string
	for line := range strings.Lines(string(run.stdout)) {
		_, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		values = append(values, value)
	}
	return values, nil
}

// paths is the paths a git command run with -z --name-only names, sorted, each once, and whether
// it gave them: whether it exited 0 by itself.
func gitPaths(run gitRun) ([]string, bool) {
	if !run.ok() {
		return nil, false
	}
	paths := slices.DeleteFunc(strings.Split(string(run.stdout), "\x00"), func(p string) bool { return p == "" })
	slices.Sort(paths)
	return slices.Compact(paths), true
}

// gitVerdict is git's verdict that run, a merge-tree --write-tree --name-only -z, gives, and
// whether it gives one: exit 0 with the merged tree is clean, exit 1 with the merged tree a
// conflict in the distinct paths it names after it, which it counts. Any other exit, an output
// that begins with no tree, a clean merge that names a path and a conflict that names none give
// none: git also exits 1 where it cannot merge at all.
func gitVerdict(run gitRun) (mergeVerdict, bool) {
	if run.err != nil || run.killed != "" || (run.code != 0 && run.code != 1) {
		return mergeVerdict{}, false
	}
	parts := strings.Split(string(run.stdout), "\x00")
	if !raw.IsCommitSHA(strings.TrimSpace(parts[0])) {
		return mergeVerdict{}, false
	}
	paths := slices.DeleteFunc(parts[1:], func(p string) bool { return strings.TrimSpace(p) == "" })
	if (run.code == 0) != (len(paths) == 0) {
		return mergeVerdict{}, false
	}
	slices.Sort(paths)
	return mergeVerdict{conflict: run.code == 1, paths: len(slices.Compact(paths))}, true
}

// commitPair is two commits a collection merges, in the order it names them to git, and
// mergeVerdict what git made of that merge: a conflict or not, and in how many paths. A
// collection merges each pair once, however many readings of a head or pairs of pull requests
// ask for it (collection.verdicts).
type (
	commitPair struct {
		one, two string
	}
	mergeVerdict struct {
		conflict bool
		paths    int
	}
)

// verdictOf is the verdict as a line of the git file holds it, at the base commit base.
func (v mergeVerdict) verdictOf(base string) raw.GitVerdict {
	return raw.GitVerdict{Base: base, Conflict: v.conflict, PathCount: v.paths}
}

// gitMergeBatch is how many merges one git merge-tree reading them from stdin makes: few, since
// the command keeps the trees and blobs of every merge it makes in its object directory until it
// ends (gitClone.merge).
const gitMergeBatch = 25

// mergeLines is a batch of pairs as the stdin of a merge-tree reading its merges from stdin: a
// line of the two commits of each.
func mergeLines(pairs []commitPair) []byte {
	var stdin []byte
	for _, pair := range pairs {
		stdin = fmt.Appendf(stdin, "%s %s\n", pair.one, pair.two)
	}
	return stdin
}

// gitVerdicts is git's verdict of each of the first pairs that stdout, what a merge-tree reading
// as many merges from stdin wrote, gives whole, however the command ended: a record of each
// merge, its status, 1 a clean merge and 0 a conflict, its merged tree and the paths of its
// conflict, each ended by a NUL, and the record by one more; each conflict counts its distinct
// paths. The first record that is not whole or not so, a clean one that names a path and a
// conflict that names none among them, as where git stopped at a merge it could not make or the
// guard killed it, ends them, and the pairs from it are merged one command each (mergePairs).
func gitVerdicts(stdout []byte, pairs []commitPair) []mergeVerdict {
	// Each field is ended by a NUL: what follows the last NUL is no whole field.
	fields := strings.Split(string(stdout), "\x00")
	fields = fields[:len(fields)-1]
	var verdicts []mergeVerdict
	for range pairs {
		end := slices.Index(fields, "")
		if end < 2 || (fields[0] != "0" && fields[0] != "1") || !raw.IsCommitSHA(fields[1]) ||
			(fields[0] == "1") != (end == 2) {
			break
		}
		paths := slices.Clone(fields[2:end])
		slices.Sort(paths)
		verdicts = append(verdicts, mergeVerdict{conflict: fields[0] == "0", paths: len(slices.Compact(paths))})
		fields = fields[end+1:]
	}
	return verdicts
}

// missingLine is the missing input of the pull request pr, the head and the base commit, with the
// reason git's run gives: the guard's kill where it killed the command, else reason, with git's
// own words.
func missingLine(pr int, head, base, reason string, run gitRun, what string) raw.GitMissingFields {
	line := raw.GitMissingFields{Kind: raw.GitMissingLine, PR: pr, Head: head, Base: base, Reason: reason}
	switch {
	case run.killed != "":
		line.Reason = run.killed
		line.Detail = fmt.Sprintf("%s was killed past the guard's %s", what, strings.ReplaceAll(run.killed, "-", " "))
	case run.err != nil:
		line.Detail = fmt.Sprintf("%s: %v", what, run.err)
	case what != "":
		line.Detail = strings.TrimSpace(fmt.Sprintf("%s exited %d: %s", what, run.code, stderrSummary(run.stderr)))
	}
	return line
}

// headAt is a head of a pull request before its reading: its commit, the moment it stood from,
// where that moment comes from, and its place in the timeline, which tells two of one second
// apart.
type headAt struct {
	sha   string
	at    time.Time
	from  string
	place int
}

// later says whether the head a stood after b: by time, then a force push after a commit of the
// same second, then the later event of the timeline.
func later(a, b headAt) bool {
	switch {
	case !a.at.Equal(b.at):
		return a.at.After(b.at)
	case a.from != b.from:
		return a.from == raw.GitHeadForcePush
	default:
		return a.place > b.place
	}
}

// selectHeads is the heads of a pull request the git file holds: each head its timeline gives
// whose moment falls in the window's inputs [reach, end), the one standing at that start, each
// head a read of the window's log names, and, from those reads, each head a read names that the
// timeline does not give, at the earliest read's time. Each head is written once, at its earliest
// moment, a force push before a commit of that moment; by time, then commit.
func selectHeads(timeline []raw.TimelineEvent, reads []headRead, reach, end time.Time) []raw.GitHead {
	named := make(map[string]bool, len(reads))
	for _, read := range reads {
		named[read.sha] = true
	}
	var candidates []headAt
	for place, event := range timeline {
		switch {
		case event.Kind == raw.EventCommitted:
			candidates = append(candidates, headAt{sha: event.Commit, at: event.At, from: raw.GitHeadCommit, place: place})
		case event.Kind == raw.EventForcePushed && event.Commit != "":
			candidates = append(candidates, headAt{sha: event.Commit, at: event.At, from: raw.GitHeadForcePush, place: place})
		}
	}
	kept := make(map[string]headAt)
	keep := func(head headAt) {
		if held, ok := kept[head.sha]; !ok || later(held, head) {
			kept[head.sha] = head
		}
	}
	var standing *headAt
	for _, head := range candidates {
		switch {
		case head.at.Before(reach):
			if standing == nil || later(head, *standing) {
				standing = &headAt{sha: head.sha, at: head.at, from: head.from, place: head.place}
			}
		case head.at.Before(end), named[head.sha]:
			keep(head)
		}
	}
	if standing != nil {
		keep(*standing)
	}
	for _, read := range reads {
		if _, held := kept[read.sha]; !held {
			keep(headAt{sha: read.sha, at: read.at, from: raw.GitHeadRead, place: -1})
		}
	}
	heads := make([]raw.GitHead, 0, len(kept))
	for _, head := range kept {
		heads = append(heads, raw.GitHead{SHA: head.sha, At: head.at.UTC(), From: head.from})
	}
	slices.SortFunc(heads, func(a, b raw.GitHead) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return strings.Compare(a.SHA, b.SHA)
	})
	return heads
}

// headRead is a head of a pull request that a read of its merge state in the window's log names,
// with the moment of the read.
type headRead struct {
	sha string
	at  time.Time
}

// prGit is one pull request of a repository as the git phase reads it: its number, the commit
// GitHub records it merged as where the tip its heads are read against is read from that commit
// (readTip), its base branch and the times its base changed, its heads, and that tip where the
// window's merges give it.
type prGit struct {
	number      int
	merge       string
	base        string
	baseChanges []time.Time
	heads       []raw.GitHead
	tip         string
	// stretch is from the pull request's first approval to its merge or close, and stretchHead the
	// head standing at its start; the stretch is empty where no approval stands in the window's
	// inputs.
	from, to    time.Time
	stretchHead string
}

// stretches says whether the two pull requests' stretches from their first approval to their
// merge or close overlap, so that the conflict between them is one the record could have met.
func (p prGit) overlaps(other prGit) bool {
	if p.from.IsZero() || other.from.IsZero() {
		return false
	}
	return p.from.Before(other.to) && other.from.Before(p.to)
}
