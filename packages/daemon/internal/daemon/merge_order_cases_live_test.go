//go:build e2e

// The cases of the merge order's live proof (mergeOrderLiveCases in merge_order_live_test.go), and
// what they share: the issues of a case in Dispatch, the predecessor the daemon holds in merging on
// its open pull request, the reads of the check runs Dispatch posts to the stand-in, and the queue.
// Each case acts as each role itself, through Dispatch, the stand-in and the daemon's store; no
// agent works.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// mergeOrderRelease bounds the release of a held pull request once its predecessor's merge
// completed: c-merge-order's two minutes, under the evaluator's five-minute backstop.
const mergeOrderRelease = 2 * time.Minute

// orderIssue is one issue of a case: its key and rank in Dispatch, the sequence Dispatch's answer
// carried, its pull request on the stand-in, once it has one, and the id of its primary document
// where the case reads it (modelIssue).
type orderIssue struct {
	createdIssue
	pull   orderPull
	design string
}

// ---- merge-order (c-merge-order) -----------------------------------------------------------------

// mergeOrder is c-merge-order's merge-order: B has merge_after [A] and no blocked_by, and A stands
// in merging on its open pull request. B starts while A is open. Before B enters the queue, B's
// merge-window check run is a failure whose title names A, and the queue refuses B. A enters the
// queue and merges; B's check then passes within two minutes of A's merge, and B enters the queue
// and merges. The board ranks of A and B are what they were.
func (m *mergeOrderLive) mergeOrder() {
	var a, b orderIssue
	var ranks map[string]string
	m.step("start", func() {
		a = m.rootIssue("merge-order: the predecessor A")
		b = m.rootIssue("merge-order: the dependent B, which merges after A")
		m.writeOrder(b.Key, "merge_after", a.Key)
		ranks = m.ranks(a.Key, b.Key)
		a.pull = m.readyPull(a.Key, "merge-order: A's change", map[string]string{"src/order_a.go": "package widgets\n\n// A is the predecessor's change.\nconst A = 1\n"})
		m.seedMerging(a)
		m.status(b.Key, "todo")
		m.awaitStarted(b.Key, a.Key)
	})
	m.step("hold", func() {
		b.pull = m.readyPull(b.Key, "merge-order: B's change", map[string]string{"src/order_b.go": "package widgets\n\n// B is the dependent's change.\nconst B = 1\n"})
		m.awaitHeld(b.pull, a.Key)
		m.refused(b.pull.number)
	})
	m.step("release", func() {
		landed := m.land(a.pull.number)
		m.awaitMergeWorkEnded(a.Key)
		run := m.awaitFree(b.pull, "the release of #"+fmt.Sprint(b.pull.number)+" once "+a.Key+" merged")
		if after := run.postedAt.Sub(landed); after > mergeOrderRelease {
			m.fails("release-time", "B's check passed %s after A's merge, over the %s bound", after.Round(time.Second), mergeOrderRelease)
		}
		m.note("#%d's check passed %s after %s's merge", b.pull.number, run.postedAt.Sub(landed).Round(time.Second), a.Key)
		m.land(b.pull.number)
	})
	m.step("ranks", func() { m.ranksKept(ranks) })
	m.park(a.Key, b.Key)
}

// heldDependent makes what each other c-merge-order case starts from: B has merge_after [A] and no
// blocked_by; A stands in merging on its open pull request (the daemon's branch, legion/<A>),
// approved with its CI passed; B starts while A is open, and its own pull request, approved with
// its CI passed, is held for A. Each file is named for the case, so no case's pull requests
// conflict with another's. before, where set, acts on A before its own pull request opens.
func (m *mergeOrderLive) heldDependent(name string, before func(a orderIssue)) (orderIssue, orderIssue) {
	m.t.Helper()
	a := m.rootIssue(name + ": the predecessor A")
	b := m.rootIssue(name + ": the dependent B, which merges after A")
	m.writeOrder(b.Key, "merge_after", a.Key)
	if before != nil {
		before(a)
	}
	a.pull = m.readyPull(a.Key, name+": A's change", map[string]string{"src/" + name + "_a.go": "package widgets\n\n// A is the predecessor's change.\nconst A = 1\n"})
	m.seedMerging(a)
	m.status(b.Key, "todo")
	m.awaitStarted(b.Key, a.Key)
	b.pull = m.readyPull(b.Key, name+": B's change", map[string]string{"src/" + name + "_b.go": "package widgets\n\n// B is the dependent's change.\nconst B = 1\n"})
	m.awaitHeld(b.pull, a.Key)
	return a, b
}

