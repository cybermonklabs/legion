package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/githubrate"

	legionclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type repositories struct {
	project string
	renames ghrepo.Renames

	mu      sync.RWMutex
	entries map[string]*repositoryEntry
	live    map[string]ghrepo.Repository
}

type repositoryEntry struct {
	appInstallations
	readError      string
	webhookApp     string
	webhookChecked bool
	recorded       ghbranch.Repository
}

type appInstallation struct{ answered, installed bool }

type appInstallations struct{ implement, review appInstallation }

func (a *appInstallations) of(role appauth.AppRole) *appInstallation {
	if role == appauth.Review {
		return &a.review
	}
	return &a.implement
}

func (a appInstallations) answered() bool { return a.implement.answered && a.review.answered }

func (a appInstallations) served() bool {
	return a.answered() && a.implement.installed && a.review.installed
}

func (a appInstallations) missing() []appauth.AppRole {
	var missing []appauth.AppRole
	for _, role := range appauth.Roles {
		if answer := *a.of(role); answer.answered && !answer.installed {
			missing = append(missing, role)
		}
	}
	return missing
}

func newRepositories(project string, renames ghrepo.Renames) *repositories {
	return &repositories{project: project, renames: renames, entries: map[string]*repositoryEntry{}, live: map[string]ghrepo.Repository{}}
}

func (r *repositories) entry(key string) *repositoryEntry {
	key = strings.ToLower(key)
	held := r.entries[key]
	if held == nil {
		held = &repositoryEntry{}
		r.entries[key] = held
	}
	return held
}

func (r *repositories) entryOf(repo string) repositoryEntry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if held := r.entries[strings.ToLower(repo)]; held != nil {
		return *held
	}
	return repositoryEntry{}
}

func (r *repositories) serving(recorded ghrepo.Repository) ghrepo.Repository {
	if r == nil {
		return recorded
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.renames.Serving(recorded, r.servesLocked)
}

func (r *repositories) same(a, b string) bool {
	if r == nil {
		return strings.EqualFold(a, b)
	}
	return r.renames.Same(a, b)
}

func (r *repositories) left(from, now string) bool {
	if r == nil {
		return ghrepo.Renames{}.Left(from, now)
	}
	return r.renames.Left(from, now)
}

func (r *repositories) servesRepository(repo ghrepo.Repository) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.servesLocked(repo)
}

func (r *repositories) servesLocked(repo ghrepo.Repository) bool {
	if held := r.entries[strings.ToLower(repo.String())]; held != nil && held.answered() {
		return held.served()
	}
	if _, moved := r.renames.MovedTo(repo); moved {
		return false
	}
	_, paired := r.renames.Partner(repo.String())
	return paired
}

func (r *repositories) lookup(resolved string) (ghbranch.Repository, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	read, _ := ghrepo.Under(r.renames, resolved, func(name string) (ghbranch.Repository, error) {
		if held := r.entries[strings.ToLower(name)]; held != nil {
			return held.recorded, nil
		}
		return ghbranch.Repository{}, nil
	})
	return read, read != (ghbranch.Repository{})
}

func (r *repositories) recordRepository(asked string, read ghbranch.Repository) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entry(read.Name.String()).recorded = read
	if !strings.EqualFold(asked, read.Name.String()) {
		r.entry(asked).recorded = read
	}
}

func (r *repositories) keepRead(name ghrepo.Repository, apps appInstallations, readError string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.entry(name.String())
	before := *held
	for _, role := range appauth.Roles {
		if answer := *apps.of(role); answer.answered {
			*held.of(role) = answer
		}
	}
	held.readError = readError
	return held.appInstallations != before.appInstallations || held.readError != before.readError
}

func (r *repositories) keepWebhookAnswer(repo ghrepo.Repository, gap string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.entry(repo.String())
	held.webhookApp, held.webhookChecked = gap, true
}

func (r *repositories) servedEntryLocked(repo ghrepo.Repository) (ghrepo.Repository, *repositoryEntry) {
	served := r.renames.Serving(repo, r.servesLocked)
	return served, r.entries[strings.ToLower(served.String())]
}

func (r *repositories) setLive(repos map[string]ghrepo.Repository) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.live = repos
}

func (r *repositories) addLive(repo ghrepo.Repository) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := strings.ToLower(repo.String())
	if _, held := r.live[key]; !held {
		r.live[key] = repo
	}
}

func (r *repositories) liveNames() map[string]ghrepo.Repository {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return maps.Clone(r.live)
}

func (r *repositories) isLive(repo ghrepo.Repository) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, held := r.live[strings.ToLower(repo.String())]
	return held
}

func (r *repositories) badLive() (reread, recheck []ghrepo.Repository, reasons []string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, key := range slices.Sorted(maps.Keys(r.live)) {
		repo := r.live[key]
		served, held := r.servedEntryLocked(repo)
		var why string
		switch {
		case held == nil || !held.answered():
			why = "GitHub has not answered both role Apps' installation reads of " + served.String()
		case held.readError != "":
			why = held.readError
		case len(held.missing()) != 0:
			why = appauth.NotInstalledOn(held.missing(), served.String())
		case held.webhookApp != "":
			recheck = append(recheck, served)
			reasons = append(reasons, repo.String()+": "+held.webhookApp)
			continue
		default:
			continue
		}
		reread = append(reread, repo)
		reasons = append(reasons, repo.String()+": "+why)
	}
	return reread, recheck, reasons
}

func (r *repositories) unansweredPairs() ([]ghrepo.Repository, []string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var names []ghrepo.Repository
	var reasons []string
	for _, pair := range r.renames.Pairs() {
		for _, name := range []ghrepo.Repository{pair.From, pair.To} {
			if held := r.entries[strings.ToLower(name.String())]; held != nil && held.answered() {
				continue
			}
			names = append(names, name)
			reasons = append(reasons, name.String()+": a configured rename's name GitHub has not answered both role Apps' installation reads of")
		}
	}
	return names, reasons
}

func (r *repositories) uncheckedLive(before map[string]ghrepo.Repository) []ghrepo.Repository {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var unchecked []ghrepo.Repository
	for key, repo := range r.live {
		if _, held := before[key]; held {
			continue
		}
		if served, held := r.servedEntryLocked(repo); held == nil || !held.webhookChecked {
			unchecked = append(unchecked, served)
		}
	}
	return unchecked
}

func (r *repositories) view(live map[string]ghrepo.Repository, caches []sandbox.CacheStatus) api.RepositoriesView {
	byRepo := make(map[string]sandbox.CacheStatus, len(caches))
	for _, cache := range caches {
		byRepo[strings.ToLower(cache.Repo.String())] = cache
	}
	view := api.RepositoriesView{Live: make([]api.LiveRepositoryView, 0, len(live))}
	r.mu.RLock()
	for _, key := range slices.Sorted(maps.Keys(live)) {
		repo := live[key]
		entry := api.LiveRepositoryView{Repo: repo.String()}
		served, held := r.servedEntryLocked(repo)
		if served != repo {
			entry.ServedAs = served.String()
		}
		if held != nil {
			if held.answered() {
				entry.Apps = &api.AppInstallationsView{Implement: held.implement.installed, Review: held.review.installed}
			}
			entry.ReadError = held.readError
			if held.webhookApp != "" {
				view.WithoutWebhookApp = append(view.WithoutWebhookApp, api.WebhookAppGapView{Repo: entry.Repo, Reason: held.webhookApp})
			}
		}
		if cache, held := byRepo[key]; held {
			entry.Cache = new(cacheView(cache))
			delete(byRepo, key)
		}
		view.Live = append(view.Live, entry)
	}
	r.mu.RUnlock()
	for _, cache := range caches {
		if _, unnamed := byRepo[strings.ToLower(cache.Repo.String())]; unnamed {
			view.Caches = append(view.Caches, cacheView(cache))
		}
	}
	return view
}

func cacheView(cache sandbox.CacheStatus) api.CacheView {
	view := api.CacheView{
		Repo: cache.Repo.String(), Sandbox: cache.Sandbox, State: cache.State, Reason: cache.Reason, Ready: cache.Ready,
		Address: cache.Address, HealthError: cache.HealthError, RetainedUntil: cache.RetainedUntil,
	}
	if health := cache.Health; health != nil {
		view.Head, view.LastFetchAt, view.Bytes = health.Head, health.LastFetchAt, health.Bytes
	}
	return view
}

func checkWebhookApp(ctx context.Context, client dispatch.Client, repo ghrepo.Repository) (string, error) {
	installed, err := client.WebhookAppInstalled(ctx, repo.String())
	switch {
	case dispatch.Missing(err):
		return "this Dispatch does not answer the webhook App check", nil
	case err != nil:
		return "the webhook App check failed: " + storetext.FarSideError(err.Error()), err
	case !installed:
		return fmt.Sprintf("Dispatch's GitHub App is not installed on %s: GitHub sends Legion none of its events, nothing redelivers them, and no periodic pass makes up for them, so its issues stand still until the App is installed", repo), nil
	}
	return "", nil
}

func (w *workflowRuntime) checkWebhookAppOn(ctx context.Context, repo ghrepo.Repository) (string, error) {
	check, cancel := context.WithTimeout(ctx, w.reads().attempt)
	gap, err := checkWebhookApp(check, w.dispatch, repo)
	cancel()
	if ctx.Err() == nil {
		w.repositories.keepWebhookAnswer(repo, gap)
	}
	return gap, err
}

type repositoryReadBounds struct {
	attempt   time.Duration
	retry     bootprobe.Retry
	holdBound time.Duration
}

func productionRepositoryReads() repositoryReadBounds {
	return repositoryReadBounds{
		attempt:   productionAppCalls().attempt,
		retry:     bootprobe.Retry{Initial: 30 * time.Second, Max: 10 * time.Minute},
		holdBound: defaultHoldWarnEvery,
	}
}

func (w *workflowRuntime) reads() repositoryReadBounds {
	if w.readBounds != nil {
		return *w.readBounds
	}
	return productionRepositoryReads()
}

const repositoryReads = 8

