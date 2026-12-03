package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// visibilityAnswerBound is the longest `legion gh` takes to answer either of the shared check's own
// two reads, from the moment runGh starts: its visibility read (answerVisibilityRead) and its
// fork-parent lookup (answerParentLookup). The installed check gives each of its two tries of each
// read 20 s (public_leak_check.py's vis_of and fork_parent), so the answer, or its refusal, comes
// before the check stops waiting, and no read made for it outlives the check's wait: for the
// lookup, 15 s and procgroup's grace after a stop stay under those 20 s. The guard waits for a
// near rate-limit reset only where its caller's bound has room for the wait and the reads after
// it, and this bound has room for none. It is a variable so that this package's tests can give it
// their own deadline (programbound).
var visibilityAnswerBound = 15 * time.Second

func init() {
	programbound.Register(&visibilityAnswerBound)
}

// sharedCheckVisibilityRead is the repository the shared public leak check's own visibility read
// names, and whether argv is that read: exactly leakguard.VisibilityReadArgs of the repository
// PUBLIC_LEAK_CHECK_VISIBILITY_READ names, a name GitHub could serve. runGh decides it before it
// reads anything else of the call, so visibilityAnswerBound covers the whole answer.
func sharedCheckVisibilityRead(argv []string, env map[string]string) (ghrepo.Repository, bool) {
	repo, ok := visibilityReadRepository(env)
	if !ok || !slices.Equal(argv, leakguard.VisibilityReadArgs(env[leakguard.VisibilityReadVar])) {
		return ghrepo.Repository{}, false
	}
	return repo, true
}

// visibilityReadRepository is the repository PUBLIC_LEAK_CHECK_VISIBILITY_READ names, and whether
// it names one GitHub could serve.
func visibilityReadRepository(env map[string]string) (ghrepo.Repository, bool) {
	slug := env[leakguard.VisibilityReadVar]
	if slug == "" {
		return ghrepo.Repository{}, false
	}
	repo, err := ghrepo.Parse(leakguard.VisibilityReadVar, slug)
	return repo, err == nil
}

// parentLookupUnset are the names the shared check takes out of the environment of its
// fork-parent lookup, so that a call is that lookup only where env sets none of them, not even
// empty (sharedCheckParentLookup): GH_ENTERPRISE_TOKEN and GITHUB_ENTERPRISE_TOKEN, the tokens gh
// sends to a host other than github.com, and PUBLIC_LEAK_CHECK_VISIBILITY_READ, which names the
// check's visibility read instead.
var parentLookupUnset = []string{"GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", leakguard.VisibilityReadVar}

// sharedCheckParentLookup is the repository the shared public leak check's fork-parent lookup
// names, and whether argv and env are that lookup: argv is exactly leakguard.ParentLookupArgs of a
// name GitHub could serve (ghrepo.Parse), env's GH_HOST is exactly github.com, and env sets none
// of parentLookupUnset. A name set to the empty string counts as set: the check takes the names
// out, and environmentOf keeps an empty value. Every other call, one that differs from the lookup
// by one word or one of these variables included, takes the path it takes with no lookup to
// answer. runGh decides it after the refusals of a reentry and of a gh that cannot run, and before
// it reads gh's help, routes the call or runs the guard (answerParentLookup).
func sharedCheckParentLookup(argv []string, env map[string]string) (ghrepo.Repository, bool) {
	if len(argv) < 4 || env["GH_HOST"] != "github.com" {
		return ghrepo.Repository{}, false
	}
	slug, ok := strings.CutPrefix(argv[3], "repos/")
	if !ok || !slices.Equal(argv, leakguard.ParentLookupArgs(slug)) {
		return ghrepo.Repository{}, false
	}
	for _, name := range parentLookupUnset {
		if _, set := env[name]; set {
			return ghrepo.Repository{}, false
		}
	}
	repo, err := ghrepo.Parse("the shared check's parent lookup", slug)
	return repo, err == nil
}

