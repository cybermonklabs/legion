package api

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTheShadowReportUsesTheQueueEntryProposal(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"waiting entry", "same head reentered", "continuous since two days ago", "earliest member entry", "GitHub start before membership read", "unnamed entries", "membership not read"} {
		t.Run(scenario, func(t *testing.T) {
			ready := mergebot.Group{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(0, 30), BaseSHA: "base-a", Size: 4,
				Mode: mergebot.ModePrint, Members: []mergebot.Member{{Number: 1, Head: "h1"}}}
			empty := mergebot.Group{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(1, 5), BaseSHA: "base-a", Size: 4, Mode: mergebot.ModePrint}
			records := &shadowRecords{groups: []mergebot.Group{ready, empty}, reads: []mergebot.QueueRead{shadowQueueRead(shadowAt(1, 0), "g1", 1)}, bases: map[string]string{"g1": "base-a"}}
			started := shadowAt(1, 10)
			want := ready.ID.String()
			switch scenario {
			case "same head reentered":
				old := ready
				old.ID, old.BaseSHA = uuid.Must(uuid.NewV7()), "old-base"
				ready.PassAt, ready.BaseSHA = shadowAt(2, 10), "new-base"
				empty.PassAt, empty.BaseSHA = shadowAt(2, 30), "new-base"
				records.groups = []mergebot.Group{old, ready, empty}
				records.reads = []mergebot.QueueRead{
					shadowQueueRead(shadowAt(1, 0), "old-group", 1),
					{Repo: shadowRepo, ReadAt: shadowAt(2, 0)},
					shadowQueueRead(shadowAt(2, 20), "g1", 1),
					shadowQueueRead(shadowAt(2, 25), "g1", 1),
					{Repo: shadowRepo, ReadAt: shadowAt(2, 40)},
				}
				records.bases["g1"], started = "new-base", shadowAt(3, 0)
			case "continuous since two days ago":
				ready.PassAt = shadowAt(-48, 30)
				records.groups = []mergebot.Group{ready, empty}
				records.reads = append([]mergebot.QueueRead{shadowQueueRead(shadowAt(-47, 0), "g1", 1)}, records.reads...)
			case "earliest member entry":
				ready.Members = append(ready.Members, mergebot.Member{Number: 2, Head: "h2"})
				records.groups = []mergebot.Group{ready, empty}
				records.reads = []mergebot.QueueRead{shadowQueueRead(shadowAt(1, 0), "earlier-group", 1), shadowQueueRead(shadowAt(1, 10), "g1", 1, 2)}
				started = shadowAt(1, 20)
			case "GitHub start before membership read":
				ready.PassAt = shadowAt(2, 5)
				records.groups = []mergebot.Group{empty, ready}
				records.reads = []mergebot.QueueRead{
					shadowQueueRead(shadowAt(1, 0), "old-group", 1),
					{Repo: shadowRepo, ReadAt: shadowAt(1, 30)},
					shadowQueueRead(shadowAt(2, 10), "g1", 1),
				}
				started = shadowAt(2, 0)
			case "unnamed entries":
				records.reads = []mergebot.QueueRead{{Repo: shadowRepo, ReadAt: shadowAt(1, 0),
					Groups: []mergebot.QueueGroup{{GroupSHA: "g1", Entries: []mergebot.QueueEntry{{Position: 1}}}}}}
				want = ""
			case "membership not read":
				records.reads = []mergebot.QueueRead{shadowQueueRead(shadowAt(1, 0), "another-group", 1)}
				want = ""
			}
			for _, member := range ready.Members {
				records.outcomes = append(records.outcomes, shadowOutcome(member.Number, mergebot.OutcomeLanded, started.Add(time.Minute), 101, ""))
			}
			handler, _ := shadowServer(t, records, []shadowRun{{id: 101, sha: "g1", created: started, conclusion: "success"}}, nil)
			run := shadowRunOf(t, shadowOf(t, handler, "alice"), 101)
			if want == "" {
				if run.BotGroup != nil || run.BotVerdict != "not_tested" {
					t.Errorf("missing queue entry used a default proposal: %+v", run)
				}
				if !slices.Contains(run.Differences, mergeBotShadowDifferenceV2{Kind: "unknown", GitHub: "queue entry unknown", Bot: "not compared", Reason: "fact_not_read"}) {
					t.Errorf("missing queue entry evidence was not named: %+v", run.Differences)
				}
			} else if run.BotGroup == nil || *run.BotGroup != want || run.BotVerdict != "lands" || len(run.Differences) != 0 {
				t.Errorf("run must compare with its queue-entry proposal %s, not the later empty group: %+v", want, run)
			}
		})
	}
}

