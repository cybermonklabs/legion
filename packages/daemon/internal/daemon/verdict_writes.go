package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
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
	verdictRateLimited     = "verdict: GitHub refused a call for its rate limit; legion-verdict calls GitHub in that budget on that owner for nothing until the wait it asks has passed, then makes that call again"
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
	// foreign is, by repository (lowercased) and number, each pull request the writer has logged
	// once as a head of another project's issue branch (noteOtherProject). It decides nothing.
	foreign map[string]bool
	// limits is, by owner and budget, when the last rate limit GitHub answered the writer or the
	// writers' sweep with there ends (hold). Only the implement App's installation on that owner
	// met it, so it holds no call on another owner, and none of the review App's reads, which keep
	// their own wait (workflowRuntime.limitedUntil): no verdict code reads or writes that one.
	limits map[rateLimitKey]time.Time
	// beneath is, by the node id of a head's newest legion-verdict status that another account than
	// the App's bot created, what a write's REST listing showed beneath it (restHeadView). GraphQL
	// names the newest status of each context alone, so the writers' sweep reads here what its
	// listing cannot show (sweptPullRequest.view). GitHub changes no status, and a newer status of
	// the bot would be the head's newest itself, so what lies beneath a status stays as listed.
	beneath map[string]beneathStatus
	// tokenMode logs once that the implement App mints no verdict token.
	tokenMode sync.Once
}

// beneathStatus is what lies beneath a head's newest legion-verdict status that another account
// created: the newest status of the App's bot there, nil for none, and the repository, as GitHub
// serves it, lowercased, so the sweep of that repository drops what it no longer lists
// (keepBeneath).
type beneathStatus struct {
	repository string
	status     *shownStatus
}

// see keeps status, nil for none, as the newest status of the App's bot beneath node, a head's
// newest legion-verdict status of repository that another account created. A status GitHub named
// no node id of is kept nowhere.
func (v *verdictWriter) see(repository ghrepo.Repository, node string, status *shownStatus) {
	if node == "" {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.beneath[node] = beneathStatus{repository: strings.ToLower(repository.String()), status: status}
}

// under is the newest status of the App's bot beneath node, nil for none, and whether a write has
// read what lies beneath it (see).
func (v *verdictWriter) under(node string) (*shownStatus, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	kept, read := v.beneath[node]
	return kept.status, read
}

// keepBeneath drops what the writer keeps beneath each status of repository but listed, the node
// ids of the newest statuses the writers' sweep listed there now, so it holds no more than the open
// heads of each verdict repository show.
func (v *verdictWriter) keepBeneath(repository ghrepo.Repository, listed map[string]bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	name := strings.ToLower(repository.String())
	for node, kept := range v.beneath {
		if kept.repository == name && !listed[node] {
			delete(v.beneath, node)
		}
	}
}

// rateLimitKey names one of GitHub's rate-limit budgets on one owner's installation of the
// implement App: the owner as GitHub serves the repository under it, lowercased, and the budget a
// limit there spent (githubrest.Budget), the REST API's core budget, GraphQL's, or the secondary
// limit, which every call of the token meets.
type rateLimitKey struct {
	owner  string
	budget githubrest.Budget
}

// verdictTarget is one head a write of legion-verdict is asked for: the pull request's repository
// and number, the head, and the issue whose merge-state reads wait on the write ("" for a pull
// request no Legion issue owns). A merge group's write (queueMergeGroupWrite) names the group's
// commit as group, which it writes on, and no head: it decides the pull request at the head that
// stands when the write is made (writeMergeGroup). overForeign is writeDecided's: the writers'
// sweep's ask to put the head's conclusion over another writer's run or status, failure where no
// verdict stands. pulls is the sweep's list of the open pull requests it decided head over, their
// numbers joined by commas (sweptAtHead), which the write decides head over too, reading GitHub for
// none of them (pullRequestsAt); "" for every other target.
type verdictTarget struct {
	issue       string
	repository  ghrepo.Repository
	number      int
	head        string
	group       string
	overForeign bool
	pulls       string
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
		wake: make(chan struct{}, 1), foreign: map[string]bool{}, limits: map[rateLimitKey]time.Time{}, beneath: map[string]beneathStatus{}}
}