func (w *workflowRuntime) readInstallations(ctx context.Context, name ghrepo.Repository) (apps appInstallations, unread string) {
	installed := w.installs.InstalledOn
	if _, paired := w.repositories.renames.Partner(name.String()); paired {
		installed = w.installs.InstalledUnder
	}
	for _, role := range distinctApps(w.oneApp) {
		read, cancel := context.WithTimeout(ctx, w.reads().attempt)
		answered, err := installed(read, role, name)
		cancel()
		switch {
		case err == nil:
			*apps.of(role) = appInstallation{answered: true, installed: answered}
		case unread == "":
			unread = fmt.Sprintf("the %s App's installation on %s could not be read: %s", role, name, storetext.FarSideError(err.Error()))
		}
	}
	if w.oneApp {
		apps.review = apps.implement
	}
	return apps, unread
}

type nameAnswer struct {
	under        ghrepo.Repository
	missing      []appauth.AppRole
	read         ghbranch.Repository
	limited      *limitedRead
	readError    string
	changed      bool
	webhookApp   string
	webhookError error
}

func (a nameAnswer) refusal() string {
	if len(a.missing) != 0 {
		return appauth.NotInstalledOn(a.missing, a.under.String())
	}
	return a.readError
}

func (w *workflowRuntime) prepareName(ctx context.Context, under, named ghrepo.Repository, branches recordBranches, fresh bool) (nameAnswer, error) {
	apps, unread := w.readInstallations(ctx, under)
	answer := nameAnswer{under: under, readError: unread}
	if unread == "" {
		answer.missing = apps.missing()
	}
	if unread == "" && named != (ghrepo.Repository{}) {
		read, readError, err := w.readName(ctx, named, fresh)
		if limit, wait, limited := defaultBranchLimit(err); limited {
			refused := limitedRead{repo: named, answer: limit, err: err, wait: wait, until: w.defaultBranches.now().Add(wait)}
			answer.limited = &refused
			if branches != nil {
				if held, ok, holdErr := w.holdLimited(refused, branches); holdErr == nil && ok {
					read, readError, answer.limited = held, "", nil
				}
			}
		}
		if readError != "" {
			answer.readError = readError
		} else {
			answer.read = read
			if len(answer.missing) == 0 {
				checked := under
				if strings.EqualFold(read.Name.String(), under.String()) {
					checked = read.Name
				}
				answer.webhookApp, answer.webhookError = w.checkWebhookAppOn(ctx, checked)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return nameAnswer{}, err
	}
	answer.changed = w.repositories.keepRead(under, apps, answer.readError)
	return answer, nil
}

func (w *workflowRuntime) readName(ctx context.Context, repo ghrepo.Repository, fresh bool) (read ghbranch.Repository, unread string, err error) {
	attempt, cancel := context.WithTimeout(ctx, w.reads().attempt)
	defer cancel()
	if fresh {
		read, err = w.defaultBranches.Fresh(attempt, repo)
	} else {
		read, err = w.defaultBranches.Named(attempt, repo)
	}
	if err != nil {
		unread = fmt.Sprintf("the name and default branch of %s could not be read: %s", repo, storetext.FarSideError(err.Error()))
	}
	return read, unread, err
}

func (w *workflowRuntime) prepareLive(ctx context.Context, repo ghrepo.Repository, branches recordBranches) (ghbranch.Repository, error) {
	served := w.repositories.serving(repo)
	answer, err := w.prepareName(ctx, served, repo, branches, false)
	if err != nil {
		return ghbranch.Repository{}, err
	}
	if refusal := answer.refusal(); refusal != "" {
		if answer.changed {
			attrs := []any{"repo", repo.String(), "servedAs", served.String(), "reason", refusal}
			if w.repositories.isLive(repo) {
				attrs = append(attrs, "live", true, "retryIn", w.reads().retry.Initial.String())
			} else {
				attrs = append(attrs, "live", false)
			}
			w.log.Warn("workflow: GitHub's answer for a repository leaves it unworkable for now; no record changes, and legion state shows it and the refresher reads it again while a live record names it", attrs...)
		}
		wake(w.rereadWake)
		if len(answer.missing) != 0 {
			w.readAnswered(repo)
		}
		return ghbranch.Repository{}, errors.New(refusal)
	}
	w.repositories.recordRepository(repo.String(), answer.read)
	w.readAnswered(repo)
	return answer.read, nil
}

func (w *workflowRuntime) readPairs(ctx context.Context, onlyUnanswered bool) {
	var names []ghrepo.Repository
	if onlyUnanswered {
		names, _ = w.repositories.unansweredPairs()
	} else {
		for _, pair := range w.repositories.renames.Pairs() {
			names = append(names, pair.From, pair.To)
		}
	}
	w.readPairNames(ctx, names)
}

func (w *workflowRuntime) readPairNames(ctx context.Context, names []ghrepo.Repository) {
	eachRepository(names, func(name ghrepo.Repository) {
		answer, err := w.prepareName(ctx, name, ghrepo.Repository{}, nil, false)
		if err == nil && answer.changed && answer.readError != "" {
			w.log.Warn("workflow: GitHub did not answer the installation reads of a configured rename's name, so the rename rule serves the pair as configured until it does",
				"repo", name.String(), "reason", answer.readError, "retryIn", w.reads().retry.Initial.String())
		}
	})
}

func eachRepository(repos []ghrepo.Repository, read func(ghrepo.Repository)) {
	var group errgroup.Group
	group.SetLimit(repositoryReads)
	for _, repo := range repos {
		group.Go(func() error {
			read(repo)
			return nil
		})
	}
	_ = group.Wait()
}

func (w *workflowRuntime) prepareAtStart(ctx context.Context) {
	w.readPairs(ctx, false)
	repos, err := w.recordedRepositories(ctx)
	if err != nil {
		w.log.Warn("workflow: the repositories the records name were not read, so the refresher prepares the live records' repositories as it reads them again",
			"error", err)
		return
	}
	branches := w.onceRecordedBranches(ctx)
	eachRepository(repos, func(repo ghrepo.Repository) { _, _ = w.prepareLive(ctx, repo, branches) })
	if ctx.Err() == nil {
		w.log.Info("legion workflow prepared the repositories its records name", "repositories", repositoryNames(repos))
	}
}

func (w *workflowRuntime) recordedRepositories(ctx context.Context) ([]ghrepo.Repository, error) {
	read, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancel()
	var issues []record.Issue
	if err := store.TransactWith(read, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issues, err = w.records.Issues(ctx, tx)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the repositories the project's records name: %w", err)
	}
	named, err := repositoriesOf(issues)
	if err != nil {
		return nil, err
	}
	return sortedRepositories(named), nil
}

func (w *workflowRuntime) rereadBadAnswers(ctx context.Context) {
	w.readPairs(ctx, true)
	reread, recheck, _ := w.repositories.badLive()
	branches := w.onceRecordedBranches(ctx)
	eachRepository(reread, func(repo ghrepo.Repository) { _, _ = w.prepareLive(ctx, repo, branches) })
	eachRepository(recheck, func(served ghrepo.Repository) { _, _ = w.checkWebhookAppOn(ctx, served) })
	if w.backfillPending.Load() {
		w.backfillLater(ctx)
	}
}

func (w *workflowRuntime) badAnswers() []string {
	_, _, reasons := w.repositories.badLive()
	_, pairs := w.repositories.unansweredPairs()
	reasons = append(reasons, pairs...)
	if w.backfillPending.Load() {
		reasons = append(reasons, "a record without its repository columns, whose backfill is tried again")
	}
	return reasons
}

func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (w *workflowRuntime) wakeLive() { wake(w.liveWake) }

type retrying struct {
	wait time.Duration
	due  time.Time
}

func (r *retrying) stand(standing bool, now time.Time, retry bootprobe.Retry) {
	switch {
	case !standing:
		r.wait, r.due = retry.Initial, time.Time{}
	case r.due.IsZero():
		if r.wait == 0 {
			r.wait = retry.Initial
		}
		r.due = now.Add(r.wait)
	}
}

func (r *retrying) ran(retry bootprobe.Retry) {
	r.wait, r.due = min(2*r.wait, retry.Max), time.Time{}
}

func isDue(at, now time.Time) bool { return !at.IsZero() && !at.After(now) }

func (w *workflowRuntime) refreshRepositories(ctx context.Context) {
	ctx = githubrate.WithCaller(ctx, callerRepositoryRefresh)
	clock := w.refresherClock()
	clockNow := clock.Now
	if w.refreshClock == nil && w.defaultBranches != nil {
		clockNow = w.defaultBranches.now
	}
	w.prepareAtStart(ctx)
	retry := w.reads().retry
	var reread, recovery, heard, live, follow, listedWrites, issueReconcile retrying
	liveFailed := false
	for {
		now := clockNow()
		bad := w.badAnswers()
		reread.stand(len(bad) != 0, now, retry)
		unread := append(w.recoveringReasons(), w.unreadReasons()...)
		recovery.stand(len(unread) != 0, now, retry)
		heard.stand(w.heardPending.Load(), now, retry)
		live.stand(liveFailed, now, retry)
		owed := w.followReasons()
		follow.stand(len(owed) != 0, now, retry)
		listedWrites.stand(w.owesListedWrites(), now, retry)
		recoverAt, cut := recovery.due, false
		if left, due := w.recoveryHoldLeft(); due && !recoverAt.IsZero() && now.Add(left).Before(recoverAt) {
			recoverAt, cut = now.Add(left), true
		}
		heldAt := w.heldDue()
		var next time.Time
		issueReconcile.stand(w.owesIssueReconcile(), now, retry)
		for _, at := range []time.Time{reread.due, recoverAt, heard.due, live.due, heldAt, follow.due, listedWrites.due, issueReconcile.due} {
			if !at.IsZero() && (next.IsZero() || at.Before(next)) {
				next = at
			}
		}
		var timer <-chan time.Time
		var armed legionclock.Timer
		switch {
		case next.IsZero():
		case w.recheckAfter != nil:
			timer = w.recheckAfter(max(0, next.Sub(now)))
		default:
			armed = clock.NewTimer(max(0, next.Sub(now)))
			timer = armed.C()
		}
		select {
		case <-ctx.Done():
			return
		case <-w.rereadWake:
		case <-w.heldWake:
		case <-w.recoverWake:
			w.recoverRepositories(ctx)
		case <-w.heardWake:
			_ = w.republishHeard(ctx)
		case <-w.liveWake:
			liveFailed = w.refreshLive(ctx) != nil
		case <-w.followWake:
			w.followRecorded(ctx)
		case <-w.issueReconcileWake:
			w.reconcileOwed(ctx)
		case <-timer:
			now := clockNow()
			if isDue(reread.due, now) {
				w.log.Info("workflow: reading GitHub again for the repositories whose last answer was bad",
					"waiting", bad, "waited", reread.wait.String())
				w.rereadBadAnswers(ctx)
				reread.ran(retry)
			}
			if isDue(recoverAt, now) {
				w.log.Info("workflow: recovering again the issues of the repositories GitHub did not answer for",
					"waiting", unread, "waited", recovery.wait.String())
				w.recoverRepositories(ctx)
				if cut {
					recovery.due = time.Time{}
				} else {
					recovery.ran(retry)
				}
			}
			if isDue(heard.due, now) {
				_ = w.republishHeard(ctx)
				heard.ran(retry)
			}
			if isDue(live.due, now) {
				liveFailed = w.refreshLive(ctx) != nil
				live.ran(retry)
			}
			if isDue(heldAt, now) {
				w.rereadHeldBranches(ctx, now)
			}
			if isDue(follow.due, now) {
				w.log.Info("workflow: following again Dispatch's resolution of the recorded issues a follow is still owed for",
					"waiting", owed, "waited", follow.wait.String())
				w.followRecorded(ctx)
				follow.ran(retry)
			}
			if isDue(listedWrites.due, now) {
				w.retryListedWritesOnce(ctx)
				listedWrites.ran(retry)
			}
			if isDue(issueReconcile.due, now) {
				w.reconcileOwed(ctx)
				issueReconcile.ran(retry)
			}
		}
		if armed != nil {
			armed.Stop()
		}
	}
}

func (w *workflowRuntime) refresherClock() legionclock.Clock {
	if w.refreshClock == nil {
		return legionclock.Real()
	}
	return w.refreshClock
}

func (w *workflowRuntime) republishHeard(ctx context.Context) error {
	w.heardMu.Lock()
	defer w.heardMu.Unlock()
	publish, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancel()
	var recorded []ghrepo.Repository
	err := store.TransactWith(publish, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = w.heardRepositories(ctx, tx)
		return err
	})
	var heard []ghrepo.Repository
	if err == nil {
		named := map[string]ghrepo.Repository{}
		if held := w.heard.Load(); held != nil {
			for _, repo := range *held {
				named[strings.ToLower(repo.String())] = repo
			}
		}
		for _, repo := range slices.Concat(w.heardMissed, recorded) {
			if _, held := named[strings.ToLower(repo.String())]; held && repo.String() == strings.ToLower(repo.String()) {
				continue
			}
			named[strings.ToLower(repo.String())] = repo
		}
		heard = sortedRepositories(named)
		err = w.updateSubscription(publish, heard)
	}
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow: the repositories GitHub intake hears were not published again; publishing them again",
				"retryIn", w.reads().retry.Initial.String(), "error", err)
		}
		return err
	}
	w.heard.Store(&heard)
	w.heardMissed = nil
	w.heardPending.Store(false)
	w.log.Info("legion workflow published again the repositories GitHub intake hears", "heard", repositoryNames(heard))
	return nil
}

