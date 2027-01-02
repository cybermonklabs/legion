package beside

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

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

type checkRun struct{ name, group, disposition string }

func checksSettled(t testing.TB, id, sha string, again bool, runs ...checkRun) listenerwire.Envelope {
	t.Helper()
	payload := map[string]any{"kind": "checks", "repo": "o/r", "number": "5", "sha": sha, "generation": 1, "snapshot": "s-" + id}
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
	unchanged := checksSettled(t, "s4", headB, true, lint)
	for seq, e := range []listenerwire.Envelope{
		pullRequestEvent(t, "p1", "opened", headA),
		checksSettled(t, "s1", headA, false, lint),
		pullRequestEvent(t, "p2", "synchronize", headB),
		checksSettled(t, "s2", headA, true, lintPassed),
		checksSettled(t, "s3", headB, false, lint),
		unchanged,
		checksSettled(t, "s5", headB, true, lintPassed),
		unchanged,
		checksSettled(t, "s6", headB, true, lintPassed),
	} {
		i.Receive(frame(t, uint64(seq+1), e))
	}
	i.waitPut("s1", "s3", "s5")
	i.done(1, 3, 4, 6, 8, 9)
	i.read(func() {
		require.Contains(t, text(i.put[1]), "sha: "+headB+"\nresult: failed\n")
		require.Contains(t, text(i.put[2]), "sha: "+headB+"\nresult: passed\n")
		require.Contains(t, text(i.put[2]), "\nThis result replaces an earlier one for the same commit.\n")
	})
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
			i.cfg.EveryEvent, i.cfg.Unfollowed = controller, func([]string) {}
			i.following(pullTopic + ".>")
			var want []string
			for seq, action := range slices.Concat(passed, shown) {
				i.Receive(frame(t, uint64(seq+1), pullRequestEvent(t, "p-"+action, action, headA)))
				if controller || slices.Contains(shown, action) {
					want = append(want, "p-"+action)
				}
			}
			i.waitPut(want...)
			if !controller {
				i.done(1, 2, 3, 4, 5, 6, 7, 8, 9)
			}
		})
	}
}

func TestTheFollowsOfAPullRequestEndWhenItCloses(t *testing.T) {
	t.Parallel()
	var left []any
	l, _ := startLink(t, t.TempDir(), func(path string, body map[string]any) (int, any) {
		if path == "/v1/interests/unsubscribe" {
			left = body["topics"].([]any)
			return http.StatusOK, listenerwire.UnsubscribeResponse{}
		}
		return http.StatusOK, registeredAnswer()
	})
	ended := []string{pullTopic + ".>", "notifications.github.o.r.pr_workflow.5.ci_yaml.completed", "notifications.github.o.r.stream.5.>", checksTopic}
	stay := []string{team, "notifications.github.o.r.pr.50.>", "notifications.github.o.r.pr.6.>", "notifications.github.o.r2.pr.5.>", "notifications.github.o.r.issue.5.>"}
	require.NoError(t, l.change(func(a *asked) { a.Topics = slices.Concat(stay, ended) }))
	i := startMail(t)
	i.cfg.Unfollowed = l.unfollowed
	i.following(append(forms(l.wants().Topics), "github.o.r.pr.5.review")...)
	i.Receive(frame(t, 1, pullRequestEvent(t, "p1", "closed", headB)))
	shown := text(i.one())
	require.Contains(t, shown, "\n\nThis session no longer follows this pull request, since it is closed: it left ")
	require.True(t, strings.HasSuffix(shown, ". To follow it again: envoy topic follow "+pullTopic+".>"), shown)
	require.ElementsMatch(t, stay, l.wants().Topics)
	require.Len(t, l.changed, 1, "the listener hears of it at the next heartbeat")
	require.NoError(t, l.register(t.Context()))
	var want []any
	for _, topic := range append(forms(ended), "github.o.r.pr.5.review") {
		want = append(want, topic)
	}
	require.ElementsMatch(t, want, left)
	require.Empty(t, l.wants().Leaving)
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
			i.cfg.Unfollowed = l.unfollowed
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
		{"notifications.github.o.r.stream.5.>", false},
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
