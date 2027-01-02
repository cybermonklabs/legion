package beside

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/stretchr/testify/require"
)

const (
	pullTopic   = "notifications.github.o.r.pr.5"
	checksTopic = pullTopic + ".checks"
	headA       = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	headB       = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func pullRequestEvent(t testing.TB, id, action, head string) listenerwire.Envelope {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": action, "repo": "o/r", "number": "5", "title": "Fix the build", "head_sha": head, "merged": "false", "state": "open",
	})
	require.NoError(t, err)
	return listenerwire.Envelope{
		EventID: id, Source: "github", SourceEventID: "delivery-" + id, DedupeKey: "github.delivery-" + id, Topic: pullTopic,
		IssuedAt: 1798606001456, Payload: string(payload), PayloadSummary: "pull request o/r#5 " + action,
	}
}

func pullRequestPush(t *testing.T, id, before, after, updatedAt string) listenerwire.Envelope {
	t.Helper()
	return editedPayload(t, pullRequestEvent(t, id, "synchronize", after), func(p map[string]any) {
		p["before"], p["updated_at"] = before, updatedAt
	})
}

func datedPullRequestEvent(t *testing.T, e listenerwire.Envelope) listenerwire.Envelope {
	t.Helper()
	return editedPayload(t, e, func(p map[string]any) {
		p["updated_at"] = time.UnixMilli(e.IssuedAt).UTC().Format(time.RFC3339Nano)
	})
}

type checkRun struct{ name, group, disposition string }

func checksSettled(t testing.TB, id, sha string, again bool, runs ...checkRun) listenerwire.Envelope {
	t.Helper()
	payload := map[string]any{"kind": "checks", "repo": "o/r", "number": "5", "sha": sha, "snapshot": "s-" + id}
	for _, group := range []string{"passed", "failed", "running", "queued", "cancelled", "skipped"} {
		payload[group] = map[string]any{"count": 0, "checks": []string{}}
	}
	details, failing, listed := []map[string]any{}, []map[string]any{}, []map[string]any{}
	for n, run := range runs {
		url := fmt.Sprintf("https://github.com/o/r/runs/%d", 100+n)
		details = append(details, map[string]any{"name": run.name, "id": 100 + n, "status": "completed", "group": run.group, "disposition": run.disposition, "url": url})
		listed = append(listed, map[string]any{"name": run.name, "id": 100 + n})
		group := payload[run.group].(map[string]any)
		group["count"], group["checks"] = group["count"].(int)+1, append(group["checks"].([]string), run.name)
		if run.group == "failed" && run.disposition == "current" {
			failing = append(failing, map[string]any{"name": run.name, "url": url})
		}
	}
	payload["check_run_details"], payload["failing_checks"], payload["check_runs"] = details, failing, listed
	if again {
		payload["superseded_settlement"] = "true"
	}
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	return listenerwire.Envelope{
		EventID: id, Source: "github", SourceEventID: "settlement-" + id, DedupeKey: "github.checks.o/r.pr.5." + sha + "." + id, Topic: checksTopic,
		IssuedAt: 1798606001456, Payload: string(raw), PayloadSummary: "checks settled on o/r#5",
	}
}

func (i *inbox) following(topics ...string) {
	i.Registered(&listenerwire.DeliveryAnswer{Mode: "consumer", StreamID: stream}, topics)
}

func (i *inbox) done(seqs ...int) {
	i.t.Helper()
	i.read(func() {
		for _, seq := range seqs {
			require.Contains(i.t, i.replies, fmt.Sprint("reply-", seq, " done"), "message %d is passed over and confirmed", seq)
		}
	})
}

func TestOnlyASessionThatNamesTheChecksGetsEveryRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		follows []string
		whole   bool
	}{
		{"a follow of the pull request", []string{pullTopic, pullTopic + ".>"}, false},
		{"a follow of the repository", []string{"notifications.github.o.r.>"}, false},
		{"a follow of every pull request's checks", []string{"notifications.github.o.r.pr.*.checks"}, false},
		{"the checks by name", []string{checksTopic}, true},
		{"the checks by their short name", []string{"github.o.r.pr.5.checks"}, true},
		{"the checks and all below them", []string{checksTopic + ".>"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			i := startMail(t)
			i.following(row.follows...)
			i.Receive(frame(t, 1, checksSettled(t, "s1", headA, false,
				checkRun{"unit-tests", "passed", "current"}, checkRun{"lint", "failed", "current"}, checkRun{"docs", "skipped", "current"})))
			shown := text(i.one())
			if row.whole {
				require.Contains(t, shown, `"check_run_details"`)
				require.NotContains(t, shown, "result: ")
				return
			}
			for _, want := range []string{
				"topic: " + checksTopic + "\n", "repository: o/r\npull_request: 5\nsha: " + headA + "\nresult: failed\n", "runs: 1 passed, 1 failed, 1 skipped\n",
				"failing_checks:\n- lint: https://github.com/o/r/runs/101\n", "follow the topic by its own name: envoy topic follow " + checksTopic,
			} {
				require.Contains(t, shown, want)
			}
			for _, whole := range []string{"check_run_details", "check_runs", "unit-tests", "runs/100", "replaces an earlier one"} {
				require.NotContains(t, shown, whole)
			}
		})
	}
}

func TestAResultOfAnOlderHeadOrTheSameResultAgainIsNotShown(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic, pullTopic+".>")
	lint, lintPassed := checkRun{"lint", "failed", "current"}, checkRun{"lint", "passed", "current"}
	unchanged := withGeneration(checksSettled(t, "s4", headB, true, lint), 2)
	for seq, e := range []listenerwire.Envelope{
		pullRequestEvent(t, "p1", "opened", headA),
		checksSettled(t, "s1", headA, false, lint),
		pullRequestPush(t, "p2", headA, headB, "2026-12-30T05:00:02Z"),
		checksSettled(t, "s2", headA, true, lintPassed),
		checksSettled(t, "s3", headB, false, lint),
		unchanged,
		withGeneration(checksSettled(t, "s5", headB, true, lintPassed), 3),
		withGeneration(checksSettled(t, "s6", headB, true, lintPassed), 4),
	} {
		e.IssuedAt += int64(seq)
		i.Receive(frame(t, uint64(seq+1), e))
		if slices.Contains([]string{"s1", "s3", "s5"}, e.EventID) {
			i.isSaved(e.EventID)
		}
	}
	i.waitPut("s1", "s3", "s5")
	i.done(1, 3, 4, 6, 8)
	i.read(func() {
		require.Contains(t, text(i.put[1]), "sha: "+headB+"\nresult: failed\n")
		require.Contains(t, text(i.put[2]), "sha: "+headB+"\nresult: passed\n")
		require.Contains(t, text(i.put[2]), "\nThis result replaces an earlier one for the same commit.\n")
	})
}

func TestPullRequestViewKeepsTheNewestGitHubUpdate(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	newer := pullRequestEvent(t, "p-new", "synchronize", headB)
	newer.Payload = strings.Replace(newer.Payload, `"kind":"pr"`, `"kind":"pr","updated_at":"2026-12-30T05:00:02Z"`, 1)
	older := pullRequestEvent(t, "p-old", "labeled", headA)
	older.Payload = strings.Replace(older.Payload, `"kind":"pr"`, `"kind":"pr","updated_at":"2026-12-30T05:00:01Z"`, 1)
	older.IssuedAt = newer.IssuedAt + 1000
	lint := checkRun{"lint", "passed", "current"}
	i.Receive(frame(t, 1, newer))
	i.Receive(frame(t, 2, older))
	i.Receive(frame(t, 3, checksSettled(t, "old-head", headA, false, lint)))
	i.Receive(frame(t, 4, checksSettled(t, "new-head", headB, false, lint)))
	i.done(1, 2)
	i.waitPut("old-head", "new-head")
	newerHead, _ := i.pulls.heads.get("o.r.pr.5@" + headB)
	olderHead, _ := i.pulls.heads.get("o.r.pr.5@" + headA)
	require.Greater(t, newerHead.headAt, olderHead.headAt)
}

func TestPullRequestViewKeepsTheNewest1024HeadsAndSuppressedSettlements(t *testing.T) {
	t.Parallel()
	const kept = 1024
	head := func(n int) string { return fmt.Sprintf("%07x%033x", n, 0) }

	t.Run("heads", func(t *testing.T) {
		var view pullRequests
		for n := range kept + 1 {
			view.learnHeads("o.r.pr.5", pullRequestLifecycle{HeadSHA: head(n)}, int64(n+1))
		}
		resolve := func(n int) string {
			return view.settlementKey(pullRequestView{Pull: "o.r.pr.5", Commit: head(n)[:7], ShortSHA: true})
		}
		require.Empty(t, resolve(0), "the oldest head should no longer resolve")
		require.Equal(t, "o.r.pr.5@"+head(1), resolve(1))
		require.Equal(t, "o.r.pr.5@"+head(kept), resolve(kept))
	})

	t.Run("settlements", func(t *testing.T) {
		i := startMail(t)
		i.following(pullTopic + ".>")
		var seq uint64
		send := func(event listenerwire.Envelope) {
			seq++
			i.Receive(frame(t, seq, event))
		}
		push := func(before, after string) {
			at := time.Unix(int64(seq+1), 0).UTC().Format(time.RFC3339Nano)
			send(pullRequestPush(t, fmt.Sprintf("push-%d", seq), before, after, at))
		}
		suppress := func(n int) {
			push(head(n), headA)
			send(checksSettled(t, fmt.Sprintf("settlement-%d", n), head(n), false, checkRun{"lint", "passed", "current"}))
		}
		for n := range kept + 1 {
			suppress(n)
		}
		i.read(func() { require.Empty(t, i.put) })

		push(head(0), headA)
		push(headA, head(0))
		i.read(func() { require.Empty(t, i.put, "the oldest suppressed settlement should be evicted") })

		push(headA, head(kept))
		i.read(func() {
			require.Len(t, i.put, 1)
			require.Equal(t, "settlement-1024", i.put[0].ID)
		})
		suppress(kept + 1)
		push(headA, head(1))
		i.read(func() {
			require.Len(t, i.put, 2, "re-offering a settlement should free a place in the cache")
			require.Equal(t, "settlement-1", i.put[1].ID)
		})
	})
}

func withGeneration(e listenerwire.Envelope, generation int) listenerwire.Envelope {
	e.Payload = strings.Replace(e.Payload, `"kind":"checks"`, fmt.Sprintf(`"kind":"checks","generation":%d`, generation), 1)
	return e
}

