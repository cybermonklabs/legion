package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const zetaImplement = "implement zeta/tools"

func parkingRuntime(t *testing.T, installs *installations, clock *clocktest.Fake) *workflowRuntime {
	t.Helper()
	github := newNamedGitHub(t, map[string]string{"zeta/tools": "zeta/tools@main", "zeta/gizmos": "zeta/gizmos@main", "acme/widgets": "acme/widgets@main"})
	reads := productionRepositoryReads()
	return &workflowRuntime{dispatch: &repositoryDispatch{}, installs: installs, repositories: newRepositories("LEGION", ghrepo.Renames{}),
		log: quietLogger(), readBounds: &reads, refreshClock: clock,
		defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, defaultBranchTTL, clock.Now)}
}

func readRepo(w *workflowRuntime, repo string) func(ctx context.Context) {
	name := ghrepo.MustParse(repo)
	return func(ctx context.Context) { _, _ = w.prepareLive(ctx, name, w.onceRecordedBranches(ctx)) }
}

func TestAFailedReadParksPastItsRereadsAndIsTriedOnceEachRetryThenForNewWorkBeforeItsBackstop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := clocktest.New(refresherEpoch)
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	w := parkingRuntime(t, installs, clock)
	bounds := w.reads()
	read := readRepo(w, "zeta/tools")
	reads := func() int { return installs.reads(zetaImplement) }
	expect := func(want int, what string) {
		t.Helper()
		if got := reads(); got != want {
			t.Fatalf("%s: %d reads of the implement App's installation on zeta/tools, want %d", what, got, want)
		}
	}

	for range bounds.rereads + 1 {
		read(ctx)
		clock.Advance(time.Minute)
	}
	expect(bounds.rereads+1, "the first read and the ladder's re-reads")
	parkedAt := clock.Now().Add(-time.Minute)
	for range 10 {
		read(ctx)
	}
	expect(bounds.rereads+1, "ten more reads of the timers once parked")

	clock.Set(parkedAt.Add(bounds.parkedRetry - time.Second))
	read(ctx)
	expect(bounds.rereads+1, "a read a second before the parked retry")
	clock.Set(parkedAt.Add(bounds.parkedRetry))
	read(ctx)
	read(ctx)
	expect(bounds.rereads+2, "two reads at the parked retry")
	for range bounds.parkedTries - 1 {
		clock.Advance(bounds.parkedRetry)
		read(ctx)
		read(ctx)
	}
	expect(bounds.rereads+1+bounds.parkedTries, "two reads at each parked retry")
	clock.Advance(5 * bounds.parkedRetry)
	read(ctx)
	expect(bounds.rereads+1+bounds.parkedTries, "a read of the timers past the parked tries")

	read(forNewWork(ctx))
	read(forNewWork(ctx))
	read(ctx)
	expect(bounds.rereads+3+bounds.parkedTries, "two reads for new work and one of the timers past the parked tries: each read for new work goes out")
	clock.Advance(5 * bounds.parkedRetry)
	read(ctx)
	expect(bounds.rereads+3+bounds.parkedTries, "a read of the timers with no new work, five parked retries later")
	installs.setFailing(nil, zetaImplement)
	read(forNewWork(ctx))
	expect(bounds.rereads+4+bounds.parkedTries, "a read for new work once GitHub answers")
	if entry := w.repositories.entryOf("zeta/tools"); entry.readError != "" || !entry.served() || !recordsOn(w, "zeta/tools") {
		t.Fatalf("zeta/tools = %+v once GitHub answered the read for new work, want it served and recorded on", entry)
	}
	read(ctx)
	expect(bounds.rereads+5+bounds.parkedTries, "a read of the timers once GitHub answered")
}

func TestEachReadForNewWorkOfAParkedRepositoryGoesOutWithinItsTries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := clocktest.New(refresherEpoch)
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	w := parkingRuntime(t, installs, clock)
	read := readRepo(w, "zeta/tools")
	parked := w.reads().rereads + 1
	for range parked {
		read(ctx)
	}
	for range 3 {
		read(forNewWork(ctx))
	}
	if got := installs.reads(zetaImplement); got != parked+3 {
		t.Fatalf("%d reads after three for new work once parked, want %d: each goes out", got, parked+3)
	}
	installs.setFailing(nil, zetaImplement)
	read(forNewWork(ctx))
	if entry := w.repositories.entryOf("zeta/tools"); entry.readError != "" || !recordsOn(w, "zeta/tools") {
		t.Fatalf("zeta/tools = %+v after the read for new work GitHub answered, want it recorded on", entry)
	}
}

func TestGitHubsAnswerForAnOwnerWakesOneReadOfEachOfItsParkedRepositories(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := clocktest.New(refresherEpoch)
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	w := parkingRuntime(t, installs, clock)
	w.rereadWake, w.recoverWake = make(chan struct{}, 1), make(chan struct{}, 1)
	read := readRepo(w, "zeta/tools")
	parked := w.reads().rereads + 1
	for range parked {
		read(ctx)
	}
	readRepo(w, "acme/widgets")(ctx)
	read(ctx)
	if got := installs.reads(zetaImplement); got != parked {
		t.Fatalf("%d reads of zeta/tools after GitHub answered for acme/widgets, want %d: another owner wakes none", got, parked)
	}
	readRepo(w, "zeta/gizmos")(ctx)
	if len(w.rereadWake) != 1 || len(w.recoverWake) != 1 {
		t.Fatalf("the reread and recovery wakes hold %d and %d after GitHub answered for zeta/gizmos, want both woken", len(w.rereadWake), len(w.recoverWake))
	}
	read(ctx)
	read(ctx)
	if got := installs.reads(zetaImplement); got != parked+1 {
		t.Fatalf("%d reads of zeta/tools after GitHub answered for zeta/gizmos, want %d: one woken read", got, parked+1)
	}
	readRepo(w, "zeta/gizmos")(ctx)
	read(ctx)
	if got := installs.reads(zetaImplement); got != parked+1 {
		t.Fatalf("%d reads of zeta/tools after a second answer for zeta/gizmos, want %d: an answer wakes a parked repository once", got, parked+1)
	}
}

