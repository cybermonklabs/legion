// Package leakguard is the one check a Legion write to a public GitHub repository passes before
// it writes, but a push of a tmux pane's git or jj, which runs no leak guard (docs/deployment.md).
// The check is the shared public leak check, a script this repository does not hold, found at
// each call (Resolve) and run in the shape the write has: a push, a gh call, or a piece of text.
// The deployment names it (Setting); under a deployment that names none, a write where no check
// is named skips it rather than being refused for its absence (Guard.sharedCheck).
//
// A call site reaches the guard through one of three entry points — Push, GhCall and Text — and
// reads one of two answers from a refused write: a *Refusal, which is about the text the write
// carries or a source ref that moved; and a *SetupFailure, which is the check missing, the check
// failing or a source ref that cannot be read. Both refuse the write; they are two types so that
// a call site can say which one it met, the way the shared check itself keeps "LEAK CHECK:
// refusing" apart from "LEAK CHECK SETUP ERROR". A setup failure prints a path, a repository slug
// or an option on one line and bounded (shownText): as it was written, where that is printable
// text of at most 200 bytes.
//
// A pre-push hook calls RecheckPushRefs once, after Push and any push step, and refuses a push
// whose source moved; a source may still move after that read and before the transport sends it.
package leakguard

import (
	"context"
	"os"
	"slices"
	"strings"
	"time"
)

// Visibility is what GitHub reports a repository as, which `legion gh` answers the shared check's
// own read of (Guard.Visibility).
type Visibility string

const (
	Public   Visibility = "public"
	Private  Visibility = "private"
	Internal Visibility = "internal"
)