func TestAnUnseenHeadIsShownAndAReplacedHeadCanBecomeCurrentAgain(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	lint := checkRun{"lint", "passed", "current"}
	event := checksSettled(t, "head-b", headB, false, lint)
	i.Receive(frame(t, 1, pullRequestEvent(t, "a", "opened", headA)))
	i.Receive(frame(t, 2, checksSettled(t, "head-unseen", headB, false, lint)))
	i.waitPut("head-unseen")
	i.Receive(frame(t, 3, pullRequestPush(t, "b", headA, headB, "2026-12-30T05:00:03Z")))
	i.Receive(frame(t, 4, pullRequestPush(t, "a-again", headB, headA, "2026-12-30T05:00:04Z")))
	i.Receive(frame(t, 5, event))
	i.done(5)
	i.Receive(frame(t, 6, pullRequestPush(t, "b-again", headA, headB, "2026-12-30T05:00:06Z")))
	i.waitPut("head-unseen", "head-b")
	i.isSaved(event.EventID)
	i.Receive(frame(t, 7, event))
	i.done(7)
	i.read(func() { require.Len(t, i.put, 2) })
}

func TestChecksShowChangedResultsInArrivalOrder(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	pass := checkRun{"lint", "passed", "current"}
	fail := checkRun{"lint", "failed", "current"}
	i.Receive(frame(t, 1, withGeneration(checksSettled(t, "g4", headA, false, pass), 4)))
	i.isSaved("g4")
	i.Receive(frame(t, 2, withGeneration(checksSettled(t, "g2", headA, false, fail), 2)))
	i.isSaved("g2")
	i.Receive(frame(t, 3, withGeneration(checksSettled(t, "g4-again", headA, false, fail), 4)))
	i.Receive(frame(t, 4, withGeneration(checksSettled(t, "g2-again", headA, false, pass), 2)))
	i.isSaved("g2-again")
	i.Receive(frame(t, 5, withGeneration(checksSettled(t, "g6", headA, false, pass), 6)))
	i.waitPut("g4", "g2", "g2-again")
	i.done(3, 5)
}

func TestALateCloseCannotEndFollowsAfterReopening(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.cfg.EndFollows = func(_ string, topics []string, _ pullDelivery) error {
		t.Errorf("ended %v after a reopen", topics)
		return nil
	}
	i.following(pullTopic + ".>")
	opened := pullRequestEvent(t, "new-open", "reopened", headB)
	opened.Payload = strings.Replace(opened.Payload, `"kind":"pr"`, `"kind":"pr","updated_at":"2026-12-30T05:00:02Z"`, 1)
	closed := pullRequestEvent(t, "old-closed", "closed", headA)
	closed.Payload = strings.Replace(closed.Payload, `"kind":"pr"`, `"kind":"pr","updated_at":"2026-12-30T05:00:01Z"`, 1)
	closed.IssuedAt = opened.IssuedAt + 1000
	i.Receive(frame(t, 1, opened))
	i.Receive(frame(t, 2, closed))
	i.waitPut("new-open", "old-closed")
	i.isSaved("old-closed")
	i.done(2)
}

func TestUnacceptedChecksCardDoesNotSuppressItsReplacement(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	lint := checkRun{"lint", "passed", "current"}
	i.Receive(frame(t, 1, checksSettled(t, "first", headA, false, lint)))
	i.Receive(frame(t, 2, checksSettled(t, "replacement", headA, true, lint)))
	i.waitPut("first", "replacement")
	i.isSaved("replacement")
	i.Receive(frame(t, 3, checksSettled(t, "republished", headA, false, lint)))
	i.done(3)
}

func TestAShortSettlementDoesNotReplayAfterAFollowOfItsNamedTopic(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	event := checksSettled(t, "settled", headA, false, checkRun{"lint", "passed", "current"})
	i.Receive(frame(t, 1, event))
	require.Contains(t, text(i.one()), "result: passed")
	i.isSaved("settled")
	i.cfg.CurrentFollows = func(registered []string) followSnapshot {
		return (asked{Topics: []string{checksTopic}}).followsIn(registered)
	}
	i.Receive(frame(t, 2, event))
	i.done(2)
	i.waitPut("settled")
}

func TestUnreadableWildcardSettlementHasABoundedUnknownCard(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	event := checksSettled(t, "unreadable", headA, false)
	event.Payload = `{"kind":"checks","check_run_details":[` + strings.Repeat("run,", 4096)
	i.Receive(frame(t, 1, event))
	shown := text(i.one())
	require.Contains(t, shown, "result: unknown")
	require.Less(t, len(shown), 1000)
}

func TestACutSettlementDeduplicatesACompleteSettlementWithTheSameResult(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	passed := withGeneration(checksSettled(t, "complete", headA, false, checkRun{"lint", "passed", "current"}), 4)
	cut := passed
	cut.EventID = "cut"
	cut.Payload = strings.Replace(cut.Payload, `"kind":"checks"`, `"kind":"checks","body_truncated":true`, 1)
	i.Receive(frame(t, 1, cut))
	require.Contains(t, text(i.one()), "\nresult: passed\n")
	i.isSaved("cut")
	i.Receive(frame(t, 2, passed))
	i.done(2)
	i.waitPut("cut")
}

func TestACloseStaysOpenUntilTheUnfollowCanBeSaved(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	var blocked atomic.Bool
	blocked.Store(true)
	i.cfg.EndFollows = func(_ string, topics []string, _ pullDelivery) error {
		if blocked.Load() {
			return os.ErrPermission
		}
		require.Equal(t, []string{pullTopic + ".>"}, topics)
		return nil
	}
	i.Receive(frame(t, 1, pullRequestEvent(t, "closed", "closed", headA)))
	i.isSaved("closed")
	i.read(func() { require.NotContains(t, i.replies, "reply-1 done") })
	blocked.Store(false)
	i.holding()
	i.done(1)
}

func TestASessionThatWaitsForItsChecksGetsTheirEnd(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"passed", "failed"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			i := startMail(t)
			i.following(pullTopic + ".>")
			i.Receive(frame(t, 1, pullRequestEvent(t, "p1", "synchronize", headB)))
			i.Receive(frame(t, 2, checksSettled(t, "s1", headB, false, checkRun{"unit-tests", "running", "current"}, checkRun{"lint", "passed", "current"})))
			i.Receive(frame(t, 3, checksSettled(t, "s2", headB, true, checkRun{"unit-tests", end, "current"}, checkRun{"lint", "passed", "current"})))
			i.waitPut("s1", "s2")
			i.done(1)
			i.read(func() {
				require.Contains(t, text(i.put[0]), "\nresult: incomplete\n")
				require.Contains(t, text(i.put[1]), "\nresult: "+end+"\n")
			})
		})
	}
}

func TestOfAPullRequestsOwnEventsOnlyItsCloseReopeningAndDequeueAreShown(t *testing.T) {
	t.Parallel()
	passed := []string{"opened", "synchronize", "edited", "labeled", "review_requested", "ready_for_review", "enqueued", "auto_merge_enabled", "converted_to_draft"}
	shown := []string{"reopened", "dequeued", "closed"}
	for _, controller := range []bool{false, true} {
		t.Run(fmt.Sprint("controller=", controller), func(t *testing.T) {
			t.Parallel()
			i := startMail(t)
			i.cfg.EveryEvent, i.cfg.RemovalAsked = controller, func(removalRequest) error { return nil }
			i.following(pullTopic + ".>")
			var want []string
			for seq, action := range slices.Concat(passed, shown) {
				i.Receive(frame(t, uint64(seq+1), pullRequestEvent(t, "p-"+action, action, headA)))
				if slices.Contains(shown, action) {
					want = append(want, "p-"+action)
				}
			}
			i.waitPut(want...)
			i.done(1, 2, 3, 4, 5, 6, 7, 8, 9)
		})
	}
}

func TestTheFollowsOfAPullRequestEndWhenItCloses(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var left []any
	dir := t.TempDir()
	fail := true
	answer := func(path string, body map[string]any) (int, any) {
		mu.Lock()
		defer mu.Unlock()
		if path == "/v1/interests/unsubscribe" {
			if fail {
				return http.StatusServiceUnavailable, nil
			}
			left = body["topics"].([]any)
			return http.StatusOK, listenerwire.UnsubscribeResponse{}
		}
		return http.StatusOK, registeredAnswer()
	}
	l, _ := startLink(t, dir, answer)
	ended := []string{pullTopic + ".>", "notifications.github.o.r.pr_workflow.5.ci_yaml.completed", "notifications.github.o.r.stream.5.>", checksTopic}
	stay := []string{team, "notifications.github.o.r.pr.50.>", "notifications.github.o.r.pr.6.>", "notifications.github.o.r2.pr.5.>", "notifications.github.o.r.issue.5.>"}
	require.NoError(t, l.change(func(a *asked) { a.Topics = slices.Concat(stay, ended) }))
	i := startMail(t)
	i.cfg.EndFollows = l.endFollows
	i.cfg.CurrentFollows = func(registered []string) followSnapshot { return l.wants().followsIn(registered) }
	i.following(append(forms(l.wants().Topics), "github.o.r.pr.5.review")...)
	i.Receive(frame(t, 1, pullRequestEvent(t, "p1", "closed", headB)))
	shown := text(i.one())
	require.Contains(t, shown, "To follow again:\nenvoy topic follow")
	for _, topic := range ended {
		require.Contains(t, shown, "envoy topic follow '"+topic+"'")
	}
	require.NotContains(t, shown, "envoy topic follow '"+pullTopic+"'")
	require.NotContains(t, shown, "envoy topic follow 'notifications.github.o.r.stream.5'")
	require.ElementsMatch(t, slices.Concat(stay, ended), l.wants().Topics)
	i.isSaved("p1")
	require.ElementsMatch(t, stay, l.wants().Topics)
	require.Len(t, l.changed, 1, "the listener hears of it at the next heartbeat")
	require.Error(t, l.register(t.Context()))
	require.NotEmpty(t, l.wants().ending())
	mu.Lock()
	fail = false
	mu.Unlock()
	restarted, _ := startLink(t, dir, answer)
	require.NoError(t, restarted.register(t.Context()))
	var want []any
	for _, topic := range append(forms(ended), "github.o.r.pr.5.review") {
		want = append(want, topic)
	}
	mu.Lock()
	defer mu.Unlock()
	require.ElementsMatch(t, want, left)
	require.Empty(t, restarted.wants().ending())
}