func (w *workflowRuntime) heldDue() time.Time {
	w.heldMu.Lock()
	defer w.heldMu.Unlock()
	var due time.Time
	for _, read := range w.heldReads {
		if due.IsZero() || read.until.Before(due) {
			due = read.until
		}
	}
	return due
}

func (w *workflowRuntime) rereadHeldBranches(ctx context.Context, now time.Time) {
	w.heldMu.Lock()
	var due []limitedRead
	for key, read := range w.heldReads {
		if !read.until.After(now) {
			due = append(due, read)
			delete(w.heldReads, key)
		}
	}
	w.heldMu.Unlock()
	for _, read := range due {
		attempt, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
		_, err := w.defaultBranches.Named(attempt, read.repo)
		cancel()
		if err != nil && ctx.Err() == nil {
			w.log.Warn("workflow: the read of a default branch held through GitHub's rate limit failed after the limit, so the next read of it asks GitHub again",
				"repo", read.repo.String(), "error", err)
		}
	}
}

func (w *workflowRuntime) refreshLive(ctx context.Context) error {
	before := w.repositories.liveNames()
	read, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	err := store.ReadScoped(read, w.pool, "read the live records", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return w.refreshCacheRepositories(ctx, tx)
	})
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("workflow: the live records were not read again for the repository caches; reading them again",
				"retryIn", w.reads().retry.Initial.String(), "error", err)
		}
		return err
	}
	eachRepository(w.repositories.uncheckedLive(before), func(repo ghrepo.Repository) { _, _ = w.checkWebhookAppOn(ctx, repo) })
	return nil
}

func (w *workflowRuntime) recoveryHoldLeft() (time.Duration, bool) {
	w.recoveringMu.Lock()
	defer w.recoveringMu.Unlock()
	if w.recoveryHeldSince.IsZero() || w.recoveryBoundChecked {
		return 0, false
	}
	waits := false
	for repo := range w.recovering {
		waits = waits || len(w.releaseWaits[repo]) != 0
	}
	for repo := range w.unread {
		waits = waits || len(w.releaseWaits[repo]) != 0
	}
	if !waits {
		return 0, false
	}
	return max(0, w.reads().holdBound-w.refresherClock().Now().Sub(w.recoveryHeldSince)), true
}

func (w *workflowRuntime) recoveringReasons() []string {
	w.recoveringMu.Lock()
	defer w.recoveringMu.Unlock()
	reasons := make([]string, 0, len(w.recovering))
	for repo := range w.recovering {
		reasons = append(reasons, repo+": its issues are to be recovered from Dispatch's listing")
	}
	slices.Sort(reasons)
	return reasons
}

func (w *workflowRuntime) recoverRepositories(ctx context.Context) {
	w.recoveringMu.Lock()
	if !w.recoveryHeldSince.IsZero() && w.refresherClock().Now().Sub(w.recoveryHeldSince) >= w.reads().holdBound {
		w.recoveryBoundChecked = true
	}
	repos := make(map[string]bool, len(w.recovering)+len(w.unread))
	maps.Copy(repos, w.recovering)
	unread := make(map[string]bool, len(w.unread))
	for repo := range w.unread {
		repos[repo] = true
		unread[repo] = true
	}
	taken := make(map[string]map[string]bool, len(repos))
	silenced := map[string]string{}
	waits := make(map[string]map[string]releaseWait, len(repos))
	marks := make(map[string]uint64, len(repos))
	for repo := range repos {
		if keys := w.silenced[repo]; len(keys) != 0 {
			taken[repo] = keys
			for key := range keys {
				silenced[key] = repo
			}
			delete(w.silenced, repo)
		}
		if held := w.releaseWaits[repo]; len(held) != 0 {
			waits[repo] = maps.Clone(held)
		}
		marks[repo] = w.unreadMarks[repo]
	}
	w.recoveringMu.Unlock()
	if len(repos) == 0 {
		return
	}
	names := slices.Sorted(maps.Keys(repos))
	attempt, cancel := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancel()
	issues, err := w.dispatch.ListIssues(attempt, w.dispatchProject, nil)
	var deferred []dispatch.IssueSummary
	scopedOn := map[string]string{}
	var refused []string
	if err == nil {
		scope := recoveredOn(repos, silenced, issues)
		refused, _, err = w.reconcileListing(attempt, issues, func(records map[string]*record.Issue, summary dispatch.IssueSummary) bool {
			repo, in := scope(records, summary)
			if !in {
				return false
			}
			scopedOn[summary.Key] = repo
			if records[summary.Key] == nil && intake.ListedIssue(summary).AdmissionBound() && unread[strings.ToLower(summary.ResolvedRepo)] {
				deferred = append(deferred, summary)
				return false
			}
			return true
		}, false, nil, nil)
	}
	if err != nil {
		w.putBackSilenced(taken)
		w.log.Warn("workflow: the issues of the repositories to recover were not recovered from Dispatch's listing; recovering them again",
			"repositories", names, "error", err)
		return
	}
	if len(refused) != 0 {
		kept := make(map[string]map[string]bool, len(refused))
		for _, key := range refused {
			repo := scopedOn[key]
			if kept[repo] == nil {
				kept[repo] = map[string]bool{}
			}
			kept[repo][key] = true
		}
		w.putBackSilenced(kept)
		w.log.Info("workflow: the recovery's listing was older than an issue fact the daemon applied for these issues, so they stay in the scope of its next pass",
			"issues", refused)
	}
	w.deferUnreadIssues(ctx, attempt, deferred)
	answered, told, dropped := w.settleRecovery(names, waits, marks)
	held := w.admission != nil && w.admission.Held()
	heldBack := false
	if waiting := waitingLetGo(dropped); len(waiting) != 0 {
		if held && !w.heldPastBound() {
			w.putBackLetGo(waiting)
			heldBack = true
			w.log.Info("workflow: the recovery's listing waits on the Dispatch consumer, so the repositories it would stop reading GitHub for are read again until it is released",
				"repositories", letGoNames(waiting))
		} else if err := w.tellLetGoWaits(attempt, waiting, issues); err != nil {
			w.putBackLetGo(waiting)
			w.putBackSilenced(taken)
			w.log.Warn("workflow: the architects of the children left on repositories the daemon stops reading GitHub for were not told, so the repositories stay unread and a later pass tells them",
				"repositories", letGoNames(waiting), "error", err)
			return
		}
	}
	if len(told) != 0 && held {
		w.putBackSilenced(taken)
		if !w.heldPastBound() {
			w.log.Info("workflow: the recovery's listing waits on the Dispatch consumer; its release waits are told once it is released", "repositories", answered)
			return
		}
		if err := w.tellReleaseWaits(attempt, answered, told); err != nil {
			w.log.Warn("workflow: the release waits of a recovery held past its bound were not told; telling them again", "repositories", answered, "error", err)
			return
		}
		w.log.Warn("workflow: the recovery's listing has waited on the Dispatch consumer past its bound, so its release waits still unrecorded are told now",
			"repositories", answered, "bound", w.reads().holdBound.String())
		w.recoveringMu.Lock()
		for _, repo := range answered {
			for key := range waits[repo] {
				delete(w.releaseWaits[repo], key)
			}
		}
		w.recoveringMu.Unlock()
		return
	}
	if err := w.tellReleaseWaits(attempt, answered, told); err != nil {
		w.putBackSilenced(taken)
		w.log.Warn("workflow: the release waits of the repositories GitHub answered for again, or that GitHub's answer for another name answers for, were not told; recovering them again",
			"repositories", answered, "error", err)
		return
	}
	w.recoveringMu.Lock()
	if !heldBack {
		w.recoveryHeldSince, w.recoveryBoundChecked = time.Time{}, false
	}
	for _, repo := range answered {
		delete(w.recovering, repo)
		for key := range waits[repo] {
			delete(w.releaseWaits[repo], key)
		}
	}
	w.recoveringMu.Unlock()
	if len(answered) != 0 {
		w.log.Info("workflow: recovered the issues of the repositories GitHub answered for again, or that GitHub's answer for another name answers for", "repositories", answered)
	}
}