func TestAConfirmedAbsenceEndsAReadStreakAndParksNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := clocktest.New(refresherEpoch)
	installs := &installations{}
	w := parkingRuntime(t, installs, clock)
	read := readRepo(w, "zeta/tools")
	rereads := w.reads().rereads
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	for range rereads {
		read(ctx)
	}
	installs.setFailing(nil, zetaImplement)
	installs.setMissing(true, zetaImplement)
	read(ctx)
	installs.setMissing(false, zetaImplement)
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	for range rereads {
		read(ctx)
	}
	installs.setFailing(nil, zetaImplement)
	installs.setMissing(true, zetaImplement)
	for range 3 * rereads {
		read(ctx)
	}
	if got, want := installs.reads(zetaImplement), 5*rereads+1; got != want {
		t.Fatalf("%d reads, want %d: an answer that the App is not installed ends the streak of failures, and is read again as before", got, want)
	}
}

func TestAMissingAppWhoseNameReadFailsIsAnsweredAndNeverParks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := clocktest.New(refresherEpoch)
	installs := &installations{}
	installs.setMissing(true, zetaImplement)
	w := parkingRuntime(t, installs, clock)
	var named atomic.Int64
	failing := githubtest.Server(t, githubtest.Spec{Handle: func(rw http.ResponseWriter, _ *http.Request) {
		named.Add(1)
		rw.WriteHeader(http.StatusBadGateway)
		_, _ = rw.Write([]byte(`{"message":"Server Error"}`))
	}})
	w.defaultBranches = newDefaultBranches(roleTokens{}, nil, failing, defaultBranchTTL, clock.Now)
	read := readRepo(w, "zeta/tools")
	reads := 3 * (w.reads().rereads + 1)
	for range reads {
		read(ctx)
		clock.Advance(time.Minute)
	}
	if entry := w.repositories.entryOf("zeta/tools"); entry.readError == "" || named.Load() == 0 {
		t.Fatalf("zeta/tools = %+v after %d name reads, want each read of its name failed, so the test proves something", entry, named.Load())
	}
	if got := installs.reads(zetaImplement); got != reads {
		t.Fatalf("%d reads of the implement App's installation on zeta/tools, want %d: an answer that the App is not installed is an answer, even when the name read fails, and is read again as before", got, reads)
	}
}

func parkLive(t *testing.T, refresher *refresherFake, w *workflowRuntime, installs *installations) {
	t.Helper()
	bounds := w.reads()
	wait := bounds.retry.Initial
	for i := range bounds.rereads {
		if got := refresher.tick(t); got != wait {
			t.Fatalf("re-read %d of zeta/tools came %s after the one before it, want %s", i+1, got, wait)
		}
		wait = min(2*wait, bounds.retry.Max)
	}
	if got := installs.reads(zetaImplement); got != bounds.rereads+1 {
		t.Fatalf("%d reads of zeta/tools after the ladder, want the start's and %d re-reads", got, bounds.rereads)
	}
	if armed := refresher.settle(t); len(armed) != 1 || armed[0].Sub(refresher.Now()) != bounds.parkedRetry {
		t.Fatalf("the refresher's waits once zeta/tools parked are %v at %s, want the parked retry alone, %s on", armed, refresher.Now(), bounds.parkedRetry)
	}
}

func parkedLiveRig(t *testing.T) (*workflowRuntime, *repositoryDispatch, *installations, *refresherFake) {
	t.Helper()
	refresher := newRefresherFake()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	w, client, installs, _ := repositoryRigWith(t, installs, refresher.install)
	rigHandlers(w)
	parkLive(t, refresher, w, installs)
	return w, client, installs, refresher
}

func TestALiveRepositoryWhoseReadsFailParksAndIsReadOnTheParkedRetry(t *testing.T) {
	t.Parallel()
	w, _, installs, refresher := parkedLiveRig(t)
	installs.setFailing(nil, zetaImplement)
	refresher.tick(t)
	if got, want := installs.reads(zetaImplement), w.reads().rereads+2; got != want {
		t.Fatalf("%d reads of zeta/tools at its parked retry, want %d", got, want)
	}
	if entry := w.repositories.entryOf("zeta/tools"); entry.readError != "" || !entry.served() {
		t.Fatalf("zeta/tools = %+v after its parked retry GitHub answered, want it served", entry)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed %v once zeta/tools was served, want nothing", armed)
	}
}

func TestAParkedLiveRepositoryIsReadForANewIssueBeforeItsParkedRetry(t *testing.T) {
	t.Parallel()
	w, client, installs, refresher := parkedLiveRig(t)
	installs.setFailing(nil, zetaImplement)
	deliver(t, w, client, issue("LEGION-3663", "zeta/tools", "todo", true, "", 1))
	if got, want := installs.reads(zetaImplement), w.reads().rereads+2; got != want {
		t.Fatalf("%d reads of zeta/tools after a new issue on it, want %d", got, want)
	}
	if got := recordedIssue(t, w, "LEGION-3663"); got == nil || got.Repo != "zeta/tools" {
		t.Fatalf("LEGION-3663 = %+v, want it recorded on zeta/tools before the parked retry", got)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed %v once zeta/tools was served, want nothing", armed)
	}
}