// mergeCompletion is c-merge-order's merge-completion: A has two pull requests. The first, on a
// branch of its own that names A, merges while A has merge work left in merging, and B stays held;
// then A's own pull request merges, the daemon moves A to verifying, and B is freed and merges.
func (m *mergeOrderLive) mergeCompletion() {
	var a, b orderIssue
	var first orderPull
	m.step("start", func() {
		a, b = m.heldDependent("merge-completion", func(a orderIssue) {
			first = m.readyPullOn(a.Key, "first-part-"+strings.ToLower(a.Key), a.Key+": the first part",
				map[string]string{"src/merge-completion_first.go": "package widgets\n\n// First is A's first part.\nconst First = 1\n"})
		})
	})
	m.step("first-merge", func() {
		landed := m.land(first.number)
		// The window judges again within seconds of each write a merge makes; for 90 seconds after
		// it, A stands in merging and B's check still holds it for A.
		testwait.Holds(90*time.Second, mergeOrderPoll, func() bool {
			if now := m.stateRead().phases[a.Key]; now != string(phase.Merging) {
				m.fails("still-merging", "%s moved to %q after its first pull request merged", a.Key, now)
			}
			if run, _ := m.github.latestRun(b.pull.head); run.conclusion != "failure" || !strings.HasPrefix(run.title, "Held by "+a.Key+" (merge order)") {
				m.fails("released", "B's check is %s %q %s after A's first pull request merged, while A has merge work left",
					run.conclusion, run.title, time.Since(landed).Round(time.Second))
			}
			return false
		})
		m.note("for 90s after #%d merged, %s stood in merging and #%d stayed held", first.number, a.Key, b.pull.number)
	})
	m.step("last-merge", func() {
		landed := m.land(a.pull.number)
		m.awaitMergeWorkEnded(a.Key)
		run := m.awaitFree(b.pull, "the release of #"+fmt.Sprint(b.pull.number)+" once "+a.Key+"'s merge work ended")
		if after := run.postedAt.Sub(landed); after > mergeOrderRelease {
			m.fails("release-time", "B's check passed %s after A's last merge, over the %s bound", after.Round(time.Second), mergeOrderRelease)
		}
		m.land(b.pull.number)
	})
	m.park(a.Key, b.Key)
}

// removeOrder is c-merge-order's remove-order: with A open, removing only B's merge_after changes
// B's check, which passes, and does not change whether B can start: B started with the order and
// still holds its slot without it.
func (m *mergeOrderLive) removeOrder() {
	var a, b orderIssue
	m.step("start", func() { a, b = m.heldDependent("remove-order", nil) })
	m.step("remove", func() {
		m.writeOrder(b.Key, "merge_after")
		m.awaitFree(b.pull, "#"+fmt.Sprint(b.pull.number)+"'s check once its merge_after is removed")
		state := m.stateRead()
		if !slices.Contains(state.active, b.Key) {
			m.fails("start-kept", "%s no longer holds its slot once its merge_after was removed: admission holds %v", b.Key, state.active)
		}
		if now := state.phases[a.Key]; now != string(phase.Merging) {
			m.fails("start-kept", "%s left merging (%q) during the case", a.Key, now)
		}
		m.note("%s still holds its slot, and %s stands in merging", b.Key, a.Key)
	})
	m.park(a.Key, b.Key)
}