// Options are what a guard is built with, and a field left empty is the ordinary case, a role's:
// every call resolves the check for itself (Resolve) in this process's own environment, and makes
// the private copy of a check under a deployment's digest under this package's PrivateCopyBase or
// its fallback. A caller sets what it holds of its own: `legion gh` an observer of the visibility
// answer (OnVisibility), the daemon the environment it resolves the machine's check in (Env), and a
// caller that is no role may set, on every call, the check it resolved for that call, the
// environment the guard's children start from, and the directory of the private copy (Check, Env
// and PrivateCopyBase). Visibility, Clock and Curl are seams a test fills.
type Options struct {
	// Check is the shared public leak check's path, which stands in front of every place Resolve
	// reads. Empty, every call resolves the check for itself (Resolve), as a role's `legion gh`
	// does. A caller that resolves the check itself sets it on every call, to the check it
	// resolved for that call, so its guard resolves none of its own; a test fills it with a
	// stand-in.
	Check string
	// Visibility is the REST read of what GitHub reports a repository slug ("owner/name"). Nil is
	// the ordinary case, gh's REST read with headers (Guard.ghVisibility). It replaces that first
	// read alone: a read it refuses for a spent rate limit still goes on to the GraphQL read and
	// ls-remote, and one that failed on its connection (a *transportError), or that a bound the
	// caller's deadline shortened stopped after GitHub answered (a *stoppedAfterAnswerError), to
	// curl and ls-remote (Guard.Visibility), which a test stands gh, curl and git in for on Env's
	// PATH.
	Visibility func(ctx context.Context, slug string) (Visibility, error)
	// GhRead is the gh of the guard's own two reads through gh, the REST read with headers and
	// the GraphQL read (Guard.ghVisibility, Guard.graphQLVisibility): asked for slug, it answers
	// the program each read runs, with gh's arguments as ever, and the whole environment it runs
	// with (GhReadChild). environ is the environment the guard would otherwise have started `gh`
	// from PATH with (Guard.env, ghReadEnv on top), which in a pane or a pod is the wrapper that
	// runs `legion gh`, so an answer can hand its program what that `legion gh` would have handed
	// the real gh. Nil is the ordinary case: each read runs `gh` from Env's PATH. cmd/legion's
	// `legion gh` and `legion leak-check` fill it to run each read with the real gh themselves,
	// routed as `legion gh` routes the read (its ghVisibilityReadChild), so the read starts no
	// second `legion gh`. An error is that routing's refusal, before any gh runs: an
	// *OwnerNotServedError alone is read as the line `legion gh` prints for it is
	// (Guard.unservedOwner), with no credential, and any other error refuses the read, naming it
	// (Guard.ghReadRefused).
	GhRead func(slug string, environ []string) (GhReadChild, error)
	// Clock supplies the time and bounded wait of a rate-limited visibility read. Nil is wall time.
	Clock Clock
	// OnVisibility observes the source of a successful visibility answer. A caller uses it for
	// audit logging and leaves it nil when it has no audit record of its own.
	OnVisibility func(VisibilitySource)
	// OnStep is told each step of GhCall as the step starts, the shared check (StepCheck). Nil is
	// the ordinary case. cmd/legion's `legion gh` fills it to write the step a call is in for a
	// caller that asked (its LEGION_GH_STEP_FILE); Push and Text tell it nothing.
	OnStep func(Step)
	// Env is the environment the guard's children start from: the shared check, the visibility
	// reads and the git commands a push runs. Nil means this process's own environment
	// (os.Environ()).
	// Four children filter it. The anonymous Git read for visibility (anonymousGit) uses
	// lsRemoteInherits. The curl read (Guard.CurlGet) uses TokenChildKeeps. The read of the push's
	// configuration (Guard.pushConfiguration) keeps all of it but GIT_CONFIG (withoutConfigFile).
	// The read of git's own exec path (Guard.ownExecPath) keeps all of it but GIT_EXEC_PATH
	// (withoutExecPath). A gh read GhRead answers runs with that answer's environment alone.
	// The guard adds the names that make a credential prompt fail closed
	// (promptsNothing), blanks RunByRealGhVar, and adds each child's own names on top of those.
	Env []string
	// Curl is the curl the guard's reads through curl run (Guard.CurlGet). Empty is the ordinary
	// case, curlProgram: the system's own curl at a fixed path, never the first curl on the
	// caller's PATH, since the curl that runs is handed a token on its standard input. A test fills
	// it with a stand-in of its own: no shipped binary sets it, and cmd/legion's test binary sets
	// the value it passes from LEGION_CMD_TEST_CURL (its TestMain).
	Curl string
	// OnCurl runs once for each read through curl that passes CurlGet's local checks, when curl
	// has ended, even after cancellation. path is the REST path without its leading slash, and
	// response is curl's actual output: Exit -1 means curl never started, and Status 0 means it
	// printed no HTTP answer. Nil changes nothing.
	OnCurl func(path string, response CurlResponse)
	// PrivateCopyBase is the directory a guard under a deployment's digest makes the copy of the
	// check it runs under (Guard.sharedCheck, privateCopy), in place of this package's
	// PrivateCopyBase and its fallback. Empty is the ordinary case, a role's: the role's own
	// private directory where it is there, else /tmp. A caller that is no role sets it to a
	// directory of its own that only its user reaches, as one whose container may hold the worker
	// image's root-owned, empty PrivateCopyBase and bind nothing writable there must. The copy is
	// made in it and nowhere else.
	PrivateCopyBase string
}

// Guard runs the shared check. Each call site builds a guard for one write.
type Guard struct {
	opts Options
	// noAnswer is the askpass program the children are pointed at, resolved once from the base
	// environment's PATH.
	noAnswer string
	// curl is the curl the guard's reads through curl run (Guard.CurlGet): Options.Curl, or
	// curlProgram where that is empty. This package's own tests set it directly.
	curl string
	// privateBase and privateFallback are the base and the fallback the private copy of a check
	// under a deployment's digest is made under (privateCopy, copyBase): Options.PrivateCopyBase
	// for both where it is set, and otherwise PrivateCopyBase and privateCopyFallback. This
	// package's own tests set them directly.
	privateBase, privateFallback string
	// waitDelay, where it is not 0, stands in for procgroup.WaitDelay in every child of the guard,
	// as exec's WaitDelay (Guard.exitDelay).
	waitDelay time.Duration
}