func TestARepositoryParkedPastItsTriesIsReadAtOnceForTheNextIssueSpawnOrFollow(t *testing.T) {
	t.Parallel()
	const key = "LEGION-3664"
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, w *workflowRuntime, client *repositoryDispatch)
		trigger func(t *testing.T, w *workflowRuntime, client *repositoryDispatch) error
	}{
		{name: "issue", trigger: func(t *testing.T, w *workflowRuntime, client *repositoryDispatch) error {
			deliver(t, w, client, issue(key, "zeta/tools", "todo", true, "", 1))
			return nil
		}},
		{name: "spawn", trigger: func(t *testing.T, w *workflowRuntime, client *repositoryDispatch) error {
			client.show(issue(key, "zeta/tools", "todo", true, "", 1))
			_, err := w.issueLaunchRepository(context.Background(), key)
			return err
		}},
		{name: "follow", prepare: func(t *testing.T, w *workflowRuntime, client *repositoryDispatch) {
			liveRoot(t, w, client, key)
		}, trigger: func(t *testing.T, w *workflowRuntime, client *repositoryDispatch) error {
			client.show(issue(key, "zeta/tools", "todo", true, "", 2))
			w.requestFollowOf(key)
			return nil
		}},
	} {
		for _, soon := range []bool{false, true} {
			when := "a retry past the last try"
			if soon {
				when = "right after the last try"
			}
			t.Run(tc.name+" "+when, func(t *testing.T) {
				t.Parallel()
				refresher := newRefresherFake()
				installs := &installations{}
				installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
				w, client, installs, _ := repositoryRigWith(t, installs, refresher.install)
				rigHandlers(w)
				if tc.prepare != nil {
					tc.prepare(t, w, client)
				}
				parkLive(t, refresher, w, installs)
				bounds := w.reads()
				for i := range bounds.parkedTries {
					if got := refresher.tick(t); got != bounds.parkedRetry {
						t.Fatalf("parked try %d came %s after the one before it, want %s", i+1, got, bounds.parkedRetry)
					}
				}
				tried := bounds.rereads + 1 + bounds.parkedTries
				if got := installs.reads(zetaImplement); got != tried {
					t.Fatalf("%d reads of zeta/tools after its parked tries, want %d", got, tried)
				}
				if armed := refresher.settle(t); len(armed) != 1 || armed[0].Sub(refresher.Now()) != bounds.parkedBackstop {
					t.Fatalf("the refresher armed %v at %s past the parked tries, want the parked backstop alone, %s on", armed, refresher.Now(), bounds.parkedBackstop)
				}
				installs.setFailing(nil, zetaImplement)
				if !soon {
					refresher.Set(refresher.Now().Add(bounds.parkedRetry))
				}
				if err := tc.trigger(t, w, client); err != nil {
					t.Fatalf("the %s %s: %v", tc.name, when, err)
				}
				testwait.Eventually(t, "the "+tc.name+"'s one read of zeta/tools, at once, which GitHub answers", func() bool {
					return installs.reads(zetaImplement) == tried+1 && w.repositories.entryOf("zeta/tools").served()
				})
				if tc.name == "issue" {
					testwait.Eventually(t, key+" recorded on zeta/tools once GitHub answered", func() bool {
						got := recordedIssue(t, w, key)
						return got != nil && got.Repo == "zeta/tools"
					})
				}
			})
		}
	}
}

func TestAParkedLiveRepositoryPastItsTriesIsReadOnceEachBackstopUntilGitHubAnswers(t *testing.T) {
	t.Parallel()
	w, _, installs, refresher := parkedLiveRig(t)
	bounds := w.reads()
	for range bounds.parkedTries {
		refresher.tick(t)
	}
	if armed := refresher.settle(t); len(armed) != 1 || armed[0].Sub(refresher.Now()) != bounds.parkedBackstop {
		t.Fatalf("the refresher armed %v at %s past the parked tries of zeta/tools, want its backstop alone, %s on", armed, refresher.Now(), bounds.parkedBackstop)
	}
	tried := bounds.rereads + 1 + bounds.parkedTries
	for backstop := 1; backstop <= 3; backstop++ {
		if got := refresher.tick(t); got != bounds.parkedBackstop {
			t.Fatalf("read %d of zeta/tools past its parked tries came %s after the read before it, want the parked backstop, %s", backstop, got, bounds.parkedBackstop)
		}
		if got := installs.reads(zetaImplement); got != tried+backstop {
			t.Fatalf("%d reads of zeta/tools at its backstop %d, want %d: one read for each backstop", got, backstop, tried+backstop)
		}
	}
	if entry := w.repositories.entryOf("zeta/tools"); entry.readError == "" {
		t.Fatalf("zeta/tools = %+v while GitHub still fails its backstop reads, want its stored error", entry)
	}
	installs.setFailing(nil, zetaImplement)
	if got := refresher.tick(t); got != bounds.parkedBackstop {
		t.Fatalf("the first read of zeta/tools once GitHub answers came %s after the read before it, want the parked backstop, %s", got, bounds.parkedBackstop)
	}
	if entry := w.repositories.entryOf("zeta/tools"); entry.readError != "" || !entry.served() {
		t.Fatalf("zeta/tools = %+v after the backstop read GitHub answered, want it served with no stored error", entry)
	}
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed %v once zeta/tools was served, want nothing", armed)
	}
}