// readGap is c-merge-order's read-gap: with B held for A, GitHub answers none of the reconcile's
// reads for 16 minutes, past Dispatch's 15-minute bound (mergewindow.GitHubReadBound): the
// stand-in refuses each at once with a 502, as GitHub answers a read it cannot serve, and keeps
// taking the check runs Dispatch writes (orderGitHub.silence). Before reads return, B's check is
// the give-way success that says the window could not judge; once they return, B is held naming A
// again.
func (m *mergeOrderLive) readGap() {
	const gap = 16 * time.Minute
	var a, b orderIssue
	m.step("start", func() { a, b = m.heldDependent("read-gap", nil) })
	var silenced time.Time
	m.step("give-way", func() {
		silenced = time.Now()
		m.github.silence(gap)
		var last orderCheckRun
		gaveWay := testwait.Holds(gap, 5*time.Second, func() bool {
			last, _ = m.github.latestRun(b.pull.head)
			return last.conclusion == "success" && strings.Contains(last.summary, "could not judge")
		})
		if !gaveWay || !last.postedAt.Before(silenced.Add(gap)) {
			m.fails("give-way", "B's check is %s %q, posted %s into the read gap of %s: no give-way success was posted before reads returned (refused reads: %d)",
				last.conclusion, last.title, last.postedAt.Sub(silenced).Round(time.Second), gap, m.github.refusedReadCount())
		}
		m.note("%s into the read gap of %s, #%d's check gave way: %q; summary %q; the stand-in refused %d reads", last.postedAt.Sub(silenced).Round(time.Second), gap,
			b.pull.number, last.title, last.summary, m.github.refusedReadCount())
	})
	m.step("held-again", func() {
		testwait.Holds(time.Until(silenced.Add(gap)), 5*time.Second, func() bool { return false })
		m.note("reads answer again %s after the gap began", time.Since(silenced).Round(time.Second))
		m.awaitHeld(b.pull, a.Key)
	})
	m.park(a.Key, b.Key)
}

// ---- what the cases share -------------------------------------------------------------------------

// rootIssue creates a root issue handed to Legion in Dispatch, titled title, with a spec, and
// answers it as Dispatch created it. It stands in triage, out of the workflow, until the case moves
// it.
func (m *mergeOrderLive) rootIssue(title string) orderIssue {
	m.t.Helper()
	return m.createIssue(title, nil, true)
}

// rankedIssue creates an issue at priority (P0 to P3), the first key of the window's delivery
// rank: a root handed to Legion as rootIssue makes one where legion is set, which a case seeds in
// merging (seedMerging) to complete its merge as the daemon moves it on, and else an issue Legion
// does not run, whose merge Dispatch reads as not complete while it is not done.
func (m *mergeOrderLive) rankedIssue(title string, priority int, legion bool) orderIssue {
	m.t.Helper()
	return m.createIssue(title, &priority, legion)
}

// createIssue creates an issue of the run's project titled title in Dispatch, at priority where it
// is not nil, a root handed to Legion with a spec where legion is set, and answers it as Dispatch
// created it.
func (m *mergeOrderLive) createIssue(title string, priority *int, legion bool) orderIssue {
	m.t.Helper()
	body := map[string]any{"project": m.cfg.Project, "title": title, "force": true}
	if legion {
		body["labels"], body["spec"] = []string{"legion"}, "The issue's change, as its owner states it.\n"
	}
	if priority != nil {
		body["priority"] = *priority
	}
	var created createdIssue
	m.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
	if created.Key == "" {
		m.fails("issue", "Dispatch made no key for %q", title)
	}
	m.note("%s: %s", created.Key, title)
	return orderIssue{createdIssue: created}
}

// writeOrder writes issue's relation list (merge_after or blocked_by) as keys, and holds that it
// reads back so.
func (m *mergeOrderLive) writeOrder(issue, list string, keys ...string) {
	m.t.Helper()
	if keys == nil {
		keys = []string{}
	}
	if status, body := m.dispatch(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{list: keys}); status != http.StatusOK {
		m.fails("order-write", "PATCH %s %s %v = %d %s, want 200", issue, list, keys, status, body)
	}
	var read map[string]any
	m.person(http.MethodGet, "/api/v1/issues/"+issue, nil, http.StatusOK, &read)
	m.note("%s: %s %v (blocked_by %v, merge_after %v)", issue, list, keys, read["blocked_by"], read["merge_after"])
}

// status moves issue to status in Dispatch, as a person moves it.
func (m *mergeOrderLive) status(issue, status string) {
	m.t.Helper()
	m.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": status}, http.StatusOK, nil)
}

// ranks is each issue's board rank in Dispatch now.
func (m *mergeOrderLive) ranks(keys ...string) map[string]string {
	m.t.Helper()
	ranks := map[string]string{}
	for _, key := range keys {
		var read struct {
			Rank string `json:"rank"`
		}
		m.person(http.MethodGet, "/api/v1/issues/"+key, nil, http.StatusOK, &read)
		ranks[key] = read.Rank
	}
	return ranks
}

