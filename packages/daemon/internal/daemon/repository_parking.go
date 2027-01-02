package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

type readStreak struct {
	failed   int
	parked   bool
	tried    time.Time
	retries  int
	woken    bool
	wokeOnce bool
	absent   bool
	wait     time.Duration
	due      time.Time
}

func (s *readStreak) nextTry(bounds repositoryReadBounds) time.Time {
	switch {
	case s.absent && s.woken:
		return s.due
	case s.absent:
		return time.Time{}
	case s.woken:
		return s.tried
	case s.retries < bounds.parkedTries:
		return s.tried.Add(bounds.parkedRetry)
	}
	return s.tried.Add(bounds.parkedBackstop)
}

type readOutcome int

const (
	readAnswered readOutcome = iota
	readFailed
	readAbsent
)

type newWorkKey struct{}

func forNewWork(ctx context.Context) context.Context {
	return context.WithValue(ctx, newWorkKey{}, true)
}

func isNewWork(ctx context.Context) bool {
	work, _ := ctx.Value(newWorkKey{}).(bool)
	return work
}

type freshWork struct {
	issues map[string]bool
	all    bool
}

func (f *freshWork) add(key string) {
	if f.issues == nil {
		f.issues = map[string]bool{}
	}
	f.issues[key] = true
}

func (f *freshWork) take(key string) bool {
	fresh := f.all || f.issues[key]
	delete(f.issues, key)
	return fresh
}

func (f *freshWork) keep(owed map[string]bool, all bool) {
	if all {
		return
	}
	f.all = false
	maps.DeleteFunc(f.issues, func(key string, _ bool) bool { return !owed[key] })
}

func (f *freshWork) spread(keys []string) {
	if !f.all {
		return
	}
	for _, key := range keys {
		f.add(key)
	}
	f.all = false
}

func (w *workflowRuntime) takeIssueReconcileFresh(key string) bool {
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	return w.issueReconcileFresh.take(key)
}

func (w *workflowRuntime) keepIssueReconcileFresh() {
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	w.issueReconcileFresh.keep(w.issueReconcileOwed.issues, w.issueReconcileOwed.all)
}

func (w *workflowRuntime) spreadIssueReconcileFresh(listed []dispatch.IssueSummary) {
	keys := make([]string, 0, len(listed))
	for _, summary := range listed {
		keys = append(keys, summary.Key)
	}
	w.issueReconcileMu.Lock()
	defer w.issueReconcileMu.Unlock()
	w.issueReconcileFresh.spread(keys)
}

func (w *workflowRuntime) freshFollowRepositories(listed []dispatch.IssueSummary, follows func(key string) bool, every bool) map[string][]string {
	w.followMu.Lock()
	defer w.followMu.Unlock()
	needed := map[string][]string{}
	for _, summary := range listed {
		if !follows(summary.Key) {
			continue
		}
		if w.followFresh.all {
			w.followFresh.add(summary.Key)
		}
		if w.followFresh.issues[summary.Key] {
			repo := strings.ToLower(summary.ResolvedRepo)
			needed[repo] = append(needed[repo], summary.Key)
		}
	}
	if every {
		w.followFresh.all = false
	}
	return needed
}

func (w *workflowRuntime) takeFollowFresh(keys ...string) {
	w.followMu.Lock()
	defer w.followMu.Unlock()
	for _, key := range keys {
		w.followFresh.take(key)
	}
}

func (r *repositories) parkedStreakLocked(name ghrepo.Repository) *readStreak {
	if streak := r.streaks[strings.ToLower(name.String())]; streak != nil && streak.parked {
		return streak
	}
	return nil
}

func (r *repositories) parkedLocked(name ghrepo.Repository) bool {
	return r.parkedStreakLocked(name) != nil
}

func (r *repositories) rereadsParked() (parked, absent bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, repo := range r.live {
		served, _ := r.servedEntryLocked(repo)
		if streak := r.parkedStreakLocked(served); streak != nil {
			parked, absent = true, absent || streak.absent
		}
	}
	for _, pair := range r.renames.Pairs() {
		parked = parked || r.parkedLocked(pair.From) || r.parkedLocked(pair.To)
	}
	return parked, absent
}