func TestAnIssueQueuedOnAnUnreadRepositoryParkedPastItsTriesIsRecordedAtTheBackstop(t *testing.T) {
	t.Parallel()
	const gadgets, key = "implement orbit/gadgets", "LEGION-3675"
	refresher := newRefresherFake()
	w, client, installs, _ := repositoryRigWith(t, &installations{}, withReads(func(reads *repositoryReadBounds) {
		reads.retry = bootprobe.Retry{Initial: time.Second, Max: time.Minute}
		reads.parkedRetry, reads.parkedTries, reads.parkedBackstop = 10*time.Minute, 2, 2*time.Hour
	}), refresher.install)
	rigHandlers(w)
	installs.setFailing(errors.New("GitHub answered 502"), gadgets)
	deliver(t, w, client, issue(key, "orbit/gadgets", "todo", true, "", 1))
	bounds := w.reads()
	refresher.run(t, 30*time.Minute)
	tried := bounds.rereads + 1 + bounds.parkedTries
	if got := installs.reads(gadgets); got != tried {
		t.Fatalf("%d reads of orbit/gadgets in its first 30 min, want %d: the event's, the ladder's and its parked tries", got, tried)
	}
	refresher.run(t, 105*time.Minute)
	if got := installs.reads(gadgets); got != tried {
		t.Fatalf("%d reads of orbit/gadgets before its backstop, want %d: the recovery takes the stored answer past the parked tries", got, tried)
	}
	installs.setFailing(nil, gadgets)
	if got := recordedIssue(t, w, key); got != nil || len(w.unreadReasons()) == 0 {
		t.Fatalf("%s = %+v with %q unread before the backstop read, want it still queued on the stored error", key, got, w.unreadReasons())
	}
	refresher.run(t, 20*time.Minute)
	if got := installs.reads(gadgets); got != tried+1 {
		t.Fatalf("%d reads of orbit/gadgets by the recovery's run past its backstop, want %d: one backstop read", got, tried+1)
	}
	testwait.Eventually(t, key+" recorded on orbit/gadgets by the backstop read, with no new work", func() bool {
		got := recordedIssue(t, w, key)
		return got != nil && got.Repo == "orbit/gadgets" && len(w.unreadReasons()) == 0
	})
}

func TestTheFollowKeepsItsTimerWhileTheRepositoryItMovesOntoIsParked(t *testing.T) {
	t.Parallel()
	const key = "LEGION-3665"
	refresher := newRefresherFake()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	w, client, installs, _ := repositoryRigWith(t, installs, refresher.install)
	rigHandlers(w)
	liveRoot(t, w, client, key)
	parkLive(t, refresher, w, installs)
	client.show(issue(key, "zeta/tools", "todo", true, "", 2))
	w.requestFollowOf(key)
	testwait.Eventually(t, "the follow's read of zeta/tools for its new request", func() bool {
		return installs.reads(zetaImplement) == w.reads().rereads+2
	})
	listed := client.listingCount()
	refresher.run(t, 20*time.Minute)
	if got := client.listingCount() - listed; got < 4 {
		t.Fatalf("the follow listed Dispatch %d times in 20 minutes, want its timer's passes, at least 4", got)
	}
	if got, want := installs.reads(zetaImplement), w.reads().rereads+2; got != want {
		t.Fatalf("%d reads of zeta/tools while the follow ran on its timer, want %d: its passes use the stored answer", got, want)
	}
}

func TestAnUnreadRepositoryParksWhileTheRecoveryKeepsItsTimer(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	refresher := newRefresherFake()
	w, client, installs, _ := repositoryRigWith(t, &installations{}, withReads(func(reads *repositoryReadBounds) {
		reads.retry = bootprobe.Retry{Initial: 10 * time.Millisecond, Max: 80 * time.Millisecond}
		reads.parkedRetry = time.Second
	}), refresher.install, func(w *workflowRuntime) {
		w.log = slog.New(slog.NewJSONHandler(logs, nil))
	})
	rigHandlers(w)
	const gadgets = "implement orbit/gadgets"
	installs.setFailing(errors.New("GitHub answered 502"), gadgets)
	deliver(t, w, client, issue("LEGION-3666", "orbit/gadgets", "todo", true, "", 1))
	rereads := w.reads().rereads
	for range rereads + 5 {
		refresher.tick(t)
	}
	if got := installs.reads(gadgets); got != rereads+1 {
		t.Fatalf("%d reads of orbit/gadgets after %d runs of the recovery, want %d: the event's and the ladder's", got, rereads+5, rereads+1)
	}
	if got := len(recoveryRuns(t, logs)); got != rereads+5 {
		t.Fatalf("the recovery ran %d times of its own, want %d: it keeps its timer", got, rereads+5)
	}
	installs.setFailing(nil, gadgets)
	refresher.run(t, w.reads().parkedRetry)
	if got := installs.reads(gadgets); got != rereads+2 {
		t.Fatalf("%d reads of orbit/gadgets by its parked retry, want %d", got, rereads+2)
	}
	if got := recordedIssue(t, w, "LEGION-3666"); got == nil || got.Repo != "orbit/gadgets" || len(w.unreadReasons()) != 0 {
		t.Fatalf("LEGION-3666 = %+v with %q unread after the parked retry, want it recorded on orbit/gadgets", got, w.unreadReasons())
	}
}

func TestADaemonStartReadsAParkedRepositoryOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	before := parkingRuntime(t, installs, clocktest.New(refresherEpoch))
	read := readRepo(before, "zeta/tools")
	for range before.reads().rereads + 2 {
		read(ctx)
	}
	parked := installs.reads(zetaImplement)
	if want := before.reads().rereads + 1; parked != want {
		t.Fatalf("%d reads of zeta/tools before the restart, want %d: the first, the ladder's and none once parked", parked, want)
	}
	refresher := newRefresherFake()
	w, _, _, _ := repositoryRigWith(t, installs, refresher.install)
	if got := installs.reads(zetaImplement); got != parked+1 {
		t.Fatalf("%d reads of zeta/tools by the restarted daemon's start, want %d: one", got, parked+1)
	}
	if got := refresher.tick(t); got != w.reads().retry.Initial {
		t.Fatalf("the restarted daemon's first re-read of zeta/tools came %s on, want the ladder's first, %s", got, w.reads().retry.Initial)
	}
}

