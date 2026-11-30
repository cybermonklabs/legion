package daemon

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/verdict"
)

// The lines the writer logs, besides each write's own legion_verdict_write: once where it is built
// on an App id that is no number, once per pull request whose head is another project's issue
// branch, where no verdict stands, once while the implement App mints no verdict token, each time a
// merge-state read goes on after waiting its bound on its issue's write, each write that fails,
// naming what repairs it, and each call GitHub refuses for its rate limit, the writer's or the
// writers' sweep's.
const (
	verdictAppIDNotANumber = "verdict: github_apps.implement.app_id is no number, so the writer of legion-verdict tells no check run as the App's, its own among them, and writes nothing; set it to the App's id"
	otherProjectsHead      = "verdict: the head is another project's issue branch, of whose steps this daemon holds none, so no verdict stands there"
	verdictTokenMode       = "verdict: legion-verdict is not written: the implement App mints no verdict token (token mode)"
	verdictReadWentOn      = "verdict: a merge-state read went on before its issue's write of legion-verdict ended"
	verdictWriteFailed     = "verdict: a write of legion-verdict failed; the writers' sweep at boot and every 10 minutes writes it again"
	verdictRateLimited     = "verdict: GitHub refused a call for its rate limit; legion-verdict calls GitHub for nothing until the wait it asks has passed, then makes that call again"
)

// verdictTokens mints the token the writer of legion-verdict writes check runs and commit statuses
// with: the implement App's installation token on an owner, asked for checks and statuses at write
// alone (appauth.Manager.VerdictToken). A token source without it mints none, and the writer then
// writes nothing, as a daemon in token mode does (appauth.ErrNoVerdictToken).
type verdictTokens interface {
	VerdictToken(ctx context.Context, owner string) (appauth.Lease, error)
}

// verdictTokensOf is source's verdict token (verdictTokens), nil for a source that mints none.
func verdictTokensOf(source appauth.Tokens) verdictTokens {
	mint, _ := source.(verdictTokens)
	return mint
}

// verdictWriter is the state of the daemon's writer of the required check legion-verdict (spec
// R4, R6, R19): the repositories its configuration names under verdict_repositories, the id of the
// implement App, by which it tells that App's check runs from every other App's, the minter of its
// token, the heads a fact asked it to write on that it has not written yet, and what the
// merge-state reads of an issue wait on. A fact that can change a head's verdict asks for the write
// on its commit (queueVerdictWrite), a merge group's asks for one on the group's commit
// (queueMergeGroupWrite), and one goroutine writes them one at a time (writeVerdicts), so a fact's
// transaction waits on no GitHub call and two writes of one head never both make a run. A write a
// fact asked for is held in memory, and a restart loses one not made: the writers' sweep, at boot
// and every 10 minutes, writes each open head of each verdict repository again.
type verdictWriter struct {
	entries []config.VerdictRepository
	// appID is the implement App's id (github_apps.implement.app_id), 0 where the configuration
	// names none a number reads from, which tells no run as the App's, so the writer writes nothing
	// (writeDecided). A rename of the App changes its slug and its bot's login, never its id (spec
	// R16, R19).
	appID int64
	// mint is the token source's verdict token, nil for a source that mints none.
	mint verdictTokens
	// bound is how long a merge-state read waits on its issue's write (await).
	bound time.Duration

	mu sync.Mutex
	// queue is each head a fact asked for and not yet taken, oldest first, and swept each the
	// writers' sweep asked for (overForeign), which the writer takes only while queue is empty, so
	// a fact's write, which its issue's merge-state reads wait on, waits behind no sweep's; running
	// is how many writes are being made; pending is, by issue, how many of all three are that
	// issue's, which its merge-state reads wait on (await), and ended is closed and made again each
	// time a write ends.
	queue   []verdictTarget
	swept   []verdictTarget
	running int
	pending map[string]int
	ended   chan struct{}
	wake    chan struct{}
	// foreign is, by repository (lowercased) and number, each pull request whose head is another
	// project's issue branch, with that issue, which the daemon has logged once and decides as a
	// head no verdict stands at.
	foreign map[string]string
	// tokenMode logs once that the implement App mints no verdict token.
	tokenMode sync.Once
}

