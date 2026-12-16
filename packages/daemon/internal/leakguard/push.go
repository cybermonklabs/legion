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
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// gitPins is the configuration every git this package starts reads last: no hook or file-system
// monitor runs.
var gitPins = []string{
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.fsmonitor=false",
}

// gitArgv puts the pins before one git command.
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

// deletion reports whether this update has no local commit to push.
func (u Update) deletion() bool {
	return u.LocalSHA == "" || zeroSHA(u.LocalSHA)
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
	// Dir is the repository the push is made from, which the shared check runs in.
	Dir string
	// Remote is the remote's name, as git hands it to a pre-push hook ("origin"): for a push to a
	// URL rather than to a remote (`git push <url>`), git hands the URL as typed here.
	Remote string
	// URL is the remote's URL, as git hands it to a pre-push hook.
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
// lines on its standard input, the repository as its working directory. Under a deployment that
// runs no shared check (sharedCheck) the push is cleared. The caller rereads the source refs after
// every check with RecheckPushRefs.
func (g *Guard) Push(ctx context.Context, req PushRequest) error {
	what := PushName(req.Remote)
	check, err := g.sharedCheck(what)
	if err != nil {
		return err
	}
	defer check.remove()
	if check.path == "" {
		return nil
	}
	var lines strings.Builder
	for _, update := range req.Updates {
		lines.WriteString(update.Line())
		lines.WriteString("\n")
	}
	// bash runs the check rather than the check running itself: that is the shape git's own
	// pre-push hook calls it in, and the one the check documents for a push.
	return g.shared(ctx, what, child{
		argv:  []string{"bash", check.path, req.Remote, req.URL},
		dir:   req.Dir,
		stdin: strings.NewReader(lines.String()),
	})
}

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
	out, err := g.git(ctx, dir, slices.Concat([]string{"for-each-ref", "--format=%(objectname) %(refname)", "--"}, strong, weak)...)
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
		object, err := g.git(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", source)
		return strings.TrimSpace(object), err
	case 1:
		return matched[0], nil
	}
	return "", fmt.Errorf("the source matches more than one ref")
}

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

// zeroSHA is whether sha is git's "this ref is not there": all zeros, of whatever length the
// repository's hash is.
func zeroSHA(sha string) bool {
	return sha != "" && strings.Trim(sha, "0") == ""
}

// git runs one git command in dir and answers its standard output, failing where git itself does.
// A failure quotes only what git wrote on its standard error (gitSaid), never its standard
// output, while git says why it failed on its standard error. Reading the two apart also keeps a
// warning git writes on its standard error out of what is parsed from its output.
func (g *Guard) git(ctx context.Context, dir string, args ...string) (string, error) {
	return g.gitRun(ctx, child{dir: dir, argv: gitArgv(args...)})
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

// gitRun runs c, a git whose argv c already holds, and captures its standard error separately. A
// git that exits nonzero is named by its command (gitCommand), which skips git's own options and
// pins.
func (g *Guard) gitRun(ctx context.Context, c child) (string, error) {
	var stderr bytes.Buffer
	c.stderr = &stderr
	status, out, err := g.run(ctx, c)
	if err != nil {
		return "", procgroup.Said(err, gitSaid(stderr.String()))
	}
	if status != 0 {
		return "", gitExited("git "+gitCommand(c.argv[1:]), status, stderr.String())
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