func TestAParkedLiveRenameWhoseNameReadFailsIsTriedOnceEachParkedRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := clocktest.New(refresherEpoch)
	installs := &installations{}
	w := parkingRuntime(t, installs, clock)
	renames, err := ghrepo.NewRenames([]ghrepo.Rename{{From: ghrepo.MustParse("zeta/old"), To: ghrepo.MustParse("zeta/tools")}})
	if err != nil {
		t.Fatal(err)
	}
	w.repositories = newRepositories("LEGION", renames)
	w.repositories.addLive(ghrepo.MustParse("zeta/tools"))
	var named atomic.Int64
	failing := githubtest.Server(t, githubtest.Spec{Handle: func(rw http.ResponseWriter, _ *http.Request) {
		named.Add(1)
		rw.WriteHeader(http.StatusBadGateway)
		_, _ = rw.Write([]byte(`{"message":"Server Error"}`))
	}})
	w.defaultBranches = newDefaultBranches(roleTokens{}, nil, failing, defaultBranchTTL, clock.Now)
	bounds := w.reads()
	read := readRepo(w, "zeta/tools")
	for range bounds.rereads + 1 {
		read(ctx)
		clock.Advance(time.Minute)
	}
	if entry := w.repositories.entryOf("zeta/tools"); !entry.answered() || entry.readError == "" || named.Load() != int64(bounds.rereads+1) {
		t.Fatalf("zeta/tools = %+v after %d name reads, want its installations answered and each read of its name failed", entry, named.Load())
	}
	for try := range 3 {
		due := w.repositories.nextParkedTry(bounds)
		if due.IsZero() {
			t.Fatalf("zeta/tools is not parked before its parked try %d", try+1)
		}
		clock.Set(due)
		w.tryParked(ctx, due)
		if got, want := installs.reads(zetaImplement), bounds.rereads+2+try; got != want {
			t.Fatalf("%d reads of the implement App's installation on zeta/tools after its parked try %d, want %d: one read for each try", got, try+1, want)
		}
		if got, want := named.Load(), int64(bounds.rereads+2+try); got != want {
			t.Fatalf("%d reads of the name of zeta/tools after its parked try %d, want %d", got, try+1, want)
		}
	}
	if due := w.repositories.nextParkedTry(bounds); due.Sub(clock.Now()) != bounds.parkedRetry {
		t.Fatalf("the next parked try of zeta/tools is at %s, want one parked retry on from %s: its name read still fails, so it stays parked", due, clock.Now())
	}
}

type unansweredInstallations struct {
	*installations
	mu    sync.Mutex
	calls map[string]int
	hang  map[string]bool
}

