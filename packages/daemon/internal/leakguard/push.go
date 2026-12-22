package leakguard

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// gitCommonPins is the configuration every git this package starts reads last: no hook or
// file-system monitor runs; a path is printed as it is, rather than with its non-ASCII bytes
// escaped, so that what the rules read is the path the destination would hold; and git show
// writes UTF-8, whatever i18n.logOutputEncoding — or i18n.commitEncoding, which git show falls
// back to where i18n.logOutputEncoding is unset — the repository's configuration or a `git -c` on
// the push (GIT_CONFIG_PARAMETERS) names, which a command line's -c outranks: in UTF-16 each
// letter would hold a zero byte, and the fields Guard.commitRecords splits git show's answer into
// at zero bytes would be single letters, a merge's parents read as one.
var gitCommonPins = []string{
	"-c", "core.quotePath=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.fsmonitor=false",
	"-c", "i18n.logOutputEncoding=UTF-8",
}

// gitPins is gitCommonPins for the content scans, with no replacement object standing in for a
// commit, so the records they read are the objects the push sends. The reread of a push's sources
// alone keeps replacement objects, as git's push resolves a source with them (Guard.gitPushSource).
var gitPins = append([]string{"--no-replace-objects"}, gitCommonPins...)

// gitArgv puts the content-scan pins before one git command.
func gitArgv(args ...string) []string {
	return append(append([]string{"git"}, gitPins...), args...)
}

// Update is one line of what git hands a pre-push hook on standard input: the ref being pushed,
// the commit it is at, the ref it is being pushed to, and the commit the destination holds there.
// A sha of all zeros means the ref is not there: on the local side a deletion, on the remote side
// a ref the push creates.
type Update struct {
	LocalRef  string
	LocalSHA  string
	RemoteRef string
	RemoteSHA string
}

// Line is the update as git writes it to a pre-push hook, which is how the shared check reads it.
func (u Update) Line() string {
	return strings.Join([]string{u.LocalRef, u.LocalSHA, u.RemoteRef, u.RemoteSHA}, " ")
}

// ref is the name the destination would hold, which is the name a push publishes. A deletion
// names only the remote ref; a push of a local ref to no remote ref at all can only report the
// local one.
func (u Update) ref() string {
	if u.RemoteRef != "" {
		return u.RemoteRef
	}
	return u.LocalRef
}

// deletion reports whether this update has no local commit to push.
func (u Update) deletion() bool {
	return u.LocalSHA == "" || zeroSHA(u.LocalSHA)
}

// addsObjects reports whether some update of the push is no deletion: a push of deletions alone
// adds nothing, and the guard reads nothing of the repository for it.
func (r PushRequest) addsObjects() bool {
	return slices.ContainsFunc(r.Updates, func(update Update) bool { return !update.deletion() })
}

// ParseUpdates reads git's pre-push lines, four fields a line, as a `legion leak-check` standing
// in for a pre-push hook reads them from its own standard input. A line with another field count
// is refused rather than guessed at: a check that misread its input would scan the wrong commits.
func ParseUpdates(r io.Reader) ([]Update, error) {
	var updates []Update
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 4 {
			return nil, fmt.Errorf("a pre-push line holds %d fields, not the four git writes", len(fields))
		}
		updates = append(updates, Update{LocalRef: fields[0], LocalSHA: fields[1], RemoteRef: fields[2], RemoteSHA: fields[3]})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return updates, nil
}

// PushRequest is one push: the repository it is made from, the remote it is made to, and what it
// would move there.
type PushRequest struct {
	// Dir is the repository the push is made from, which the shared check and the git commands
	// that read the records both run in, and which a URL that is a relative local path is read
	// against (againstDir).
	Dir string
	// Remote is the remote's name, as git hands it to a pre-push hook ("origin"): for a push to a
	// URL rather than to a remote (`git push <url>`), git hands the URL as typed here.
	Remote string
	// URL is the remote's URL, as git hands it to a pre-push hook. The destination repository is
	// read from it (RepoFromURL).
	URL string
	// Updates is what the push would move, one entry per ref.
	Updates []Update
}

// PushName is what a refusal and a setup failure of a push call the write: "the push to origin",
// the remote as git named it to the hook and as shownText shows it, and "the push" where the
// caller has no remote's name. It is exported because a caller that reports a failure of its own
// before the guard runs — `legion leak-check pre-push` reading git's update lines — must name the
// write in the same words the guard would, and two copies of one sentence are two that drift
// apart.
func PushName(remote string) string {
	if remote == "" {
		return "the push"
	}
	return "the push to " + shownText(remote)
}

