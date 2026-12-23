// Package leakguard is the one check a Legion write to a public GitHub repository passes before
// it writes, but a push of a tmux pane's git or jj, which runs no leak guard (docs/deployment.md).
// Two checks run, in this order, and either one refuses the write:
//
//   - The shared public leak check, a script this repository does not hold, found at each call
//     (Resolve) and run in the shape the write has: a push, a gh call, or a piece of text. The
//     deployment names it (Setting); under a deployment that names none, a write where no check
//     is named skips it rather than being refused for its absence (Guard.sharedCheck).
//   - The deployment's private-name rules, a gitleaks rule file the deployment names in
//     LEGION_PRIVATE_NAME_RULES_FILE (RulesFileVar), run in process over the records the write is
//     made of, and only when the destination repository is one GitHub reports public. A
//     deployment that names no rule file runs no private-name rule: the guard runs the shared
//     check alone, where one runs, reads no visibility, builds no record, and says nothing of it,
//     write after write. The daemon says it once, at boot, in its own log (internal/daemon's
//     privateNameRulesNone).
//
// A call site reaches the guard through one of three entry points — Push, GhCall and Text — and
// reads one of three answers from a refused write: a *Refusal, which is about the text the write
// carries or a source ref that moved; a *SetupFailure, which is the check missing, the check
// failing, the engine failing, a source ref or rule file that cannot be read, or a destination
// whose visibility cannot be read; and a
// *NotFound, which is a destination GitHub answers 404 for. All three refuse the write; they are
// three types so that a call site can say which one it met, the way the shared check itself keeps
// "LEAK CHECK: refusing" apart from "LEAK CHECK SETUP ERROR". A write with no repository behind
// it, the daemon's branch create, builds no guard: it runs the rule set the daemon compiled at
// boot through RuleSet.Check, which answers a *Refusal or a *SetupFailure.
//
// A rule-pass refusal shows what matched: each line of its report names the record, the class
// (the description of the deployment's rule), the text that matched and the line it stands on,
// quoted and cut to the bounds RuleSet.scan names. The agent that would make the write wrote that
// text, so there is nothing in it to hide from the agent the refusal is shown to; this
// repository's public CI never prints the guard's report. Nothing the detection engine itself
// printed is reported. A record about a file is named by its path, and a report or a setup failure
// prints a record's label, a path, a repository slug or an option on one line and bounded
// (shownText): as it was written, where that is printable text of at most 200 bytes.
//
// The rule pass of a push scans each record as it arrives (pass), and a refusal shows at most
// maxLinesShown lines, counting the rest (shownReport). A commit is read from its blobs, one
// changed file at a time, a commit of at most one parent against its parent (Guard.fileLines) and
// a merge against each of its parents (Guard.mergeLines), so the pass holds the record in hand,
// the detector's cost of scanning it, one commit's author, committer and message, and of one file
// the commit's file whole, the set of its distinct lines and one line of a file it is compared
// with, held whole however long, at most blobBound bytes of file: a text file above that refuses
// the push. Whether a file with a zero byte is binary, git's own diff decides (Guard.binaries).
// What grows with the push is the list of its commits, about one line of a commit's id each, with
// one commit the entries of its files with a zero byte git is still to be asked about, never their
// blobs, and with one merge the paths its diff against its first parent lists.
//
// A pre-push hook calls RecheckPushRefs once, after Push and any push step, and refuses a push
// whose source moved; a source may still move after that read and before the transport sends it.
package leakguard

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// Visibility is what GitHub reports a repository as. The rule-file pass runs for a public
// destination alone, as the shared check's own content scan does: a private or internal
// destination is not somewhere a private name can leak to.
type Visibility string

const (
	Public   Visibility = "public"
	Private  Visibility = "private"
	Internal Visibility = "internal"
)

// Options are what a guard is built with, and a field left empty is the ordinary case, a role's:
// every call resolves the check for itself (Resolve) and reads the deployment's rule file
// (RulesFileVar) in this process's own environment, and makes the private copy of a check under a
// deployment's digest under this package's PrivateCopyBase or its fallback. A caller sets what it
// holds of its own: `legion gh` an observer of the visibility answer (OnVisibility), the daemon
// the environment it resolves the machine's check in (Env), and a caller that is no role may set,
// on every call, the check it resolved for that call, the environment the guard's children start
// from, which names the deployment's rule file where the deployment names one, and the directory
// of the private copy (Check, Env and PrivateCopyBase). Visibility, Clock, Curl and LsRemoteOrigin
// are seams a test fills. The engine needs no seam: it is linked into this binary, and the rules it
// runs are the deployment's, so a test names a fixture rule file in Env as a deployment names its
// own.
type Options struct {
	Check           string
	Visibility      func(ctx context.Context, slug string) (Visibility, error)
	GhRead          func(slug string, environ []string) (GhReadChild, error)
	Clock           Clock
	OnVisibility    func(VisibilitySource)
	OnStep          func(Step)
	OnTLSTimeout    func(host string, event tlstimeout.Event)
	Env             []string
	Curl            string
	LsRemoteOrigin  string
	OnCurl          func(path string, response CurlResponse)
	Stderr          io.Writer
	RoleState       string
	PrivateCopyBase string
}