// verdictTarget is one head a write of legion-verdict is asked for: the pull request's repository
// and number, the head, and the issue whose merge-state reads wait on the write ("" for a pull
// request no Legion issue owns). A merge group's write (queueMergeGroupWrite) names the group's
// commit as group, which it writes on, and no head: it decides the pull request at the head that
// stands when the write is made (writeMergeGroup). overForeign is writeDecided's: the writers'
// sweep's ask to put the head's conclusion over another writer's run or status, failure where no
// verdict stands. alone is the sweep's word that its list of open pull requests shows no other at
// head, so the write reads GitHub for none (atHead).
type verdictTarget struct {
	issue       string
	repository  ghrepo.Repository
	number      int
	head        string
	group       string
	overForeign bool
	alone       bool
}

// newVerdictWriter is the writer of entries, appID being the implement App's id as the
// configuration spells it and mint the token source's verdict token, nil for none. An id that is
// set and is no number is logged on log, once, here (verdictAppIDNotANumber); an id that is not
// set holds 0 and says nothing, since a daemon with no App id writes no legion-verdict as the App.
func newVerdictWriter(entries []config.VerdictRepository, appID string, mint verdictTokens, log *slog.Logger) *verdictWriter {
	var id int64
	if appID != "" {
		parsed, err := strconv.ParseInt(appID, 10, 64)
		if err != nil {
			log.Error(verdictAppIDNotANumber, "setting", "github_apps.implement.app_id", "app_id", appID, "error", err)
		} else {
			id = parsed
		}
	}
	return &verdictWriter{entries: entries, appID: id, mint: mint, bound: issueRead, pending: map[string]int{}, ended: make(chan struct{}),
		wake: make(chan struct{}, 1), foreign: map[string]string{}}
}

// entry is the verdict_repositories entry that names repository, compared without case as GitHub
// compares names, and whether one does. A writer of no configuration names none.
func (v *verdictWriter) entry(repository string) (config.VerdictRepository, bool) {
	if v == nil {
		return config.VerdictRepository{}, false
	}
	for _, entry := range v.entries {
		if strings.EqualFold(entry.Repository.String(), repository) {
			return entry, true
		}
	}
	return config.VerdictRepository{}, false
}

// repositories is every repository the writer writes on, which GitHub intake hears whatever the
// project's records name (heardRepositories) and decodes the outside facts of
// (intake.ConsumerSpec.VerdictRepositories).
func (v *verdictWriter) repositories() []ghrepo.Repository {
	if v == nil {
		return nil
	}
	repositories := make([]ghrepo.Repository, 0, len(v.entries))
	for _, entry := range v.entries {
		repositories = append(repositories, entry.Repository)
	}
	return repositories
}

// add queues target, a fact's or, where it asks for overForeign, the writers' sweep's, unless the
// same target is queued already and not yet taken, which the one write answers; and wakes the
// writer.
func (v *verdictWriter) add(target verdictTarget) {
	v.mu.Lock()
	defer v.mu.Unlock()
	queue := &v.queue
	if target.overForeign {
		queue = &v.swept
	}
	if slices.Contains(*queue, target) {
		return
	}
	*queue = append(*queue, target)
	v.pending[target.issue]++
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

// next takes the oldest queued target a fact asked for, or, where none waits, the oldest the
// writers' sweep asked for, and whether there was one.
func (v *verdictWriter) next() (verdictTarget, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	queue := &v.queue
	if len(*queue) == 0 {
		queue = &v.swept
	}
	if len(*queue) == 0 {
		return verdictTarget{}, false
	}
	target := (*queue)[0]
	*queue = (*queue)[1:]
	v.running++
	return target, true
}

// retry puts target, which next took and GitHub's rate limit stopped, back at the front of the
// queue it came from, unless the same target waits there already, so it is the first write of that
// queue made once the limit's wait has passed. done still ends the take.
func (v *verdictWriter) retry(target verdictTarget) {
	v.mu.Lock()
	defer v.mu.Unlock()
	queue := &v.queue
	if target.overForeign {
		queue = &v.swept
	}
	if slices.Contains(*queue, target) {
		return
	}
	*queue = slices.Insert(*queue, 0, target)
	v.pending[target.issue]++
}

// done ends the write of target that next took, and tells every read waiting on its issue.
func (v *verdictWriter) done(target verdictTarget) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.running--
	if v.pending[target.issue]--; v.pending[target.issue] <= 0 {
		delete(v.pending, target.issue)
	}
	close(v.ended)
	v.ended = make(chan struct{})
}