// Push checks a push before it is made. The shared check runs in its pre-push shape — the update
// lines on its standard input, the repository as its working directory — and then, where a rule is
// named and for a destination GitHub reports public, the deployment's private-name rules read the
// push's records: each ref name; for each annotated tag the destination does not hold, along the
// chain of tags it is of, the tag's name, its tagger, each other header and its message
// (Guard.tagRecords); for each commit neither the destination nor its public fork parent already
// holds, the author, the committer, each other header (a merge's mergetag), the message, each
// added or renamed path, and each added line; and for a blob or a tree a ref or a tag is at, the
// blob's lines or the tree's paths and lines (Guard.blobRecords, Guard.treeRecords). Where no rule
// is named, no visibility is read and no git reads the push's records. Under a deployment that runs
// no shared check (sharedCheck) the rules are the whole of it.
// The caller rereads the source refs after every check with RecheckPushRefs.
//
// What the destination already holds, the commits and the tag objects, blobs and trees at its
// refs, is read from the destination itself, once, where an update is no deletion
// (Guard.advertised), and a read that fails refuses the push as a setup failure naming the URL.
// No ref of the repository's own says what it holds: git moves
// refs/remotes/<remote>/* for a push to whatever URL the remote pushes to at the time, a
// rehearsal's pushurl included, and a ref can be written by hand.
// After that read the guard checks for a public fork parent and counts its advertised history
// as held too. It reports a failed parent read without refusing the push.
//
// In a partial clone (Guard.pushPromisors) under a named rule file, the guard reads the
// destination's visibility and what the push adds (Guard.planPush) before the shared check runs,
// and fetches in one batch the blobs the clone lacks that its records are read from
// (Guard.prefetch), so that neither the shared check nor the guard's own read fetches them one at
// a time. A failure of those reads then refuses the push before the shared check runs, where in
// any other clone it refuses it after. The shared check can fetch a tip of the destination into
// the clone, so after it the guard lists the push again where the clone now holds more of the
// destination's tips (Guard.relistPush), and reads the push as it would have read it after the
// shared check. The rule file is read first in any clone, and a rule file that cannot be used
// refuses the push after the shared check; where none is named, the guard runs no git at all.
//
// The records are scanned one at a time as they are read (pass), so the rule pass never holds the
// push's whole content: a commit's files are read one at a time (Guard.fileLines). The prefetch and
// the read of the records each run under a watch (Guard.watched): one that makes no progress for
// pushReadStallBound, as a partial clone's read waits on a promisor remote that does not answer, is
// stopped and refuses the push as a setup failure, a stalled prefetch before the shared check runs.
func (g *Guard) Push(ctx context.Context, req PushRequest) error {
	what := PushName(req.Remote)
	check, err := g.sharedCheck(what)
	if err != nil {
		return err
	}
	defer check.remove()
	rules, rulesErr := g.rules(what)
	// plan reads the destination's visibility and what the push adds (Guard.planPush) once: before
	// the shared check in a partial clone, after it in any other.
	plan := sync.OnceValues(func() (*pushRead, error) { return g.planPush(ctx, req, what) })
	var remotes []string
	if rulesErr == nil && rules != nil {
		if remotes = g.pushPromisors(ctx, req); len(remotes) > 0 {
			read, err := plan()
			if err != nil {
				return err
			}
			if read != nil {
				if err := g.watched(ctx, req, func(reading context.Context) error {
					return g.prefetch(reading, req, remotes, read)
				}); err != nil {
					return &SetupFailure{What: what, Why: pushReadFailed, Err: err}
				}
			}
		}
	}
	if check.path != "" {
		var lines strings.Builder
		for _, update := range req.Updates {
			lines.WriteString(update.Line())
			lines.WriteString("\n")
		}
		// bash runs the check rather than the check running itself: that is the shape git's own
		// pre-push hook calls it in, and the one the check documents for a push.
		if err := g.shared(ctx, what, child{
			argv:  []string{"bash", check.path, req.Remote, req.URL},
			dir:   req.Dir,
			stdin: strings.NewReader(lines.String()),
		}); err != nil {
			return err
		}
	}
	if rulesErr != nil {
		return rulesErr
	}
	if rules == nil {
		return nil
	}
	read, err := plan()
	if err != nil {
		return err
	}
	if read == nil {
		return nil
	}
	if len(remotes) > 0 {
		// The push was listed before the shared check, which can fetch a tip of the destination
		// into the clone (Guard.relistPush).
		if err := g.relistPush(ctx, req, read); err != nil {
			return &SetupFailure{What: what, Why: pushReadFailed, Err: err}
		}
	}
	pass := rules.newPass(ctx)
	if err := g.readRecords(ctx, req, read, pass.add); err != nil && pass.err == nil {
		return &SetupFailure{What: what, Why: pushReadFailed, Err: err}
	}
	return pass.end(what)
}

// planPush reads the destination's visibility (Guard.scanThrough) and, for a public destination,
// what the push adds (Guard.readPush), and answers nil for a destination that is not public.
func (g *Guard) planPush(ctx context.Context, req PushRequest, what string) (*pushRead, error) {
	slug := RepoFromURL(req.URL)
	public, err := g.scanThrough(ctx, what, slug)
	if err != nil || !public {
		return nil, err
	}
	return g.readPush(ctx, req, what, slug)
}