func (r *repositories) mayRead(name ghrepo.Repository, work bool, now time.Time, bounds repositoryReadBounds) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	streak := r.parkedStreakLocked(name)
	if streak == nil {
		return true
	}
	if streak.absent {
		held := r.entries[strings.ToLower(name.String())]
		switch {
		case held == nil || len(held.missing()) == 0:
		case streak.woken && !now.Before(streak.due):
			streak.woken, streak.wait = false, min(2*streak.wait, bounds.retry.Max)
		case !work:
			return false
		}
		streak.tried = now
		return true
	}
	switch {
	case streak.woken:
		streak.woken = false
	case !now.Before(streak.nextTry(bounds)):
		streak.retries++
	case !work:
		return false
	}
	streak.tried = now
	return true
}

func (r *repositories) readEnded(name ghrepo.Repository, outcome readOutcome, reached bool, now time.Time, bounds repositoryReadBounds) (parked, absent bool, woken []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.ToLower(name.String())
	if reached {
		owner := strings.ToLower(name.Owner())
		for _, other := range slices.Sorted(maps.Keys(r.streaks)) {
			streak := r.streaks[other]
			if other == key || !streak.parked || streak.absent || streak.wokeOnce || !strings.HasPrefix(other, owner+"/") {
				continue
			}
			streak.woken, streak.wokeOnce = true, true
			woken = append(woken, other)
		}
	}
	streak := r.streaks[key]
	switch {
	case outcome == readAnswered, outcome == readAbsent && !r.absenceWaits:
		delete(r.streaks, key)
		return false, false, woken
	case outcome == readAbsent && streak != nil && streak.absent:
		return false, false, woken
	}
	if r.streaks == nil {
		r.streaks = map[string]*readStreak{}
	}
	if outcome == readAbsent {
		r.streaks[key] = &readStreak{parked: true, absent: true, tried: now, wait: bounds.retry.Initial}
		return false, true, woken
	}
	if streak == nil || streak.absent {
		streak = &readStreak{}
		r.streaks[key] = streak
	}
	streak.failed++
	if !streak.parked && streak.failed > bounds.rereads {
		streak.parked, streak.tried = true, now
		return true, false, woken
	}
	return false, false, woken
}

func (r *repositories) waitForInstallations(waits bool) (ended []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.absenceWaits = waits
	if waits {
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(r.streaks)) {
		if r.streaks[key].absent {
			delete(r.streaks, key)
			ended = append(ended, key)
		}
	}
	return ended
}

func (r *repositories) wakeAbsent(names []string, owner string, now time.Time) (woken []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	named := map[string]bool{}
	for _, name := range names {
		named[strings.ToLower(name)] = true
	}
	owner = strings.ToLower(owner)
	for _, key := range slices.Sorted(maps.Keys(r.streaks)) {
		streak := r.streaks[key]
		switch {
		case !streak.absent:
			continue
		case len(named) != 0 && !named[key]:
			continue
		case len(named) == 0 && owner != "" && !strings.HasPrefix(key, owner+"/"):
			continue
		}
		due := streak.tried.Add(streak.wait)
		if settled := now.Add(installationEventSettle); settled.After(due) {
			due = settled
		}
		if streak.woken && streak.due.After(due) {
			due = streak.due
		}
		streak.woken, streak.due = true, due
		woken = append(woken, key)
	}
	return woken
}

type parkedTry struct {
	repo ghrepo.Repository
	pair bool
	at   time.Time
}

func (r *repositories) parkedSchedule(bounds repositoryReadBounds) []parkedTry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.streaks) == 0 {
		return nil
	}
	var tries []parkedTry
	add := func(repo, under ghrepo.Repository, pair bool) {
		if streak := r.parkedStreakLocked(under); streak != nil {
			if at := streak.nextTry(bounds); !at.IsZero() {
				tries = append(tries, parkedTry{repo: repo, pair: pair, at: at})
			}
		}
	}
	covered := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(r.live)) {
		repo := r.live[key]
		served, _ := r.servedEntryLocked(repo)
		covered[strings.ToLower(served.String())] = true
		add(repo, served, false)
	}
	for _, pair := range r.renames.Pairs() {
		for _, name := range []ghrepo.Repository{pair.From, pair.To} {
			key := strings.ToLower(name.String())
			if held := r.entries[key]; covered[key] || held != nil && held.answered() {
				continue
			}
			add(name, name, true)
		}
	}
	return tries
}