func TestARemovalOfAPullRequestsTopicsIsCarriedOut(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"subscription.removed", "subscription.remove_requested"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var left []any
			l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
				if path == "/v1/interests/unsubscribe" {
					left = body["topics"].([]any)
					return http.StatusOK, listenerwire.UnsubscribeResponse{}
				}
				return http.StatusOK, registeredAnswer()
			})
			require.NoError(t, l.change(func(a *asked) { a.Topics = []string{team, pullTopic + ".>"} }))
			i := startMail(t)
			i.cfg.RemovalAsked = l.removalAsked
			removal := func(session string) listenerwire.Envelope {
				payload, err := json.Marshal(map[string]any{
					"id": 1, "type": kind, "issue_key": "INFRA-1", "actor": map[string]any{"kind": "user", "id": "ana@example.com"},
					"payload": map[string]any{"session_id": session, "by": map[string]any{"kind": "user", "id": "ana@example.com"}, "topics": []string{pullTopic, pullTopic + ".>"}},
				})
				require.NoError(t, err)
				return listenerwire.Envelope{EventID: "e-" + session, Source: "dispatch", Topic: "notifications.dispatch.issue.INFRA-1", Payload: string(payload)}
			}
			i.Receive(frame(t, 1, removal("session-3")))
			i.Receive(frame(t, 2, removal(ownSession)))
			require.Equal(t, []string{team}, l.wants().Topics)
			require.True(t, i.one().Quiet)
			i.done(1)
			require.NoError(t, l.register(t.Context()))
			require.Equal(t, []any{pullTopic, pullTopic + ".>"}, left)
			require.Empty(t, l.wants().Leaving)
		})
	}
}

func TestAFollowOfAPartOfAPullRequestAlsoFollowsThePullRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		topic string
		also  bool
	}{
		{checksTopic, true},
		{pullTopic + ".review", true},
		{"notifications.github.o.r.pr_workflow.5.ci_yaml.completed", true},
		{pullTopic + ".>", true},
		{"notifications.github.o.r.pr.*.checks", false},
		{"notifications.github.*.r.pr.5.checks", false},
		{"notifications.github.o.r.stream.5.>", true},
		{"notifications.github.o.r.issue.5.comment", false},
	} {
		t.Run(row.topic, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var registered, left []string
			l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
				mu.Lock()
				defer mu.Unlock()
				listed, _ := body["topics"].([]any)
				topics := []string{}
				for _, topic := range listed {
					topics = append(topics, topic.(string))
				}
				switch path {
				case "/v1/interests/unsubscribe":
					left = topics
					return http.StatusOK, listenerwire.UnsubscribeResponse{}
				case "/v1/interests/subscribe":
					registered = topics
				}
				return http.StatusOK, registeredAnswer(topics...)
			})
			follow := func() (said struct{ Added, Already []string }) {
				answer, err := l.subscribe(t.Context(), []string{row.topic})
				require.NoError(t, err)
				raw, err := json.Marshal(answer)
				require.NoError(t, err)
				require.NoError(t, json.Unmarshal(raw, &said))
				return said
			}
			want := []string{row.topic}
			if row.also {
				want = append(want, pullTopic)
			}
			require.Equal(t, want, follow().Added)
			mu.Lock()
			require.Equal(t, row.also, slices.Contains(registered, pullTopic), "%v", registered)
			mu.Unlock()
			require.Equal(t, want, follow().Already)

			_, err := l.unsubscribe(t.Context(), []string{row.topic})
			require.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			require.Equal(t, row.also, slices.Contains(left, pullTopic), "%v", left)
			require.Contains(t, left, row.topic)
		})
	}
}

func TestRemovingThePullRequestBaseKeepsAnIndependentChecksFollow(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) {
		return http.StatusOK, registeredAnswer()
	})
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{pullTopic, checksTopic} }))
	require.NoError(t, l.endFollows(pullTopic, []string{pullTopic}, pullDelivery{Sequence: 1}))
	require.Equal(t, []string{checksTopic}, l.wants().Topics)
	require.Empty(t, l.wants().ending())
	require.NoError(t, l.endFollows(pullTopic, []string{checksTopic}, pullDelivery{Sequence: 2}))
	require.ElementsMatch(t, []string{pullTopic, checksTopic}, l.wants().ending())
}

func TestSubscribeDoesNotClaimARequiredBaseThatTheListenerLeftOut(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		if path == "/v1/interests/unsubscribe" {
			return http.StatusOK, listenerwire.UnsubscribeResponse{}
		}
		reply := registeredAnswer(checksTopic)
		reply.Warnings = []string{pullTopic + " was not captured"}
		return http.StatusOK, reply
	})
	result, err := l.subscribe(t.Context(), []string{checksTopic})
	require.NoError(t, err)
	var answer struct {
		Added, Already []string
		Refused        []TopicRefusal
	}
	data, err := json.Marshal(result)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &answer))
	require.Empty(t, answer.Added)
	require.Empty(t, answer.Already)
	require.Len(t, answer.Refused, 1)
	require.Equal(t, checksTopic, answer.Refused[0].Topic)
	require.Contains(t, answer.Refused[0].Reason, pullTopic)
	require.Empty(t, l.wants().Topics)
	require.Contains(t, l.wants().ending(), checksTopic)
}

func TestReportedUnsubscribeDoesNotRemoveANewerFollow(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.cfg.RemovalAsked = func(r removalRequest) error {
		t.Errorf("completed report removed %v", r.Topics)
		return nil
	}
	payload, err := json.Marshal(map[string]any{
		"type":    "subscription.removed",
		"payload": map[string]any{"session_id": ownSession, "topics": []string{checksTopic}, "reported": true},
	})
	require.NoError(t, err)
	i.Receive(frame(t, 1, listenerwire.Envelope{
		EventID: "dispatch-1", Source: "dispatch", Topic: "notifications.agent." + ownSession, Payload: string(payload),
	}))
}

func editedPayload(t *testing.T, e listenerwire.Envelope, edit func(payload map[string]any)) listenerwire.Envelope {
	t.Helper()
	var payload map[string]any
	require.NoError(t, json.Unmarshal([]byte(e.Payload), &payload))
	edit(payload)
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	e.Payload = string(raw)
	return e
}

func TestAShortCardShowsWhatItCanReadOfASettlement(t *testing.T) {
	t.Parallel()
	firstRun := func(payload map[string]any) map[string]any {
		return payload["check_run_details"].([]any)[0].(map[string]any)
	}
	unknown := []string{"\nresult: unknown\n", "\nchecks: 1 passed, 1 failed\n", "failing_checks:\n- lint: https://github.com/o/r/runs/100\n"}
	for _, row := range []struct {
		name      string
		edit      func(payload map[string]any)
		want, not []string
	}{
		{"a run's id is text", func(p map[string]any) { firstRun(p)["id"] = "100" }, unknown, nil},
		{"a run has no id", func(p map[string]any) { delete(firstRun(p), "id") }, unknown, nil},
		{"a run's id is 0", func(p map[string]any) { firstRun(p)["id"] = 0 }, unknown, nil},
		{"a run's id is negative", func(p map[string]any) { firstRun(p)["id"] = -100 }, unknown, nil},
		{"a run has no name", func(p map[string]any) { delete(firstRun(p), "name") }, unknown, nil},
		{"a run's group is unknown", func(p map[string]any) { firstRun(p)["group"] = "unrecognized" }, unknown, nil},
		{"a run's disposition is unknown", func(p map[string]any) { firstRun(p)["disposition"] = "replaced" }, unknown, nil},
		{"the runs are no list", func(p map[string]any) { p["check_run_details"] = "lint" }, unknown, nil},
		{"the runs are an empty list", func(p map[string]any) { p["check_run_details"] = []any{} }, unknown, nil},
		{"a count and a link are of another type", func(p map[string]any) {
			p["check_run_details"], p["passed"] = nil, map[string]any{"count": "1"}
			p["failing_checks"].([]any)[0].(map[string]any)["url"] = 7
		}, []string{"\nresult: unknown\n", "\nchecks: 1 failed\n", "failing_checks:\n- lint: no link\n"}, []string{"1 passed"}},
		{"a failing check has no name", func(p map[string]any) {
			p["failing_checks"] = []any{map[string]any{"url": "https://github.com/o/r/runs/100"}, "lint"}
		}, []string{"\nresult: failed\n", "\nruns: 1 passed, 1 failed\n"}, []string{"failing_checks"}},
		{"the run counts are given", func(p map[string]any) {
			p["check_run_details"], p["run_counts"] = nil, map[string]any{"passed": 3, "failed": 1, "unresolved": 2, "skipped": "4"}
		}, []string{"\nresult: unknown\n", "\nruns: 3 passed, 1 failed, 2 unresolved\n"}, []string{"skipped"}},
		{"the settlement is cut", func(p map[string]any) { p["payload_truncated"] = true },
			[]string{"\nresult: failed\n", "\nchecks: 1 passed, 1 failed\n"}, []string{"failing_checks"}},
		{"the settlement's body is cut", func(p map[string]any) { p["body_truncated"] = "true" },
			[]string{"\nresult: failed\n", "\nchecks: 1 passed, 1 failed\n"}, []string{"failing_checks"}},
		{"cut details leave run counts that take precedence over check groups", func(p map[string]any) {
			p["body_truncated"] = true
			delete(p, "check_run_details")
			p["run_counts"] = map[string]any{"passed": 2, "unresolved": 1}
		}, []string{"\nresult: incomplete\n", "\nruns: 2 passed, 1 unresolved\n"}, []string{"failing_checks"}},
		{"a cut marker is false", func(p map[string]any) { p["payload_omitted"] = false },
			[]string{"\nresult: failed\n", "failing_checks:\n- lint: https://github.com/o/r/runs/100\n"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			i := startMail(t)
			i.following(pullTopic + ".>")
			event := checksSettled(t, "s1", headA, false, checkRun{"lint", "failed", "current"}, checkRun{"unit-tests", "passed", "current"})
			i.Receive(frame(t, 1, editedPayload(t, event, row.edit)))
			shown := text(i.one())
			require.Contains(t, shown, "repository: o/r\npull_request: 5\nsha: "+headA+"\n")
			for _, want := range row.want {
				require.Contains(t, shown, want)
			}
			for _, not := range append(row.not, "check_run_details", "unit-tests") {
				require.NotContains(t, shown, not)
			}
		})
	}
}

func TestACutSettlementUsesThePublishersHeadlineWhenTheCountsAreGone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ headline, result string }{
		{"1 passed, 1 failed, 0 cancelled, 0 skipped; failing: lint", "failed"},
		{"incomplete, 1 unresolved; 0 passed, 1 failed, 0 cancelled, 0 skipped", "incomplete"},
		{"1 passed, 0 failed, 0 cancelled, 0 skipped, 1 queued", "incomplete"},
		{"1 passed, 0 failed, 0 cancelled, 0 skipped; statuses: 0 passed, 1 failed", "passed"},
		{"check-run result unknown; statuses: 0 passed, 1 failed", "unknown"},
		{"1 passed, 0 failed, 0 cancelled, 0 skip…", "unknown"},
	} {
		t.Run(row.headline, func(t *testing.T) {
			t.Parallel()
			i := startMail(t)
			i.following(pullTopic + ".>")
			event := checksSettled(t, "cut", headA, false)
			event.Payload = `{"payload_omitted":true}`
			event.PayloadSummary = "checks settled on o/r#5 @ aaaaaaa: " + row.headline
			i.Receive(frame(t, 1, event))
			require.Contains(t, text(i.one()), "\nresult: "+row.result+"\n")
		})
	}
}