func (u *unansweredInstallations) InstalledOn(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	key := string(role) + " " + repo.String()
	u.mu.Lock()
	u.calls[key]++
	hang := u.hang[key]
	u.mu.Unlock()
	if hang {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return u.installations.InstalledOn(ctx, role, repo)
}

func (u *unansweredInstallations) InstalledUnder(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return u.InstalledOn(ctx, role, repo)
}

func (u *unansweredInstallations) called(key string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls[key]
}

func failingOrUnanswered(unanswered bool, key string) *unansweredInstallations {
	u := &unansweredInstallations{installations: &installations{}, calls: map[string]int{}, hang: map[string]bool{key: unanswered}}
	if !unanswered {
		u.setFailing(errors.New("GitHub answered 502"), key)
	}
	return u
}

const recoveryEndedBeforeReadLine = "workflow: the recovery's deadline ended before it read GitHub for the repositories these unrecorded issues name"

func recoveryRunsCutShort(t *testing.T, logs *syncBuffer) int {
	t.Helper()
	text := logs.String()
	return len(loggedMessages(t, text, notRecovered)) + len(loggedMessages(t, text, recoveryEndedBeforeReadLine))
}

func TestAnUnreadRepositoryWhoseReadsFailOrGoUnansweredParksOnTheRecovery(t *testing.T) {
	t.Parallel()
	for _, unanswered := range []bool{false, true} {
		t.Run(map[bool]string{false: "502", true: "unanswered"}[unanswered], func(t *testing.T) {
			t.Parallel()
			const gadgets = "implement orbit/gadgets"
			installs := failingOrUnanswered(unanswered, gadgets)
			calls := productionAppCalls()
			logs := &syncBuffer{}
			refresher := newRefresherFake()
			w, client, _, _ := repositoryRigWith(t, installs.installations, withReads(func(reads *repositoryReadBounds) {
				reads.retry = bootprobe.Retry{Initial: 10 * time.Millisecond, Max: 80 * time.Millisecond}
				reads.attempt = 2 * time.Second
			}), refresher.install, func(w *workflowRuntime) {
				w.installs, w.appCalls, w.log = installs, &calls, slog.New(slog.NewJSONHandler(logs, nil))
			})
			rigHandlers(w)
			refresher.settle(t)
			calls.attempt = 300 * time.Millisecond
			deliver(t, w, client, issue("LEGION-3699", "orbit/gadgets", "todo", true, "", 1))
			refresher.settle(t)
			rereads, cutBeforeRead := w.reads().rereads, 0
			testwait.Eventually(t, "the runs of the recovery that come to orbit/gadgets before their time bound cuts them", func() bool {
				reads, cut := installs.called(gadgets), recoveryRunsCutShort(t, logs)
				refresher.tick(t)
				if cut = recoveryRunsCutShort(t, logs) - cut; cut != 0 && installs.called(gadgets) == reads {
					cutBeforeRead += cut
					calls.attempt *= 2
				}
				return len(recoveryRuns(t, logs))-cutBeforeRead >= rereads+5
			})
			if got := installs.called(gadgets); got != rereads+1 {
				t.Fatalf("%d reads of orbit/gadgets after %d runs of the recovery that came to it, want %d: the event's and the ladder's, then it parks", got, rereads+5, rereads+1)
			}
		})
	}
}

func TestTheIssueReconcileParksAnUnreadRepositoryWhoseReadsFailOrGoUnanswered(t *testing.T) {
	t.Parallel()
	for _, unanswered := range []bool{false, true} {
		for _, relist := range []bool{false, true} {
			name := map[bool]string{false: "502", true: "unanswered"}[unanswered] + map[bool]string{false: " on an issue's wake", true: " on a relist"}[relist]
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				const gadgets = "implement orbit/gadgets"
				installs := failingOrUnanswered(unanswered, gadgets)
				calls := productionAppCalls()
				calls.attempt = 300 * time.Millisecond
				h := &requestHarness{installs: installs.installations, refresher: newRefresherFake()}
				url := githubtest.Server(t, githubtest.Spec{Handle: h.serveName})
				h.w, h.client, _, _ = repositoryRigWith(t, installs.installations, h.refresher.install, withReads(func(reads *repositoryReadBounds) {
					reads.attempt = 300 * time.Millisecond
				}), func(w *workflowRuntime) {
					w.defaultBranches = newDefaultBranches(roleTokens{}, nil, url, defaultBranchTTL, h.refresher.Now)
					w.taskIssues, w.issueReconcileWake = &taskIssueQueue{work: w}, make(chan struct{}, 1)
					w.installs, w.appCalls = installs, &calls
				})
				rigHandlers(h.w)
				h.client.mu.Lock()
				h.client.failing = map[string]error{"LEGION-3690": &dispatch.TransientError{Err: errors.New("Dispatch answered 502")}}
				h.client.mu.Unlock()
				h.client.show(issue("LEGION-3691", "orbit/gadgets", "todo", true, "LEGION-3690", 1))
				if relist {
					h.w.wakeIssueRelist()
				} else {
					h.w.wakeIssueReconcile("LEGION-3691")
				}
				h.runReconciling(t, 2*time.Hour)
				want, overlap := h.w.reads().rereads+2, 0
				if unanswered {
					overlap = 1
				}
				if got := installs.called(gadgets); got < want || got > want+overlap {
					t.Fatalf("%d reads of orbit/gadgets in 2 h of the issue reconcile's retries, want %d to %d: the wake's, the ladder's re-reads, at most one recovery read that starts while the parking read goes unanswered, and one parked try an hour after it parked", got, want, want+overlap)
				}
			})
		}
	}
}

func TestAFollowOnAnotherRepositoryReadsNoParkedRepository(t *testing.T) {
	t.Parallel()
	const parked, other = "LEGION-3695", "LEGION-3696"
	refresher := newRefresherFake()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	w, client, installs, _ := repositoryRigWith(t, installs, refresher.install)
	rigHandlers(w)
	liveRoot(t, w, client, parked)
	liveRoot(t, w, client, other)
	parkLive(t, refresher, w, installs)
	client.show(issue(parked, "zeta/tools", "todo", true, "", 2))
	w.requestFollowOf(parked)
	testwait.Eventually(t, "the follow's read of zeta/tools for "+parked+", which needs it", func() bool {
		return installs.reads(zetaImplement) == w.reads().rereads+2
	})
	refresher.settle(t)
	before, listed := installs.reads(zetaImplement), client.listingCount()
	client.show(issue(other, "acme/widgets", "todo", true, "", 2))
	w.requestFollowOf(other)
	testwait.Eventually(t, "the follow's pass for "+other, func() bool { return client.listingCount() > listed })
	refresher.settle(t)
	if got := installs.reads(zetaImplement); got != before {
		t.Fatalf("%d reads of zeta/tools after a follow of %s onto acme/widgets, want %d: that follow does not need zeta/tools", got, other, before)
	}
}

func TestAFollowCutShortByAnUnansweredReadSpendsTheNewWorkOfEachIssueThatNeedsTheRepository(t *testing.T) {
	t.Parallel()
	const owed, fresh = "LEGION-3697", "LEGION-3698"
	refresher := newRefresherFake()
	installs := &unansweredInstallations{installations: &installations{}, calls: map[string]int{}, hang: map[string]bool{}}
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	calls := productionAppCalls()
	calls.attempt = 300 * time.Millisecond
	w, client, _, _ := repositoryRigWith(t, installs.installations, refresher.install, withReads(func(reads *repositoryReadBounds) {
		reads.attempt = 300 * time.Millisecond
	}), func(w *workflowRuntime) { w.installs, w.appCalls = installs, &calls })
	rigHandlers(w)
	liveRoot(t, w, client, owed)
	liveRoot(t, w, client, fresh)
	parkLive(t, refresher, w, installs.installations)
	client.show(issue(owed, "zeta/tools", "todo", true, "", 2), issue(fresh, "zeta/tools", "todo", true, "", 2))
	listed := client.listingCount()
	w.requestFollowFor(owed, false)
	testwait.Eventually(t, "the follow's pass for "+owed+", which leaves it owed on the parked zeta/tools", func() bool {
		return client.listingCount() > listed && len(w.followReasons()) != 0
	})
	refresher.settle(t)
	installs.mu.Lock()
	installs.hang[zetaImplement] = true
	installs.mu.Unlock()
	before := installs.called(zetaImplement)
	w.requestFollowOf(fresh)
	testwait.Eventually(t, "the new-work read of zeta/tools for "+fresh+", which GitHub does not answer", func() bool {
		return installs.called(zetaImplement) > before
	})
	refresher.settle(t)
	listed = client.listingCount()
	refresher.run(t, 30*time.Minute)
	if passes := client.listingCount() - listed; passes < 3 {
		t.Fatalf("%d follow passes in 30 min, want the follow's retries of %s and %s", passes, owed, fresh)
	}
	if got := installs.called(zetaImplement) - before; got != 1 {
		t.Fatalf("%d reads of the parked zeta/tools after the follow request for %s, want 1: its new work is spent by the read that the pass made for %s, which GitHub did not answer", got, fresh, owed)
	}
}