// pushRead is what the guard reads of a push before its records (Guard.readPush): tips, the
// destination's advertised tips, and not and objects, the commits the clone holds of them as
// rev-list exclusions and the tag objects, blobs and trees it holds at them (Guard.advertised);
// and updates, the commits each update would add, listed with not (Guard.pushCommits).
type pushRead struct {
	tips    []string
	not     string
	objects []string
	updates [][]pushCommit
}

// held is a walk's read map (Guard.walkPush) at its start: the objects the destination holds,
// which are never read.
func (r *pushRead) held() map[string]bool {
	held := make(map[string]bool, len(r.objects))
	for _, object := range r.objects {
		held[object] = true
	}
	return held
}

// readPush reads what the destination holds, where an update is no deletion, and the destination's
// fork parent, where slug names a repository on GitHub, and lists each update's commits. If a walk
// with the parent's exclusions fails, every update is listed again using only the destination's
// exclusions. A failed read of the destination, and a listing that fails, refuse the push as a
// setup failure; a failed parent read is told in one line (Guard.parentWarning). It removes the
// parent's scratch repository once the commits are listed, the scratch's last use.
func (g *Guard) readPush(ctx context.Context, req PushRequest, what, slug string) (*pushRead, error) {
	read := &pushRead{}
	var parent parentHistory
	if req.addsObjects() {
		var err error
		if read.tips, read.not, read.objects, err = g.advertised(ctx, req.Dir, req.URL); err != nil {
			return nil, &SetupFailure{What: what, Why: "the destination's refs could not be read", Err: err}
		}
		if slug != "" {
			parent = g.readParent(ctx, req, slug)
			if parent.scratch != "" {
				defer g.removeParentScratch(ctx, req, parent.scratch)
			}
		}
	}
	not := read.not
	updates, err := g.pushCommits(ctx, req, not, parent)
	var walk *parentWalkError
	switch {
	case errors.As(err, &walk):
		// One diagnostic describes both failures if the parent read was partial and the walk
		// with the remaining tips also fails. Cleanup can still report a separate failure.
		g.parentWarning(ctx, req, "the push is read as at main", errors.Join(parent.readErr, err))
		updates, err = g.pushCommits(ctx, req, not, parentHistory{})
	case parent.readErr != nil:
		g.parentWarning(ctx, req, parent.consequence, parent.readErr)
	}
	if err != nil {
		return nil, &SetupFailure{What: what, Why: pushReadFailed, Err: err}
	}
	read.updates = updates
	return read, nil
}

// relistPush lists read's commits again where the clone now holds more of the destination's tips
// than when they were listed (Guard.readPush): the shared check fetches a tip of the destination
// the clone lacks, such as its default branch's, before it reads the push, and a push listed
// before that fetch would hold commits the destination already has. Each update keeps the commits
// of its first listing that the new exclusions do not reach. The walk also excludes the first
// listing's frontier, the parents of its commits that it did not list, which the destination, the
// fork parent or the remote ref holds: it walks no commit the first listing did not, so it keeps
// out what the parent's exclusions kept out, the parent's scratch being gone by now, and it meets
// no shallow commit the first listing did not meet. Where the clone holds no more tips, nothing is
// listed again.
func (g *Guard) relistPush(ctx context.Context, req PushRequest, read *pushRead) error {
	not, objects, _, err := g.commitTips(ctx, req.Dir, read.tips, fetchesNothing)
	if err != nil || not == read.not {
		return err
	}
	for i, update := range req.Updates {
		if update.deletion() || len(read.updates[i]) == 0 {
			continue
		}
		first := make(map[string]bool, len(read.updates[i]))
		for _, commit := range read.updates[i] {
			first[commit.id] = true
		}
		var frontier strings.Builder
		for _, commit := range read.updates[i] {
			for _, parent := range commit.parents {
				if !first[parent] {
					frontier.WriteString("^" + parent + "\n")
				}
			}
		}
		listed, err := g.commits(ctx, req, not+frontier.String(), update, parentHistory{})
		if err != nil {
			return err
		}
		read.updates[i] = slices.DeleteFunc(listed, func(commit pushCommit) bool { return !first[commit.id] })
	}
	read.not, read.objects = not, objects
	return nil
}

// pushReadFailed is the setup failure of a read of what a push adds: the listing of its commits
// (Guard.readPush) and the read of its records (Guard.pushRecords).
const pushReadFailed = "what the push adds could not be read"

// RecheckPushRefs reads each source but a deletion's once more, as git's push resolves it after
// the hook returns (Guard.pushSourceObject), and refuses the push where a source names another
// object than the one checked. A read that fails, and a source that matches more than one ref,
// refuse as a setup failure.
func (g *Guard) RecheckPushRefs(ctx context.Context, req PushRequest) error {
	what := PushName(req.Remote)
	for _, update := range req.Updates {
		if update.deletion() {
			continue
		}
		now, err := g.pushSourceObject(ctx, req.Dir, update.LocalRef)
		if err != nil {
			return &SetupFailure{What: what, Why: "the source ref " + shownText(update.LocalRef) + " could not be reread", Err: err}
		}
		if now != update.LocalSHA {
			return &Refusal{What: what, By: byMovedRef, Lines: []string{
				fmt.Sprintf("%s was %s and now names %s; nothing was sent; push again", shownText(update.LocalRef), update.LocalSHA, now),
			}}
		}
	}
	return nil
}