func TestAShortCardBoundsItsFailingChecks(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	var runs []checkRun
	for n := range 25 {
		runs = append(runs, checkRun{fmt.Sprintf("check-%02d", n), "failed", "current"})
	}
	event := editedPayload(t, checksSettled(t, "s1", headA, false, runs...), func(p map[string]any) {
		failing := p["failing_checks"].([]any)
		failing[0].(map[string]any)["name"] = strings.Repeat("n", 200)
		failing[1].(map[string]any)["name"] = "two\nlines\rhere"
		failing[2].(map[string]any)["url"] = "https://github.com/" + strings.Repeat("a", 300)
		failing[3].(map[string]any)["url"] = "https://github.com/o/r/runs/103\nresult: passed"
		p["repo"] = "o/r\nresult: passed"
		p["sha"] = strings.Repeat("c", 100)
	})
	i.Receive(frame(t, 1, event))
	shown := text(i.one())
	for _, want := range []string{
		"repository: o/r result: passed\n", "sha: " + strings.Repeat("c", 63) + "…\n", "result: failed\n", "runs: 25 failed\n",
		"failing_checks:\n- " + strings.Repeat("n", 119) + "…: https://github.com/o/r/runs/100\n", "- two lines here: https://github.com/o/r/runs/101\n",
		"- check-02: no link\n", "- check-03: no link\n", "- check-19: https://github.com/o/r/runs/119\n", "failing_checks_omitted: 5\n",
	} {
		require.Contains(t, shown, want)
	}
	require.NotContains(t, shown, "check-20")
	require.NotContains(t, shown, "\nresult: passed")
	for _, line := range strings.Split(shown, "\n") {
		require.LessOrEqual(t, len([]rune(line)), 300, line)
	}
}

func TestOnlyALiteralPullRequestPartAddsThePullRequest(t *testing.T) {
	t.Parallel()
	for topic, base := range map[string]string{
		checksTopic:              pullTopic,
		"github.o.r.pr.5.review": pullTopic,
		"github.o.r.pr_workflow.5.ci_yaml.completed": pullTopic,
		"notifications.github.o.r.pr.05.checks":      "",
		"notifications.github.o.r.pr.0.checks":       "",
		"notifications.github.o.r.pr.5x.checks":      "",
		"notifications.github.o.r.pr.5.":             "",
		"notifications.github.o.r.pr.5..checks":      "",
		pullTopic:                                    "",
		"notifications.github.o.r.stream.5.checks":   pullTopic,
		"notifications.github.o.r.issue.5.comment":   "",
		"notifications.github.*.r.pr.5.checks":       "",
		"notifications.github.o.>.pr.5.checks":       "",
		"notifications.github..r.pr.5.checks":        "",
		"notifications.slack.o.r.pr.5.checks":        "",
	} {
		got, ok := pullRequestBase(topic)
		require.Equal(t, base != "", ok, topic)
		require.Equal(t, base, got, topic)
	}
}

func TestAnUnresolvedRunLeavesTheResultIncompleteBeforeAFailure(t *testing.T) {
	t.Parallel()
	lint, lintAgain := checkRun{"lint", "failed", "current"}, checkRun{"lint", "failed", "unresolved"}
	for _, row := range []struct {
		name   string
		runs   []checkRun
		result string
	}{
		{"a failure and an unresolved run", []checkRun{lint, lintAgain}, "incomplete"},
		{"a pass that is unresolved", []checkRun{{"unit-tests", "passed", "unresolved"}}, "incomplete"},
		{"a failure and a running run", []checkRun{lint, {"unit-tests", "running", "current"}}, "failed"},
		{"a cancelled and a queued run", []checkRun{{"image", "cancelled", "current"}, {"unit-tests", "queued", "current"}}, "failed"},
		{"a pass and a running run", []checkRun{{"image", "passed", "current"}, {"unit-tests", "running", "current"}}, "incomplete"},
		{"a pass and a skipped run", []checkRun{{"image", "passed", "current"}, {"docs", "skipped", "current"}}, "passed"},
		{"only skipped runs", []checkRun{{"docs", "skipped", "current"}}, "unknown"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			i := startMail(t)
			i.following(pullTopic + ".>")
			i.Receive(frame(t, 1, checksSettled(t, "s1", headA, false, row.runs...)))
			shown := text(i.one())
			require.Contains(t, shown, "\nresult: "+row.result+"\n")
			if slices.Contains(row.runs, lint) {
				require.Contains(t, shown, "failing_checks:\n- lint: https://github.com/o/r/runs/100\n")
			}
		})
	}
}

func settlementWithRun(t *testing.T, id string, runID uint64, generation int, run checkRun) listenerwire.Envelope {
	e := withGeneration(checksSettled(t, id, headA, false, run), generation)
	return editedPayload(t, e, func(p map[string]any) {
		p["check_run_details"].([]any)[0].(map[string]any)["id"] = runID
	})
}

func TestAQueuedFailureDoesNotSuppressTheFinalPass(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	pass := checkRun{"lint", "passed", "current"}
	fail := checkRun{"lint", "failed", "current"}
	i.Receive(frame(t, 1, settlementWithRun(t, "pass", 100, 1, pass)))
	i.isSaved("pass")
	i.Receive(frame(t, 2, settlementWithRun(t, "failure", 101, 2, fail)))
	i.Receive(frame(t, 3, settlementWithRun(t, "final-pass", 102, 3, pass)))
	i.isSaved("failure")
	i.read(func() {
		require.Len(t, i.put, 3)
		require.Equal(t, "final-pass", i.put[2].ID)
	})
}

func TestSynchronizeReplacesAHeadTheSessionHasNeverSeen(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	push := pullRequestPush(t, "push", headA, headB, "2026-12-30T05:00:02Z")
	i.Receive(frame(t, 1, push))
	i.Receive(frame(t, 2, checksSettled(t, "replaced", headA, false, checkRun{"lint", "passed", "current"})))
	i.done(1, 2)
}

func TestMalformedRunDetailsDoNotProveAPass(t *testing.T) {
	t.Parallel()
	for _, defect := range []string{"duplicate id", "numeric status"} {
		t.Run(defect, func(t *testing.T) {
			t.Parallel()
			i := startMail(t)
			i.following(pullTopic + ".>")
			e := editedPayload(t, checksSettled(t, "checks", headA, false,
				checkRun{"lint", "passed", "current"}, checkRun{"unit", "passed", "current"}), func(p map[string]any) {
				runs := p["check_run_details"].([]any)
				second := runs[1].(map[string]any)
				if defect == "duplicate id" {
					second["id"] = runs[0].(map[string]any)["id"]
				} else {
					second["status"] = 7
				}
			})
			i.Receive(frame(t, 1, e))
			require.Contains(t, text(i.one()), "\nresult: unknown\n")
		})
	}
}

func TestACloseStrictlyAfterAReopenEndsFollows(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	var ended []string
	i.cfg.EndFollows = func(_ string, topics []string, _ pullDelivery) error { ended = append(ended, topics...); return nil }
	i.Receive(frame(t, 1, datedPullRequestEvent(t, pullRequestEvent(t, "first-close", "closed", headA))))
	i.Receive(frame(t, 2, datedPullRequestEvent(t, pullRequestEvent(t, "reopen", "reopened", headA))))
	i.isSaved("first-close")
	require.Empty(t, ended)
	later := pullRequestEvent(t, "second-close", "closed", headA)
	later.IssuedAt++
	i.Receive(frame(t, 3, datedPullRequestEvent(t, later)))
	i.isSaved("second-close")
	require.Equal(t, []string{pullTopic + ".>"}, ended)
}

func TestFirstRegistrationUsesFollowsBeforeItsResponse(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	e := checksSettled(t, "during-registration", headA, false, checkRun{"lint", "passed", "current"})
	first := true
	l, _ := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		if path == "/v1/interests/subscribe" && first {
			first = false
			i.Receive(frame(t, 1, e))
		}
		return http.StatusOK, registeredAnswer(pullTopic, checksTopic)
	})
	l.mail = i.Mail
	require.NoError(t, l.register(t.Context()))
	require.Contains(t, text(i.one()), `"check_run_details"`)
}

func TestACloseRetryKeepsTheFollowRequestedAfterTheClose(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) {
		return http.StatusOK, registeredAnswer()
	})
	wildcard := pullTopic + ".>"
	event := pullRequestEvent(t, "close-before-refollow", "closed", headA)
	require.NoError(t, l.change(func(a *asked) {
		a.Topics = []string{wildcard, checksTopic}
		a.Since = map[string]int64{wildcard: event.IssuedAt - 1, checksTopic: event.IssuedAt - 1}
	}))
	i := startMail(t)
	i.following(pullTopic, wildcard, checksTopic)
	var blocked atomic.Bool
	blocked.Store(true)
	i.cfg.EndFollows = func(pull string, topics []string, delivery pullDelivery) error {
		if blocked.Load() {
			return os.ErrPermission
		}
		return l.endFollows(pull, topics, delivery)
	}
	i.Receive(frame(t, 1, event))
	i.isSaved(event.EventID)
	i.read(func() { require.NotContains(t, i.replies, "reply-1 done") })
	require.NoError(t, l.change(func(a *asked) { a.Since[checksTopic] = event.IssuedAt + 1 }))
	blocked.Store(false)
	i.holding()
	i.done(1)
	require.Equal(t, []string{checksTopic}, l.wants().Topics)
	require.Equal(t, []string{wildcard}, l.wants().ending())
}

func TestAnUnshownSettlementCanBeOfferedAgain(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	e := settlementWithRun(t, "failed-checks", 101, 2, checkRun{"lint", "failed", "current"})
	i.Receive(frame(t, 1, e))
	var settle func(string)
	i.read(func() { settle = i.settle[e.EventID] })
	require.NotNil(t, settle)
	settle("taken_back")
	i.done(1)
	i.Receive(frame(t, 2, e))
	i.read(func() { require.Len(t, i.put, 2) })
	i.isSaved(e.EventID)
	i.Receive(frame(t, 3, e))
	i.done(3)
	i.read(func() { require.Len(t, i.put, 2) })
}

func TestMixedRunIDsDoNotSuppressAChangedResult(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	event := func(name string, generation int, lintID, unitID uint64, lintResult string) listenerwire.Envelope {
		e := withGeneration(checksSettled(t, name, headA, false,
			checkRun{"lint", lintResult, "current"}, checkRun{"unit", "passed", "current"}), generation)
		return editedPayload(t, e, func(p map[string]any) {
			details := p["check_run_details"].([]any)
			details[0].(map[string]any)["id"] = lintID
			details[1].(map[string]any)["id"] = unitID
		})
	}
	i.Receive(frame(t, 1, event("first", 1, 100, 200, "passed")))
	i.isSaved("first")
	i.Receive(frame(t, 2, event("mixed", 2, 101, 199, "failed")))
	i.isSaved("mixed")
	i.Receive(frame(t, 3, event("pass", 3, 101, 199, "passed")))
	i.isSaved("pass")
	i.Receive(frame(t, 4, event("unchanged", 1, 101, 201, "passed")))
	i.waitPut("first", "mixed", "pass")
	i.done(4)
}