func (w *workflowRuntime) deferUnreadIssues(ctx, attempt context.Context, issues []dispatch.IssueSummary) {
	var left []string
	leftOn := map[string]bool{}
	for _, summary := range issues {
		err := attempt.Err()
		if err == nil {
			_, err = w.prepareUnrecorded(attempt, intake.ListedIssue(summary), false)
		}
		var limited *intake.RetryLater
		switch {
		case err == nil:
		case attempt.Err() != nil:
			left, leftOn[strings.ToLower(summary.ResolvedRepo)] = append(left, summary.Key), true
		case errors.As(err, &limited):
			w.log.Warn("workflow: GitHub answered the recovery's read for the repository an unrecorded issue names with its rate limit; the next pass reads it again",
				"issue", summary.Key, "repo", summary.ResolvedRepo, "wait", limited.After.String(), "error", err)
		default:
			w.log.Warn("workflow: the recovery did not read GitHub for the repository an unrecorded issue names; the next pass reads it again",
				"issue", summary.Key, "repo", summary.ResolvedRepo, "error", err)
		}
		if _, recorded := w.repositories.lookup(summary.ResolvedRepo); recorded {
			if repo, err := ghrepo.Parse("the repository Dispatch resolves "+summary.Key+" to", summary.ResolvedRepo); err == nil {
				w.readAnswered(repo)
			}
		}
		w.noteUnread(summary.Key, summary.ResolvedRepo)
	}
	if len(left) != 0 && ctx.Err() == nil {
		w.log.Warn("workflow: the recovery's deadline ended before it read GitHub for the repositories these unrecorded issues name; the next pass reads them again",
			"issues", left, "repositories", slices.Sorted(maps.Keys(leftOn)), "deadline", w.callBounds().attempt.String())
	}
}

func (w *workflowRuntime) heldPastBound() bool {
	w.recoveringMu.Lock()
	defer w.recoveringMu.Unlock()
	if w.recoveryHeldSince.IsZero() {
		w.recoveryHeldSince = w.refresherClock().Now()
	}
	return w.refresherClock().Now().Sub(w.recoveryHeldSince) >= w.reads().holdBound
}

func (w *workflowRuntime) settleRecovery(names []string, waits map[string]map[string]releaseWait, marks map[string]uint64) (answered []string, told map[string]releaseWait, dropped []letGo) {
	told = map[string]releaseWait{}
	w.recoveringMu.Lock()
	for _, repo := range names {
		reason, unread := w.unread[repo]
		quiet := len(w.silenced[repo]) == 0 && w.unreadMarks[repo] == marks[repo]
		switch {
		case unread:
			if !quiet {
				continue
			}
			dropped = append(dropped, letGo{repo: repo, reason: reason, waits: w.releaseWaits[repo]})
			delete(w.unread, repo)
			delete(w.releaseWaits, repo)
			delete(w.unreadMarks, repo)
		case w.recovering[repo] && quiet:
			answered = append(answered, repo)
			maps.Copy(told, waits[repo])
			delete(w.unreadMarks, repo)
		}
	}
	w.recoveringMu.Unlock()
	if len(dropped) != 0 {
		w.log.Info("workflow: no issue is left for a preparation to read GitHub for on these repositories GitHub did not answer for, so the daemon stops reading them again",
			"repositories", letGoNames(dropped))
	}
	return answered, told, dropped
}

type letGo struct {
	repo   string
	reason string
	waits  map[string]releaseWait
}

func waitingLetGo(dropped []letGo) []letGo {
	var waiting []letGo
	for _, gone := range dropped {
		if len(gone.waits) != 0 {
			waiting = append(waiting, gone)
		}
	}
	return waiting
}

func letGoNames(dropped []letGo) []string {
	names := make([]string, 0, len(dropped))
	for _, gone := range dropped {
		names = append(names, gone.repo)
	}
	return names
}

func (w *workflowRuntime) putBackLetGo(dropped []letGo) {
	w.recoveringMu.Lock()
	defer w.recoveringMu.Unlock()
	for _, gone := range dropped {
		if w.unread == nil {
			w.unread = map[string]string{}
		}
		if _, marked := w.unread[gone.repo]; !marked {
			w.unread[gone.repo] = gone.reason
		}
		if len(gone.waits) == 0 {
			continue
		}
		if w.releaseWaits == nil {
			w.releaseWaits = map[string]map[string]releaseWait{}
		}
		if w.releaseWaits[gone.repo] == nil {
			w.releaseWaits[gone.repo] = map[string]releaseWait{}
		}
		maps.Copy(w.releaseWaits[gone.repo], gone.waits)
	}
}

func (w *workflowRuntime) putBackSilenced(taken map[string]map[string]bool) {
	w.recoveringMu.Lock()
	defer w.recoveringMu.Unlock()
	for repo, keys := range taken {
		if w.silenced == nil {
			w.silenced = map[string]map[string]bool{}
		}
		if w.silenced[repo] == nil {
			w.silenced[repo] = map[string]bool{}
		}
		maps.Copy(w.silenced[repo], keys)
	}
}

type releaseWait struct {
	tree, parent string
}

func (w *workflowRuntime) noteUnread(key, resolved string) {
	repo := strings.ToLower(resolved)
	w.recoveringMu.Lock()
	defer w.recoveringMu.Unlock()
	if w.silenced == nil {
		w.silenced = map[string]map[string]bool{}
	}
	if w.silenced[repo] == nil {
		w.silenced[repo] = map[string]bool{}
	}
	w.silenced[repo][key] = true
}

func (w *workflowRuntime) leaveUnread(repo ghrepo.Repository, reason string) {
	if previous, held := w.markUnread(repo, reason); held && previous != unreadAtBoot {
		return
	}
	w.log.Warn("workflow: GitHub did not answer for the repository an issue names, so the issue is left and the repository read again",
		"repo", repo.String(), "reason", reason)
}

func (w *workflowRuntime) leaveForRecovery(repo ghrepo.Repository) {
	if _, held := w.markUnread(repo, unreadAtBoot); held {
		return
	}
	w.log.Info("workflow: the boot's listing reads GitHub for no repository, so the issues on this one are left for the recovery after the boot to read it",
		"repo", repo.String())
}

const unreadAtBoot = "GitHub has not been read for it yet: the boot's listing reads GitHub for no repository, and the recovery after the boot reads it"

func (w *workflowRuntime) markUnread(repo ghrepo.Repository, reason string) (previous string, held bool) {
	key := strings.ToLower(repo.String())
	w.recoveringMu.Lock()
	previous, held = w.unread[key]
	recovering := w.recovering[key]
	if w.unread == nil {
		w.unread = map[string]string{}
	}
	w.unread[key] = reason
	w.markLocked(key)
	w.recoveringMu.Unlock()
	if !held && !recovering {
		wake(w.recoverWake)
	}
	return previous, held
}

func (w *workflowRuntime) markLocked(repo string) {
	if w.unreadMarks == nil {
		w.unreadMarks = map[string]uint64{}
	}
	w.unreadMarked++
	w.unreadMarks[repo] = w.unreadMarked
}

func (w *workflowRuntime) readAnswered(repo ghrepo.Repository) {
	key := strings.ToLower(repo.String())
	w.recoveringMu.Lock()
	_, waiting := w.unread[key]
	if waiting {
		delete(w.unread, key)
		if w.recovering == nil {
			w.recovering = map[string]bool{}
		}
		w.recovering[key] = true
		w.markLocked(key)
	}
	w.recoveringMu.Unlock()
	if waiting {
		wake(w.recoverWake)
	}
}

func (w *workflowRuntime) unreadReasons() []string {
	w.recoveringMu.Lock()
	defer w.recoveringMu.Unlock()
	reasons := make([]string, 0, len(w.unread))
	for repo, reason := range w.unread {
		reasons = append(reasons, repo+": "+reason)
	}
	slices.Sort(reasons)
	return reasons
}

func (w *workflowRuntime) awaitRecovery(repo, tree, child, parent string) bool {
	w.recoveringMu.Lock()
	defer w.recoveringMu.Unlock()
	if _, recorded := w.repositories.lookup(repo); recorded {
		return false
	}
	repo = strings.ToLower(repo)
	if _, unread := w.unread[repo]; !unread {
		return false
	}
	if w.releaseWaits == nil {
		w.releaseWaits = map[string]map[string]releaseWait{}
	}
	if w.releaseWaits[repo] == nil {
		w.releaseWaits[repo] = map[string]releaseWait{}
	}
	w.releaseWaits[repo][child] = releaseWait{tree: tree, parent: parent}
	return true
}

func (w *workflowRuntime) tellReleaseWaits(ctx context.Context, repos []string, waits map[string]releaseWait) error {
	why := fmt.Sprintf("GitHub answered for %s again, or GitHub's answer for another name answers for it, and the daemon recovered its issues from Dispatch's listing, but these children a release_children released while it was unread are still not recorded",
		strings.Join(repos, ", "))
	return w.tellWaitingArchitects(ctx, why, waits,
		func(child string, wait releaseWait, parentRecorded bool) string {
			if !parentRecorded {
				return fmt.Sprintf("%s (%s)", child, releaseParentFirst(child, wait))
			}
			return fmt.Sprintf("%s (its parent %s is recorded now: release %s again)", child, wait.parent, child)
		})
}