// pushSourceObject is the object git's push sends for source, the local ref of a pre-push hook's
// line: the name git's remote helper hands send-pack again after the hook. git's push matches
// that name against the local refs first (remote.c's count_refspec_match), and reads it as an
// object name only where no ref matches (get_oid), with replacement objects. The refs it matches
// from are every ref under refs/ but one a single level below it, such as refs/<object name>
// (remote.c's one_local_ref), so a full object name beside such a ref is still the object; and
// a ref matches by git's rules for an abbreviated ref name (refs.c's ref_rev_parse_rules). The
// strong matches are source itself, refs/<source>, refs/tags/<source> and refs/heads/<source>, and
// the weak ones refs/remotes/<source> and refs/remotes/<source>/HEAD. One strong match is the ref
// git sends; with no strong match, one weak match is; and two of the class that decides are an
// ambiguous source, which git's push refuses as well.
func (g *Guard) pushSourceObject(ctx context.Context, dir, source string) (string, error) {
	strong := []string{source, "refs/" + source, "refs/tags/" + source, "refs/heads/" + source}
	weak := []string{"refs/remotes/" + source, "refs/remotes/" + source + "/HEAD"}
	out, err := g.gitPushSource(ctx, dir, slices.Concat([]string{"for-each-ref", "--format=%(objectname) %(refname)", "--"}, strong, weak)...)
	if err != nil {
		return "", err
	}
	var strongObjects, weakObjects []string
	for line := range strings.Lines(out) {
		object, ref, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if below, ok := strings.CutPrefix(ref, "refs/"); !ok || !strings.Contains(below, "/") {
			continue
		}
		switch {
		case slices.Contains(strong, ref):
			strongObjects = append(strongObjects, object)
		case slices.Contains(weak, ref):
			weakObjects = append(weakObjects, object)
		}
	}
	matched := strongObjects
	if len(matched) == 0 {
		matched = weakObjects
	}
	switch len(matched) {
	case 0:
		object, err := g.gitPushSource(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", source)
		return strings.TrimSpace(object), err
	case 1:
		return matched[0], nil
	}
	return "", fmt.Errorf("the source matches more than one ref")
}

// pushRecords hands emit everything a push would publish, as records, update by update: the ref
// name; then the records of each annotated tag along the chain the update's local side is at,
// down to the first tag the destination holds or this push read already (Guard.tagRecords); then,
// where that side or the chain is at a blob or a tree neither holds nor read, the blob's lines
// (Guard.blobRecords) or the tree's paths and lines (Guard.treeRecords), and else, for each commit
// the update would add, one for the author identity, one for the committer identity, one for each
// other header (Guard.commitRecords), one for the message, one for each added or renamed path and
// one for each added line. read is what Guard.readPush read of the push: the objects the
// destination holds, which are never read, and each update's commits. A commit, a tag, a blob or a
// tree reached by two of the push's refs is read once. A deletion adds nothing, and a push of
// deletions alone reads nothing of the repository. An error of emit stops the read and is the
// answer. The read reads no attribute of its own: git's own diff decides whether a commit's file
// with a zero byte is binary (Guard.fileLines).
func (g *Guard) pushRecords(ctx context.Context, req PushRequest, read *pushRead, emit func(Record) error) (err error) {
	// batch reads the push's commit objects and the blobs its refs are at, one git for the whole
	// push rather than one apiece, started at the first of them (start) and ended once the push is
	// read or has failed.
	var batch *blobBatch
	defer func() {
		if batch != nil {
			err = batch.close(err)
		}
	}()
	start := func() error {
		if batch != nil {
			return nil
		}
		started, err := g.startGit(ctx, req.Dir, "cat-file", "--batch")
		if err != nil {
			return err
		}
		batch = &blobBatch{gitBatch: started}
		return nil
	}
	return g.walkPush(ctx, req, read.updates, read.held(), emit, pushReader{
		blob: func(blob string) error {
			if err := start(); err != nil {
				return err
			}
			return g.blobRecords(batch, blob, emit)
		},
		tree: func(tree string) error {
			return g.treeRecords(ctx, req.Dir, tree, emit)
		},
		commit: func(commit pushCommit) error {
			if err := start(); err != nil {
				return err
			}
			return g.commitRecords(ctx, req.Dir, commit.id, batch, emit)
		},
	})
}

// pushReader reads the objects of a push that Guard.walkPush reaches: blob and tree, a blob or a
// tree an update's tag chain ends at, and commit, each commit an update would add.
type pushReader struct {
	blob, tree func(object string) error
	commit     func(commit pushCommit) error
}

// walkPush walks the push's updates in the order Guard.pushRecords reads them, and hands reader
// each object the read reads, once, and emit each update's ref record and the records of its tag
// chain (Guard.tagRecords). updates are the commits each update would add (Guard.pushCommits),
// and read the objects not to read, which the walk adds every object it reaches to. The read of
// the push and its prefetch (Guard.prefetch) both walk the push through it, so the objects the
// prefetch lists are the ones the read reads.
func (g *Guard) walkPush(ctx context.Context, req PushRequest, updates [][]pushCommit, read map[string]bool, emit func(Record) error, reader pushReader) error {
	for i, update := range req.Updates {
		if ref := update.ref(); ref != "" {
			if err := emit(RefRecord(ref)); err != nil {
				return err
			}
		}
		if update.deletion() {
			continue
		}
		kind, object, err := g.tagRecords(ctx, req.Dir, update.LocalSHA, read, emit)
		if err != nil {
			return err
		}
		switch kind {
		case "blob":
			read[object] = true
			if err := reader.blob(object); err != nil {
				return err
			}
			continue
		case "tree":
			read[object] = true
			if err := reader.tree(object); err != nil {
				return err
			}
			continue
		}
		for _, commit := range updates[i] {
			if read[commit.id] {
				continue
			}
			read[commit.id] = true
			if err := reader.commit(commit); err != nil {
				return err
			}
		}
	}
	return nil
}

// pushCommit is a commit an update would add, and its parents as `git rev-list --parents` lists
// them (Guard.commits).
type pushCommit struct {
	id      string
	parents []string
}

// pushCommits lists each non-deletion update before any records are emitted. The result is
// indexed by update, so each ref still precedes its commits when the rule pass reads them.
func (g *Guard) pushCommits(ctx context.Context, req PushRequest, not string, parent parentHistory) ([][]pushCommit, error) {
	updates := make([][]pushCommit, len(req.Updates))
	for i, update := range req.Updates {
		if update.deletion() {
			continue
		}
		commits, err := g.commits(ctx, req, not, update, parent)
		if err != nil {
			return nil, err
		}
		updates[i] = commits
	}
	return updates, nil
}

// parentWalkError identifies a failed rev-list with the parent's exclusions so the guard can
// retry the whole push using only the destination's exclusions.
type parentWalkError struct{ err error }

// Error names the command that failed and what it reported.
func (e *parentWalkError) Error() string {
	return "git rev-list with the parent's tips: " + e.err.Error()
}

// Unwrap returns the underlying Git error.
func (e *parentWalkError) Unwrap() error { return e.err }

// pushConfiguration is the configuration of the push in dir as the push reads it: `git config -z
// --list`, with the package's pins (gitArgv), under the guard's environment with no GIT_CONFIG
// (withoutConfigFile), its standard error read apart and quoted where it fails, as Guard.git's
// is. It holds every scope down to the command line's (GIT_CONFIG_PARAMETERS, which `git -c` hands
// the hook, and a GIT_CONFIG_COUNT block). Of the gits a push and the guard run, only `git config`
// reads GIT_CONFIG, as the one file it reads in place of every scope, the command line's too:
// measured with git 2.47.3 on 2026-11-28, `GIT_CONFIG=/dev/null git -c a.b=c config -z --list`
// printed nothing, while under it `git remote get-url --all origin` printed origin's URL and a push
// by origin ran the remote.origin.receivepack the repository's own file set, which wrote to
// another repository. A read under it would see none of the settings the push runs by, which the
// review of cybermonklabs/legion#5914 reproduced through the hook: GIT_CONFIG=/dev/null over a
// remote.origin.receivepack had such a push cleared, and its receive-pack wrote the refused commit
// to another repository. Guard.StaysLocal reads it once (writesOnlyToItsURL), and R1 (e) keeps a
// push under GIT_CONFIG guarded all the same (knownGitNames).
func (g *Guard) pushConfiguration(ctx context.Context, dir string) (string, error) {
	var stderr strings.Builder
	status, out, err := g.run(ctx, child{
		argv:    gitArgv("config", "-z", "--list"),
		dir:     dir,
		inherit: withoutConfigFile,
		stderr:  &stderr,
	})
	if err != nil {
		return "", procgroup.Said(err, gitSaid(stderr.String()))
	}
	if status != 0 {
		return "", gitExited("git config", status, stderr.String())
	}
	return out, nil
}

// configFileVar is the variable `git config` reads the one file it reads from in place of every
// scope, and which no other git reads (Guard.pushConfiguration).
const configFileVar = "GIT_CONFIG"

// withoutConfigFile is the inherit of pushConfiguration's child: every entry of the base but
// GIT_CONFIG, so that `git config` reads every scope the push reads.
func withoutConfigFile([]string) func(name, value string) bool {
	return func(name, _ string) bool { return name != configFileVar }
}

// commits are the commits one update would add to the destination, oldest first: the commits
// the local side has, less the ones the destination holds already. It holds every commit a
// branch or a tag the destination advertises reaches, where the repository has that tip (not,
// Guard.advertised): a commit there is the destination's, so the push does not publish it. Where
// the destination has a commit at the ref and the repository has it too, it also holds that
// commit and everything before it. The advertised tips count for a ref the destination has as
// much as for a new one. Without them, a forward merge (the default branch merged onto an older
// tip of the branch) would read every commit of the default branch since that tip, not only the
// merge and the branch's own commits. A public parent's tips also count as held, including tips
// read from a scratch object store. Revisions are fed to rev-list on stdin, since either
// repository can advertise thousands of refs.
//
// In a shallow repository the walk from a held commit stops at a shallow commit, whose parents the
// repository does not hold, so the destination's commits beneath it read as the push's own: a
// scan of history the destination has published, refused over a commit it already holds. A
// commit of the push with parents the repository does not hold is therefore refused rather than
// read (shallowFloor). Only a rev-list that uses the parent's tips can ask for a fallback walk;
// the shallow-floor check still refuses the push as it would without a parent.
func (g *Guard) commits(ctx context.Context, req PushRequest, not string, update Update, parent parentHistory) ([]pushCommit, error) {
	fed := update.LocalSHA + "\n"
	has, err := g.holds(ctx, req.Dir, update.RemoteSHA)
	if err != nil {
		return nil, err
	}
	if has {
		fed += "^" + update.RemoteSHA + "\n"
	}
	// --parents writes each commit's parents after it, as the repository holds them: none for a
	// root commit, and none for a shallow one.
	out, err := g.gitFed(ctx, child{
		dir:   req.Dir,
		env:   parent.env,
		stdin: io.MultiReader(strings.NewReader(fed), strings.NewReader(not), strings.NewReader(parent.not)),
	}, nil, "rev-list", "--reverse", "--parents", "--stdin")
	if err != nil {
		if parent.not != "" {
			return nil, &parentWalkError{err}
		}
		return nil, err
	}
	var commits []pushCommit
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) == 1 {
			if err := g.shallowFloor(ctx, req, fields[0]); err != nil {
				return nil, err
			}
		}
		commits = append(commits, pushCommit{id: fields[0], parents: fields[1:]})
	}
	return commits, nil
}