// New is a guard with opts' seams. It resolves no check: the shared check publishes often, and a
// guard that resolved one at start would keep running a copy the current rules have moved past, so
// every call resolves it again.
func New(opts Options) *Guard {
	g := &Guard{opts: opts, curl: curlProgram, privateBase: PrivateCopyBase, privateFallback: privateCopyFallback}
	if opts.Curl != "" {
		g.curl = opts.Curl
	}
	if opts.PrivateCopyBase != "" {
		g.privateBase, g.privateFallback = opts.PrivateCopyBase, opts.PrivateCopyBase
	}
	g.noAnswer = noAnswer(g.base())
	return g
}

// base is the environment the guard's children start from before anything is added to it: the
// one the caller gave, or this process's own where it gave none.
func (g *Guard) base() []string {
	if g.opts.Env != nil {
		return g.opts.Env
	}
	return os.Environ()
}

// RunByRealGhVar is the variable `legion gh` gives every real gh it runs, naming that gh. A `legion
// gh` started under it is one a real gh led back to, a wrapper or shim run as the real gh, and it
// refuses, exit 2, once it has answered gh's own git credential helper and the shared check's
// visibility read (cmd/legion's runGh). It is exported, as VisibilityReadVar is, so that the name
// `legion gh` sets and refuses under and the name the guard blanks (Guard.env) are written once.
const RunByRealGhVar = "LEGION_GH_RUN_BY_REAL_GH"

// env is the environment a child of this guard starts from: base, the names that make a
// credential prompt fail closed, RunByRealGhVar blanked, and extra on top, which wins over all
// three because exec takes the last value of a name. inherit, where it is not nil, is made from
// base once and keeps only the entries of base it answers true for, each split once into its name
// and its value (child.inherit). The base is the caller's rather than read here, so that a child
// costs one copy of the process environment and not two, and its predicate and its entries come
// from that one copy (Guard.command).
//
// RunByRealGhVar is blanked because the guard, and not the real gh, is what runs its children. A
// real gh's own push in a pod reaches the guard with that variable set: gh's git inherits it, and
// the pod's pre-push hook runs `legion leak-check pre-push`. The guard's visibility reads run `gh`
// from PATH, which in a pod is `legion gh`, where the caller names no gh of its own for them
// (Options.GhRead), and the shared check's own read reaches `legion gh` too (its
// answerVisibilityRead, which reads through a guard of its own). Under the variable every one of
// them would be refused, and so would the push. Blanking it stays bounded: `legion gh` runs each
// read with a real gh it gives the variable again, and so does the GhRead of `legion gh` and
// `legion leak-check`, whose answer's environment is built from this one (its
// ghVisibilityReadChild), so a real gh that leads back to `legion gh` is still refused one start
// later.
func (g *Guard) env(base []string, inherit func(base []string) func(name, value string) bool, extra ...string) []string {
	out := make([]string, 0, len(base)+5+len(extra))
	if inherit == nil {
		out = append(out, base...)
	} else {
		keeps := inherit(base)
		for _, entry := range base {
			if name, value, _ := strings.Cut(entry, "="); keeps(name, value) {
				out = append(out, entry)
			}
		}
	}
	out = append(out, promptsNothing(g.noAnswer)...)
	out = append(out, RunByRealGhVar+"=")
	return append(out, extra...)
}

// Text checks a piece of text a write would publish: a pull request's title and body, an issue
// comment, a release note. The shared check reads it on standard input in its check-public-text
// shape, which reads the first line as the title and the rest as the body.
func (g *Guard) Text(ctx context.Context, text string) error {
	const what = "the text"
	check, err := g.sharedCheck(what)
	if err != nil {
		return err
	}
	defer check.remove()
	if check.path == "" {
		return nil
	}
	return g.shared(ctx, what, child{
		argv:  modeArgv(check.path, "check-public-text", "-"),
		stdin: strings.NewReader(text),
	})
}

// value is the value of key in env, as exec reads it: the last entry of that name wins.
func value(env []string, key string) string {
	v, _ := lookup(env, key)
	return v
}

// lookup is value and whether env sets key at all: an entry with an empty value sets it, which
// value cannot tell from none.
func lookup(env []string, key string) (string, bool) {
	for _, entry := range slices.Backward(env) {
		if name, v, ok := strings.Cut(entry, "="); ok && name == key {
			return v, true
		}
	}
	return "", false
}