func (r *repositories) nextParkedTry(bounds repositoryReadBounds) time.Time {
	var next time.Time
	for _, try := range r.parkedSchedule(bounds) {
		if next.IsZero() || try.at.Before(next) {
			next = try.at
		}
	}
	return next
}

func (w *workflowRuntime) refresherNow() time.Time {
	if w.refreshClock == nil && w.defaultBranches != nil {
		return w.defaultBranches.now()
	}
	return w.refresherClock().Now()
}

func (w *workflowRuntime) parkedAnswer(ctx context.Context, under ghrepo.Repository) (nameAnswer, bool) {
	if w.repositories.mayRead(under, isNewWork(ctx), w.refresherNow(), w.reads()) {
		return nameAnswer{}, false
	}
	entry := w.repositories.entryOf(under.String())
	if missing := entry.missing(); len(missing) != 0 {
		return nameAnswer{under: under, missing: missing}, true
	}
	readError := entry.readError
	if readError == "" {
		readError = fmt.Sprintf("GitHub failed the daemon's reads of %s past the retry ladder's re-reads", under)
	}
	return nameAnswer{under: under, readError: readError}, true
}

func (w *workflowRuntime) readEnded(apps appInstallations, answer nameAnswer) {
	bounds, now := w.reads(), w.refresherNow()
	under, readError := answer.under, answer.readError
	outcome := readAnswered
	switch {
	case len(answer.missing) != 0:
		outcome = readAbsent
	case readError != "":
		outcome = readFailed
	}
	parked, absent, woken := w.repositories.readEnded(under, outcome, apps.implement.answered || apps.review.answered, now, bounds)
	if parked {
		w.log.Warn("workflow: GitHub failed the daemon's reads of a repository past the retry ladder's re-reads, so the daemon's timers take the stored answer; "+
			"it is read again once each parked retry for the parked tries, then once each parked backstop, for each piece of new work that needs it (an issue, a spawn or a follow), "+
			"on GitHub's next answer for another repository of its owner, and at the daemon's start",
			"repo", under.String(), "reason", readError, "rereads", bounds.rereads, "nextTry", now.Add(bounds.parkedRetry),
			"parkedRetry", bounds.parkedRetry.String(), "parkedTries", bounds.parkedTries, "parkedBackstop", bounds.parkedBackstop.String())
	}
	if absent {
		w.log.Info("workflow: GitHub answers that a role App is not installed on a repository, so the daemon's timers take that answer; "+
			"it is read again once an installation event names it or every repository of its owner, once after each NATS reconnect, "+
			"for each piece of new work that needs it (an issue, a spawn or a follow), and at the daemon's start",
			"repo", under.String(), "reason", answer.refusal())
	}
	if len(woken) != 0 {
		w.log.Info("workflow: GitHub answered a read for an owner, so each repository of that owner parked on failed reads is read once more",
			"repo", under.String(), "woken", woken)
		wake(w.rereadWake)
		wake(w.recoverWake)
	}
}

func (w *workflowRuntime) tryParked(ctx context.Context, now time.Time) {
	var live, pairs []ghrepo.Repository
	for _, try := range w.repositories.parkedSchedule(w.reads()) {
		switch {
		case try.at.After(now):
		case try.pair:
			pairs = append(pairs, try.repo)
		default:
			live = append(live, try.repo)
		}
	}
	if len(live)+len(pairs) == 0 {
		return
	}
	w.log.Info("workflow: reading GitHub once more for the repositories parked on failed reads whose try is due",
		"repositories", repositoryNames(slices.Concat(live, pairs)))
	w.readPairNames(ctx, pairs)
	branches := w.onceRecordedBranches(ctx)
	eachRepository(live, func(repo ghrepo.Repository) { _, _ = w.prepareLive(ctx, repo, branches) })
}