// shallowFloor is an error where commit, which the repository holds no parent of, is a shallow
// commit rather than a root commit: its own object names parents, which a fetch with a depth left
// out. The error names the commit and the fetch that brings its parents in from the push's own
// destination: the remote the push names where the repository has a remote of that name, and
// otherwise the push's URL as the URL rule prints it (redact.URLCredentials), its userinfo
// written as the mark and its query removed. The remotes are read only here, where the push is
// refused.
func (g *Guard) shallowFloor(ctx context.Context, req PushRequest, commit string) error {
	object, err := g.git(ctx, req.Dir, "cat-file", "commit", commit)
	if err != nil {
		return err
	}
	header, _, _ := strings.Cut(object, "\n\n")
	if !strings.HasPrefix(header, "parent ") && !strings.Contains(header, "\nparent ") {
		return nil
	}
	remotes, err := g.git(ctx, req.Dir, "remote")
	if err != nil {
		return err
	}
	from := redact.URLCredentials(req.URL)
	if slices.Contains(strings.Fields(remotes), req.Remote) {
		from = req.Remote
	}
	fetch := strings.TrimSpace("git fetch --unshallow " + from)
	return fmt.Errorf("commit %s is a shallow commit of this repository, which holds none of its parents, so which of the commits beneath it the destination holds cannot be read; `%s` fetches them, and the push can then be made again", short(commit), fetch)
}