// ghVisibilityReadChild is the real gh that one of the guard's own two visibility reads of repo
// runs (ghVisibilityRead's REST and GraphQL argv), and the whole environment it runs with: what
// `legion gh` does for such a read before it runs gh, written once for the places that run that
// gh, so they never part. One is runGh's ghVisibilityCall mode, the read of a guard that runs `gh`
// from PATH, such as one a `legion` of another build runs; another is the guard of `legion gh`,
// the one that answers the shared check's own read among them (answerVisibilityRead), and of
// `legion leak-check`, which runs the read with the real gh itself (ghGuardRead), so no second
// `legion gh` starts for it. The last is the shared check's fork-parent lookup, a read of repo's
// own record too, which `legion gh` answers with this gh and nothing else (answerParentLookup).
// env is the read's environment by name and environ the same environment whole: for runGh and
// answerParentLookup this process's own, for ghGuardRead the one the guard would have started
// `gh` from PATH with (leakguard.Options.GhRead), which is the environment such a `legion gh`
// would have had. wrapper is the wrapper first on PATH, and LEGION_GH_PATH the real gh, each
// refused already where it is no such program (ghRunnable).
//
// Its token is that of the repository, routed by the one rule (ghroute.DirFor): a configured
// rename serves the repository from the `to` owner's directory, and the `from` owner's token
// cannot read it. The GraphQL read names its repository only in variables, so runGh reads its
// owner and name from the variable PUBLIC_LEAK_CHECK_VISIBILITY_READ, which ghVisibilityRead
// matched to the read's exact argv, and ghGuardRead from the repository the guard reads. Its argv
// names the host, `--hostname github.com`, so no GH_HOST sends it elsewhere.
//
// Under the caller's GH_TOKEN or GITHUB_TOKEN it keeps GH_CONFIG_DIR and is routed by nothing,
// because gh sends that token in place of any directory's: the bundle may hold no directory for
// the read's repository at all, and this routing would then refuse a read the caller's token can
// make. The guard could then read the visibility only with no credential, which answers for a
// public repository alone, so a push to a private repository the token writes would be refused
// (ghVisibilityRead).
//
// With no caller token, a read of a repository whose owner the bundle holds no directory for is
// refused with leakguard.OwnerNotServedError (ghroute.DirFor), alone, and no gh runs: runGh
// prints it as its line, and ghGuardRead answers it to the guard. The guard reads either exactly
// so (leakguard.Guard.Visibility), and then reads the repository's visibility with no credential.
// A configured rename whose `to` owner the bundle holds no directory for is refused with that
// error inside a longer one, which the guard reads as the setup failure it is.
//
// The directory is judged by ghConfigShape before gh runs, and gh runs with GH_PATH the wrapper,
// leakguard.RunByRealGhVar the real gh, and no pager program (runGh says why), from the
// allowlist of environ (ghChildEnviron, withGitHubUseHTTPPath).
func ghVisibilityReadChild(env map[string]string, environ []string, wrapper string, repo ghrepo.Repository) (leakguard.GhReadChild, error) {
	dir := env["GH_CONFIG_DIR"]
	if ghroute.CallerToken(env) == "" {
		var err error
		if dir, err = ghroute.DirFor(env["LEGION_GH_OWNERS_DIR"], strings.ToLower(repo.Owner()), repo.Name()); err != nil {
			return leakguard.GhReadChild{}, err
		}
	}
	if err := ghConfigShape(dir); err != nil {
		return leakguard.GhReadChild{}, err
	}
	gh := env["LEGION_GH_PATH"]
	childEnv, err := withGitHubUseHTTPPath(ghChildEnviron(environ, map[string]string{
		"GH_CONFIG_DIR": dir, "GH_PATH": wrapper, leakguard.RunByRealGhVar: gh, "GH_PAGER": "cat",
	}))
	if err != nil {
		return leakguard.GhReadChild{}, err
	}
	return leakguard.GhReadChild{Program: gh, Env: childEnv}, nil
}