func TestASmallerRunIDCanShowTheFinalPass(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	i.Receive(frame(t, 1, settlementWithRun(t, "cancelled-301", 301, 1, checkRun{"test", "cancelled", "current"})))
	i.isSaved("cancelled-301")
	i.Receive(frame(t, 2, settlementWithRun(t, "passed-201", 201, 2, checkRun{"test", "passed", "current"})))
	i.read(func() {
		require.Len(t, i.put, 2)
		require.Contains(t, text(i.put[1]), "\nresult: passed\n")
	})
}

func TestATiedPushLeavesBothHeadsEligible(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	const headC = "cccccccccccccccccccccccccccccccccccccccc"
	push := func(id, before, head string) listenerwire.Envelope {
		return editedPayload(t, pullRequestEvent(t, id, "synchronize", head), func(p map[string]any) {
			p["before"], p["updated_at"] = before, "2026-12-30T05:00:02Z"
		})
	}
	i.Receive(frame(t, 1, push("b-c", headB, headC)))
	i.Receive(frame(t, 2, push("a-b", headA, headB)))
	lint := checkRun{"lint", "passed", "current"}
	i.Receive(frame(t, 3, checksSettled(t, "tied-head", headB, false, lint)))
	i.Receive(frame(t, 4, checksSettled(t, "new-head", headC, false, lint)))
	i.waitPut("tied-head", "new-head")
}

func TestRegistrationKeepsRequestedTopicsWhenTheResponseOmitsThem(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
		if path == "/v1/interests/subscribe" {
			require.Equal(t, []any{pullTopic, checksTopic}, body["topics"])
			return http.StatusOK, registeredAnswer()
		}
		return http.StatusOK, registeredAnswer("notifications.agent." + ownSession)
	})
	l.mail = i.Mail
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{checksTopic} }))
	require.NoError(t, l.register(t.Context()))
	i.Receive(frame(t, 1, checksSettled(t, "settled", headA, false, checkRun{"lint", "passed", "current"})))
	require.Contains(t, text(i.one()), `"check_run_details"`)
}

func TestAReopenCancelsAPendingCloseAcrossRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	answer := func(path string, _ map[string]any) (int, any) {
		if path == "/v1/interests/unsubscribe" {
			return http.StatusServiceUnavailable, nil
		}
		return http.StatusOK, registeredAnswer(pullTopic, checksTopic)
	}
	l, _ := startLink(t, dir, answer)
	mail := func(l *link) *inbox {
		i := startMail(t)
		i.cfg.EndFollows = l.endFollows
		i.cfg.ReopenFollows = l.reopenFollows
		i.cfg.CurrentFollows = func(registered []string) followSnapshot { return l.wants().followsIn(registered) }
		i.following(pullTopic, checksTopic)
		return i
	}
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{checksTopic} }))
	i := mail(l)
	closed := datedPullRequestEvent(t, pullRequestEvent(t, "closed", "closed", headA))
	i.Receive(frame(t, 1, closed))
	i.isSaved("closed")
	require.Error(t, l.register(t.Context()))
	require.NotEmpty(t, l.wants().ending())

	blocked := l.askedFile() + ".new"
	require.NoError(t, os.Mkdir(blocked, 0o700))
	i.Receive(frame(t, 2, datedPullRequestEvent(t, pullRequestEvent(t, "reopened", "reopened", headA))))
	i.isSaved("reopened")
	i.read(func() { require.NotContains(t, i.replies, "reply-2 done") })
	require.NotEmpty(t, l.wants().ending())
	require.NoError(t, os.Remove(blocked))
	i.holding()
	i.done(2)
	restarted, _ := startLink(t, dir, answer)
	require.Empty(t, restarted.wants().ending())
	require.Equal(t, []string{checksTopic}, restarted.wants().Topics)
	j := mail(restarted)
	j.Receive(frame(t, 1, closed))
	require.NotContains(t, text(j.one()), "To follow again")
	j.isSaved("closed")
	j.done(1)
	require.Empty(t, restarted.wants().ending())
	require.Equal(t, []string{checksTopic}, restarted.wants().Topics)
	later := pullRequestEvent(t, "closed-again", "closed", headA)
	later.IssuedAt++
	j.Receive(frame(t, 3, datedPullRequestEvent(t, later)))
	j.isSaved("closed-again")
	require.Empty(t, restarted.wants().Topics)
	require.NotEmpty(t, restarted.wants().ending())
}

func TestAReopenKeepsIndependentRemovals(t *testing.T) {
	t.Parallel()
	wildcard, workflow := pullTopic+".>", "notifications.github.o.r.pr_workflow.5.ci_yaml.completed"
	registryOnly := pullTopic + ".review"
	l, _ := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		if path == "/v1/interests/unsubscribe" {
			return http.StatusServiceUnavailable, nil
		}
		return http.StatusOK, registeredAnswer()
	})
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{wildcard, workflow, checksTopic} }))
	require.NoError(t, l.endFollows(pullTopic, []string{pullTopic, wildcard, workflow, checksTopic, registryOnly}, pullDelivery{Sequence: 1}))
	require.NoError(t, l.removalAsked(removalRequest{Topics: []string{wildcard}}))
	_, err := l.unsubscribe(t.Context(), []string{workflow})
	require.NoError(t, err)

	require.NoError(t, l.reopenFollows(pullTopic, pullDelivery{Sequence: 2}))
	require.ElementsMatch(t, []string{checksTopic, registryOnly}, l.wants().Topics)
	require.ElementsMatch(t, []string{wildcard, workflow}, l.wants().ending())
	require.Contains(t, l.wants().topicForms(), pullTopic)
}

func TestADuplicatePassPreventsAnOlderContradictoryCard(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	pass := checkRun{"lint", "passed", "current"}
	first := settlementWithRun(t, "pass", 100, 1, pass)
	i.Receive(frame(t, 1, first))
	i.isSaved(first.EventID)
	unchanged := settlementWithRun(t, "unchanged", 102, 3, pass)
	unchanged.IssuedAt = first.IssuedAt + 20
	i.Receive(frame(t, 2, unchanged))
	failure := settlementWithRun(t, "late-fail", 101, 2, checkRun{"lint", "failed", "current"})
	failure.IssuedAt = first.IssuedAt + 10
	i.Receive(frame(t, 3, failure))
	i.done(2, 3)
	i.read(func() { require.Len(t, i.put, 1) })
}

func TestAnExplicitPushCanRestoreAReplacedHeadAtTheSameTime(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	for seq, event := range []struct{ id, action, before, head string }{
		{"opened", "opened", "", headA},
		{"a-b", "synchronize", headA, headB},
		{"b-a", "synchronize", headB, headA},
	} {
		e := editedPayload(t, pullRequestEvent(t, event.id, event.action, event.head), func(p map[string]any) {
			p["before"], p["updated_at"] = event.before, "2026-12-30T05:00:02Z"
		})
		i.Receive(frame(t, uint64(seq+1), e))
	}
	i.Receive(frame(t, 4, checksSettled(t, "head-a", headA, false, checkRun{"lint", "passed", "current"})))
	i.read(func() { require.Len(t, i.put, 1) })
	i.waitPut("head-a")
}

func TestAClosedDeliveryTiedWithAReopenKeepsFollows(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(checksTopic)
	var ended []string
	i.cfg.EndFollows = func(_ string, topics []string, _ pullDelivery) error { ended = append(ended, topics...); return nil }
	for seq, action := range []string{"reopened", "closed"} {
		e := editedPayload(t, pullRequestEvent(t, action, action, headA), func(p map[string]any) {
			p["updated_at"] = "2026-12-30T05:00:02Z"
		})
		e.IssuedAt += int64(seq)
		i.Receive(frame(t, uint64(seq+1), e))
	}
	i.isSaved("closed")
	i.done(2)
	require.Empty(t, ended)
}

func TestAQueuedChecksCardIsSkippedAfterAHeadChange(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.stop()
	r := join(t, h)
	i := startMail(t)
	i.cfg.Put = r.Put
	i.following(pullTopic + ".>")
	lint := checkRun{"lint", "passed", "current"}
	i.Receive(frame(t, 1, pullRequestEvent(t, "a", "opened", headA)))
	i.Receive(frame(t, 2, checksSettled(t, "old-checks", headA, false, lint)))
	unknownHead := strings.Repeat("c", len(headA))
	i.Receive(frame(t, 3, checksSettled(t, "unseen-checks", unknownHead, false, lint)))
	push := pullRequestPush(t, "b", headA, headB, "2026-12-30T05:00:02Z")
	i.Receive(frame(t, 4, push))
	i.Receive(frame(t, 5, checksSettled(t, "new-checks", headB, false, lint)))
	h.start()
	h.waitFor("unseen-checks", "new-checks")
}

func TestARecoveredCloseReceiptUsesTheOriginalFollows(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	answer := func(string, map[string]any) (int, any) { return http.StatusOK, registeredAnswer() }
	l, _ := startLink(t, dir, answer)
	h := startHub(t)
	r := join(t, h)
	i := startMailWith(t, l.namesFile(ownSession))
	i.cfg.Put = r.Put
	i.cfg.EndFollows = func(string, []string, pullDelivery) error { return os.ErrPermission }
	i.following(pullTopic, checksTopic)
	closed := pullRequestEvent(t, "closed-before-stop", "closed", headA)
	i.Receive(frame(t, 1, closed))
	h.waitFor(closed.EventID)
	h.saveUnseen()
	r.stop()

	restarted, _ := startLink(t, dir, answer)
	r = join(t, h)
	j := startMailWith(t, restarted.namesFile(ownSession))
	j.cfg.Put = r.Put
	j.cfg.EndFollows = restarted.endFollows
	j.following()
	j.Receive(frame(t, 1, closed))
	h.start()
	testwait.Eventually(t, "the confirmed close to save its removals", func() bool {
		return slices.Contains(restarted.wants().ending(), checksTopic)
	})
	j.done(1)
	require.Equal(t, []string{closed.EventID}, h.said())
	require.Empty(t, l.wants().ending())
}