type hookedInstallations struct {
	*installations
	mu sync.Mutex
	on map[string]func()
}

func (h *hookedInstallations) InstalledOn(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	key := string(role) + " " + repo.String()
	h.mu.Lock()
	hook := h.on[key]
	delete(h.on, key)
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return h.installations.InstalledOn(ctx, role, repo)
}

func (h *hookedInstallations) InstalledUnder(ctx context.Context, role appauth.AppRole, repo ghrepo.Repository) (bool, error) {
	return h.InstalledOn(ctx, role, repo)
}

func TestAFollowRequestMadeWhileAPassRunsKeepsItsNewWorkForTheNextPass(t *testing.T) {
	t.Parallel()
	const moving, owed = "LEGION-3701", "LEGION-3702"
	refresher := newRefresherFake()
	installs := &hookedInstallations{installations: &installations{}}
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	w, client, _, _ := repositoryRigWith(t, installs.installations, refresher.install, func(w *workflowRuntime) { w.installs = installs })
	rigHandlers(w)
	liveRoot(t, w, client, moving)
	liveRoot(t, w, client, owed)
	parkLive(t, refresher, w, installs.installations)
	client.show(issue(moving, "orbit/gadgets", "todo", true, "", 2), issue(owed, "zeta/tools", "todo", true, "", 2))
	listed := client.listingCount()
	w.requestFollowFor(owed, false)
	testwait.Eventually(t, "the follow's pass for "+owed+", which leaves it owed on the parked zeta/tools", func() bool {
		return client.listingCount() > listed && len(w.followReasons()) != 0
	})
	refresher.settle(t)
	before := installs.reads(zetaImplement)
	installs.mu.Lock()
	installs.on = map[string]func(){"implement orbit/gadgets": func() { w.requestFollowOf(owed) }}
	installs.mu.Unlock()
	w.requestFollowFor(moving, false)
	testwait.Eventually(t, moving+" followed onto orbit/gadgets by the pass that also retries "+owed, func() bool {
		issue := recordedIssue(t, w, moving)
		return issue != nil && issue.Repo == "orbit/gadgets"
	})
	installs.mu.Lock()
	hooked := len(installs.on) == 0
	installs.mu.Unlock()
	if !hooked {
		t.Fatalf("the pass that followed %s onto orbit/gadgets did not read it, so no follow request for %s came during that pass", moving, owed)
	}
	refresher.settle(t)
	refresher.run(t, 30*time.Minute)
	if got := installs.reads(zetaImplement) - before; got != 1 {
		t.Fatalf("%d reads of the parked zeta/tools after a follow request for %s came while a pass ran, want 1: the next pass reads it as new work", got, owed)
	}
}

func TestAnIssueReconcileWakeReadsOnlyTheParkedRepositoryItsIssueNeeds(t *testing.T) {
	t.Parallel()
	const gadgets = "implement orbit/gadgets"
	h := newRequestHarness(t, nil, true)
	h.installs.setFailing(errors.New("GitHub answered 502"), gadgets)
	h.client.mu.Lock()
	h.client.failing = map[string]error{"LEGION-3690": &dispatch.TransientError{Err: errors.New("Dispatch answered 502")}}
	h.client.mu.Unlock()
	h.client.show(issue("LEGION-3691", "orbit/gadgets", "todo", true, "LEGION-3690", 1))
	h.w.wakeIssueReconcile("LEGION-3691")
	h.runReconciling(t, 2*time.Hour)
	before := h.installs.reads(gadgets)
	h.client.show(issue("LEGION-3692", "acme/widgets", "todo", true, "", 1))
	h.w.wakeIssueReconcile("LEGION-3692")
	h.runReconciling(t, 0)
	if got := h.installs.reads(gadgets); got != before {
		t.Fatalf("%d reads of orbit/gadgets after the issue reconcile woke for LEGION-3692 on acme/widgets, want %d: that wake does not need orbit/gadgets", got, before)
	}
	h.client.show(issue("LEGION-3689", "orbit/gadgets", "todo", true, "", 1))
	h.w.wakeIssueReconcile("LEGION-3689")
	h.runReconciling(t, 0)
	if got := h.installs.reads(gadgets); got != before+1 {
		t.Fatalf("%d reads of orbit/gadgets after the issue reconcile woke for LEGION-3689 on it, want %d: that wake needs it, and its pass prepares it before LEGION-3691, whose ancestor read fails", got, before+1)
	}
}