// await returns true once none of issues has a write of legion-verdict queued or being made, false
// once the writer's bound passes with one still pending, or ctx's error once ctx ends. The
// merge-state reads call it before each read, of one issue's pull request (readMergeState) and of
// the pull requests of a base (readBase): GitHub answers `blocked` until the required check exists,
// so a read made before the write that a verdict asked for on the same commit would hold the round
// on a check about to be written (spec R4). The one writer makes every head's writes in turn, so a
// slow GitHub or a long queue before the issue's write would hold its reads with no end: after the
// bound the read goes on, as it did before there was a writer. A runtime with no writer waits on
// nothing, and so does a read of no issue.
func (v *verdictWriter) await(ctx context.Context, issues ...string) (bool, error) {
	if v == nil {
		return true, nil
	}
	bound := time.NewTimer(v.bound)
	defer bound.Stop()
	for {
		v.mu.Lock()
		pending := slices.ContainsFunc(issues, func(issue string) bool { return issue != "" && v.pending[issue] > 0 })
		ended := v.ended
		v.mu.Unlock()
		if !pending {
			return true, nil
		}
		select {
		case <-ended:
		case <-bound.C:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// foreignKey names a pull request in the writer's foreign set.
func foreignKey(repository string, number int) string {
	return strings.ToLower(repository) + "#" + strconv.Itoa(number)
}

// otherIssue is the other project's issue whose branch the pull request's head is, "" where the
// writer knows of none.
func (v *verdictWriter) otherIssue(repository string, number int) string {
	if v == nil {
		return ""
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.foreign[foreignKey(repository, number)]
}

// markForeign records that the pull request's head is issue's branch, another project's, and says
// whether this is the first time.
func (v *verdictWriter) markForeign(repository string, number int, issue string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	key := foreignKey(repository, number)
	if v.foreign[key] != "" {
		return false
	}
	v.foreign[key] = issue
	return true
}

// queueVerdictWrite asks the writer (writeVerdicts) for a write of legion-verdict on head of pull
// request number of repo, with issue's merge-state reads held until it ends. It is called on a
// fact's commit (store.OnCommit), registered before the workflow's own ask for a read of the same
// issue, so the read waits for the write. A repository no verdict entry names (verdictEntry) asks
// nothing, since its write would write nothing and its issue's reads would wait on it; so does a
// repository name that does not parse, which is logged, and a runtime with no writer.
func (w *workflowRuntime) queueVerdictWrite(issue, repo string, number int, head string) {
	if w.verdicts == nil {
		return
	}
	repository, err := ghrepo.Parse("the repository of a legion-verdict write", repo)
	if err != nil {
		w.log.Warn("verdict: a write of legion-verdict names no repository, so nothing is written", "repository", repo, "pull_request", number, "head", head, "error", err)
		return
	}
	if _, ok := w.verdictEntry(repository); !ok {
		return
	}
	w.verdicts.add(verdictTarget{issue: issue, repository: repository, number: number, head: head})
}

// verdictEntry is the verdict_repositories entry that names repository, under the name a record
// keeps, the one GitHub serves it under now (repositories.serving), or the other name of a
// configured rename (Renames.Partner), and whether one does: an entry written under the name a
// rename moved the repository away from names it under its new name too.
func (w *workflowRuntime) verdictEntry(repository ghrepo.Repository) (config.VerdictRepository, bool) {
	if entry, ok := w.verdicts.entry(repository.String()); ok {
		return entry, true
	}
	if entry, ok := w.verdicts.entry(w.repositories.serving(repository).String()); ok {
		return entry, true
	}
	if partner, renamed := w.renames().Partner(repository.String()); renamed {
		return w.verdicts.entry(partner.String())
	}
	return config.VerdictRepository{}, false
}

// namesVerdictRepository is whether repo, the name a webhook fact carries, is a verdict
// repository under any of its names (verdictEntry). A name that does not parse is none, and so is
// every name for a runtime with no writer.
func (w *workflowRuntime) namesVerdictRepository(repo string) bool {
	repository, err := ghrepo.Parse("the repository of a webhook fact", repo)
	if err != nil || w.verdicts == nil {
		return false
	}
	_, ok := w.verdictEntry(repository)
	return ok
}

// writeVerdicts makes each write queued, one at a time and oldest first, until ctx ends. A write
// that fails - GitHub's error, a token that could not be minted - is logged and not made again
// here: the writers' sweep, at boot and every 10 minutes, writes each open head again. A write
// GitHub refuses for its rate limit holds the limit for the wait GitHub asks (heldRateLimit) and
// goes back to the front of its queue (verdictWriter.retry), and before each write the writer waits
// out any limit the runtime holds (awaitRateLimit): GitHub warns that calls made through a limit
// can get an integration banned. Every GitHub call a write makes counts as callerVerdictWrites' in
// the rate reading.
func (w *workflowRuntime) writeVerdicts(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, callerVerdictWrites)
	for {
		if w.awaitRateLimit(ctx) != nil {
			return
		}
		target, ok := w.verdicts.next()
		if !ok {
			select {
			case <-w.verdicts.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		var err error
		if target.group != "" {
			err = w.writeMergeGroup(ctx, target)
		} else {
			err = w.writeVerdictOver(ctx, target)
		}
		switch {
		case w.heldRateLimit(err, "repository", target.repository.String(), "pull_request", target.number, "head", target.head, "group", target.group):
			w.verdicts.retry(target)
		case err != nil && ctx.Err() == nil:
			w.log.Warn(verdictWriteFailed, "repository", target.repository.String(), "pull_request", target.number, "head", target.head,
				"group", target.group, "issue", target.issue, "error", err)
		}
		w.verdicts.done(target)
	}
}

// awaitRateLimit returns once the runtime holds no rate limit of GitHub's (rateLimitLeft), or with
// ctx's error once ctx ends first. The writer calls it before each write and the writers' sweep
// before each of its calls, so neither calls GitHub while a limit that any reader of the runtime
// met stands.
func (w *workflowRuntime) awaitRateLimit(ctx context.Context) error {
	for {
		left := w.rateLimitLeft()
		if left <= 0 {
			return nil
		}
		wait := time.NewTimer(left)
		select {
		case <-ctx.Done():
			wait.Stop()
			return ctx.Err()
		case <-wait.C:
		}
	}
}

// heldRateLimit says whether err is GitHub's rate limit (githubrest.RetryAfter), and where it is,
// holds it for the wait GitHub asks (holdRateLimit) and logs it once (verdictRateLimited), with
// attrs naming what GitHub refused.
func (w *workflowRuntime) heldRateLimit(err error, attrs ...any) bool {
	after, budget := githubrest.RetryAfter(err)
	if after <= 0 {
		return false
	}
	w.holdRateLimit(after)
	w.log.Warn(verdictRateLimited, append(attrs, "retry_after", after.String(), "budget", string(budget), "error", err)...)
	return true
}

// rateLimited says whether err is GitHub's rate limit (githubrest.RetryAfter).
func rateLimited(err error) bool {
	after, _ := githubrest.RetryAfter(err)
	return after > 0
}

// writeVerdictOver writes legion-verdict on target's head, of target's pull request, from the
// verdict the daemon records at that head (verdict.Decide) of that pull request and of every other
// open pull request at the head (atHead): success where it stands, failure where a refusal stands,
// and nothing where neither does, so the head cannot merge (spec R4); with target's overForeign,
// the writers' sweep's ask, failure over another writer's run or status there (writeDecided). It
// writes only on a repository its verdict_repositories names, under the name a record keeps or the
// one GitHub serves it under now (verdictEntry), and on every legion/<KEY> head there, of whatever
// project: a Legion head holds no success here until its steps are read, and another project's
// issue head holds no verdict here at all (decideVerdict). It creates its own check run or turns
// each run of the App to the head's conclusion, the runs its record holds among them, and writes
// its conclusion over each status of the App its record does not hold (spec R19, writeDecided). A
// run this daemon wrote stands only while the head's verdict does: a write a fact asks for on a head
// with no verdict now, of its pull request or over every open pull request there, turns that run to
// failure. Where the pull request's own verdict is none and the daemon wrote nothing there, it
// writes nothing and reads nothing of GitHub.
func (w *workflowRuntime) writeVerdictOver(ctx context.Context, target verdictTarget) error {
	entry, ok := w.verdictEntry(target.repository)
	if !ok {
		return nil
	}
	written := verdictTarget{repository: target.repository, number: target.number, head: target.head}
	writes := &headWrites{}
	decided, err := w.decideHead(ctx, entry, target, written, writes)
	if err != nil {
		return err
	}
	return w.writeDecided(ctx, written, decided, target.overForeign, writes)
}

// decideHead is what writeVerdictOver writes on target's head, written being that head of target's
// pull request: the pull request's decision (decideVerdict), made over every open pull request at
// the head unless the sweep found the pull request alone there (atHead), and failure where that is
// none and the daemon wrote a run or status there (wroteAt): a success stands only while the head's
// verdict does. A failure is made over the others too, for the head's output alone (headOutput): its
// conclusion needs no other read, so where GitHub does not let the others be read (gitHubReadError)
// the pull request's own failure stands, unless GitHub refused that read for its rate limit, which
// stops the write so that no call follows it (writeVerdicts). A store failure deciding the others is
// no answer of GitHub's: it fails the write, which the writers' sweep makes again. The write reads
// the open pull requests at the head once (headPulls), and what the store records there once
// (writes).
func (w *workflowRuntime) decideHead(ctx context.Context, entry config.VerdictRepository, target, written verdictTarget, writes *headWrites) (verdictDecision, error) {
	pulls := &headPulls{}
	decided, err := w.decideVerdict(ctx, entry, target.repository, target.number, target.head)
	if err != nil {
		return verdictDecision{}, err
	}
	standing, read := false, false
	if decided.conclusion == verdict.None && !target.overForeign {
		if standing, err = w.wroteAt(ctx, written, writes); err != nil || !standing {
			return decided, err
		}
		read = true
	}
	if !target.alone {
		combined, err := w.atHead(ctx, entry, target.repository, target.number, decided, pulls)
		switch {
		case err == nil:
			decided = combined
		case !gitHubReadFailed(err) || decided.conclusion != verdict.Failure || rateLimited(err):
			return verdictDecision{}, err
		}
	}
	if decided.conclusion == verdict.None && !target.overForeign && !read {
		// Another pull request at the head turned the pull request's own verdict to none there.
		if standing, err = w.wroteAt(ctx, written, writes); err != nil {
			return verdictDecision{}, err
		}
	}
	if decided.conclusion == verdict.None && standing {
		decided.conclusion = verdict.Failure
	}
	return decided, nil
}

// wroteAt is whether the store records a run or a status the daemon wrote on target's head
// (recordedVerdictWrites), read once in the write writes is of.
func (w *workflowRuntime) wroteAt(ctx context.Context, target verdictTarget, writes *headWrites) (bool, error) {
	recorded, err := w.recordedVerdictWrites(ctx, target, writes)
	return recorded.newest != verdict.None, err
}