// hold records that GitHub's rate limit on budget stands on owner for another after, keeping the
// later of this limit and one already held there. A limit that names no budget is the core one.
func (v *verdictWriter) hold(owner string, budget githubrest.Budget, after time.Duration) {
	if budget == "" {
		budget = githubrest.BudgetCore
	}
	key := rateLimitKey{owner: strings.ToLower(owner), budget: budget}
	until := time.Now().Add(after)
	v.mu.Lock()
	defer v.mu.Unlock()
	if until.After(v.limits[key]) {
		v.limits[key] = until
	}
}

// limitLeft is how long GitHub's rate limit still stands on owner for a call that spends budget,
// zero or less when none does (limitLeftLocked).
func (v *verdictWriter) limitLeft(owner string, budget githubrest.Budget) time.Duration {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.limitLeftLocked(strings.ToLower(owner), budget, time.Now())
}

// limitLeftLocked is limitLeft at now, owner already lowercased, v.mu held: the later of budget's
// own limit on owner and the secondary limit there, which every call of the token meets, so a
// secondary limit holds each budget of its owner and a core or GraphQL limit holds only its own.
func (v *verdictWriter) limitLeftLocked(owner string, budget githubrest.Budget, now time.Time) time.Duration {
	until := v.limits[rateLimitKey{owner: owner, budget: budget}]
	if secondary := v.limits[rateLimitKey{owner: owner, budget: githubrest.BudgetSecondary}]; secondary.After(until) {
		until = secondary
	}
	return until.Sub(now)
}

// entry is the verdict_repositories entry that names repository, compared without case as GitHub
// compares names, and whether one does.
func (v *verdictWriter) entry(repository string) (config.VerdictRepository, bool) {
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

// next takes the oldest queued target a fact asked for whose owner GitHub's limit of the core
// budget does not hold (limitLeftLocked), or, where none such waits, the oldest such target the
// writers' sweep asked for, and whether there was one; ownerOf names the owner a target's calls
// are made on. Every call of a write spends the REST API's budget. A target whose owner is held
// stays where it is, so a limit on one owner holds no other owner's writes. Where it takes none,
// wait is how long until the soonest limit that holds a queued target ends, zero where none does.
func (v *verdictWriter) next(ownerOf func(ghrepo.Repository) string) (target verdictTarget, ok bool, wait time.Duration) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	for _, queue := range []*[]verdictTarget{&v.queue, &v.swept} {
		for i, queued := range *queue {
			if left := v.limitLeftLocked(ownerOf(queued.repository), githubrest.BudgetCore, now); left > 0 {
				if wait == 0 || left < wait {
					wait = left
				}
				continue
			}
			*queue = slices.Delete(*queue, i, i+1)
			v.running++
			return queued, true, 0
		}
	}
	return verdictTarget{}, false, wait
}

// retry puts target, which next took and GitHub's rate limit stopped, back at the front of the
// queue it came from, unless the same target waits there already, so it is the first write of that
// queue made on its owner once the limit's wait has passed. done still ends the take.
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