func TestARetainedRelistReadsAParkedRepositoryOnlyFromItsStoredAnswer(t *testing.T) {
	t.Parallel()
	const gadgets, key = "implement orbit/gadgets", "LEGION-3703"
	h := newRequestHarness(t, nil, true)
	relist := newRetainedRelist()
	relist.clock = h.refresher
	h.w.retainedRelist = relist
	stopped := make(chan struct{})
	go func() { h.w.relistDroppedListings(t.Context()); close(stopped) }()
	t.Cleanup(func() { testwait.Receive(t, "the relist loop to return once the test ended", stopped) })
	h.installs.setFailing(errors.New("GitHub answered 502"), gadgets)
	h.client.show(issue(key, "orbit/gadgets", "todo", true, "", 1))
	h.w.wakeIssueReconcile(key)
	h.runReconciling(t, 30*time.Minute)
	before := h.installs.reads(gadgets)
	if want := h.w.reads().rereads + 1; before != want {
		t.Fatalf("%d reads of orbit/gadgets 30 min after the wake of %s, want %d: the wake's and the ladder's, then it parks", before, key, want)
	}
	for drop := range 6 {
		relist.dropped([]string{key})
		h.runReconciling(t, relist.after+12*time.Second)
		if due := relist.next(); !due.IsZero() {
			t.Fatalf("the relist of drop %d is still due at %s, want it asked of the issue reconcile %s after the drop", drop+1, due, relist.after)
		}
	}
	if got := h.installs.reads(gadgets); got != before {
		t.Fatalf("%d reads of the parked orbit/gadgets after 6 relists of %s, want %d: a relist retries a dropped listing, and a retry takes the stored answer", got, key, before)
	}
	h.w.wakeIssueReconcile(key)
	h.runReconciling(t, 0)
	if got := h.installs.reads(gadgets); got != before+1 {
		t.Fatalf("%d reads of orbit/gadgets after a wake of %s as new work, want %d", got, key, before+1)
	}
}

func TestTheProductionReadBoundsAreSixReReadsThenHourlyTriesForADayThenADailyBackstop(t *testing.T) {
	t.Parallel()
	got := productionRepositoryReads()
	if got.rereads != 6 || got.parkedRetry != time.Hour || got.parkedTries != 24 || got.parkedBackstop != 24*time.Hour {
		t.Fatalf("the production read bounds are %d re-reads, tries every %s, %d tries and a backstop every %s; want 6 re-reads on the ladder, then a try every hour for 24 tries, then one every 24 hours",
			got.rereads, got.parkedRetry, got.parkedTries, got.parkedBackstop)
	}
}

func TestAParkedRenameNameThatNoLiveRecordNamesIsTriedOnceEachParkedRetry(t *testing.T) {
	t.Parallel()
	const oldImplement = "implement zeta/old"
	ctx := context.Background()
	clock := clocktest.New(refresherEpoch)
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), oldImplement)
	w := parkingRuntime(t, installs, clock)
	renames, err := ghrepo.NewRenames([]ghrepo.Rename{{From: ghrepo.MustParse("zeta/old"), To: ghrepo.MustParse("zeta/tools")}})
	if err != nil {
		t.Fatal(err)
	}
	w.repositories = newRepositories("LEGION", renames)
	bounds := w.reads()
	old := []ghrepo.Repository{ghrepo.MustParse("zeta/old")}
	for range bounds.rereads + 1 {
		w.readPairNames(ctx, old)
		clock.Advance(time.Minute)
	}
	if got := installs.reads(oldImplement); got != bounds.rereads+1 {
		t.Fatalf("%d reads of zeta/old after the ladder, want %d", got, bounds.rereads+1)
	}
	for try := range 3 {
		due := w.repositories.nextParkedTry(bounds)
		if due.IsZero() {
			t.Fatalf("no parked try of zeta/old is scheduled before try %d, want one each parked retry", try+1)
		}
		clock.Set(due)
		w.tryParked(ctx, due)
		if got, want := installs.reads(oldImplement), bounds.rereads+2+try; got != want {
			t.Fatalf("%d reads of zeta/old after its parked try %d, want %d: one read for each try", got, try+1, want)
		}
	}
}

func TestGitHubsAnswerForAnOwnerBringsTheTryOfItsParkedLiveRepositoryDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := clocktest.New(refresherEpoch)
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), zetaImplement)
	w := parkingRuntime(t, installs, clock)
	w.rereadWake, w.recoverWake = make(chan struct{}, 1), make(chan struct{}, 1)
	w.repositories.addLive(ghrepo.MustParse("zeta/tools"))
	bounds := w.reads()
	read := readRepo(w, "zeta/tools")
	parked := bounds.rereads + 1
	for range parked {
		read(ctx)
		clock.Advance(time.Minute)
	}
	if due := w.repositories.nextParkedTry(bounds); due.Sub(clock.Now()) != bounds.parkedRetry-time.Minute {
		t.Fatalf("the next parked try of zeta/tools is at %s at %s, want a parked retry after it parked a minute ago", due, clock.Now())
	}
	readRepo(w, "zeta/gizmos")(ctx)
	if due := w.repositories.nextParkedTry(bounds); due.IsZero() || due.After(clock.Now()) {
		t.Fatalf("the next parked try of zeta/tools is at %s after GitHub answered for zeta/gizmos at %s, want it due: the answer wakes one read of it", due, clock.Now())
	}
	w.tryParked(ctx, clock.Now())
	if got := installs.reads(zetaImplement); got != parked+1 {
		t.Fatalf("%d reads of zeta/tools after the refresher's try of it, want %d: the woken read", got, parked+1)
	}
	if due := w.repositories.nextParkedTry(bounds); due.Sub(clock.Now()) != bounds.parkedRetry {
		t.Fatalf("the next parked try of zeta/tools is at %s at %s, want a parked retry on: the woken read is spent", due, clock.Now())
	}
}