func (w *workflowRuntime) tellLetGoWaits(ctx context.Context, dropped []letGo, listing []dispatch.IssueSummary) error {
	var repos []string
	waits := map[string]releaseWait{}
	for _, gone := range dropped {
		if len(gone.waits) == 0 {
			continue
		}
		repos = append(repos, gone.repo)
		maps.Copy(waits, gone.waits)
	}
	if len(waits) == 0 {
		return nil
	}
	listed := make(map[string]string, len(listing))
	for _, summary := range listing {
		listed[summary.Key] = summary.Status
	}
	why := fmt.Sprintf("the daemon no longer waits for GitHub to answer for %s, because no todo issue labelled for Legion or under a parent of its own project names it now; these children a release_children released while it was unread were never recorded",
		strings.Join(repos, ", "))
	return w.tellWaitingArchitects(ctx, why, waits, func(child string, wait releaseWait, parentRecorded bool) string {
		status := listed[child]
		if status == "" {
			status = "no longer listed"
		}
		if !parentRecorded {
			return fmt.Sprintf("%s (%s in Dispatch now, and %s)", child, status, releaseParentFirst(child, wait))
		}
		return fmt.Sprintf("%s (%s in Dispatch now: release it again once it is todo)", child, status)
	})
}

func releaseParentFirst(child string, wait releaseWait) string {
	return fmt.Sprintf("its parent %s is not recorded: release %s first, then %s", wait.parent, wait.parent, child)
}

func (w *workflowRuntime) tellWaitingArchitects(ctx context.Context, why string, waits map[string]releaseWait,
	line func(child string, wait releaseWait, parentRecorded bool) string) error {
	type notice struct{ issue, reason string }
	var notices []notice
	byIssue := map[string][]string{}
	for _, child := range slices.Sorted(maps.Keys(waits)) {
		wait := waits[child]
		recorded, err := w.recordOf(ctx, child)
		if err != nil {
			return err
		}
		if recorded != nil {
			continue
		}
		parent, err := w.recordOf(ctx, wait.parent)
		if err != nil {
			return err
		}
		on := wait.tree
		if parent != nil && parent.Tree == wait.tree {
			on = parent.Key
		}
		byIssue[on] = append(byIssue[on], line(child, wait, parent != nil))
	}
	for _, issue := range slices.Sorted(maps.Keys(byIssue)) {
		notices = append(notices, notice{issue: issue, reason: why + ": " + strings.Join(byIssue[issue], "; ")})
	}
	if len(notices) == 0 {
		return nil
	}
	now := time.Now().UTC()
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, told := range notices {
			row, err := record.NewOutboxRow(told.issue, record.Notice{Kind: "child-release-stalled", Role: claim.RoleArchitect, Reason: told.reason}, now)
			if err != nil {
				return err
			}
			if err := w.records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("tell the architects of the children the recovery left unrecorded: %w", err)
	}
	return nil
}

func recoveredOn(repos map[string]bool, silenced map[string]string, listing []dispatch.IssueSummary) func(records map[string]*record.Issue, summary dispatch.IssueSummary) (string, bool) {
	byKey := make(map[string]dispatch.IssueSummary, len(listing))
	for _, summary := range listing {
		byKey[summary.Key] = summary
	}
	on := func(key, resolved string) (string, bool) {
		if repo, noted := silenced[key]; noted {
			return repo, true
		}
		repo := strings.ToLower(resolved)
		return repo, repos[repo]
	}
	return func(records map[string]*record.Issue, summary dispatch.IssueSummary) (string, bool) {
		if records[summary.Key] != nil {
			return "", false
		}
		if repo, in := on(summary.Key, summary.ResolvedRepo); in {
			return repo, true
		}
		seen := map[string]bool{summary.Key: true}
		for parent := intake.ParentKey(summary.Parent); parent != "" && !seen[parent]; {
			above, listed := byKey[parent]
			if !listed {
				return "", false
			}
			if repo, in := on(parent, above.ResolvedRepo); in {
				return repo, true
			}
			seen[parent] = true
			parent = intake.ParentKey(above.Parent)
		}
		return "", false
	}
}

func (w *workflowRuntime) repositoryUnread(resolved string) bool {
	if _, recorded := w.repositories.lookup(resolved); recorded {
		return false
	}
	w.recoveringMu.Lock()
	defer w.recoveringMu.Unlock()
	_, waiting := w.unread[strings.ToLower(resolved)]
	return waiting
}

func (w *workflowRuntime) heardAtBoot(ctx context.Context) ([]ghrepo.Repository, error) {
	var heard []ghrepo.Repository
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if heard, err = w.heardRepositories(ctx, tx); err != nil {
			return err
		}
		return w.refreshCacheRepositories(ctx, tx)
	})
	if err != nil {
		return nil, err
	}
	w.heardMu.Lock()
	defer w.heardMu.Unlock()
	w.heard.Store(&heard)
	return heard, nil
}

func (w *workflowRuntime) hearRecorded(ctx context.Context, recorded string) {
	if recorded == "" || !pg.CommitScoped(ctx) {
		return
	}
	repo, err := ghrepo.Parse("GitHub's spelling of the repository an issue was recorded on", recorded)
	if err != nil {
		w.log.Warn("workflow: a record names a repository GitHub intake cannot hear", "repo", recorded, "error", err)
		return
	}
	pg.OnCommit(ctx, func() {
		w.repositories.addLive(repo)
		w.cacheRepository(repo)
		w.hearOrPend(ctx, repo)
	})
}

func (w *workflowRuntime) hearOrPend(ctx context.Context, repo ghrepo.Repository) {
	if err := w.hearRepository(ctx, repo); err != nil {
		w.heardMu.Lock()
		w.heardMissed = append(w.heardMissed, repo)
		w.heardMu.Unlock()
		w.heardPending.Store(true)
		wake(w.heardWake)
		w.log.Warn("workflow: GitHub intake was not told of a repository the daemon works, so the refresher publishes the whole heard set again",
			"repo", repo.String(), "error", err)
	}
}

func (w *workflowRuntime) hearRepository(ctx context.Context, repo ghrepo.Repository) error {
	if heardNames(w.heard.Load(), repo) {
		return nil
	}
	w.heardMu.Lock()
	defer w.heardMu.Unlock()
	held := w.heard.Load()
	if heardNames(held, repo) {
		return nil
	}
	var current []ghrepo.Repository
	if held != nil {
		current = *held
	}
	heard := append(slices.Clip(current), repo)
	slices.SortFunc(heard, func(a, b ghrepo.Repository) int {
		return strings.Compare(strings.ToLower(a.String()), strings.ToLower(b.String()))
	})
	update, cancel := context.WithTimeout(context.WithoutCancel(ctx), w.callBounds().attempt)
	defer cancel()
	if err := w.updateSubscription(update, heard); err != nil {
		return err
	}
	w.heard.Store(&heard)
	w.log.Info("legion workflow hears a repository it works", "repo", repo.String(), "heard", repositoryNames(heard))
	return nil
}

func (w *workflowRuntime) updateSubscription(ctx context.Context, repositories []ghrepo.Repository) error {
	if w.setRepositories != nil {
		return w.setRepositories(ctx, repositories)
	}
	return w.consumers.SetRepositories(ctx, repositories)
}

func heardNames(held *[]ghrepo.Repository, repo ghrepo.Repository) bool {
	if held == nil {
		return false
	}
	return slices.ContainsFunc(*held, func(name ghrepo.Repository) bool {
		return strings.EqualFold(name.Owner(), repo.Owner()) && strings.EqualFold(name.Name(), repo.Name())
	})
}

func (w *workflowRuntime) cacheRepositories() []ghrepo.Repository {
	if cached := w.cacheRepos.Load(); cached != nil {
		return *cached
	}
	return nil
}

func (w *workflowRuntime) refreshCacheRepositories(ctx context.Context, tx pgx.Tx) error {
	issues, err := w.records.LiveIssues(ctx, tx, w.dispatchProject)
	if err != nil {
		return fmt.Errorf("read the repositories the project's live records name for the repository caches: %w", err)
	}
	live, err := repositoriesOf(issues)
	if err != nil {
		return err
	}
	w.cacheReposMu.Lock()
	w.storeCacheRepositories(live)
	w.cacheReposMu.Unlock()
	w.repositories.setLive(live)
	return nil
}

func repositoriesOf(issues []record.Issue) (map[string]ghrepo.Repository, error) {
	live := map[string]ghrepo.Repository{}
	for _, issue := range issues {
		if issue.GitHubRepo == "" {
			continue
		}
		if _, held := live[strings.ToLower(issue.GitHubRepo)]; held {
			continue
		}
		repo, err := ghrepo.Parse("GitHub's spelling of the repository of "+issue.Key, issue.GitHubRepo)
		if err != nil {
			return nil, err
		}
		live[strings.ToLower(repo.String())] = repo
	}
	return live, nil
}

func (w *workflowRuntime) cacheRepository(repo ghrepo.Repository) {
	if heardNames(w.cacheRepos.Load(), repo) {
		return
	}
	w.cacheReposMu.Lock()
	defer w.cacheReposMu.Unlock()
	cached := map[string]ghrepo.Repository{}
	for _, held := range w.cacheRepositories() {
		cached[strings.ToLower(held.String())] = held
	}
	if _, held := cached[strings.ToLower(repo.String())]; held {
		return
	}
	cached[strings.ToLower(repo.String())] = repo
	w.storeCacheRepositories(cached)
}

func (w *workflowRuntime) storeCacheRepositories(cached map[string]ghrepo.Repository) {
	repos := sortedRepositories(cached)
	w.cacheRepos.Store(&repos)
}

func sortedRepositories(named map[string]ghrepo.Repository) []ghrepo.Repository {
	repos := make([]ghrepo.Repository, 0, len(named))
	for _, key := range slices.Sorted(maps.Keys(named)) {
		repos = append(repos, named[key])
	}
	return repos
}