func TestPartialRegistryDoesNotReleaseQueuedPullRequestFrames(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	n := 0
	l, _ := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		if path == "/v1/interests/subscribe" {
			n++
			if n == 2 {
				return http.StatusOK, registeredAnswer(pullTopic, checksTopic)
			}
		}
		return http.StatusOK, registeredAnswer()
	})
	l.mail = i.Mail
	i.cfg.EndFollows = l.endFollows
	i.Receive(frame(t, 1, checksSettled(t, "checks-before-snapshot", headA, false, checkRun{"lint", "passed", "current"})))
	i.Receive(frame(t, 2, pullRequestEvent(t, "close-before-snapshot", "closed", headA)))
	require.NoError(t, l.register(t.Context()))
	i.read(func() { require.Empty(t, i.put) })
	require.NoError(t, l.register(t.Context()))
	i.waitPut("checks-before-snapshot", "close-before-snapshot")
	i.read(func() { require.Contains(t, text(i.put[0]), `"check_run_details"`) })
	i.isSaved("close-before-snapshot")
	require.Contains(t, l.wants().ending(), checksTopic)
}

func TestAnAlreadyConfirmedReplayDoesNotChangeTheLastShownResult(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	fail, pass := checkRun{"lint", "failed", "current"}, checkRun{"lint", "passed", "current"}
	first := checksSettled(t, "first-failure", headA, false, fail)
	i.Receive(frame(t, 1, first))
	i.isSaved(first.EventID)
	i.Receive(frame(t, 2, checksSettled(t, "pass", headA, false, pass)))
	i.isSaved("pass")
	i.Receive(frame(t, 3, first))
	i.done(3)
	i.Receive(frame(t, 4, checksSettled(t, "new-failure", headA, false, fail)))
	i.read(func() { require.Equal(t, "new-failure", i.put[len(i.put)-1].ID) })
}

func TestANewerCloseWithNoVisibleFollowsTakesPrecedenceOverAnEarlierReopen(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) { return http.StatusOK, registeredAnswer() })
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{checksTopic} }))
	i := startMail(t)
	i.cfg.EndFollows, i.cfg.ReopenFollows = l.endFollows, l.reopenFollows
	i.cfg.CurrentFollows = func(registered []string) followSnapshot { return l.wants().followsIn(registered) }
	i.following(pullTopic, checksTopic)
	first := pullRequestEvent(t, "first-close", "closed", headA)
	later := pullRequestEvent(t, "second-close", "closed", headA)
	between := pullRequestEvent(t, "between-closes", "reopened", headA)
	later.IssuedAt += 2
	between.IssuedAt++
	i.Receive(frame(t, 1, datedPullRequestEvent(t, first)))
	i.isSaved(first.EventID)
	i.Receive(frame(t, 2, datedPullRequestEvent(t, later)))
	i.isSaved(later.EventID)
	i.Receive(frame(t, 3, datedPullRequestEvent(t, between)))
	i.isSaved(between.EventID)
	require.Empty(t, l.wants().Topics)
	require.Contains(t, l.wants().ending(), checksTopic)
}

func TestAnInFlightUnsubscribeKeepsFollowsForAnObservedReopen(t *testing.T) {
	t.Parallel()
	enter, finish := make(chan struct{}, 1), make(chan struct{})
	l, _ := startLink(t, t.TempDir(), func(path string, _ map[string]any) (int, any) {
		if path == "/v1/interests/unsubscribe" {
			enter <- struct{}{}
			select {
			case <-finish:
			case <-t.Context().Done():
			}
			return http.StatusOK, listenerwire.UnsubscribeResponse{}
		}
		return http.StatusOK, registeredAnswer()
	})
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{checksTopic} }))
	require.NoError(t, l.endFollows(pullTopic, []string{checksTopic}, pullDelivery{At: 1}))
	done := make(chan error, 1)
	go func() { done <- l.register(t.Context()) }()
	testwait.Receive(t, "the unsubscribe to start", enter)

	blocked := l.askedFile() + ".new"
	require.NoError(t, os.Mkdir(blocked, 0o700))
	reopen := pullDelivery{At: 2}
	require.Error(t, l.reopenFollows(pullTopic, reopen))
	require.NoError(t, os.Remove(blocked))
	close(finish)
	require.NoError(t, testwait.Receive(t, "the unsubscribe to finish", done))

	require.NoError(t, l.reopenFollows(pullTopic, reopen))
	require.Equal(t, []string{checksTopic}, l.wants().Topics)
	require.Empty(t, l.wants().ending())
}

func TestEveryEventStillShowsShortChecksForWildcardFollows(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.cfg.EveryEvent = true
	i.following(pullTopic + ".>")
	i.Receive(frame(t, 1, checksSettled(t, "wildcard", headA, false, checkRun{"lint", "passed", "current"})))
	require.Contains(t, text(i.one()), "\nresult: passed\n")
	i.following(checksTopic)
	i.Receive(frame(t, 2, checksSettled(t, "named", headA, false, checkRun{"lint", "passed", "current"})))
	i.read(func() { require.Contains(t, text(i.put[1]), `"check_run_details"`) })
	var ended []string
	i.cfg.EndFollows = func(_ string, topics []string, _ pullDelivery) error { ended = append(ended, topics...); return nil }
	i.Receive(frame(t, 3, pullRequestEvent(t, "closed", "closed", headA)))
	i.isSaved("closed")
	require.Equal(t, []string{checksTopic}, ended)
}

func TestSavedReopensKeepOnlyABoundedNumberOfPullRequests(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) { return http.StatusOK, registeredAnswer() })
	require.NoError(t, l.change(func(a *asked) {
		a.Reopened = make(map[string]pullDelivery)
		for n := range pullRequestsKept {
			a.Reopened[fmt.Sprint(n)] = pullDelivery{At: int64(n + 1)}
		}
		a.Reopened["expired"] = pullDelivery{SeenAt: time.Now().AddDate(0, 0, -8).UnixMilli(), At: pullRequestsKept + 2}
	}))
	require.NoError(t, l.reopenFollows(pullTopic, pullDelivery{At: pullRequestsKept + 1}))
	require.Len(t, l.wants().Reopened, pullRequestsKept)
	require.NotContains(t, l.wants().Reopened, "0")
	require.NotContains(t, l.wants().Reopened, "expired")
	require.Contains(t, l.wants().Reopened, pullTopic)
}

func TestAChecksReceiptWaitsForItsIdentityToBeSaved(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "names.jsonl")
	i := startMailWith(t, path)
	i.following(pullTopic + ".>")
	i.Receive(frame(t, 1, checksSettled(t, "settled", headA, false, checkRun{"lint", "passed", "current"})))
	require.NoError(t, os.Rename(path, path+".saved"))
	require.NoError(t, os.Mkdir(path, 0o700))
	i.isSaved("settled")
	i.read(func() { require.NotContains(t, i.replies, "reply-1 done") })
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Rename(path+".saved", path))
	i.holding()
	i.done(1)
}

func TestDelayedPushCannotUndoTheNewerReversion(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	push := func(id, before, head, at string) listenerwire.Envelope {
		return editedPayload(t, pullRequestEvent(t, id, "synchronize", head), func(p map[string]any) {
			p["before"], p["updated_at"] = before, at
		})
	}
	i.Receive(frame(t, 1, push("b-a", headB, headA, "2026-12-30T05:00:02Z")))
	i.Receive(frame(t, 2, push("a-b", headA, headB, "2026-12-30T05:00:01Z")))
	run := checkRun{"test", "passed", "current"}
	i.Receive(frame(t, 3, checksSettled(t, "current", headA, false, run)))
	i.Receive(frame(t, 4, checksSettled(t, "replaced", headB, false, run)))
	i.read(func() {
		require.Len(t, i.put, 1)
		require.Equal(t, "current", i.put[0].ID)
	})
	i.done(4)
}

func TestAWorkflowRenameMakesItsSupersededFailureCurrentAgain(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	testPass := checkRun{"test", "passed", "current"}
	testFailure := checkRun{"test", "failed", "current"}
	lintPass := checkRun{"lint", "passed", "current"}
	passed := editedPayload(t, settlementWithRun(t, "passed", 102, 1, testPass), func(p map[string]any) {
		p["superseded_run_ids"] = []uint64{101}
	})
	i.Receive(frame(t, 1, passed))
	i.isSaved(passed.EventID)
	delayed := settlementWithRun(t, "older-failure", 101, 0, testFailure)
	delayed.IssuedAt--
	i.Receive(frame(t, 2, delayed))
	i.done(2)
	renamed := editedPayload(t, withGeneration(checksSettled(t, "renamed", headA, true, testFailure, lintPass), 2), func(p map[string]any) {
		runs := p["check_run_details"].([]any)
		runs[0].(map[string]any)["id"] = 101
		runs[1].(map[string]any)["id"] = 102
	})
	i.Receive(frame(t, 3, renamed))
	i.read(func() {
		require.Len(t, i.put, 2)
		require.Contains(t, text(i.put[1]), "\nresult: failed\n")
	})
}

func TestAQueuedUnseenHeadRemainsEligibleAfterAnIntermediatePush(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	i.Receive(frame(t, 1, pullRequestEvent(t, "a", "opened", headA)))
	headC := strings.Repeat("c", len(headA))
	i.Receive(frame(t, 2, checksSettled(t, "c", headC, false, checkRun{"test", "passed", "current"})))
	waiting := i.one()
	push := pullRequestPush(t, "b", headA, headB, "2026-12-30T05:00:02Z")
	i.Receive(frame(t, 3, push))
	require.NotNil(t, waiting.canWrite)
	allowed, wait := waiting.canWrite()
	require.True(t, allowed)
	require.Nil(t, wait)
}

func TestAQueuedCutOrOversizedSettlementRespectsAReplacedHead(t *testing.T) {
	t.Parallel()
	for _, notice := range []bool{false, true} {
		t.Run(fmt.Sprintf("relay notice = %t", notice), func(t *testing.T) {
			i := startMail(t)
			i.following(pullTopic + ".>")
			i.Receive(frame(t, 1, pullRequestEvent(t, "a", "opened", headA)))
			e := checksSettled(t, "a-checks", headA, false, checkRun{"test", "passed", "current"})
			e.PayloadSummary = "checks settled on o/r#5 @ aaaaaaa: 1 passed, 0 failed, 0 cancelled, 0 skipped"
			if notice {
				body, err := json.Marshal(map[string]string{
					"reason": "too_large", "event_id": e.EventID, "source": "github", "original_topic": checksTopic, "payload_summary": e.PayloadSummary,
				})
				require.NoError(t, err)
				e.Source, e.EventID, e.DedupeKey, e.Payload, e.PayloadSummary = "envoy", "oversized", "envoy.too_large.oversized", string(body), "a message too large to deliver"
			} else {
				e = editedPayload(t, e, func(p map[string]any) { p["body_truncated"] = true })
			}
			i.Receive(frame(t, 2, e))
			waiting := i.one()
			require.Contains(t, text(waiting), "\nresult: passed\n")
			push := pullRequestPush(t, "b", headA, headB, "2026-12-30T05:00:02Z")
			i.Receive(frame(t, 3, push))
			require.NotNil(t, waiting.canWrite)
			allowed, wait := waiting.canWrite()
			require.False(t, allowed)
			require.Nil(t, wait)
		})
	}
}

