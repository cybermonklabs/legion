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
}

func (s *readStreak) nextTry(bounds repositoryReadBounds) time.Time {
	switch {
	case s.woken:
		return s.tried
	case s.retries < bounds.parkedTries:
		return s.tried.Add(bounds.parkedRetry)
	}
	return s.tried.Add(bounds.parkedBackstop)
}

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
	maps.DeleteFunc(f.issues, func(key string, _ bool) bool {
		_, pending := owed[key]
		return !pending
	})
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

func (r *repositories) rereadsParked() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, repo := range r.live {
		if served, _ := r.servedEntryLocked(repo); r.parkedLocked(served) {
			return true
		}
	}
	for _, pair := range r.renames.Pairs() {
		if r.parkedLocked(pair.From) || r.parkedLocked(pair.To) {
			return true
		}
	}
	return false
}

func (r *repositories) mayRead(name ghrepo.Repository, work bool, now time.Time, bounds repositoryReadBounds) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	streak := r.parkedStreakLocked(name)
	if streak == nil {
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

func (r *repositories) readEnded(name ghrepo.Repository, failed, reached bool, now time.Time, rereads int) (parked bool, woken []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.ToLower(name.String())
	if reached {
		owner := strings.ToLower(name.Owner())
		for _, other := range slices.Sorted(maps.Keys(r.streaks)) {
			streak := r.streaks[other]
			if other == key || !streak.parked || streak.wokeOnce || !strings.HasPrefix(other, owner+"/") {
				continue
			}
			streak.woken, streak.wokeOnce = true, true
			woken = append(woken, other)
		}
	}
	if !failed {
		delete(r.streaks, key)
		return false, woken
	}
	if r.streaks == nil {
		r.streaks = map[string]*readStreak{}
	}
	streak := r.streaks[key]
	if streak == nil {
		streak = &readStreak{}
		r.streaks[key] = streak
	}
	streak.failed++
	if !streak.parked && streak.failed > rereads {
		streak.parked, streak.tried = true, now
		return true, woken
	}
	return false, woken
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
			tries = append(tries, parkedTry{repo: repo, pair: pair, at: streak.nextTry(bounds)})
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
	readError := w.repositories.entryOf(under.String()).readError
	if readError == "" {
		readError = fmt.Sprintf("GitHub failed the daemon's reads of %s past the retry ladder's re-reads", under)
	}
	return nameAnswer{under: under, readError: readError}, true
}

func (w *workflowRuntime) readEnded(apps appInstallations, answer nameAnswer) {
	bounds, now := w.reads(), w.refresherNow()
	under, readError := answer.under, answer.readError
	failed := readError != "" && len(answer.missing) == 0
	parked, woken := w.repositories.readEnded(under, failed, apps.implement.answered || apps.review.answered, now, bounds.rereads)
	if parked {
		w.log.Warn("workflow: GitHub failed the daemon's reads of a repository past the retry ladder's re-reads, so the daemon's timers take the stored answer; "+
			"it is read again once each parked retry for the parked tries, then once each parked backstop, for each piece of new work that needs it (an issue, a spawn or a follow), "+
			"on GitHub's next answer for another repository of its owner, and at the daemon's start",
			"repo", under.String(), "reason", readError, "rereads", bounds.rereads, "nextTry", now.Add(bounds.parkedRetry),
			"parkedRetry", bounds.parkedRetry.String(), "parkedTries", bounds.parkedTries, "parkedBackstop", bounds.parkedBackstop.String())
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