func (w *workflowRuntime) heardRepositories(ctx context.Context, tx pgx.Tx) ([]ghrepo.Repository, error) {
	issues, err := w.records.Issues(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("read the repositories the project's records name: %w", err)
	}
	heard, err := repositoriesOf(issues)
	if err != nil {
		return nil, err
	}
	linked, err := w.linkRepositories(ctx, tx)
	if err != nil {
		return nil, err
	}
	open, err := w.openPullRequestRepositories(ctx, tx)
	if err != nil {
		return nil, err
	}
	for name, repo := range open {
		if held, seen := linked[name]; !seen || held.String() == strings.ToLower(held.String()) {
			linked[name] = repo
		}
	}
	for name, repo := range linked {
		if _, held := heard[name]; !held {
			heard[name] = repo
		}
	}
	for _, pair := range w.repositories.renames.Pairs() {
		from, to := strings.ToLower(pair.From.String()), strings.ToLower(pair.To.String())
		_, heardFrom := heard[from]
		_, heardTo := heard[to]
		if heardFrom && !heardTo {
			heard[to] = pair.To
		}
		if heardTo && !heardFrom {
			heard[from] = pair.From
		}
	}
	return sortedRepositories(heard), nil
}

func (w *workflowRuntime) openPullRequestRepositories(ctx context.Context, tx pgx.Tx) (map[string]ghrepo.Repository, error) {
	repos, err := w.records.OpenPullRequestRepositories(ctx, tx, w.dispatchProject)
	if err != nil {
		return nil, fmt.Errorf("read the repositories the project's open pull requests name: %w", err)
	}
	named := map[string]ghrepo.Repository{}
	for _, name := range repos {
		repo, err := ghrepo.Parse("the repository of an open pull request", name)
		if err != nil {
			w.log.Warn("workflow: an open pull request names a repository GitHub intake cannot hear", "repo", name, "error", err)
			continue
		}
		key := strings.ToLower(repo.String())
		if held, seen := named[key]; !seen || held.String() == key {
			named[key] = repo
		}
	}
	return named, nil
}

func (w *workflowRuntime) issueLaunchRepository(ctx context.Context, key string) (launchRepository, error) {
	return w.repositoryOf(ctx, key, true)
}

func (w *workflowRuntime) issueRepository(ctx context.Context, key string) (ghrepo.Repository, string, error) {
	read, err := w.repositoryOf(ctx, key, false)
	if err != nil {
		return ghrepo.Repository{}, "", err
	}
	return read.Repo, read.DefaultBranch, nil
}

func (w *workflowRuntime) repositoryOf(ctx context.Context, key string, launch bool) (launchRepository, error) {
	issue, left, err := w.recordWithLeftPullRequests(ctx, key, launch)
	if err != nil {
		return launchRepository{}, err
	}
	if issue == nil {
		repo, branch, err := w.unrecordedRepository(ctx, key)
		return launchRepository{Repo: repo, DefaultBranch: branch}, err
	}
	repo, err := issue.Repository()
	if err != nil {
		return launchRepository{}, err
	}
	read := launchRepository{Repo: repo, DefaultBranch: issue.DefaultBranch}
	if !launch {
		return read, nil
	}
	if !heardNames(w.cacheRepos.Load(), repo) {
		if _, err := w.prepareLive(ctx, repo, w.onceRecordedBranches(ctx)); err != nil && ctx.Err() == nil {
			w.log.Warn("workflow: a launch's preparation of its record's repository did not answer, so the launch works the record's repository on what the record holds",
				"issue", key, "repo", repo.String(), "reason", err)
		}
		w.workLaunched(ctx, repo)
	}
	if issue.RepoCorrection != nil {
		read.Corrected = &RepositoryCorrection{RepositoryCorrection: *issue.RepoCorrection}
		for _, pull := range left {
			if !w.repositories.same(pull.Repo, issue.Repo) {
				read.Corrected.PullRequests = append(read.Corrected.PullRequests, LeftPullRequest{Repo: pull.Repo, Number: pull.Number})
			}
		}
	}
	return read, nil
}

func (w *workflowRuntime) recordWithLeftPullRequests(ctx context.Context, key string, withLeft bool) (*record.Issue, []record.PullRequest, error) {
	var issue *record.Issue
	var left []record.PullRequest
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = w.records.Issue(ctx, tx, key); err != nil || issue == nil {
			return err
		}
		if !withLeft || issue.RepoCorrection == nil {
			return nil
		}
		left, err = w.records.LeftPullRequests(ctx, tx, key)
		return err
	}); err != nil {
		return nil, nil, fmt.Errorf("read the record of %s: %w", key, err)
	}
	return issue, left, nil
}

func (w *workflowRuntime) unrecordedRepository(ctx context.Context, key string) (ghrepo.Repository, string, error) {
	if kept, held := w.keptRepository(key); held {
		w.workLaunched(ctx, kept.Name)
		return kept.Name, kept.DefaultBranch, nil
	}
	issue, err := w.dispatch.IssueRow(ctx, key)
	if err != nil {
		return ghrepo.Repository{}, "", fmt.Errorf("read the repository of %s from Dispatch: %w", key, err)
	}
	if issue.ResolvedRepo == "" {
		return ghrepo.Repository{}, "", fmt.Errorf("%s names no repository: set the repository of %s, or the default repository of project %s, in Dispatch", key, key, cmp.Or(issue.Project, w.dispatchProject))
	}
	repo, err := ghrepo.Parse("the repository Dispatch resolves "+key+" to", issue.ResolvedRepo)
	if err != nil {
		return ghrepo.Repository{}, "", err
	}
	read, err := w.prepareLive(ctx, repo, w.onceRecordedBranches(ctx))
	if err != nil {
		return ghrepo.Repository{}, "", fmt.Errorf("prepare %s, the repository Dispatch resolves %s to: %w", repo, key, err)
	}
	w.workLaunched(ctx, read.Name)
	w.launchedMu.Lock()
	defer w.launchedMu.Unlock()
	if w.launched == nil {
		w.launched = map[string]ghbranch.Repository{}
	}
	w.launched[strings.ToLower(key)] = read
	return read.Name, read.DefaultBranch, nil
}

func (w *workflowRuntime) keptRepository(key string) (ghbranch.Repository, bool) {
	w.launchedMu.Lock()
	defer w.launchedMu.Unlock()
	kept, held := w.launched[strings.ToLower(key)]
	if !held {
		return ghbranch.Repository{}, false
	}
	if w.workspaceHeld != nil && w.workspaceHeld(key, kept.Name) {
		return kept, true
	}
	delete(w.launched, strings.ToLower(key))
	return ghbranch.Repository{}, false
}

func (w *workflowRuntime) dropLaunchedRepository(issue string) {
	w.launchedMu.Lock()
	defer w.launchedMu.Unlock()
	delete(w.launched, strings.ToLower(issue))
}

func (w *workflowRuntime) workLaunched(ctx context.Context, repo ghrepo.Repository) {
	w.cacheRepository(repo)
	w.hearOrPend(ctx, repo)
}

func (w *workflowRuntime) recordOf(ctx context.Context, key string) (*record.Issue, error) {
	var issue *record.Issue
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = w.records.Issue(ctx, tx, key)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the record of %s: %w", key, err)
	}
	return issue, nil
}

func (w *workflowRuntime) prepareRepository(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error) {
	return w.prepareIssue(ctx, issue, true)
}

func (w *workflowRuntime) prepareObserved(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error) {
	return w.prepareIssue(ctx, issue, false)
}

func (w *workflowRuntime) prepareIssue(ctx context.Context, issue intake.DispatchIssue, observe bool) (intake.DispatchIssue, error) {
	ctx = githubrate.WithCaller(ctx, callerIntakePrepare)
	var recorded *record.Issue
	var pending *intake.OwnWritePending
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if recorded, err = w.records.Issue(ctx, tx, issue.Key); err != nil {
			return err
		}
		pending, err = intake.PendingOwnWrite(ctx, tx, w.pool.InFlight(), issue)
		return err
	}); err != nil {
		return issue, fmt.Errorf("read the record of %s: %w", issue.Key, err)
	}
	if pending != nil {
		if err := w.catchUpOwnWrites(ctx, issue.Key, pending, func(ctx context.Context, tx pgx.Tx) (*intake.OwnWritePending, error) {
			return intake.PendingOwnWrite(ctx, tx, w.pool.InFlight(), issue)
		}); err != nil {
			return issue, err
		}
		var err error
		if recorded, err = w.recordOf(ctx, issue.Key); err != nil {
			return issue, err
		}
	}
	return w.prepareIssueOn(ctx, issue, recorded, observe)
}

func (w *workflowRuntime) prepareIssueOn(ctx context.Context, issue intake.DispatchIssue, recorded *record.Issue, observe bool) (intake.DispatchIssue, error) {
	var err error
	if recorded != nil {
		prepared, owesFollow := w.prepareRecorded(ctx, issue, recorded, false, nil)
		if owesFollow {
			w.requestFollowOf(issue.Key)
		}
		return w.withAncestry(ctx, prepared, recorded, observe)
	}
	if !issue.AdmissionBound() {
		if issue.LabelledTriageRoot() {
			if issue.LabelSetter, err = w.labelSetter(ctx, issue.Key); err != nil {
				return issue, err
			}
		}
		prepared, err := w.prepareUnrecorded(ctx, issue, false)
		if err != nil {
			return prepared, err
		}
		return w.withAncestry(ctx, prepared, nil, observe)
	}
	delivered := issue.Seq
	if observe {
		now, err := w.dispatch.IssueRow(ctx, issue.Key)
		if err != nil {
			return issue, fmt.Errorf("read %s from Dispatch before applying its admission event %d: %w", issue.Key, delivered, err)
		}
		event := issue
		issue = intake.ObservedIssue(now)
		if issue.CreatedAt.IsZero() {
			issue.CreatedAt = event.CreatedAt
		}
		issue.Seq, issue.Delivered = max(delivered, issue.Seq), &event
		if issue.LabelledTriageRoot() {
			if issue.LabelSetter, err = w.labelSetter(ctx, issue.Key); err != nil {
				return issue, err
			}
		}
	}
	prepared, err := w.prepareUnrecorded(ctx, issue, false)
	if err != nil {
		return prepared, err
	}
	return w.withAncestry(ctx, prepared, nil, observe)
}