// Guard runs the two checks. Each call site builds a guard for one write; visibility answers can
// also be reused across guards through the role's local keep and the daemon's project-wide keep.
type Guard struct {
	opts                                                                       Options
	noAnswer                                                                   string
	curl                                                                       string
	privateBase, privateFallback                                               string
	waitDelay                                                                  time.Duration
	onWait                                                                     func(argv []string, waitErr error)
	heldReadBound, ghReadBound, curlReserve, lsRemoteBound, pushReadStallBound time.Duration
	processTempDir                                                             string
	ghReadDeadline                                                             func(parent context.Context, bound time.Duration) (context.Context, context.CancelFunc)
	blobBound                                                                  int64
	numstatBound                                                               int
}

// New is a guard with opts' seams. It resolves no check: the shared check publishes often, and a
// guard that resolved one at start would keep running a copy the current rules have moved past, so
// every call resolves it again.
func New(opts Options) *Guard {
	g := &Guard{opts: opts, curl: curlProgram, privateBase: PrivateCopyBase, privateFallback: privateCopyFallback, blobBound: 32 << 20, numstatBound: 64 << 10}
	if opts.Curl != "" {
		g.curl = opts.Curl
	}
	if opts.PrivateCopyBase != "" {
		g.privateBase, g.privateFallback = opts.PrivateCopyBase, opts.PrivateCopyBase
	}
	g.noAnswer = noAnswer(g.base())
	return g
}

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

// Record is one piece of a write the rules read.
type Record struct {
	Label     string
	Text      string
	Path      string
	FirstLine int
}

// RefRecord is the record of a ref name, the whole of what the daemon's branch create has to
// show (RuleSet.Check) and one record of every push the guard judges. A report shows the ref name
// as the line its match stands on, as it shows any record's text.
func RefRecord(ref string) Record {
	return Record{Label: "the ref name", Text: ref}
}

func (g *Guard) rules(what string) (*RuleSet, error) {
	path := value(g.base(), RulesFileVar)
	if path == "" {
		return nil, nil
	}
	named := "the private-name rule file " + shownText(path) + ", which " + RulesFileVar + " names, "
	content, err := ReadRulesContent(path)
	if err != nil {
		return nil, &SetupFailure{What: what, Why: named + err.Error()}
	}
	rules, err := LoadRules(content)
	if err != nil {
		return nil, &SetupFailure{What: what, Why: named + "is no rule file the guard can run", Err: err}
	}
	return rules, nil
}

// TextRequest is a piece of text a write would publish, as the shared check's text shape reads it:
// the first line is the title and the rest is the body.
type TextRequest struct {
	Repo string
	Text string
}

// Text checks a piece of text a write would publish: a pull request's title and body, an issue
// comment, a release note. The shared check reads it on standard input in its check-public-text
// shape, and the rule pass, where a rule is named, then reads the title and the body as two
// records of their own. Under a deployment that runs no shared check (sharedCheck) the rule pass
// is the whole of it.
func (g *Guard) Text(ctx context.Context, req TextRequest) error {
	const what = "the text"
	check, err := g.sharedCheck(what)
	if err != nil {
		return err
	}
	defer check.remove()
	if check.path != "" {
		if err := g.shared(ctx, what, child{
			argv:  modeArgv(check.path, "check-public-text", "-"),
			stdin: strings.NewReader(req.Text),
		}); err != nil {
			return err
		}
	}
	rules, err := g.rules(what)
	if err != nil {
		return err
	}
	if rules == nil {
		return nil
	}
	public, err := g.scanThrough(ctx, what, req.Repo)
	if err != nil {
		return err
	}
	if !public {
		return nil
	}
	title, body, _ := strings.Cut(req.Text, "\n")
	return rules.Check(ctx, what, Record{Label: "the title", Text: title}, Record{Label: "the body", Text: body})
}

func (g *Guard) scanThrough(ctx context.Context, what, slug string) (bool, error) {
	if slug == "" {
		return true, nil
	}
	if _, err := ghrepo.Parse("", slug); err != nil {
		return false, &SetupFailure{
			What: what,
			Why:  "the destination " + shownText(slug) + " is no repository GitHub serves, so no visibility can be read for it",
		}
	}
	visibility, err := g.Visibility(ctx, slug)
	switch {
	case errors.As(err, new(*notFoundError)):
		return false, &NotFound{What: what, Repo: shownText(slug)}
	case err != nil:
		return false, &SetupFailure{
			What: what,
			Why:  "the visibility of " + shownText(slug) + " could not be read",
			Err:  err,
		}
	}
	return visibility == Public, nil
}

func value(env []string, key string) string {
	v, _ := lookup(env, key)
	return v
}

func lookup(env []string, key string) (string, bool) {
	for _, entry := range slices.Backward(env) {
		if name, v, ok := strings.Cut(entry, "="); ok && name == key {
			return v, true
		}
	}
	return "", false
}
