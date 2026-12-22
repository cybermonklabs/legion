package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const personOrderRepo = "cybermonklabs/legion"

func runtimePersonOrderAsk(t *testing.T, h *mergeBotRuntime, head, choice, text string, narrow bool) string {
	t.Helper()
	body := map[string]any{
		"question": fmt.Sprintf("Merge bot order: %s#2 at %s", personOrderRepo, head),
		"options": []map[string]string{
			{"label": "Next, despite the hold", "description": "Next"},
			{"label": "At its rank, despite the hold", "description": "At rank"},
			{"label": "Keep the hold", "description": "Keep"},
		},
		"actor": map[string]string{"kind": "session", "id": "person-order-runtime"},
	}
	opened := h.process.send(t, http.MethodPost, "/api/v1/issues/ACME-2/asks", censusBody(t, body), agentBearer())
	var ask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(opened.body, &ask); opened.status != http.StatusCreated || err != nil || ask.ID == "" {
		t.Fatalf("open order ask: %s; decode: %v", opened, err)
	}
	answer := map[string]any{"selected": []string{choice}, "expected_edited_at": nil}
	if text != "" {
		answer["text"] = text
	}
	header := asUser("alice")
	if narrow {
		minted := h.process.send(t, http.MethodPost, "/api/v1/me/agent-tokens",
			censusBody(t, map[string]any{"name": "person-order-narrow", "scopes": []string{"person"}}), header)
		var token struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal(minted.body, &token); minted.status != http.StatusCreated || err != nil || token.Token == "" {
			t.Fatalf("mint person-scoped token: %s; decode: %v", minted, err)
		}
		header = http.Header{"Authorization": {"Bearer " + token.Token}}
	}
	answered := h.process.send(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", censusBody(t, answer), header)
	if answered.status != http.StatusOK {
		t.Fatalf("answer order ask: %s", answered)
	}
	return ask.ID
}

// Each case owns its origin, database, NATS server and Dispatch process. Run them beside the
// other non-timed runtime cases; the next-poll recovery proof still runs alone.
func TestMergeBotPersonOrderRuntime(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" { // CI's target starts the server: a skip there tests nothing
			t.Fatal(storetest.DatabaseURLEnv + " must be set for whole-process person-order proof")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set for whole-process person-order proof")
	}
	for _, tc := range []struct {
		name, mode, headChange, answerText, choice     string
		noOrder, withdraw, failedTitle, narrow, follow bool
	}{
		{name: "next", mode: "land", follow: true},
		{name: "at-rank-before-holder", mode: "land", choice: "At its rank, despite the hold", follow: true},
		{name: "base-merge-only", mode: "land", headChange: "base-merge", follow: true},
		{name: "no-order", mode: "land", noOrder: true},
		{name: "new-change", mode: "land", headChange: "change"},
		{name: "answer-text", mode: "land", answerText: "not an order"},
		{name: "no-approve-scope", mode: "land", narrow: true},
		{name: "withdrawn", mode: "land", withdraw: true},
		{name: "failed-pr-title", mode: "land", failedTitle: true},
		{name: "stage-mode", mode: "stage"},
	} {
		if !runtimeSelect(t, "person-order", tc.name) {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var orderedHead, askID string
			scenario := runtimeScenario{Name: "person-order-" + tc.name, Repo: personOrderRepo, Members: 2}
			if tc.failedTitle {
				scenario.FailedTitle = 2
			}
			scenario.BeforeChecks = func(h *mergeBotRuntime) {
				orderedHead = h.origin.Commit(t, h.work, h.base, "member 2 conflicts", map[string]string{"pkg/one.go": "second change\n"})
				h.pulls[1].Head = orderedHead
				h.pulls[1].Files = []string{"pkg/one.go"}
				if tc.headChange == "base-merge" {
					h.base = h.origin.Commit(t, h.work, h.base, "advance main", map[string]string{"pkg/unrelated.go": "advanced main\n"})
					h.origin.Git(t, h.work, "checkout", "--quiet", "--detach", orderedHead)
					h.origin.Git(t, h.work, "merge", "--quiet", "--no-ff", "-m", "merge main", h.base)
					h.pulls[1].Head = h.origin.Git(t, h.work, "rev-parse", "HEAD")
					h.origin.Push(t, h.work, h.pulls[1].Head)
				} else if tc.headChange == "change" {
					h.pulls[1].Head = h.origin.Commit(t, h.work, orderedHead, "another change", map[string]string{"pkg/unrelated.go": "new work\n"})
				}
				h.origin.Git(t, h.bare, "update-ref", "refs/heads/main", h.base)
			}
			scenario.BeforePublish = func(h *mergeBotRuntime) {
				if tc.noOrder {
					return
				}
				choice := tc.choice
				if choice == "" {
					choice = "Next, despite the hold"
				}
				askID = runtimePersonOrderAsk(t, h, orderedHead, choice, tc.answerText, tc.narrow)
				if tc.withdraw {
					askID = runtimePersonOrderAsk(t, h, orderedHead, "Keep the hold", "", false)
				}
			}
			h := startMergeBotRuntime(t, tc.mode, scenario)
			testwait.Until(t, "the window to hold #2 behind #1", func() (string, bool) {
				var conclusion, title string
				err := h.database.Pool.QueryRow(t.Context(), `select conclusion,title from merge_window_verdicts where repo=$1 and head_sha=$2`, personOrderRepo, h.pulls[1].Head).Scan(&conclusion, &title)
				return fmt.Sprintf("conclusion=%s title=%s err=%v", conclusion, title, err), err == nil && conclusion == "failure" && strings.Contains(title, "Held by #1")
			})
			h.awaitCIResultsRepairListed(t)
			if !tc.follow {
				testwait.Until(t, "the higher-ranked head to finish staging", func() (withOutput[string], bool) {
					rows := h.stagings()
					for _, s := range rows {
						if s.Verdict == mergebot.StagingPassed && len(s.Members) == 1 && s.Members[0].Number == 1 {
							return readWith(fmt.Sprintf("%+v", rows), h.process.Output), true
						}
					}
					return readWith(fmt.Sprintf("%+v", rows), h.process.Output), false
				})
				// The window lists no held head as an admission, so the bot's group names #2 only when an
				// order lifts its hold; a lifted hold still leaves #2 out for any readiness it lacks.
				group, found, err := mergebotstore.New(h.database.Pool).LastGroup(t.Context(), personOrderRepo)
				if err != nil || !found {
					t.Fatalf("last group: found=%t err=%v", found, err)
				}
				if slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 2 }) {
					t.Fatalf("%s followed an ineligible order: %+v", tc.name, group)
				}
				left := slices.IndexFunc(group.LeftOut, func(l mergebot.LeftOut) bool { return l.Number == 2 })
				if tc.failedTitle {
					if left < 0 || group.LeftOut[left].Reason != mergebot.LeftOutCheckNotPassed || group.LeftOut[left].Check != "pr-title" {
						t.Fatalf("%s did not leave #2 out for its failed pr-title: %+v", tc.name, group)
					}
				} else if left >= 0 {
					t.Fatalf("%s judged held #2 into the group: %+v", tc.name, group)
				}
				for _, s := range h.stagings() {
					if slices.ContainsFunc(s.Members, func(m mergebot.Member) bool { return m.Number == 2 }) {
						t.Fatalf("%s staged an ineligible order: %+v", tc.name, s)
					}
				}
				for _, request := range h.recorder.all() {
					if request.Method == http.MethodPut && strings.HasPrefix(request.URL, runtimeRepoPath+"/pulls/2/merge") {
						t.Fatalf("%s merged an ineligible order: %+v", tc.name, request)
					}
					var check runtimeCheck
					if request.Method == http.MethodPost && request.URL == runtimeRepoPath+"/check-runs" && json.Unmarshal([]byte(request.Body), &check) == nil &&
						check.Name == "merge-bot" && check.Head == h.pulls[1].Head && check.Conclusion == "success" {
						t.Fatalf("%s posted merge-bot success on an ineligible order's head: %s", tc.name, request.Body)
					}
				}
				return
			}
			var conflict, passed mergebot.Staging
			testwait.Until(t, "the holder to conflict and the ordered head to pass staging", func() (withOutput[string], bool) {
				rows := h.stagings()
				for _, s := range rows {
					if s.Verdict == mergebot.StagingConflict && len(s.Members) == 2 && s.Members[0].Number == 2 && s.Members[1].Number == 1 {
						conflict = s
					}
					if s.Verdict == mergebot.StagingPassed && len(s.Members) == 1 && s.Members[0].Number == 2 && s.Members[0].Head == h.pulls[1].Head {
						passed = s
					}
				}
				// A passed land staging stays in flight until its members land, so it has no end here.
				return readWith(fmt.Sprintf("stagings=%+v", rows), h.process.Output), !conflict.EndedAt.IsZero() && passed.Verdict == mergebot.StagingPassed
			})
			var leftCount int
			if err := h.database.Pool.QueryRow(t.Context(), `select count(*) from merge_bot_staging_left where repo=$1 and staging=$2 and number=1 and reason='conflict'`, personOrderRepo, conflict.ID).Scan(&leftCount); err != nil || leftCount != 1 {
				t.Fatalf("holder conflict departure: count=%d err=%v", leftCount, err)
			}
			testwait.Until(t, "holder comment linking the order", func() (string, bool) {
				var body string
				err := h.database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(body, E'\n'),'') from comments where issue_key='ACME-1'`).Scan(&body)
				return fmt.Sprintf("%s %v", body, err), err == nil && strings.Contains(body, askID) && strings.Contains(body, "#2") && strings.Contains(strings.ToLower(body), "conflict")
			})
			var merge runtimeHTTP
			testwait.Until(t, "the squash merge of the tested ordered head", func() (withOutput[string], bool) {
				for _, request := range h.recorder.all() {
					var body struct {
						MergeMethod string `json:"merge_method"`
						SHA         string `json:"sha"`
					}
					if request.Method == http.MethodPut && request.URL == runtimeRepoPath+"/pulls/2/merge" && request.Status == http.StatusOK &&
						json.Unmarshal([]byte(request.Body), &body) == nil && body.MergeMethod == "squash" && body.SHA == h.pulls[1].Head {
						merge = request
						return readWith(request.Body, h.process.Output), true
					}
				}
				return readWith("no squash merge of #2 at its tested head", h.process.Output), false
			})
			var merged struct {
				SHA string `json:"sha"`
			}
			if err := json.Unmarshal([]byte(merge.Answer), &merged); err != nil || merged.SHA == "" {
				t.Fatalf("the merge of #2 answered no commit: %s (%v)", merge.Answer, err)
			}
			// The merge-bot success GitHub took the merge on: posted on the tested head, under the
			// journal row the merge confirms.
			var success runtimeCheck
			for _, request := range h.recorder.all() {
				if request.Method == merge.Method && request.URL == merge.URL && request.At.Equal(merge.At) {
					break
				}
				var check runtimeCheck
				if request.Method == http.MethodPost && request.URL == runtimeRepoPath+"/check-runs" && request.Status == http.StatusCreated && json.Unmarshal([]byte(request.Body), &check) == nil &&
					check.Name == "merge-bot" && check.Head == h.pulls[1].Head && check.Conclusion == "success" {
					success = check
				}
			}
			journal, err := strconv.ParseInt(strings.TrimPrefix(success.ExternalID, "merge-bot-merge-"), 10, 64)
			if err != nil {
				t.Fatalf("no merge-bot success under a journal row preceded the merge of #2: %+v", success)
			}
			testwait.Until(t, "the merge and followed order to be journalled", func() (string, bool) {
				var merges, orders int
				mergeErr := h.database.Pool.QueryRow(t.Context(), `select count(*) from merge_bot_merges where id=$1 and repo=$2 and staging=$3 and confirmed_at is not null
					and layers=jsonb_build_array(jsonb_build_object('number',2,'head',$4::text,'commit',$5::text))`, journal, personOrderRepo, passed.ID, h.pulls[1].Head, merged.SHA).Scan(&merges)
				orderErr := h.database.Pool.QueryRow(t.Context(), `select count(*) from merge_bot_person_order_journal where ask_id=$1::uuid and number=2 and ordered_head=$2 and covered_head=$3 and followed`, askID, orderedHead, h.pulls[1].Head).Scan(&orders)
				return fmt.Sprintf("merges=%d (%v) orders=%d (%v)", merges, mergeErr, orders, orderErr), mergeErr == nil && orderErr == nil && merges == 1 && orders > 0
			})
		})
	}
	if !runtimeSelect(t, "person-order", "next-keeps-inflight-staging") {
		return
	}
	t.Run("next-keeps-inflight-staging", func(t *testing.T) {
		t.Parallel()
		scenario := runtimeScenario{Name: "person-order-inflight", Repo: personOrderRepo, Members: 1, HoldCI: true, HoldStaging: true}
		scenario.BeforeChecks = func(h *mergeBotRuntime) {
			h.pulls[1].Head = h.origin.Commit(t, h.work, h.base, "member 2 conflicts", map[string]string{"pkg/one.go": "second change\n"})
			h.pulls[1].Files = []string{"pkg/one.go"}
			h.origin.Git(t, h.bare, "update-ref", "refs/heads/main", h.base)
		}
		h := startMergeBotRuntime(t, "land", scenario)
		first := h.awaitStaging("first staging to run", func(s mergebot.Staging) bool {
			return len(s.Pushes) > 0 && s.Pushes[0].Run != 0 && s.EndedAt.IsZero()
		})
		runtimePersonOrderAsk(t, h, h.pulls[1].Head, "Next, despite the hold", "", false)
		h.mu.Lock()
		h.visible = 2
		h.mu.Unlock()
		h.publishPull(h.pulls[1])
		h.publishApproval(h.pulls[1])
		testwait.Until(t, "the later order to enter a bot judgement", func() (withOutput[string], bool) {
			group, found, err := mergebotstore.New(h.database.Pool).LastGroup(t.Context(), personOrderRepo)
			ordered := found && slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 2 })
			return readWith(fmt.Sprintf("group=%+v err=%v", group, err), h.process.Output), err == nil && ordered
		})
		// The staging step that could end the in-flight staging for the later order runs only when a
		// claim comes due: three newer claims are two complete staging steps after the order entered.
		h.awaitStagingClaims(3)
		for _, s := range h.stagings() {
			if s.ID == first.ID && !s.EndedAt.IsZero() {
				t.Fatalf("the later order ended in-flight staging: %+v", s)
			}
		}
		h.mu.Lock()
		h.ciComplete = true
		for id, run := range h.runs {
			if run.Push > 0 {
				run.Status, run.Conclusion = "completed", "success"
				h.runs[id] = run
			}
		}
		h.mu.Unlock()
		testwait.Until(t, "the same staging to pass", func() (withOutput[string], bool) {
			rows := h.stagings()
			for _, s := range rows {
				if s.ID == first.ID && s.Verdict == mergebot.StagingPassed {
					return readWith(fmt.Sprintf("%+v", s), h.process.Output), true
				}
			}
			return readWith(fmt.Sprintf("%+v", rows), h.process.Output), false
		})
	})
}