// ghGuardRead is leakguard.Options.GhRead for the guard `legion gh` runs over a call, the one that
// answers the shared check's own visibility read (answerVisibilityRead) and the one `legion
// leak-check` runs over a write, in a process whose environment is env. It is nil where env names
// no LEGION_GH_PATH, or where PATH's first gh is not the wrapper that runs `legion gh`
// (ghWrapperPath), and the guard then runs `gh` from PATH: a `legion gh` that read reaches
// refuses it as it refuses every call with no real gh named, and a machine's own gh first on PATH
// answers it, as it answers every other run of gh there. Of the guards that run in such an
// environment, only `legion leak-check pre-push`'s, run as git's hook, and the one answering the
// shared check's read come to read so: runGh refuses every other call there before its guard runs
// (ghRunnable). For the read of slug it answers what a `legion gh` started for that read would
// have run: ghVisibilityReadChild of the environment the guard hands it, after the refusals runGh
// makes before it reads anything of a call (ghUnsetRefusal, ghRunnable). It checks no
// leakguard.RunByRealGhVar: the guard blanks it in the environment it hands, as for every child
// of its own, and the real gh is given it again. So the guard's read runs one gh process, the read
// itself, and no `legion gh` before it, whose start would cost a loaded pod about 0.6 s before its
// real gh started.
//
// The read counts itself as that `legion gh` counted it. gh runs under GH_DEBUG, and what it
// prints for the guard to read goes through ghDebugFilter first (leakguard.GhReadChild.Output),
// which counts each request its request lines name and takes the lines GH_DEBUG adds out before
// the guard reads the rest. The counts go to the read's own record (ghKindGuardRead,
// ghCallRecord.guardReads), made of the environment the guard hands, which names the file of the
// call that runs the guard where that call made one (ghGuardCountsVar, openGuardFile): at its end
// the record hands them there (handGuardCounts), or writes its own line where no file is named,
// and while it runs it writes one every ghCallReportEvery (startReporting).
func ghGuardRead(env map[string]string) func(slug string, environ []string) (leakguard.GhReadChild, error) {
	if env["LEGION_GH_PATH"] == "" {
		return nil
	}
	if _, err := ghWrapperPath(); err != nil {
		return nil
	}
	return func(slug string, environ []string) (leakguard.GhReadChild, error) {
		// The slug is the guard's, which only a repository ghroute.TargetOf routed reaches; one
		// that names none is refused without the parse's words, which quote it, as
		// visibilityReadRepository leaves the shared check's read with none.
		repo, err := ghrepo.Parse(leakguard.VisibilityReadVar, slug)
		if err != nil {
			return leakguard.GhReadChild{}, errors.New("the guard's visibility read names no repository GitHub could serve")
		}
		readEnv := environmentOf(environ)
		if err := ghUnsetRefusal(readEnv); err != nil {
			return leakguard.GhReadChild{}, err
		}
		_, wrapper, err := ghRunnable(readEnv)
		if err != nil {
			return leakguard.GhReadChild{}, err
		}
		read, err := ghVisibilityReadChild(readEnv, environ, wrapper, repo)
		if err != nil {
			return leakguard.GhReadChild{}, err
		}
		env, debugFilter := ghDebugged(read.Env)
		read.Env = env
		read.Output = func(stderr io.Writer) (io.Writer, func(status int)) {
			record := newGhCallRecord(readEnv)
			record.guardReads(repo, read.Env)
			filter := debugFilter(ghPasser{out: stderr}, record)
			record.startReporting()
			return filter, func(status int) {
				filter.finish()
				record.end(status)
			}
		}
		return read, nil
	}
}