// ranksKept holds that each issue's board rank is the one before.
func (m *mergeOrderLive) ranksKept(before map[string]string) {
	m.t.Helper()
	keys := make([]string, 0, len(before))
	for key := range before {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	now := m.ranks(keys...)
	for _, key := range keys {
		if now[key] != before[key] {
			m.fails("board-rank", "%s's board rank is %q, and was %q before the case", key, now[key], before[key])
		}
	}
	m.note("the board ranks stand as they were: %v", now)
}

// readyPull opens the run's next pull request of issue on the stand-in, its CI passed and approved
// at its head, as the issue's implementer, CI and reviewer leave it.
func (m *mergeOrderLive) readyPull(issue, title string, files map[string]string) orderPull {
	m.t.Helper()
	pull := m.open(issue, title, files)
	m.github.settle(pull.number)
	m.github.approve(pull.number)
	m.note("#%d of %s at %s: CI passed, approved at its head", pull.number, issue, pull.head[:8])
	return pull
}

// readyPullOn is readyPull from branch, a branch of the issue's other than the daemon's own.
func (m *mergeOrderLive) readyPullOn(issue, branch, title string, files map[string]string) orderPull {
	m.t.Helper()
	pull := m.openOn(issue, branch, title, files)
	m.github.settle(pull.number)
	m.github.approve(pull.number)
	m.note("#%d of %s on %s at %s: CI passed, approved at its head", pull.number, issue, branch, pull.head[:8])
	return pull
}

// seedMerging stops the daemon, records each issue as the daemon holds it in merging on its open
// pull request, with its merger's launch unfinished, and boots the daemon again on that store. A
// predecessor in merging is the state c-merge-order's B starts beside: A has merge work left until
// its pull request merges and the daemon moves it to verifying.
func (m *mergeOrderLive) seedMerging(issues ...orderIssue) {
	t := m.t
	t.Helper()
	m.d.stop()
	ctx := context.Background()
	if err := store.Transact(ctx, m.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range issues {
			if err := m.records.PutIssue(ctx, tx, record.Issue{
				Key: issue.Key, Repo: orderRepo, DefaultBranch: "main", GitHubRepo: orderRepo, Tree: issue.Key, Project: m.cfg.Project,
				Title: "the predecessor " + issue.Key, Phase: phase.Merging, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: issue.Rank, LastDispatchSeq: issue.LastSeq, HandedOver: true,
			}); err != nil {
				return err
			}
			if err := m.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: orderRepo,
				Number: issue.pull.number, Branch: issue.pull.branch, HeadSHA: issue.pull.head, MergeState: record.MergeStateClean, Failing: []string{}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the predecessors in merging: %v", err)
	}
	for _, issue := range issues {
		if _, err := m.st.OpenTreeLifecycle(ctx, m.project, issue.Key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", issue.Key, err)
		}
		token := m.token(issue.Key, claim.RoleMerger)
		if _, err := m.st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: m.project, Tree: issue.Key, Issue: issue.Key, Role: claim.RoleMerger,
			Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record the unfinished launch of %s: %v", token, err)
		}
		writePrompt(t, m.cfg, token)
		m.status(issue.Key, "in_progress")
	}
	m.boot()
	for _, issue := range issues {
		m.awaitPhase(issue.Key, phase.Merging)
		m.note("the daemon holds %s in merging on #%d at %s", issue.Key, issue.pull.number, issue.pull.head[:8])
	}
}

// awaitStarted waits for the daemon to start issue: it holds an admission slot, while each of open
// stands open in Dispatch and in the daemon.
func (m *mergeOrderLive) awaitStarted(issue string, open ...string) {
	m.t.Helper()
	var state stateRead
	if !testwait.Holds(3*time.Minute, mergeOrderPoll, func() bool {
		state = m.stateRead()
		return slices.Contains(state.active, issue)
	}) {
		m.fails("start", "%s did not start within 3m: admission holds %v and blocks %v", issue, state.active, state.blocked)
	}
	for _, key := range open {
		if phase := state.phases[key]; phase == "" || phase == "verifying" || phase == "done" {
			m.fails("start", "%s started, and %s was no longer open: the daemon holds it in %q", issue, key, phase)
		}
	}
	m.note("%s started: admission holds %v, while %v stand open in %v", issue, state.active, open, state.phases)
}

// stateRead is what a case reads of the daemon's state: the issues holding an admission slot, the
// issues admission holds blocked with what each waits on, and each issue's phase.
type stateRead struct {
	active  []string
	blocked map[string][]string
	phases  map[string]string
}

// stateRead is the daemon's state now.
func (m *mergeOrderLive) stateRead() stateRead {
	m.t.Helper()
	state := m.d.state()
	read := stateRead{active: state.Admission.Active, blocked: map[string][]string{}, phases: map[string]string{}}
	for _, blocked := range state.Admission.Blocked {
		read.blocked[blocked.Issue] = blocked.BlockedBy
	}
	for key, issue := range state.Issues {
		read.phases[key] = string(issue.Phase)
	}
	return read
}

// awaitPhase waits for the daemon to hold issue in want.
func (m *mergeOrderLive) awaitPhase(issue string, want phase.Phase) {
	m.t.Helper()
	var last string
	if !testwait.Holds(mergeOrderWait, mergeOrderPoll, func() bool {
		last = m.stateRead().phases[issue]
		return last == string(want)
	}) {
		m.fails("phase", "the daemon holds %s in %q, want %s", issue, last, want)
	}
}

// awaitMergeWorkEnded waits for the daemon to move issue out of merging once its pull request
// merged: to verifying, or on through it to done where its project checks nothing in production,
// which ends its tree, so the state may hold the issue no more and Dispatch reads it done.
func (m *mergeOrderLive) awaitMergeWorkEnded(issue string) {
	m.t.Helper()
	var last string
	if !testwait.Holds(mergeOrderWait, mergeOrderPoll, func() bool {
		last = m.stateRead().phases[issue]
		if last == string(phase.Verifying) || last == string(phase.Done) {
			return true
		}
		var read struct {
			Status string `json:"status"`
		}
		m.person(http.MethodGet, "/api/v1/issues/"+issue, nil, http.StatusOK, &read)
		return last == "" && read.Status == "done"
	}) {
		m.fails("merge-work", "the daemon holds %s in %q after its pull request merged, want verifying or done", issue, last)
	}
	m.note("the daemon moved %s out of merging (now %q)", issue, last)
}

// awaitHeld waits for the newest merge-window run at pull's head to be the failure that holds it
// for predecessor's merge (`Held by <predecessor> (merge order)`), and answers it.
func (m *mergeOrderLive) awaitHeld(pull orderPull, predecessor string) orderCheckRun {
	m.t.Helper()
	title := "Held by " + predecessor + " (merge order)"
	var last orderCheckRun
	var found bool
	if !testwait.Holds(mergeOrderWait, mergeOrderPoll, func() bool {
		last, found = m.github.latestRun(pull.head)
		return found && last.conclusion == "failure" && strings.HasPrefix(last.title, title)
	}) {
		m.fails("held", "#%d's newest merge-window run is %s %q (found %v), want a failure titled %q", pull.number, last.conclusion, last.title, found, title)
	}
	m.note("#%d is held: run %d, %s %q", pull.number, last.id, last.conclusion, last.title)
	return last
}

// awaitFree waits for the newest merge-window run at pull's head to be a success, and answers it.
func (m *mergeOrderLive) awaitFree(pull orderPull, what string) orderCheckRun {
	m.t.Helper()
	var last orderCheckRun
	var found bool
	if !testwait.Holds(mergeOrderWait, mergeOrderPoll, func() bool {
		last, found = m.github.latestRun(pull.head)
		return found && last.conclusion == "success"
	}) {
		m.fails("free", "%s: #%d's newest merge-window run is %s %q (found %v), want a success", what, pull.number, last.conclusion, last.title, found)
	}
	m.note("#%d's check passed: run %d %q", pull.number, last.id, last.title)
	return last
}

// refused holds that the stand-in's queue refuses number now.
func (m *mergeOrderLive) refused(number int) {
	m.t.Helper()
	err := m.github.enqueue(number)
	if err == nil {
		m.fails("queue", "the queue took #%d while its check holds it", number)
	}
	m.note("the queue refused #%d: %v", number, err)
}

// land enqueues number, as its merger does, and waits for it to merge, answering when the stand-in
// sent its merge.
func (m *mergeOrderLive) land(number int) time.Time {
	m.t.Helper()
	if err := m.github.enqueue(number); err != nil {
		m.fails("enqueue", "the queue refused #%d: %v", number, err)
	}
	m.awaitLanded(number)
	pull := m.github.pullOf(number)
	m.note("#%d entered the queue and merged as %s", number, pull.merge[:8])
	return pull.mergedAt
}

// park moves each issue to backlog in Dispatch, so the next case starts with the slots free.
func (m *mergeOrderLive) park(keys ...string) {
	m.t.Helper()
	for _, key := range keys {
		if status, body := m.dispatch(http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "backlog"}); status != http.StatusOK {
			m.note("parking %s answered %d %s", key, status, body)
		}
	}
}