// await returns true once none of issues has a write of legion-verdict queued or being made that
// can be made now, false once the writer's bound passes with one still pending, or ctx's error once
// ctx ends. The merge-state reads call it before each read, of one issue's pull request
// (readMergeState) and of the pull requests of a base (readBase): GitHub answers `blocked` until
// the required check exists, so a read made before the write that a verdict asked for on the same
// commit would hold the round on a check about to be written (spec R4). The one writer makes every
// head's writes in turn, so a slow GitHub or a long queue before the issue's write would hold its
// reads with no end: after the bound the read goes on, as it did before there was a writer. An
// issue whose every pending write is queued on an owner GitHub's limit holds (heldAlone, ownerOf
// naming a target's owner) has no write that can end within the bound, so the read waits on none
// of them. A read of no issue waits on nothing.
func (v *verdictWriter) await(ctx context.Context, ownerOf func(ghrepo.Repository) string, issues ...string) (bool, error) {
	bound := time.NewTimer(v.bound)
	defer bound.Stop()
	for {
		v.mu.Lock()
		now := time.Now()
		pending := slices.ContainsFunc(issues, func(issue string) bool {
			return issue != "" && v.pending[issue] > 0 && !v.heldAlone(issue, ownerOf, now)
		})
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

// heldAlone is whether every pending write of issue is queued on an owner GitHub's core limit holds
// at now, none being made, v.mu held: such a write is taken only once the limit ends (next).
func (v *verdictWriter) heldAlone(issue string, ownerOf func(ghrepo.Repository) string, now time.Time) bool {
	held := 0
	for _, queue := range [][]verdictTarget{v.queue, v.swept} {
		for _, target := range queue {
			if target.issue != issue {
				continue
			}
			if v.limitLeftLocked(ownerOf(target.repository), githubrest.BudgetCore, now) <= 0 {
				return false
			}
			held++
		}
	}
	return held == v.pending[issue]
}

// foreignKey names a pull request in the writer's foreign set.
func foreignKey(repository string, number int) string {
	return strings.ToLower(repository) + "#" + strconv.Itoa(number)
}

// markForeign marks the pull request as logged once as a head of another project's issue branch,
// and says whether this is the first time.
func (v *verdictWriter) markForeign(repository string, number int) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	key := foreignKey(repository, number)
	if v.foreign[key] {
		return false
	}
	v.foreign[key] = true
	return true
}

// queueVerdictWrite asks the writer (writeVerdicts) for a write of legion-verdict on head of pull
// request number of repo, with issue's merge-state reads held until it ends. It is called on a
// fact's commit (store.OnCommit), registered before the workflow's own ask for a read of the same
// issue, so the read waits for the write. A repository no verdict entry names (verdictEntry) asks
// nothing, since its write would write nothing and its issue's reads would wait on it; so does a
// repository name that does not parse, which is logged.
func (w *workflowRuntime) queueVerdictWrite(issue, repo string, number int, head string) {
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
	if partner, renamed := w.repositories.renames.Partner(repository.String()); renamed {
		return w.verdicts.entry(partner.String())
	}
	return config.VerdictRepository{}, false
}

// namesVerdictRepository is whether repo, the name a webhook fact carries, is a verdict
// repository under any of its names (verdictEntry). A name that does not parse is none.
func (w *workflowRuntime) namesVerdictRepository(repo string) bool {
	repository, err := ghrepo.Parse("the repository of a webhook fact", repo)
	if err != nil {
		return false
	}
	_, ok := w.verdictEntry(repository)
	return ok
}

// writeVerdicts makes each write queued, one at a time and oldest first, until ctx ends. A write
// that fails - GitHub's error, a token that could not be minted - is logged and not made again
// here: the writers' sweep, at boot and every 10 minutes, writes each open head again. A write
// GitHub answered 401 drops the implement App's leases on its owner first (forgetRefusedLease). A
// write GitHub refuses for its rate limit holds the limit on the write's owner and the budget GitHub
// names (heldVerdictLimit) and goes back to the front of its queue (verdictWriter.retry). The
// writer takes no write on an owner while a limit there stands, and makes the writes of every
// other owner meanwhile (verdictWriter.next): GitHub warns that calls made through a limit can
// get an integration banned, and a limit is the budget of one installation. Where every queued
// write waits on a limit, it sleeps until the soonest ends or a write is queued. Every GitHub call
// a write makes counts as callerVerdictWrites' in the rate reading.
func (w *workflowRuntime) writeVerdicts(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, callerVerdictWrites)
	for {
		target, ok, wait := w.verdicts.next(w.verdictOwner)
		if !ok {
			if !w.verdicts.sleep(ctx, wait) {
				return
			}
			continue
		}
		var err error
		if target.group != "" {
			err = w.writeMergeGroup(ctx, target)
		} else {
			err = w.writeVerdictOver(ctx, target)
		}
		switch {
		case w.heldVerdictLimit(w.verdictOwner(target.repository), err,
			"repository", target.repository.String(), "pull_request", target.number, "head", target.head, "group", target.group) > 0:
			w.verdicts.retry(target)
		case err != nil && ctx.Err() == nil:
			w.forgetRefusedLease(target.repository, err)
			w.log.Warn(verdictWriteFailed, "repository", target.repository.String(), "pull_request", target.number, "head", target.head,
				"group", target.group, "issue", target.issue, "error", err)
		}
		w.verdicts.done(target)
	}
}