// guardReads makes c the record of one of the guard's own visibility reads of repo, whose gh runs
// with the environment childEnv: no line of the call log and the command `api`. With no caller
// token it also names the repository by the owner lowercased, as `legion gh` routes it, and the
// owner whose installation's token the read runs with (ghCallOwner), of childEnv's gh directory.
// Under the caller's GH_TOKEN or GITHUB_TOKEN the read is routed by nothing
// (ghVisibilityReadChild), and its line names neither. runGh's ghVisibilityCall mode and
// ghGuardRead's read, which the guard runs in this process, both record the read here, so their
// lines never part.
func (c *ghCallRecord) guardReads(repo ghrepo.Repository, childEnv []string) {
	c.kind, c.command = ghKindGuardRead, "api"
	if ghroute.CallerToken(c.env) != "" {
		return
	}
	owner := strings.ToLower(repo.Owner())
	c.repository = owner + "/" + repo.Name()
	c.owner = ghCallOwner(c.env, envValue(childEnv, "GH_CONFIG_DIR"), owner)
}

// answerVisibilityRead answers the shared public leak check's own visibility read of repo
// (sharedCheckVisibilityRead) by the guard's one rule, read fresh (Guard.FreshVisibility): the
// REST read, and where GitHub refuses it for a rate limit, GraphQL with the same token or git's
// ls-remote with no credential, which can answer only public, and where this command refuses the
// REST read because the bundle holds no directory for the repository's owner, that same
// ls-remote. Its guard runs its reads through gh with the real gh itself (ghGuardRead of env, this
// process's environment), with the repository's token, or with the caller's GH_TOKEN or
// GITHUB_TOKEN where one is set (ghVisibilityReadChild), as the guard of a guarded call does, so
// the read starts no second `legion gh`; only where PATH's first gh is no wrapper does it run that
// gh. The real gh's read, which the check made before, answers nothing while the installation's
// REST limit is spent, and the check then refuses the push. So this is how an example-org push
// gets through in a spent hour: the check reads the visibility of every example-org repository
// itself, before the guard's own read runs.
//
// The read takes no kept answer and keeps none. The check keeps answers of its own, and reads each
// other remote of a push fresh: a remote it reads public widens the commits it counts as held,
// which it does not scan. For that read a false public is the leak, so a public the guard kept
// for a repository made private since must not answer it.
//
// It prints what `gh api ... --jq .visibility` prints, the word public, private or internal and a
// newline, and exits 0. Where no read answers, it prints nothing on standard output, says why on
// standard error, and exits 1, which the check reads as an unknown visibility and refuses; the
// check prints its own refusal. A signal that reached this command before or during the reads
// ends it with 128+<signal>, as it ends a call gh was never started for (runGhChild,
// endedBySignal).
func answerVisibilityRead(ctx context.Context, env map[string]string, repo ghrepo.Repository, stdout, stderr io.Writer) int {
	if status, ok := signalled(ctx); ok {
		return status
	}
	bounded, cancel := context.WithTimeout(ctx, programbound.Of(&visibilityAnswerBound))
	defer cancel()
	visibility, err := leakguard.New(leakguard.Options{Curl: leakguardCurl, GhRead: ghGuardRead(env)}).FreshVisibility(bounded, repo.String())
	if status, ok := signalled(ctx); ok {
		return status
	}
	if err != nil {
		ghroute.PrintRefusal(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, visibility)
	return 0
}

// answerParentLookup answers the shared public leak check's fork-parent lookup of repo
// (sharedCheckParentLookup) with one run of the real gh, handed argv, the call's own, unchanged:
// no shared check, no visibility read and no private-name pass runs for it. A guard would read it
// whole, since no read grammar takes its --hostname (ghroute.Target.WritesNothing): it would run
// the shared check again inside the check's own scan, and a private-name rule naming the push's
// destination would refuse the check's own read of it. Its gh is
// ghVisibilityReadChild's for repo, the one the guard's own visibility reads run: the directory
// repo routes to (ghroute.DirFor), or GH_CONFIG_DIR under the caller's GH_TOKEN or GITHUB_TOKEN,
// with GH_PAGER=cat, GH_PATH the wrapper, leakguard.RunByRealGhVar the real gh, and
// ghChildEnviron's allowlist, which keeps no GH_HOST and no enterprise token: the argv names the
// host. A refusal of that routing (an owner the bundle holds no directory for, with no caller
// token; a rename to such an owner; a gh directory ghConfigShape refuses) is printed, exit 1, and
// no gh starts. Nothing else reads the repository in its place, neither GH_CONFIG_DIR's token nor
// curl nor a read with no credential: the check reads the exit 1 as a failed lookup.
//
// gh reads /dev/null on standard input and writes stdout and stderr itself, which runGh hands it
// as this process's own descriptors, as runGhChild hands them to gh: nothing filters, parses or
// adds to what gh prints, and gh runs with no GH_DEBUG. This exits with gh's status. Each line this
// writes itself goes through ghroute.PrintRefusal, which holds it to the URL rule.
//
// gh runs in a process group of its own (procgroup.Configure), under visibilityAnswerBound
// counted from started, the moment runGh started: the check gives a try of the lookup 20 s for the
// whole call, the refusals and the routing before gh included. Where the bound has passed before
// gh would start, gh does not start; where it passes while gh runs, procgroup stops the group, a
// SIGTERM and then a SIGKILL after its grace, and what gh wrote before the stop has reached the
// caller as gh wrote it. Either way this says so in one line on standard error, writes nothing on
// standard output, and exits 1. A start that fails exits 1 with its error. A signal that ends ctx,
// runGh's beforeGh, before or during the run stops the group the same way and ends this command
// with 128+<signal> (signalled, endedBySignal). Nothing is tried again: the check owns its two
// tries.
func answerParentLookup(ctx context.Context, started time.Time, env map[string]string, wrapper string, argv []string, repo ghrepo.Repository, stdout, stderr io.Writer) int {
	if status, ok := signalled(ctx); ok {
		return status
	}
	read, err := ghVisibilityReadChild(env, os.Environ(), wrapper, repo)
	if err != nil {
		ghroute.PrintRefusal(stderr, err)
		return 1
	}
	bound := programbound.Of(&visibilityAnswerBound)
	bounded, cancel := context.WithDeadline(ctx, started.Add(bound))
	defer cancel()
	child := exec.CommandContext(bounded, read.Program, argv...)
	child.Env = read.Env
	child.Stdout, child.Stderr = stdout, stderr
	killed := procgroup.Configure(child)
	err = child.Run()
	if status, ok := signalled(ctx); ok {
		return status
	}
	// A bound that passed before gh would start leaves no process: exec refuses the start with the
	// context's error, and the line names the bound as it does for a gh the bound stopped.
	if ran := killed(); ran || child.Process == nil && errors.Is(err, context.DeadlineExceeded) {
		ghroute.PrintRefusal(stderr, parentLookupPastBound(bound, ran))
		return 1
	}
	var exited *exec.ExitError
	switch {
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		// exec answers ErrWaitDelay only for a gh that exited 0 while something it started still
		// held a stream exec copies: gh's own status is 0.
		return 0
	case errors.As(err, &exited):
		return procgroup.ExitStatus(exited.ProcessState)
	}
	ghroute.PrintRefusal(stderr, err)
	return 1
}

// parentLookupPastBound is answerParentLookup's line where bound, visibilityAnswerBound counted
// from the start of the call, ended the lookup: before its gh started, or, where ran, while it ran.
// It names the bound in milliseconds and no part of the call, whose repository is the caller's.
func parentLookupPastBound(bound time.Duration, ran bool) error {
	if ran {
		return fmt.Errorf("the shared check's parent lookup reached its bound of %d ms, counted from the start of this call, so its gh was stopped and the lookup answers nothing", bound.Milliseconds())
	}
	return fmt.Errorf("the shared check's parent lookup reached its bound of %d ms, counted from the start of this call, before gh started, so gh was not started and the lookup answers nothing", bound.Milliseconds())
}