func (w *workflowRuntime) labelSetter(ctx context.Context, key string) (string, error) {
	events, err := w.dispatch.EventsAfter(ctx, key, 0)
	if err != nil {
		return "", fmt.Errorf("read the event log of %s from Dispatch for who set its label: %w", key, err)
	}
	setter, err := intake.LabelSetter(events)
	if err != nil {
		return "", fmt.Errorf("read who set the label of %s from its event log: %w", key, err)
	}
	return setter, nil
}

func (w *workflowRuntime) prepareArtifact(ctx context.Context, fact intake.DispatchArtifact) (intake.DispatchArtifact, error) {
	if !fact.PersonApproval() {
		return fact, nil
	}
	project, _, _ := strings.Cut(fact.Key, "-")
	parked, err := w.dispatch.ParkedLabelled(ctx, project)
	if err != nil {
		return fact, fmt.Errorf("read the parked labelled issues of %s from Dispatch before applying a person's approval of document %s of %s: %w",
			project, fact.ArtifactID, fact.Key, err)
	}
	if listed := slices.IndexFunc(parked, func(issue dispatch.IssueSummary) bool { return issue.Key == fact.Key }); listed >= 0 {
		issue := parked[listed].Issue()
		fact.Issue = &issue
	}
	if !fact.NeedsEventLog() {
		return fact, nil
	}
	events, err := w.dispatch.EventsAfter(ctx, fact.Key, 0)
	if err != nil {
		return fact, fmt.Errorf("read the event log of %s from Dispatch for a change of its status after the approval at %d: %w", fact.Key, fact.Mark.Seq, err)
	}
	if fact, err = fact.WithStatusChange(events); err != nil {
		return fact, fmt.Errorf("read a change of the status of %s after the approval at %d from its event log: %w", fact.Key, fact.Mark.Seq, err)
	}
	return fact, nil
}

func (w *workflowRuntime) prepareListed(ctx context.Context, records map[string]*record.Issue, walk ancestry, issue intake.DispatchIssue, boot bool) (intake.DispatchIssue, error) {
	recorded := records[issue.Key]
	if recorded != nil {
		var owesFollow bool
		if issue, owesFollow = w.prepareRecorded(ctx, issue, recorded, boot, nil); owesFollow {
			w.requestFollowOf(issue.Key)
		}
	} else {
		prepared, err := w.prepareUnrecorded(ctx, issue, boot)
		if err != nil {
			return prepared, err
		}
		issue = prepared
	}
	if !issue.QueuesUnderParent(recorded) {
		return issue, nil
	}
	chain, err := w.chainOf(ctx, walk, issue.Key, issue.Parent)
	issue.Ancestry = chain
	return issue, err
}

func (w *workflowRuntime) prepareRecorded(ctx context.Context, issue intake.DispatchIssue, recorded *record.Issue, boot bool,
	reads followReads) (prepared intake.DispatchIssue, owesFollow bool) {
	issue.PreparedAgainst = recorded.Repo
	if issue.ResolvedRepoMissing {
		issue.ResolvedRepo, issue.ResolvedRepoMissing = recorded.Repo, false
	}
	if !w.correctionMoves(issue.ResolvedRepo, recorded) {
		return issue, false
	}
	if boot {
		w.requestFollow()
		return issue, false
	}
	issue, answer := w.readCorrection(ctx, issue, reads)
	return issue, answer.unanswered()
}

func (w *workflowRuntime) correctionMoves(resolved string, recorded *record.Issue) bool {
	return w.repositories.left(recorded.Repo, resolved)
}

type followReads map[string]correctionRead

type correctionRead struct {
	read    *ghbranch.Repository
	refusal string
	kind    intake.RepositoryRefusalKind
}

func (a correctionRead) unanswered() bool {
	return a.read == nil && a.refusal == ""
}

func (w *workflowRuntime) readCorrection(ctx context.Context, issue intake.DispatchIssue, reads followReads) (intake.DispatchIssue, correctionRead) {
	key := strings.ToLower(issue.ResolvedRepo)
	answer, taken := reads[key]
	if !taken {
		answer = w.correctionReads(ctx, issue.Key, issue.ResolvedRepo)
		if reads != nil && answer.kind != intake.RefusedName {
			reads[key] = answer
		}
	}
	issue.RepositoryRead, issue.RepositoryRefusal, issue.RepositoryRefusalKind = answer.read, answer.refusal, answer.kind
	return issue, answer
}

func (w *workflowRuntime) correctionReads(ctx context.Context, key, resolved string) correctionRead {
	repo, err := ghrepo.Parse("the repository Dispatch resolves "+key+" to", resolved)
	if err != nil {
		return correctionRead{refusal: storetext.FarSideError(err.Error()), kind: intake.RefusedName}
	}
	if w.installs == nil {
		return correctionRead{}
	}
	answer, err := w.prepareName(ctx, repo, repo, nil, true)
	if err != nil {
		return correctionRead{}
	}
	refusal := answer.refusal()
	if partner, paired := w.repositories.renames.Partner(repo.String()); paired && len(answer.missing) == len(appauth.Roles) {
		moved, err := w.prepareName(ctx, partner, partner, nil, true)
		if err != nil {
			return correctionRead{}
		}
		if len(moved.missing) != 0 {
			refusal += "; " + moved.refusal()
		} else {
			refusal = moved.refusal()
		}
		answer = moved
	}
	switch {
	case len(answer.missing) != 0:
		w.readAnswered(repo)
		return correctionRead{refusal: refusal, kind: intake.RefusedByGitHub}
	case refusal != "":
		if ctx.Err() == nil {
			w.leaveUnread(repo, refusal+"; Legion reads it again")
		}
		return correctionRead{}
	}
	w.repositories.recordRepository(repo.String(), answer.read)
	if answer.under != repo {
		w.repositories.recordRepository(answer.under.String(), answer.read)
	}
	w.readAnswered(repo)
	read := answer.read
	return correctionRead{read: &read}
}

func (w *workflowRuntime) prepareHandover(ctx context.Context, handover intake.Handover) (intake.Handover, error) {
	if handover.ResolvedRepo == "" {
		return handover, nil
	}
	recorded, err := w.recordOf(ctx, handover.Issue)
	if err != nil || recorded == nil {
		return handover, err
	}
	handover.PreparedAgainst = recorded.Repo
	if !w.correctionMoves(handover.ResolvedRepo, recorded) || recorded.Outdates(record.ReadSeq, handover.Seq) {
		return handover, nil
	}
	answer := w.correctionReads(ctx, handover.Issue, handover.ResolvedRepo)
	if answer.unanswered() {
		w.requestFollowOf(handover.Issue)
	}
	handover.RepositoryRead, handover.RepositoryRefusal, handover.RepositoryRefusalKind = answer.read, answer.refusal, answer.kind
	return handover, nil
}

func (w *workflowRuntime) requestFollow() {
	w.followMu.Lock()
	w.followEvery = true
	w.followRequested.Add(1)
	w.flowReasonVersion.Add(1)
	w.followMu.Unlock()
	wake(w.followWake)
}

func (w *workflowRuntime) requestFollowOf(key string) {
	w.followMu.Lock()
	owed := w.followEvery || w.followOwed[key]
	if w.followOwed == nil {
		w.followOwed = map[string]bool{}
	}
	w.followOwed[key] = true
	w.followRequested.Add(1)
	w.flowReasonVersion.Add(1)
	w.followMu.Unlock()
	if !owed {
		wake(w.followWake)
	}
}

func (w *workflowRuntime) followRecorded(ctx context.Context) {
	w.followMu.Lock()
	follows, every, owed := w.followRequested.Load(), w.followEvery, w.followOwed
	if follows <= w.followApplied.Load() {
		w.followMu.Unlock()
		return
	}
	w.followEvery, w.followOwed = false, nil
	w.followReadingEvery, w.followReading = every, owed
	w.followMu.Unlock()
	defer func() {
		w.followMu.Lock()
		w.followReadingEvery, w.followReading = false, nil
		w.flowReasonVersion.Add(1)
		w.followMu.Unlock()
	}()
	only := owed
	if every {
		only = nil
	}
	left, err := w.followListing(ctx, only)
	if err != nil {
		w.oweFollows(every, owed)
		if ctx.Err() == nil {
			w.log.Warn("workflow: the recorded issues did not follow Dispatch's resolution of them; reading Dispatch's listing again",
				"error", err, "retryIn", w.reads().retry.Initial.String())
		}
		return
	}
	if len(left) > 0 {
		w.oweFollows(false, left)
		w.log.Warn("workflow: the follow of Dispatch's resolution left recorded issues unread, its bound having cut it short or GitHub "+
			"not having answered for the repository they move onto; it wrote what it read, and its next pass reads them again",
			"left", len(left), "bound", w.callBounds().attempt.String())
		return
	}
	w.followApplied.Store(follows)
}

func (w *workflowRuntime) oweFollows(every bool, keys map[string]bool) {
	w.followMu.Lock()
	defer w.followMu.Unlock()
	w.followEvery = w.followEvery || every
	w.flowReasonVersion.Add(1)
	if len(keys) == 0 {
		return
	}
	if w.followOwed == nil {
		w.followOwed = make(map[string]bool, len(keys))
	}
	maps.Copy(w.followOwed, keys)
}

func (w *workflowRuntime) followReasons() []string {
	if w.followRequested.Load() <= w.followApplied.Load() {
		return nil
	}
	return []string{"the recorded issues are to follow Dispatch's resolution of them, from its listing"}
}