// forgetRefusedLease drops the implement App's leases on the owner GitHub serves repository under
// (appauth.Forgetter) where err is GitHub's 401: the token was revoked, or its installation
// removed, and a cached lease would meet the same refusal until it ends. The verdict token and the
// read token are both the implement App's, and either's refusal drops both, so the next write or
// pass of the sweep mints anew.
func (w *workflowRuntime) forgetRefusedLease(repository ghrepo.Repository, err error) {
	var answer *githubrest.Answer
	if errors.As(err, &answer) && answer.Status == http.StatusUnauthorized {
		w.forget.Forget(appauth.Implement, w.verdictOwner(repository))
	}
}

// sleep waits until a write is queued (wake), wait has passed where it is above zero, or ctx ends,
// and says false for the last.
func (v *verdictWriter) sleep(ctx context.Context, wait time.Duration) bool {
	var ends <-chan time.Time
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		ends = timer.C
	}
	select {
	case <-v.wake:
	case <-ends:
	case <-ctx.Done():
		return false
	}
	return true
}

// verdictOwner is the owner GitHub serves repository under now (repositories.serving), lowercased:
// the owner whose installation of the implement App every call of a write on repository, and of
// the writers' sweep of it, is made on, and so the owner a rate limit GitHub answers them with
// holds (verdictWriter.hold).
func (w *workflowRuntime) verdictOwner(repository ghrepo.Repository) string {
	return strings.ToLower(w.repositories.serving(repository).Owner())
}

// heldVerdictLimit holds GitHub's rate limit that err is (githubrest.RetryAfter) on owner, for the
// wait GitHub asks, in the budget the limit spent, logs it once (verdictRateLimited) with attrs
// naming what GitHub refused, and answers that wait; zero for an err that is no rate limit, which
// holds nothing. It holds the verdict writer's own wait alone (verdictWriter.hold), never the
// runtime's, which the review App's reads keep.
func (w *workflowRuntime) heldVerdictLimit(owner string, err error, attrs ...any) time.Duration {
	after, budget := githubrest.RetryAfter(err)
	if after <= 0 {
		return 0
	}
	if budget == "" {
		budget = githubrest.BudgetCore
	}
	w.verdicts.hold(owner, budget, after)
	w.log.Warn(verdictRateLimited, append(attrs, "owner", owner, "budget", string(budget), "retry_after", after.String(), "error", err)...)
	return after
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
// the head (atHead), and failure where that is none and the daemon wrote a run or status there
// (wroteAt): a success stands only while the head's verdict does. A failure is made over the others
// too, for the head's output alone (headOutput): its conclusion needs no other read, so where GitHub
// does not let the others be read (gitHubReadError) the pull request's own failure stands, unless
// GitHub refused that read for its rate limit, which stops the write so that no call follows it
// (writeVerdicts). A store failure deciding the others is no answer of GitHub's: it fails the write,
// which the writers' sweep makes again. The write reads what the store records at the head once
// (writes).
func (w *workflowRuntime) decideHead(ctx context.Context, entry config.VerdictRepository, target, written verdictTarget, writes *headWrites) (verdictDecision, error) {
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
	combined, err := w.atHead(ctx, entry, target, decided)
	switch {
	case err == nil:
		decided = combined
	case !gitHubReadFailed(err) || decided.conclusion != verdict.Failure || rateLimited(err):
		return verdictDecision{}, err
	}
	if decided.conclusion == verdict.None && !target.overForeign && !read {
		// Another pull request at the head turned the pull request's own verdict to none there.
		if standing, err = w.wroteAt(ctx, written, writes); err != nil {
			return verdictDecision{}, err
		}
	}
	if standing {
		decided.conclusion = shownConclusion(decided.conclusion)
	}
	return decided, nil
}

// wroteAt is whether the store records a run or a status the daemon wrote on target's head
// (recordedVerdictWrites), read once in the write writes is of.
func (w *workflowRuntime) wroteAt(ctx context.Context, target verdictTarget, writes *headWrites) (bool, error) {
	recorded, err := w.recordedVerdictWrites(ctx, target, writes)
	return recorded.newest != verdict.None, err
}