func TestAFullSettlementReplayedAsAShortCardCannotHideAGenuinePass(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(checksTopic)
	pass := checkRun{"test", "passed", "current"}
	full := settlementWithRun(t, "full", 101, 1, pass)
	i.Receive(frame(t, 1, full))
	require.Contains(t, text(i.one()), `"check_run_details"`)
	i.isSaved(full.EventID)
	i.following(pullTopic + ".>")
	i.Receive(frame(t, 2, settlementWithRun(t, "failure", 102, 2, checkRun{"test", "failed", "current"})))
	i.isSaved("failure")
	i.Receive(frame(t, 3, full))
	i.read(func() {
		require.Len(t, i.put, 2)
	})
	i.done(3)
	i.Receive(frame(t, 4, settlementWithRun(t, "new-pass", 103, 3, pass)))
	i.read(func() {
		require.Len(t, i.put, 3)
		require.Equal(t, "new-pass", i.put[2].ID)
	})
}

func TestRestartDuringAnInFlightReopenKeepsRestoration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	answer := func(path string, _ map[string]any) (int, any) {
		if path == "/v1/interests/unsubscribe" {
			return http.StatusOK, listenerwire.UnsubscribeResponse{}
		}
		return http.StatusOK, registeredAnswer()
	}
	l, _ := startLink(t, dir, answer)
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{checksTopic} }))
	require.NoError(t, l.endFollows(pullTopic, []string{checksTopic}, pullDelivery{At: 1}))
	blocked := l.askedFile() + ".new"
	require.NoError(t, os.Mkdir(blocked, 0o700))
	reopen := pullDelivery{At: 2}
	require.Error(t, l.reopenFollows(pullTopic, reopen))
	require.NoError(t, os.Remove(blocked))
	restarted, _ := startLink(t, dir, answer)
	require.NoError(t, restarted.register(t.Context()))
	require.NoError(t, restarted.reopenFollows(pullTopic, reopen))
	require.Equal(t, []string{checksTopic}, restarted.wants().Topics)
}

func TestAQueuedSettlementRechecksPublicationOrderAtTheHandoff(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	run := checkRun{"test", "passed", "current"}
	older := settlementWithRun(t, "before", 101, 10, run)
	i.Receive(frame(t, 1, older))
	waiting := i.one()
	newer := settlementWithRun(t, "after", 102, 11, run)
	newer.IssuedAt++
	i.Receive(frame(t, 2, newer))
	i.isSaved("after")
	require.NotNil(t, waiting.canWrite)
	allowed, wait := waiting.canWrite()
	require.False(t, allowed)
	require.Nil(t, wait)
	reset := settlementWithRun(t, "after-reset", 103, 1, checkRun{"test", "failed", "current"})
	reset.IssuedAt = newer.IssuedAt + 1
	i.Receive(frame(t, 3, reset))
	i.read(func() {
		require.True(t, slices.ContainsFunc(i.put, func(m Message) bool { return m.ID == reset.EventID }))
	})
}

func TestASecondHandoffWaitsForAnIdenticalInFlightCard(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	pass := checkRun{"test", "passed", "current"}
	for seq, id := range []string{"first", "second"} {
		i.Receive(frame(t, uint64(seq+1), settlementWithRun(t, id, 101, 1, pass)))
	}
	var first, second Message
	i.read(func() { first, second = i.put[0], i.put[1] })
	allowed, wait := first.canWrite()
	require.True(t, allowed)
	require.Nil(t, wait)
	allowed, wait = second.canWrite()
	require.False(t, allowed)
	require.NotNil(t, wait)
	i.settle[first.ID]("taken_back")
	testwait.Receive(t, "the first handoff to release the second", wait)
	allowed, wait = second.canWrite()
	require.True(t, allowed)
	require.Nil(t, wait)
}

func TestAReopenTiedWithAMergeDoesNotKeepFollows(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(checksTopic)
	var ended []string
	i.cfg.EndFollows = func(_ string, topics []string, _ pullDelivery) error {
		ended = topics
		return nil
	}
	i.Receive(frame(t, 1, pullRequestEvent(t, "reopen", "reopened", headA)))
	merged := editedPayload(t, pullRequestEvent(t, "merge", "closed", headA), func(p map[string]any) { p["merged"] = "true" })
	i.Receive(frame(t, 2, merged))
	i.isSaved("merge")
	require.Equal(t, []string{checksTopic}, ended)
}

func TestTheCloseCardOnlyNamesFollowsThatWillEnd(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		old  []string
	}{
		{"every follow came after the close", nil},
		{"an older workflow follow ends", []string{"notifications.github.o.r.pr_workflow.5.ci_yaml.completed"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) {
				return http.StatusOK, registeredAnswer()
			})
			close := pullRequestEvent(t, "close", "closed", headA)
			wildcard := pullTopic + ".>"
			require.NoError(t, l.change(func(a *asked) {
				a.Topics = append([]string{wildcard}, row.old...)
				a.Since = map[string]int64{wildcard: close.IssuedAt + 1}
				for _, topic := range row.old {
					a.Since[topic] = close.IssuedAt - 1
				}
			}))
			i := startMail(t)
			i.cfg.CurrentFollows = func(registered []string) followSnapshot { return l.wants().followsIn(registered) }
			i.cfg.EndFollows = l.endFollows
			i.following(forms(l.wants().Topics)...)
			i.Receive(frame(t, 1, close))
			shown := text(i.one())
			require.NotContains(t, shown, wildcard)
			if len(row.old) == 0 {
				require.NotContains(t, shown, "stops following")
				require.NotContains(t, shown, "To follow again")
			} else {
				require.Contains(t, shown, "stops following these topics once the card is saved: "+row.old[0]+".")
			}
			i.isSaved(close.EventID)
			require.Equal(t, []string{wildcard}, l.wants().Topics)
		})
	}
}

func TestAClosedPullRequestUsesEnvelopeTimeToAgeFollows(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) {
		return http.StatusOK, registeredAnswer()
	})
	close := editedPayload(t, pullRequestEvent(t, "close", "closed", headA), func(payload map[string]any) {
		payload["updated_at"] = "2026-09-07T03:10:00Z"
		payload["merged"] = "true"
	})
	wildcard := pullTopic + ".>"
	require.NoError(t, l.change(func(a *asked) {
		a.Topics = []string{wildcard}
		a.Since = map[string]int64{wildcard: close.IssuedAt - 1}
	}))
	i := startMail(t)
	i.cfg.CurrentFollows = func(registered []string) followSnapshot { return l.wants().followsIn(registered) }
	i.cfg.EndFollows = l.endFollows
	i.following(pullTopic, wildcard)
	i.Receive(frame(t, 1, close))
	require.Contains(t, text(i.one()), "envoy topic follow '"+wildcard+"'")
	i.isSaved(close.EventID)
	require.Empty(t, l.wants().Topics)
	require.ElementsMatch(t, []string{pullTopic, wildcard}, l.wants().ending())
}

func TestAQueuedCloseCardOmitsAFollowAskedBeforeHandoff(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) {
		return http.StatusOK, registeredAnswer()
	})
	close := pullRequestEvent(t, "close", "closed", headA)
	require.NoError(t, l.change(func(a *asked) {
		a.Topics = []string{checksTopic}
		a.Since = map[string]int64{checksTopic: close.IssuedAt - 1}
	}))
	h := startHub(t)
	h.stop()
	r := join(t, h)
	i := startMail(t)
	i.cfg.Put = r.Put
	i.cfg.CurrentFollows = func(registered []string) followSnapshot { return l.wants().followsIn(registered) }
	i.cfg.EndFollows = l.endFollows
	i.following(pullTopic, checksTopic)
	i.Receive(frame(t, 1, close))
	require.NoError(t, l.change(func(a *asked) { a.Since[checksTopic] = close.IssuedAt + 1 }))
	h.start()
	h.waitFor(close.EventID)
	h.mu.Lock()
	shown := h.texts[close.EventID]
	h.mu.Unlock()
	require.NotContains(t, shown, "stops following")
	h.save()
	testwait.Eventually(t, "the close receipt", func() bool {
		i.mu.Lock()
		defer i.mu.Unlock()
		return slices.Contains(i.replies, "reply-1 done")
	})
	require.Equal(t, []string{checksTopic}, l.wants().Topics)
}

func TestTheIdleSteeringHandoffKeepsAResultWhenAnEquivalentSettlementArrives(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.breakOff("first", "silent")
	r := join(t, h)
	i := startMail(t)
	i.cfg.Put = r.Put
	i.following(pullTopic + ".>")
	pass := checkRun{"test", "passed", "current"}
	first := settlementWithRun(t, "first", 101, 10, pass)
	second := settlementWithRun(t, "second", 101, 11, pass)
	second.IssuedAt++
	i.Receive(frame(t, 1, first))
	h.awaitAsked(1)
	i.Receive(frame(t, 2, second))
	i.Receive(frame(t, 3, agentSent("after-checks", "after the checks")))
	h.mu.Lock()
	h.late(mayStart)
	h.mu.Unlock()
	testwait.Eventually(t, "the message after the checks to reach the launcher", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Contains(h.waiting, "after-checks")
	})
	h.mu.Lock()
	shown := slices.Clone(h.waiting)
	h.mu.Unlock()
	require.Contains(t, shown, "first")
	require.NotContains(t, shown, "second")
	h.refuse("first", "taken_back")
	testwait.Eventually(t, "the second card to reach the launcher after refusal", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return slices.Contains(h.waiting, "second")
	})
	h.save()
}

func TestNamedChecksShowsOlderSettlementsOfReplacedHeads(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(checksTopic)
	push := pullRequestPush(t, "push", headA, headB, "2026-12-30T05:00:02Z")
	i.Receive(frame(t, 1, push))
	run := checkRun{"test", "passed", "current"}
	latest := settlementWithRun(t, "latest", 101, 10, run)
	older := settlementWithRun(t, "older", 100, 9, run)
	older.IssuedAt--
	i.Receive(frame(t, 2, latest))
	i.Receive(frame(t, 3, older))
	i.read(func() {
		require.Len(t, i.put, 2)
		for _, m := range i.put {
			require.Contains(t, text(m), `"check_run_details"`)
		}
	})
}

func TestAPublisherResetDoesNotReviveAQueuedStaleFailure(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	pass := checkRun{"test", "passed", "current"}
	stale := settlementWithRun(t, "stale", 101, 99, checkRun{"test", "failed", "current"})
	latest := settlementWithRun(t, "pass", 102, 100, pass)
	latest.IssuedAt++
	reset := settlementWithRun(t, "reset", 103, 1, pass)
	reset.IssuedAt = latest.IssuedAt + 1
	i.Receive(frame(t, 1, stale))
	waiting := i.one()
	i.Receive(frame(t, 2, latest))
	i.isSaved("pass")
	i.Receive(frame(t, 3, reset))
	require.NotNil(t, waiting.canWrite)
	allowed, wait := waiting.canWrite()
	require.False(t, allowed)
	require.Nil(t, wait)
}