func TestTheShadowReportRequiresNonemptyTestedGroupsAndKnownFailedCauses(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"control evidence present", "only empty groups", "every run not tested", "failed cause unknown", "no failed run"} {
		t.Run(scenario, func(t *testing.T) {
			members := []mergebot.Member{{Number: 1, Head: "h1"}}
			want := []string{}
			cause := mergebot.RunCause{Repo: shadowRepo, Run: 101, Attempt: 1, GroupSHA: "g1", At: shadowAt(2, 30), Verdict: "lands"}
			conclusion := "failure"
			switch scenario {
			case "only empty groups":
				members, want = nil, []string{"no_group", "groups_not_tested"}
			case "every run not tested":
				members, want = append(members, mergebot.Member{Number: 2, Head: "h2"}), []string{"groups_not_tested"}
			case "failed cause unknown":
				cause.Verdict, want = "unknown", []string{"no_known_cause"}
			case "no failed run":
				conclusion, want = "success", []string{"no_known_cause"}
			}
			records := &shadowRecords{
				groups: []mergebot.Group{{Repo: shadowRepo, ID: uuid.Must(uuid.NewV7()), PassAt: shadowAt(1, 0), BaseSHA: "base", Size: 4, Mode: mergebot.ModePrint, Members: members}},
				reads:  []mergebot.QueueRead{shadowQueueRead(shadowAt(1, 59), "g1", 1)}, bases: map[string]string{"g1": "base"}, causes: []mergebot.RunCause{cause},
				outcomes: []mergebot.Outcome{shadowOutcome(1, mergebot.OutcomeLanded, shadowAt(2, 30), 101, "")},
			}
			handler, _ := shadowServer(t, records, []shadowRun{{id: 101, sha: "g1", created: shadowAt(2, 0), conclusion: conclusion}}, nil)
			report := shadowOf(t, handler, "alice")
			got := []string{}
			for _, failure := range report.Failures {
				got = append(got, failure.Kind)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("day failures = %v, want %v", got, want)
			}
		})
	}
}

func TestTheShadowReportRefusesRepositoriesOutsideTheWindow(t *testing.T) {
	t.Parallel()
	var reads atomic.Int64
	handler, _, _ := newTestServer(t, testServerOptions{
		mergeWindowRepos: []string{shadowRepo}, app: &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)},
		githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			http.NotFound(w, r)
		}}),
	})
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/shadow?repo=another/repo&day="+shadowDay.Format("2006-01-02"), nil, "alice")
	assertRankRouteRefusal(t, response, http.StatusNotFound, "NOT_FOUND")
	if got := reads.Load(); got != 0 {
		t.Fatalf("an unserved repository made %d GitHub reads", got)
	}
}

func TestTheShadowReportFindsStagingCIRunsOfEveryEvent(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", mergeBotStagingBranches + "g1"} {
		t.Run(branch, func(t *testing.T) {
			records := &shadowRecords{}
			handler, _ := shadowServer(t, records, nil, []shadowRun{{id: 301, sha: "staging", branch: branch, event: "workflow_dispatch", created: shadowAt(2, 0), conclusion: "success"}})
			report := shadowOf(t, handler, "alice")
			want := strings.HasPrefix(branch, mergeBotStagingBranches)
			if got := slices.ContainsFunc(report.Failures, func(f mergeBotShadowFailureV2) bool { return f.Kind == shadowBotRanCI }); got != want {
				t.Errorf("workflow_dispatch on %s: bot_ran_ci=%t, want %t; failures=%+v", branch, got, want, report.Failures)
			}
			if (len(report.BotRuns) == 1) != want {
				t.Errorf("workflow_dispatch on %s: bot runs=%+v", branch, report.BotRuns)
			}
		})
	}
}