// holds is whether the repository has the commit sha names: false for a ref the push creates
// (a sha of all zeros), and false for a remote sha this repository has never fetched, where the
// destination's advertised refs alone say what it holds. It fetches nothing (fetchesNothing): in
// a partial clone a commit the clone lacks would otherwise be fetched to be answered.
func (g *Guard) holds(ctx context.Context, dir, sha string) (bool, error) {
	if sha == "" || zeroSHA(sha) {
		return false, nil
	}
	status, _, err := g.run(ctx, child{argv: gitArgv("cat-file", "-e", sha+"^{commit}"), dir: dir, env: fetchesNothing})
	if err != nil {
		return false, err
	}
	return status == 0, nil
}

// zeroSHA is whether sha is git's "this ref is not there": all zeros, of whatever length the
// repository's hash is.
func zeroSHA(sha string) bool {
	return sha != "" && strings.Trim(sha, "0") == ""
}

// commitRecords hands emit one commit as records: the identities, the commit's other headers, the
// message, then the added and renamed paths and the added lines. The identities and the message
// come from the commit itself as git show formats them, and the added and renamed paths and the
// added lines from its files, read from their blobs, git's own diff deciding whether a file with a
// zero byte is binary: a commit of at most one parent's from diff-tree's listing of its files
// against its parent (Guard.fileLines), and a merge's from the files that differ from every
// parent's (Guard.mergeLines).
//
// A commit publishes every header it holds, and git show formats no other: a merge of a signed
// tag holds that whole tag object in its mergetag header, the tag's name, its tagger and its
// message. So each header is read too, from the commit's object as batch, the push's one
// cat-file --batch, answers it (Guard.pushRecords), as a record of the whole header
// (headerRecord, objectHeaders), unless the commit's other records hold it already: a tree or a
// parent line that holds an object id, and an author or a committer line that holds the identity
// read as that record and its date alone (identityLine).
//
// A record about a file carries that file's path as its label and as its Path, which is what the
// engine's path rules and a rule file's path-scoped allowlist read, and the path or the line as its
// text; an added line carries the line of the file it is added at as its FirstLine.
func (g *Guard) commitRecords(ctx context.Context, dir, commit string, batch *blobBatch, emit func(Record) error) error {
	parts, err := g.commitFields(ctx, dir, commit)
	if err != nil {
		return err
	}
	object, err := batch.object(commit, "commit")
	if err != nil {
		return fmt.Errorf("commit %s could not be read: %w", short(commit), err)
	}
	headers, _, _ := bytes.Cut(object, []byte("\n\n"))
	parents := strings.Fields(parts[3])
	label := "commit " + short(commit)
	for _, record := range []Record{
		{Label: label + " author", Text: parts[1]},
		{Label: label + " committer", Text: parts[2]},
	} {
		if err := emit(record); err != nil {
			return err
		}
	}
	for name, value := range objectHeaders(string(headers)) {
		if (name == "tree" || name == "parent") && commitid.Valid(value) ||
			name == "author" && identityLine(value, parts[1]) ||
			name == "committer" && identityLine(value, parts[2]) {
			continue
		}
		if err := emit(headerRecord(label, name, value, commitHeaders)); err != nil {
			return err
		}
	}
	if err := emit(Record{Label: label + " message", Text: parts[4]}); err != nil {
		return err
	}
	if len(parents) > 1 {
		return g.mergeLines(ctx, dir, commit, parents, emit)
	}
	return g.fileLines(ctx, dir, "commit", commit, len(parents), emit)
}