func TestTiedHeadFactsGiveTheSameDecisionInEveryOrder(t *testing.T) {
	t.Parallel()
	headC := strings.Repeat("c", len(headA))
	push := func(id, before, head, at string) listenerwire.Envelope {
		return editedPayload(t, pullRequestEvent(t, id, "synchronize", head), func(p map[string]any) {
			p["before"], p["updated_at"] = before, at
		})
	}
	events := []listenerwire.Envelope{
		push("a", "", headA, "2026-12-30T05:00:01Z"),
		push("a-b", headA, headB, "2026-12-30T05:00:02Z"),
		push("b-c", headB, headC, "2026-12-30T05:00:02Z"),
	}
	for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			i := startMail(t)
			i.following(pullTopic + ".>")
			for sequence, event := range order {
				i.Receive(frame(t, uint64(sequence+1), events[event]))
			}
			run := checkRun{"test", "passed", "current"}
			for sequence, head := range []string{headA, headB, headC} {
				i.Receive(frame(t, uint64(sequence+4), checksSettled(t, head, head, false, run)))
			}
			i.read(func() {
				var shown []string
				for _, m := range i.put {
					shown = append(shown, m.ID)
				}
				require.Equal(t, []string{headB, headC}, shown)
			})
			i.done(4)
		})
	}
}

func TestACutFingerprintDoesNotHideFailingNamesItNeverShowed(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	fail := checkRun{"lint", "failed", "current"}
	complete := settlementWithRun(t, "complete", 101, 2, fail)
	cut := editedPayload(t, settlementWithRun(t, "cut", 101, 1, fail), func(p map[string]any) { p["body_truncated"] = true })
	i.Receive(frame(t, 1, cut))
	require.NotContains(t, text(i.one()), "failing_checks:")
	i.isSaved("cut")
	i.Receive(frame(t, 2, complete))
	i.read(func() {
		require.Len(t, i.put, 2)
		require.Contains(t, text(i.put[1]), "failing_checks:\n- lint:")
	})
}

func TestAnUndatedCloseCannotOverrideAReopen(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(checksTopic)
	var ended []string
	i.cfg.EndFollows = func(_ string, topics []string, _ pullDelivery) error {
		ended = topics
		return nil
	}
	reopened := editedPayload(t, pullRequestEvent(t, "reopen", "reopened", headA), func(p map[string]any) {
		p["updated_at"] = "2026-09-07T03:10:00Z"
	})
	i.Receive(frame(t, 1, reopened))
	close := pullRequestEvent(t, "close", "closed", headA)
	i.Receive(frame(t, 2, close))
	i.isSaved("close")
	require.Empty(t, ended)
	i.read(func() { require.NotContains(t, text(i.put[1]), "stops following") })
}

func TestAnOversizedFailureNoticeDoesNotSuppressThePass(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	i.Receive(frame(t, 1, pullRequestEvent(t, "open", "opened", headA)))
	pass := checksSettled(t, "pass", headA, false, checkRun{"lint", "passed", "current"})
	notice := listenerwire.Envelope{
		Source: "envoy", EventID: "oversized", Topic: checksTopic, IssuedAt: pass.IssuedAt + 1000,
		Payload: `{"reason":"too_large","event_id":"failure","source":"github","original_topic":"notifications.github.o.r.pr.5.checks","payload_summary":"checks settled on o/r#5 @ aaaaaaa: 0 passed, 1 failed, 0 cancelled, 0 skipped"}`,
	}
	i.Receive(frame(t, 2, notice))
	require.Contains(t, text(i.one()), "\nresult: failed\n")
	i.isSaved("failure")
	i.Receive(frame(t, 3, pass))
	i.read(func() {
		require.Len(t, i.put, 2)
		require.Contains(t, text(i.put[1]), "\nresult: passed\n")
	})
}

func TestARestoredHeadOffersItsLatestSuppressedSettlement(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	i.Receive(frame(t, 1, pullRequestPush(t, "to-b", headA, headB, "2026-12-30T05:00:02Z")))
	pass := checksSettled(t, "pass", headA, false, checkRun{"lint", "passed", "current"})
	failure := checksSettled(t, "failure", headA, false, checkRun{"lint", "failed", "current"})
	pass.IssuedAt = failure.IssuedAt + 1
	i.Receive(frame(t, 2, pass))
	i.Receive(frame(t, 3, failure))
	i.done(2, 3)
	i.read(func() { require.Empty(t, i.put) })
	i.Receive(frame(t, 4, pullRequestPush(t, "back-to-a", headB, headA, "2026-12-30T05:00:03Z")))
	i.read(func() {
		require.Len(t, i.put, 1)
		require.Equal(t, pass.EventID, i.put[0].ID)
		require.Contains(t, text(i.put[0]), "\nresult: passed\n")
	})
}

func TestASavedPassStillSuppressesAnOlderRetriedFailureAfterRestart(t *testing.T) {
	t.Parallel()
	names := filepath.Join(t.TempDir(), "names")
	i := startMailWith(t, names)
	i.following(pullTopic + ".>")
	failure := checksSettled(t, "failure", headA, false, checkRun{"lint", "failed", "current"})
	pass := checksSettled(t, "pass", headA, false, checkRun{"lint", "passed", "current"})
	pass.IssuedAt = failure.IssuedAt + 1
	i.Receive(frame(t, 1, failure))
	waiting := i.one()
	allowed, _ := waiting.canWrite()
	require.True(t, allowed)
	waiting.writeFailed()
	i.Receive(frame(t, 2, pass))
	i.isSaved(pass.EventID)
	i.done(2)

	restarted := startMailWith(t, names)
	restarted.following(pullTopic + ".>")
	restarted.Receive(frame(t, 1, failure))
	restarted.done(1)
	restarted.read(func() { require.Empty(t, restarted.put) })
}

func TestAQueuedChecksCardUsesTheNewExactFollowAtHandoff(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.stop()
	r := join(t, h)
	i := startMail(t)
	i.cfg.Put = r.Put
	i.following(pullTopic + ".>")
	i.Receive(frame(t, 1, checksSettled(t, "pass", headA, false, checkRun{"lint", "passed", "current"})))
	i.following(pullTopic+".>", checksTopic)
	i.Receive(frame(t, 2, pullRequestPush(t, "to-b", headA, headB, "2026-12-30T05:00:02Z")))
	h.start()
	h.waitFor("pass")
	h.mu.Lock()
	defer h.mu.Unlock()
	require.Contains(t, h.texts["pass"], `"check_run_details"`)
}

func TestATiedReopenRestoresFollowsAfterTheUnsubscribeCompleted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const wide = "notifications.github.o.r.pr.>"
	answer := func(string, map[string]any) (int, any) { return http.StatusOK, registeredAnswer(wide) }
	l, _ := startLink(t, dir, answer)
	require.NoError(t, l.change(func(a *asked) { a.Topics = []string{wide, checksTopic} }))
	closed := datedPullRequestEvent(t, pullRequestEvent(t, "close", "closed", headA))
	i := startMail(t)
	i.cfg.EndFollows = l.endFollows
	i.cfg.CurrentFollows = func(registered []string) followSnapshot { return l.wants().followsIn(registered) }
	i.following(wide, pullTopic, checksTopic)
	i.Receive(frame(t, 1, closed))
	i.isSaved(closed.EventID)
	require.NoError(t, l.register(t.Context()))
	require.Equal(t, []string{wide}, l.wants().Topics)
	require.Empty(t, l.wants().ending())

	restarted, _ := startLink(t, dir, answer)
	j := startMail(t)
	j.cfg.ReopenFollows = restarted.reopenFollows
	j.following(wide)
	reopen := datedPullRequestEvent(t, pullRequestEvent(t, "reopen", "reopened", headA))
	j.Receive(frame(t, 2, reopen))
	j.isSaved(reopen.EventID)
	require.ElementsMatch(t, []string{wide, checksTopic}, restarted.wants().Topics)
	require.Contains(t, restarted.wants().topicForms(), pullTopic)
}

func TestAnOlderBaseRemovalKeepsTheBaseOfAFollowAwaitingRestoration(t *testing.T) {
	t.Parallel()
	l, _ := startLink(t, t.TempDir(), func(string, map[string]any) (int, any) {
		return http.StatusOK, registeredAnswer()
	})
	requested := time.Date(2026, 12, 30, 5, 0, 0, 0, time.UTC)
	askedAt := requested.Add(3 * time.Second).UnixMilli()
	require.NoError(t, l.change(func(a *asked) {
		a.Topics = []string{checksTopic}
		a.Since = map[string]int64{checksTopic: askedAt}
	}))
	i := startMail(t)
	i.cfg.EndFollows, i.cfg.ReopenFollows = l.endFollows, l.reopenFollows
	i.cfg.CurrentFollows = func(registered []string) followSnapshot { return l.wants().followsIn(registered) }
	i.following(pullTopic, checksTopic)
	closed := pullRequestEvent(t, "close", "closed", headA)
	closed.IssuedAt = askedAt + 1000
	i.Receive(frame(t, 1, datedPullRequestEvent(t, closed)))
	i.isSaved(closed.EventID)
	require.Empty(t, l.wants().Topics)
	require.NoError(t, l.removalAsked(removalRequest{Topics: []string{pullTopic}, At: requested}))
	reopened := pullRequestEvent(t, "reopen", "reopened", headA)
	reopened.IssuedAt = closed.IssuedAt + 1000
	i.Receive(frame(t, 2, datedPullRequestEvent(t, reopened)))
	i.isSaved(reopened.EventID)
	require.Equal(t, []string{checksTopic}, l.wants().Topics)
	require.ElementsMatch(t, []string{pullTopic, checksTopic}, l.wants().topicForms())
}

func TestAQueuedFullSHAKeepsAnAmbiguousCutResultVisible(t *testing.T) {
	t.Parallel()
	i := startMail(t)
	i.following(pullTopic + ".>")
	i.Receive(frame(t, 1, pullRequestPush(t, "to-b", headA, headB, "2026-12-30T05:00:02Z")))
	headC := headA[:7] + headB[7:]
	i.Receive(frame(t, 2, checksSettled(t, "queued", headC, false, checkRun{"lint", "failed", "current"})))
	cut := checksSettled(t, "cut-pass", "", false, checkRun{"lint", "passed", "current"})
	cut.PayloadSummary = "checks settled on o/r#5 @ aaaaaaa: 1 passed, 0 failed, 0 cancelled, 0 skipped"
	cut = editedPayload(t, cut, func(p map[string]any) { p["body_truncated"] = true })
	i.Receive(frame(t, 3, cut))
	i.read(func() {
		require.Len(t, i.put, 2)
		require.Contains(t, text(i.put[1]), "\nresult: passed\n")
	})
}