func (w *workflowRuntime) followListing(ctx context.Context, only map[string]bool) (left map[string]bool, err error) {
	reading, cancelReads := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancelReads()
	var issues []record.Issue
	if err := store.TransactWith(reading, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issues, err = w.records.Issues(ctx, tx)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the records for the follow of Dispatch's resolution: %w", err)
	}
	if len(issues) == 0 {
		return nil, nil
	}
	listed, err := w.dispatch.ListIssues(reading, w.dispatchProject, nil)
	if err != nil {
		return nil, fmt.Errorf("list Dispatch issues for the follow of Dispatch's resolution: %w", err)
	}
	records := recordsByKey(issues)
	reads := followReads{}
	size := len(records)
	if only != nil {
		size = len(only)
	}
	follow := make([]intake.DispatchIssue, 0, size)
	cut := false
	for _, summary := range listed {
		recorded := records[summary.Key]
		if recorded == nil || only != nil && !only[summary.Key] {
			continue
		}
		if !cut {
			prepared, owesFollow := w.prepareRecorded(reading, intake.ListedIssue(summary), recorded, false, reads)
			cut = reading.Err() != nil
			if !cut && !owesFollow {
				follow = append(follow, prepared)
				continue
			}
		}
		if left == nil {
			left = map[string]bool{}
		}
		left[summary.Key] = true
	}
	if len(follow) == 0 {
		return left, nil
	}
	writing, cancelWrite := context.WithTimeout(ctx, w.callBounds().attempt)
	defer cancelWrite()
	if err := store.TransactScoped(writing, w.pool, "follow Dispatch's resolution", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		current, err := w.records.Issues(ctx, tx)
		if err != nil {
			return fmt.Errorf("read the records for the follow of Dispatch's resolution: %w", err)
		}
		held := recordsByKey(current)
		for _, issue := range follow {
			stored := held[issue.Key]
			if stored == nil || stored.Outdates(record.ReadSeq, issue.Seq) {
				continue
			}
			if err := w.engine.ApplyRepositoryChange(ctx, tx, *stored, issue); err != nil {
				return fmt.Errorf("have %s follow the repository Dispatch resolves it to: %w", issue.Key, err)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return left, nil
}

func recordsByKey(issues []record.Issue) map[string]*record.Issue {
	records := make(map[string]*record.Issue, len(issues))
	for i := range issues {
		records[issues[i].Key] = &issues[i]
	}
	return records
}

func (w *workflowRuntime) listingAncestry(ctx context.Context, listed []dispatch.IssueSummary) (map[string]*record.Issue, ancestry, error) {
	var issues []record.Issue
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issues, err = w.records.Issues(ctx, tx)
		return err
	}); err != nil {
		return nil, nil, fmt.Errorf("read the records for the boot listing: %w", err)
	}
	records := recordsByKey(issues)
	walk := make(ancestry, len(listed))
	for _, summary := range listed {
		walk[summary.Key] = intake.ParentKey(summary.Parent)
	}
	return records, walk, nil
}

func (w *workflowRuntime) withAncestry(ctx context.Context, issue intake.DispatchIssue, recorded *record.Issue, reread bool) (intake.DispatchIssue, error) {
	walk := ancestry{}
	if issue.QueuesUnderParent(recorded) {
		chain, err := w.chainOf(ctx, walk, issue.Key, issue.Parent)
		if err != nil {
			return issue, err
		}
		issue.Ancestry = chain
	}
	if !reread || recorded != nil && (storetext.Text(issue.Parent) == intake.ParentKey(recorded.Parent) || recorded.Outdates(record.EventSeq, issue.Seq)) {
		return issue, nil
	}
	var roots []record.Issue
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		roots, err = w.records.QueuedRootsUnder(ctx, tx, issue.Key)
		return err
	}); err != nil {
		return issue, fmt.Errorf("read the queued roots whose chain holds %s: %w", issue.Key, err)
	}
	if len(roots) != 0 && recorded != nil {
		walk[issue.Key] = issue.Parent
	}
	for i := range roots {
		root := &roots[i]
		chain, err := w.chainOf(ctx, walk, root.Key, intake.ParentKey(root.Parent))
		if err != nil {
			w.log.Warn("workflow: a queued root's Dispatch chain was not read again, so its record keeps the one it has",
				"root", root.Key, "event", issue.Key, "ancestry", root.Ancestry, "error", err)
			continue
		}
		if slices.Equal(storetext.Strings(chain), root.Ancestry) {
			continue
		}
		if issue.Reread == nil {
			issue.Reread = map[string][]string{}
		}
		issue.Reread[root.Key] = chain
	}
	return issue, nil
}

type ancestry map[string]string

func (w *workflowRuntime) chainOf(ctx context.Context, walk ancestry, key, parent string) ([]string, error) {
	project := claim.ProjectOfKey(key)
	var chain []string
	for ancestor := parent; ancestor != "" && ancestor != key && !slices.Contains(chain, ancestor); {
		if !claim.KeyOfProject(project, ancestor) {
			break
		}
		chain = append(chain, ancestor)
		next, ok := walk[ancestor]
		if !ok {
			shown, err := w.dispatch.IssueRow(ctx, ancestor)
			if err != nil {
				return nil, fmt.Errorf("read %s from Dispatch, an ancestor of %s: %w", ancestor, key, err)
			}
			next = intake.ParentKey(shown.Parent)
			walk[ancestor] = next
		}
		ancestor = next
	}
	return chain, nil
}

func (w *workflowRuntime) prepareUnrecorded(ctx context.Context, issue intake.DispatchIssue, boot bool) (intake.DispatchIssue, error) {
	if issue.ResolvedRepoMissing {
		shown, err := w.dispatch.IssueRow(ctx, issue.Key)
		if err != nil {
			return issue, fmt.Errorf("read the repository Dispatch resolves for %s, which its event %d predates: %w", issue.Key, issue.Seq, err)
		}
		issue.ResolvedRepo, issue.ResolvedRepoMissing = shown.ResolvedRepo, false
	}
	if issue.StartedRoot() {
		var err error
		if issue, err = w.statusMover(ctx, issue); err != nil {
			return issue, err
		}
	}
	if !issue.AdmissionBound() || issue.ResolvedRepo == "" {
		return issue, nil
	}
	read, recorded := w.repositories.lookup(issue.ResolvedRepo)
	if !recorded {
		return w.prepareRead(ctx, issue, boot)
	}
	if boot {
		return issue, nil
	}
	attempt, cancel := context.WithTimeout(ctx, w.reads().attempt)
	refreshed, err := w.defaultBranches.Named(attempt, read.Name)
	cancel()
	if err != nil {
		if _, _, limited := defaultBranchLimit(err); !limited && ctx.Err() == nil {
			w.log.Warn("workflow: the default branch of a repository an issue is recorded on was not read again, so the issue is recorded at the branch last read",
				"issue", issue.Key, "repo", read.Name.String(), "defaultBranch", read.DefaultBranch, "error", err)
		}
		return issue, nil
	}
	w.repositories.recordRepository(issue.ResolvedRepo, refreshed)
	return issue, nil
}

func (w *workflowRuntime) statusMover(ctx context.Context, issue intake.DispatchIssue) (intake.DispatchIssue, error) {
	events, err := w.dispatch.EventsAfter(ctx, issue.Key, 0)
	if err != nil {
		return issue, fmt.Errorf("read the event log of %s from Dispatch for who started it: %w", issue.Key, err)
	}
	change, err := intake.NewestStatusChange(events, issue.Seq)
	if err != nil {
		return issue, fmt.Errorf("read who started %s from its Dispatch event log: %w", issue.Key, err)
	}
	if change == nil {
		if len(events) == 0 {
			return issue, nil
		}
		created, err := intake.StatusChangeOf(events[0])
		if err != nil {
			return issue, fmt.Errorf("read who created %s from its Dispatch event log: %w", issue.Key, err)
		}
		change = &created
	}
	issue.StatusMoveSeq, issue.PersonActor, issue.ActorSession = change.Seq, change.Person(), ""
	if change.Actor.Kind == "session" && !change.DaemonActor {
		issue.ActorSession = change.Actor.ID
	}
	return issue, nil
}

func (w *workflowRuntime) prepareRead(ctx context.Context, issue intake.DispatchIssue, boot bool) (intake.DispatchIssue, error) {
	repo, err := ghrepo.Parse("the repository Dispatch resolves "+issue.Key+" to", issue.ResolvedRepo)
	if err != nil {
		issue.RepositoryRefusal, issue.RepositoryRefusalKind = storetext.FarSideError(err.Error()), intake.RefusedName
		return issue, nil
	}
	if boot {
		w.leaveForRecovery(repo)
		return issue, nil
	}
	answer, err := w.prepareName(ctx, repo, repo, nil, false)
	if err != nil {
		return issue, err
	}
	refusal := answer.refusal()
	if partner, paired := w.repositories.renames.Partner(repo.String()); paired && len(answer.missing) == len(appauth.Roles) {
		moved, err := w.prepareName(ctx, partner, partner, nil, false)
		if err != nil {
			return issue, err
		}
		if len(moved.missing) != 0 {
			refusal += "; " + moved.refusal()
		} else {
			refusal = moved.refusal()
		}
		answer = moved
	}
	switch {
	case len(answer.missing) != 0:
		w.readAnswered(repo)
		issue.RepositoryRefusal, issue.RepositoryRefusalKind = refusal, intake.RefusedByGitHub
		return issue, nil
	case answer.limited != nil:
		wait := answer.limited.wait
		return issue, &intake.RetryLater{After: wait, Err: fmt.Errorf("prepare %s on %s: GitHub's rate limit, retry in %s: %w", issue.Key, answer.under, wait, answer.limited.err)}
	case refusal != "":
		w.leaveUnread(repo, refusal+"; Legion reads it again")
		return issue, nil
	}
	w.repositories.recordRepository(repo.String(), answer.read)
	if answer.under != repo {
		w.repositories.recordRepository(answer.under.String(), answer.read)
	}
	w.readAnswered(repo)
	return issue, nil
}

func (w *workflowRuntime) ResolveRepository(resolved string) (workflow.Resolution, error) {
	read, recorded := w.repositories.lookup(resolved)
	if !recorded {
		return workflow.Resolution{Refusal: fmt.Sprintf("GitHub has not been read for %s yet", resolved), Unread: true}, nil
	}
	return workflow.Resolution{Repo: read.Name.String(), DefaultBranch: read.DefaultBranch, GitHubRepo: read.Name.String()}, nil
}

func repositoryNames(repos []ghrepo.Repository) []string {
	names := make([]string, 0, len(repos))
	for _, repo := range repos {
		names = append(names, repo.String())
	}
	return names
}