// commitFields is what git show formats of commit, split at the zero bytes it writes before and
// after each field: the author's identity, the committer's, the parents and the message, at 1 to 4.
// git show computes a commit's diff even with --no-patch, and in a partial clone the rename
// detection of a commit that deletes a file and adds a like one fetches the deleted file from the
// promisor to compare the two; the read needs no file, so it runs none (--no-renames).
func (g *Guard) commitFields(ctx context.Context, dir, commit string) ([]string, error) {
	// git writes the separator for itself, as %x00 in the format: an argument of this process's
	// own holding a zero byte is a child that cannot be started at all. %P comes before the
	// body, which is the one field that can hold a newline, so the parents are read without a
	// second git.
	const separator = "%x00"
	out, err := g.git(ctx, dir, "show", "--no-patch", "--no-renames", "--no-color",
		"--format="+separator+"%an <%ae>"+separator+"%cn <%ce>"+separator+"%P"+separator+"%B"+separator, commit)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(out, "\x00")
	if len(parts) < 5 {
		return nil, fmt.Errorf("git show %s answered no identity, parents and message", short(commit))
	}
	return parts, nil
}

// eachField hands each field of r that ends in delim to fn, delim included where it has one, as
// a slice fn must copy what it keeps of: a line of a blob for '\n', a field of a -z listing for 0.
// It holds one field at a time, however long: a field longer than its buffer is gathered whole
// before fn sees it. An error of fn stops the read and is the answer.
func eachField(r io.Reader, delim byte, fn func(field []byte) error) error {
	in := bufio.NewReaderSize(r, 64<<10)
	var long []byte
	for {
		chunk, err := in.ReadSlice(delim)
		if errors.Is(err, bufio.ErrBufferFull) {
			long = append(long, chunk...)
			continue
		}
		field := chunk
		if len(long) > 0 {
			long = append(long, chunk...)
			field = long
		}
		if len(field) > 0 {
			if err := fn(field); err != nil {
				return err
			}
		}
		// A long field's buffer is let go rather than kept for the rest of the read.
		long = nil
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// short is an object, a commit, a tag, a blob or a tree, as a report names it.
func short(commit string) string {
	return commit[:min(len(commit), 7)]
}

// git runs one git command in dir and answers its standard output, failing where git itself does:
// a record this package could not read is a setup failure, never a push read as clean. A failure
// quotes only what git wrote on its standard error (gitSaid), never its standard output, which is
// the push's own content (a commit's message, the paths of its files) and can be large, while git
// says why it failed on its standard error. Reading the two apart also keeps a warning git writes
// on its standard error out of the records parsed from its output.
func (g *Guard) git(ctx context.Context, dir string, args ...string) (string, error) {
	return g.gitWith(ctx, dir, nil, args...)
}

// prepushRefReadBound bounds the push step's reads of the remote-tracking ref of the default
// branch of a push's destination (Guard.DefaultBranchRef), all of them together, because the
// hook's context has no deadline and the step's own 240-second bound starts only once its script
// runs. The step's reads take 22 to 27 ms in an issue pod at no load, so the bound is far above a
// read that is not stuck.
var prepushRefReadBound = 5 * time.Second

func init() {
	programbound.Register(&prepushRefReadBound)
}

// DefaultBranchRef is the remote-tracking ref of the default branch of the destination of the
// push git hands the pre-push hook from the repository in dir, which the push step's script takes
// as its third argument. remote is the hook's first argument: git hands the remote's name there
// for a push that names a remote, and the URL for a push that names a URL. So the ref is
// refs/remotes/<remote>/HEAD where remote is one of the names `git remote` prints; for a push to
// a URL it is that ref of the first remote, in the order `git remote` prints them (sorted by
// name), whose URL (`git remote get-url`) sameRepository answers true for; and "" where there is
// none. It answers the ref's name and reads no ref: the script reads the ref itself, and leaves a
// push unchecked where the repository lacks it. A remote whose URL read fails names no repository
// and is passed over. Its reads go through Guard.git in dir, as Guard.StaysLocal's do, all under
// one bound, prepushRefReadBound. Its error is the sentence the step prints after `prepush: `,
// for a read that failed or that the bound stopped, and the step then goes on with no ref.
func (g *Guard) DefaultBranchRef(ctx context.Context, dir, remote string, sameRepository func(url string) bool) (string, error) {
	bound := programbound.Of(&prepushRefReadBound)
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	notRead := func(err error) error {
		if ctx.Err() == nil && errors.Is(bounded.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("the default branch's remote-tracking ref was not read within %d s", wholeSeconds(bound))
		}
		return fmt.Errorf("the default branch's remote-tracking ref could not be read: %w", err)
	}
	out, err := g.git(bounded, dir, "remote")
	if err != nil {
		return "", notRead(err)
	}
	// One name a line; a remote's name holds no space (Guard.remoteNames).
	names := strings.Fields(out)
	if slices.Contains(names, remote) {
		return "refs/remotes/" + remote + "/HEAD", nil
	}
	for _, name := range names {
		url, err := g.git(bounded, dir, "remote", "get-url", "--", name)
		if err == nil && sameRepository(strings.TrimSuffix(url, "\n")) {
			return "refs/remotes/" + name + "/HEAD", nil
		}
		if err != nil && bounded.Err() != nil {
			return "", notRead(err)
		}
	}
	return "", nil
}

// gitWith is git with its standard output read by stdout as git writes it (Guard.readOutput),
// where stdout is not nil, rather than answered whole: the listing of a commit's files is read so.
func (g *Guard) gitWith(ctx context.Context, dir string, stdout func(io.Reader) error, args ...string) (string, error) {
	return g.gitFed(ctx, child{dir: dir}, stdout, args...)
}

// gitFed runs git with the given child settings and the content-scan pins (gitArgv), through
// gitRun. The diffs of a merge against its parents, which bring a standard input of their own
// (Guard.mergeLines), and git's line counts of files with a zero byte, which bring an environment
// of their own (Guard.binaries), are read through it by stdout.
func (g *Guard) gitFed(ctx context.Context, c child, stdout func(io.Reader) error, args ...string) (string, error) {
	c.argv = gitArgv(args...)
	return g.gitRun(ctx, c, stdout)
}

// gitPushSource is git with gitCommonPins alone, for the reread of a push's sources: git's push
// resolves a source with replacement objects, and so does this. GIT_NO_REPLACE_OBJECTS from the
// push is inherited, as git's push inherits it.
func (g *Guard) gitPushSource(ctx context.Context, dir string, args ...string) (string, error) {
	return g.gitRun(ctx, child{dir: dir, argv: slices.Concat([]string{"git"}, gitCommonPins, args)}, nil)
}

// gitRun runs c, a git whose argv c already holds, and captures its standard error separately,
// writing it to c.stderr too where the caller set that, which reads it once git has ended
// (gitBatch). It passes standard output to stdout as git writes it (Guard.readOutput) where stdout
// is not nil, and answers it whole otherwise; where the caller sets c.stdout instead, standard
// output goes to c.stdout as git writes it, and gitRun then answers none of it (blobBatch). A git
// that exits nonzero is named by its command (gitCommand), which skips git's own options and pins,
// and one that died lacking an object (promisorLacked) names that object missing, as git 2.45's
// batches answer it. git runs untranslated, so that its line can be read.
func (g *Guard) gitRun(ctx context.Context, c child, stdout func(io.Reader) error) (string, error) {
	c.env = append(slices.Clip(c.env), untranslated)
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
		if lacked := promisorLackedIn(stderr.String()); status == 128 && len(lacked) == 1 {
			return "", fmt.Errorf("%s found %s missing: %s", what, lacked[0], gitSaid(stderr.String()))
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
