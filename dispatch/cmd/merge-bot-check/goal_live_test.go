package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestGoalLiveSelectsHistoricalExactTreeEvidence(t *testing.T) {
	fixture := goalWeekRecord(t)
	goalKnownFailure(fixture)
	fixture.Runs = nil
	for i := range 1400 {
		fixture.Runs = append(fixture.Runs, workflowRun{ID: int64(5000 + i), Event: "merge_group", HeadSHA: "landed-c", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: fixture.From.Add(time.Duration(i/700)*24*time.Hour + time.Hour)})
	}
	weekBeforeRun := workflowRun{ID: 4000, Event: "merge_group", HeadSHA: "earlier-c", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: fixture.From.Add(-3 * 24 * time.Hour)}
	otherRuns := []workflowRun{
		{ID: 3999, Event: "pull_request", HeadBranch: "feature", HeadSHA: "pr-a", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: fixture.From.Add(-2 * 24 * time.Hour)},
		{ID: 9000, Event: "pull_request", HeadBranch: "feature", HeadSHA: "pr-b", Attempt: 1, Status: "completed", Conclusion: "cancelled", CreatedAt: fixture.From.Add(2 * time.Hour)},
		{ID: 9001, Event: "push", HeadBranch: "main", HeadSHA: "landed-c", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: fixture.From.Add(3 * time.Hour)},
	}
	fixture.PullRequests = append(fixture.PullRequests, pullRequest{Number: 4, Head: goalHead(4), Base: "legion/ACME-0", Stack: &goalStack{Number: 41, Trunk: "main"}, CreatedAt: time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)})
	stackedAt := fixture.From.Add(4 * time.Hour)
	fixture.PullRequests = append(fixture.PullRequests, pullRequest{Number: 6, Head: goalHead(6), Base: "legion/ACME-1", CreatedAt: fixture.From.Add(-time.Hour), MergedAt: &stackedAt, MergeCommitSHA: "elsewhere-6"})
	waiting := goalLeftOut{Number: 4, Head: goalHead(4), Reason: "beyond_size", Rank: goalRankOf(4, 3, "a3")}
	for i := range fixture.Groups {
		fixture.Groups[i].LeftOut = append(fixture.Groups[i].LeftOut, waiting)
		fixture.Groups[i].Judgement++
	}
	fixture.Groups = append([]groupRecord{{ID: "older", PassAt: time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC), Judgement: 1, Members: []goalMember{}, LeftOut: []goalLeftOut{}}}, fixture.Groups...)
	oldReadyAt := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	oldUnknownAt := oldReadyAt.Add(-30 * time.Minute)
	type commit = struct {
		subject string
		at      time.Time
	}
	const week = 7 * 24 * time.Hour
	history := []commit{{"the repository's start", fixture.From.Add(-30 * 24 * time.Hour)}, {"older work (#87)", fixture.From.Add(-9 * 24 * time.Hour)},
		{"the day before (#89)", fixture.From.Add(-week - 2*time.Hour)}, {"at the edge (#88)", fixture.From.Add(-week - 30*time.Second)}}
	for i, number := range []int{90, 91} {
		history = append(history, commit{fmt.Sprintf("earlier work (#%d)", number), fixture.From.Add(-week + time.Duration(i+1)*time.Hour)})
	}
	for _, pr := range fixture.PullRequests {
		if goalMerged(pr, fixture.From, fixture.From.Add(2*24*time.Hour)) && pr.Base == "main" {
			history = append(history, commit{fmt.Sprintf("work (#%d)", pr.Number), *pr.MergedAt})
		}
	}
	slices.SortStableFunc(history, func(a, b commit) int { return a.at.Compare(b.at) })
	history = append(history, commit{"a direct push", fixture.From.Add(3 * 24 * time.Hour)})
	repo := goalGitRepo(t, history)
	t.Setenv("BUILD_WORKSPACE_DIRECTORY", repo)
	type mergeOf struct {
		number int
		at     time.Time
		base   string
	}
	commitPulls, renamed := map[string]mergeOf{}, map[string]string{}
	for sha, number := range goalGitSubjectNumbers(t, repo) {
		m := mergeOf{number: number, base: "main"}
		if i := slices.IndexFunc(fixture.PullRequests, func(pr pullRequest) bool { return pr.Number == number }); i >= 0 {
			pr := &fixture.PullRequests[i]
			m.at, m.base = *pr.MergedAt, pr.Base
			renamed[pr.MergeCommitSHA], pr.MergeCommitSHA = sha, sha
		} else {
			m.at = history[slices.IndexFunc(history, func(c commit) bool { return strings.HasSuffix(c.subject, fmt.Sprintf("(#%d)", number)) })].at
		}
		commitPulls[sha] = m
	}
	for i := range fixture.Journal {
		for j := range fixture.Journal[i].Layers {
			if sha, ok := renamed[fixture.Journal[i].Layers[j].Commit]; ok {
				fixture.Journal[i].Layers[j].Commit = sha
			}
		}
	}
	landedC := renamed["landed-c"]
	original := map[string]string{}
	for old, sha := range renamed {
		original[sha] = old
	}
	fixture.Journal[0].IntendedAt = fixture.Journal[0].IntendedAt.Add(-8 * time.Hour)
	runs := append(append(slices.Clone(fixture.Runs), weekBeforeRun), otherRuns...)
	for i := range runs {
		runs[i].Path = ".github/workflows/ci.yaml"
	}
	jobs := slices.Clone(fixture.Landed[0].Evidence.Jobs)
	jobs[0].CheckRunURL = "https://api.github.com/repos/acme/widgets/check-runs/99"
	// buildStagings are the week's stagings as Dispatch gives them when the build service tested the
	// group: its push ran on the build service, and so did the run of main at the group's last
	// merge, 30 seconds after that merge.
	buildStagings := slices.Clone(fixture.Stagings)
	buildStagings[0].Tester = "build"
	buildStagings[0].Pushes = []stagingPushRead{{N: 1, IntendedAt: buildStagings[0].StartedAt.Add(time.Minute), Build: goalServiceRun("passed")}}
	buildStagings[0].MainRuns = []buildMainRead{{Commit: landedC, IntendedAt: new(fixture.Landed[0].MergedAt.Add(30 * time.Second)), Build: goalServiceRun("passed")}}

	type liveFault struct {
		clock                             clock.Clock
		pullsFail                         string
		pullFails                         int
		mergedFact                        *time.Time
		stackUnread                       bool
		evidenceFails, rerun, recordsFail bool
		saturated                         bool
		lowOn, lowLeft                    string
		lowReset                          time.Time
		searchLeft                        int
		searchReset                       time.Time
		takeSearch                        bool
		tokenLife                         int64
		unreadBeforeFirstReady            bool
		reopenedAfterExpiry               bool
		pullsLimitReset                   time.Duration
		// buildTested serves the stagings the build service tested and runs goal with no
		// --actions-config and no --main-record-workflow.
		buildTested bool
	}
	type liveReading struct {
		goalReplay
		pullsCalls         int64
		stackReads         int64
		heldReads, expired int64
		actionsReads       int64
		lowServed          bool
		searchRefusals     int
	}
	live := func(t *testing.T, fault liveFault, extra ...string) liveReading {
		t.Helper()
		clk := cmp.Or(fault.clock, clock.Real())
		pullsLimitLifts := clk.Now().Add(2 * time.Hour)
		var pullsCalls, stackReads, heldReads, expired, actionsReads atomic.Int64
		var lowServed atomic.Bool
		search := goalSearchBudget{clock: clk}
		if fault.searchLeft != 0 {
			search.set(fault.searchLeft, fault.searchReset, fault.takeSearch)
		} else {
			search.fresh()
		}
		var tokenMu sync.Mutex
		tokenUses := map[string]int64{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			path := r.URL.Path
			if strings.Contains(path, "/actions/") {
				actionsReads.Add(1)
			}
			dispatchPath := strings.HasPrefix(path, "/api/v2/") || strings.HasPrefix(path, "/api/internal/")
			if version := r.Header.Get("X-GitHub-Api-Version"); !dispatchPath && version != "2022-11-28" {
				t.Errorf("GitHub read %s names API version %q, not 2022-11-28", r.URL, version)
			}
			if life := fault.tokenLife; life > 0 && !dispatchPath {
				token := r.Header.Get("Authorization")
				tokenMu.Lock()
				tokenUses[token]++
				uses := tokenUses[token]
				tokenMu.Unlock()
				if !strings.HasPrefix(token, "Bearer token-") || uses > life {
					expired.Add(1)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
			}
			switch {
			case path == "/search/issues":
				if !search.serve(w) {
					return
				}
			case !dispatchPath:
				if lowServed.Load() && clk.Now().Before(fault.lowReset) {
					heldReads.Add(1)
				}
				w.Header().Set("X-RateLimit-Resource", "core")
				w.Header().Set("X-RateLimit-Limit", "15000")
				w.Header().Set("X-RateLimit-Remaining", "14000")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(clk.Now().Add(time.Hour).Unix(), 10))
				if fault.lowOn == path && !lowServed.Load() {
					w.Header().Set("X-RateLimit-Remaining", fault.lowLeft)
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(fault.lowReset.Unix(), 10))
					lowServed.Store(true)
				}
			}
			switch {
			case path == "/search/issues":
				q := r.URL.Query().Get("q")
				_, window, _ := strings.Cut(q, "merged:")
				window, _, _ = strings.Cut(window, " ")
				lower, upper, _ := strings.Cut(window, "..")
				start, err1 := time.Parse(time.RFC3339, lower)
				last, err2 := time.Parse(time.RFC3339, upper)
				if err1 != nil || err2 != nil {
					t.Errorf("merged search names no time window: %q", q)
				}
				items := []map[string]int{}
				for _, pr := range fixture.PullRequests {
					if pr.MergedAt != nil && !pr.MergedAt.Before(start) && !pr.MergedAt.After(last) && (pr.Base == "main" || !strings.Contains(q, " base:main ")) {
						items = append(items, map[string]int{"number": pr.Number})
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(items), "incomplete_results": false, "items": items})
			case strings.HasPrefix(path, "/repos/acme/widgets/pulls/"):
				if path == fmt.Sprintf("/repos/acme/widgets/pulls/%d", fault.pullFails) {
					http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
					return
				}
				for _, pr := range fixture.PullRequests {
					if path == fmt.Sprintf("/repos/acme/widgets/pulls/%d", pr.Number) {
						mergedAt := pr.MergedAt
						if fact := fault.mergedFact; fact != nil && pr.Number == 3 {
							mergedAt = fact
							if fact.IsZero() {
								mergedAt = nil
							}
						}
						var mergedBy any
						if pr.MergedBy != "" {
							mergedBy = map[string]string{"login": pr.MergedBy, "type": pr.MergedByType}
						}
						_ = json.NewEncoder(w).Encode(map[string]any{"number": pr.Number, "head": map[string]string{"sha": pr.Head}, "base": map[string]string{"ref": pr.Base}, "merged_by": mergedBy, "created_at": pr.CreatedAt, "merged_at": mergedAt, "merge_commit_sha": pr.MergeCommitSHA})
						return
					}
				}
				t.Errorf("unexpected pull request %s", path)
				http.NotFound(w, r)
			case path == "/graphql":
				stackReads.Add(1)
				var request struct {
					Query     string `json:"query"`
					Variables struct {
						Owner, Name string
						Number      int
					} `json:"variables"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !strings.Contains(request.Query, "stack{number baseRefName}") || request.Variables.Owner != "acme" || request.Variables.Name != "widgets" {
					t.Errorf("GraphQL request %+v (%v); want the stack of a pull request of acme/widgets", request, err)
				}
				if fault.stackUnread && request.Variables.Number == 4 {
					_, _ = fmt.Fprint(w, `{"errors":[{"message":"Something went wrong while executing your query."}]}`)
					return
				}
				var stack any
				if i := slices.IndexFunc(fixture.PullRequests, func(pr pullRequest) bool { return pr.Number == request.Variables.Number }); i >= 0 && fixture.PullRequests[i].Stack != nil {
					stack = map[string]any{"number": fixture.PullRequests[i].Stack.Number, "baseRefName": fixture.PullRequests[i].Stack.Trunk}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"stack": stack}}}})
			case strings.HasPrefix(path, "/repos/acme/widgets/commits/") && strings.HasSuffix(path, "/pulls"):
				pullsCalls.Add(1)
				if fault.pullsLimitReset > 0 && clk.Now().Before(pullsLimitLifts) {
					w.Header().Set("X-RateLimit-Remaining", "0")
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(clk.Now().Add(fault.pullsLimitReset).Unix(), 10))
					http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
					return
				}
				sha := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/acme/widgets/commits/"), "/pulls")
				if fault.pullsFail != "" && (fault.pullsFail == sha || fault.pullsFail == "*") {
					http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
					return
				}
				pulls := []map[string]any{}
				if m, ok := commitPulls[sha]; ok {
					pulls = append(pulls, map[string]any{"number": m.number, "merged_at": m.at, "merge_commit_sha": sha, "base": map[string]string{"ref": m.base}})
					if m.number == 1 {
						pulls = append(pulls, map[string]any{"number": 4, "merged_at": nil, "merge_commit_sha": nil, "base": map[string]string{"ref": "legion/ACME-0"}})
					}
				}
				_ = json.NewEncoder(w).Encode(pulls)
			case path == "/api/internal/merge-bot/state":
				query := r.URL.Query()
				if query.Get("repo") != "acme/widgets" || query.Get("at") != fixture.From.Format(time.RFC3339) {
					t.Errorf("state query = %q, want repo acme/widgets and at %s", r.URL.RawQuery, fixture.From.Format(time.RFC3339))
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"first_group_at": fixture.Groups[0].PassAt, "group_at": fixture.Groups[1], "active_stagings": []any{}})
			case path == "/api/internal/merge-bot/first-readiness":
				query := r.URL.Query()
				if query.Get("repo") != "acme/widgets" || query.Get("numbers") == "" || query.Has("at") || query.Has("kind") {
					t.Errorf("first readiness query = %q, want repo acme/widgets and numbers alone", r.URL.RawQuery)
				}
				rows := []map[string]any{}
				for number := range strings.SplitSeq(query.Get("numbers"), ",") {
					switch number {
					case "1", "2", "3":
						n, _ := strconv.Atoi(number)
						rank := fixture.Groups[2].Members[n-1].Rank
						rows = append(rows, map[string]any{"number": n, "first_ready_at": fixture.Groups[2].PassAt, "first_ready_group": "ready", "rank": rank})
					case "4":
						if fault.reopenedAfterExpiry {
							rows = append(rows, map[string]any{"number": 4, "history_incomplete": true})
							continue
						}
						row := map[string]any{"number": 4, "first_ready_at": oldReadyAt, "first_ready_group": "pruned-ready", "rank": waiting.Rank}
						if fault.unreadBeforeFirstReady {
							row["first_unknown_at"], row["first_unknown_group"], row["first_unknown_reason"] = oldUnknownAt, "pruned-unread", "fact_not_read"
						}
						rows = append(rows, row)
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"items": rows, "total": len(rows), "next": nil})
			case path == "/api/v2/merge-bot/groups":
				if r.URL.Query().Get("day") <= "2026-12-07" {
					w.WriteHeader(http.StatusGone)
					return
				}
				groups := []groupRecord{}
				for _, g := range fixture.Groups {
					if g.PassAt.Format(time.DateOnly) == r.URL.Query().Get("day") {
						groups = append(groups, g)
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"groups": groups})
			case path == "/api/v2/merge-bot/staging":
				stagings, served := []stagingRead{}, fixture.Stagings
				if fault.buildTested {
					served = buildStagings
				}
				for _, s := range served {
					if s.StartedAt.Format(time.DateOnly) == r.URL.Query().Get("day") {
						stagings = append(stagings, s)
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"stagings": stagings})
			case path == "/api/v2/merge-bot/journal":
				day := r.URL.Query().Get("day")
				rows := []goalJournalRow{}
				for _, row := range fixture.Journal {
					on := row.IntendedAt.Format(time.DateOnly) == day
					for _, at := range []*time.Time{row.PostedAt, row.ConfirmedAt} {
						on = on || at != nil && at.Format(time.DateOnly) == day
					}
					if on {
						rows = append(rows, row)
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"entries": rows})
			case path == "/repos/acme/widgets/actions/workflows/ci.yaml/runs":
				if fault.saturated {
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1000, "workflow_runs": []workflowRun{}})
					return
				}
				serveCappedGoalRuns(t, w, r, runs)
			case path == "/repos/acme/widgets/actions/artifacts":
				if fault.recordsFail {
					http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
					return
				}
				_, _ = fmt.Fprint(w, `{"total_count":1,"artifacts":[{"id":701,"name":"main-record","created_at":"2026-12-09T00:00:00Z","workflow_run":{"id":700}}]}`)
			case path == "/repos/acme/widgets/actions/runs/700":
				_, _ = fmt.Fprint(w, `{"id":700,"path":".github/workflows/ci-main-record.yaml","head_branch":"main","head_repository":{"full_name":"acme/widgets"},"conclusion":"success"}`)
			case path == "/repos/acme/widgets/actions/runs/201":
				latest := fixture.Landed[0].Evidence.Run
				if fault.rerun {
					latest.Attempt = 2
				}
				_ = json.NewEncoder(w).Encode(latest)
			case path == "/repos/acme/widgets/actions/runs/201/attempts/1":
				if fault.evidenceFails {
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(fixture.Landed[0].Evidence.Run)
			case path == "/repos/acme/widgets/actions/runs/201/attempts/1/jobs":
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(jobs), "jobs": jobs})
			case path == "/repos/acme/widgets/actions/runs/201/artifacts":
				_, _ = fmt.Fprint(w, `{"total_count":1,"artifacts":[{"id":702,"name":"bazel-failed-99"}]}`)
			case path == "/repos/acme/widgets/actions/artifacts/701/zip":
				zipJSON(t, w, "main-record.json", fixture.Landed[0].Publications[0].Data)
			case path == "/repos/acme/widgets/actions/artifacts/702/zip":
				zipJSON(t, w, "failed-targets.json", fixture.Landed[0].Evidence.FailedTargets["31"])
			case path == "/repos/acme/widgets/git/commits/"+landedC, path == "/repos/acme/widgets/git/commits/staged-c":
				_, _ = fmt.Fprint(w, `{"tree":{"sha":"tree-c"}}`)
			case strings.HasPrefix(original[strings.TrimPrefix(path, "/repos/acme/widgets/git/commits/")], "landed-"):
				_, _ = fmt.Fprintf(w, `{"tree":{"sha":"tree-%s"}}`, original[strings.TrimPrefix(path, "/repos/acme/widgets/git/commits/")])
			default:
				t.Errorf("unexpected request %s", r.URL)
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		t.Setenv("DISPATCH_URL", server.URL)
		var stdout, stderr bytes.Buffer
		args := []string{"goal", "--actions-config", "testdata/staging/actions.json", "--main-record-workflow", ".github/workflows/ci-main-record.yaml", "--repo", "acme/widgets", "--branch", goalMainBranch, "--bot-login", goalBotMerger, "--from", fixture.From.Format(time.RFC3339), "--days", "2", "--github-api", server.URL}
		if fault.buildTested {
			args = slices.Delete(args, 1, 5)
		}
		previous := requestClock
		requestClock = clk
		defer func() { requestClock = previous }()
		code := run(t.Context(), append(args, extra...), &stdout, &stderr)
		return liveReading{
			goalReplay: goalReplay{code: code, stdout: stdout.String(), stderr: stderr.String()},
			pullsCalls: pullsCalls.Load(), stackReads: stackReads.Load(), heldReads: heldReads.Load(), actionsReads: actionsReads.Load(),
			expired: expired.Load(), lowServed: lowServed.Load(), searchRefusals: search.refusals(),
		}
	}
	// The week's group GitHub tested, so outcome (a) fails once: Dispatch records no run of main for
	// it. Every other judgment of the week holds.
	t.Run("historical exact-tree evidence", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "goal.json")
		g := live(t, liveFault{}, "--record", record)
		if !goalOnlyGitHubFails(g.goalReplay) {
			t.Fatalf("exit %d: %s; want only the FAIL %q", g.code, g.report(), goalGitHubFail(goalMainBranch))
		}
		b, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		var collected goalRecord
		if err := json.Unmarshal(b, &collected); err != nil {
			t.Fatal(err)
		}
		if len(collected.Runs) != 1400 {
			t.Fatalf("collected %d runs, want every one of 1400", len(collected.Runs))
		}
		numbers := make([]int, len(collected.PullRequests))
		for i, pr := range collected.PullRequests {
			numbers[i] = pr.Number
		}
		if !slices.Equal(numbers, []int{1, 2, 3, 4, 6}) || len(collected.Groups) != 2 || collected.Groups[0].ID != "prior" || len(collected.Stagings) != 1 {
			t.Fatalf("collected pull requests %+v, groups %+v and %d stagings; want the 4 merged and #4, prior and ready, and 1",
				collected.PullRequests, collected.Groups, len(collected.Stagings))
		}
		var readinessResult result
		population, _, _ := goalPopulation(&collected, newGoalReadiness(collected.Groups, collected.Stagings), goalOnMain(&collected), &readinessResult)
		i := slices.IndexFunc(population, func(pr goalReady) bool { return pr.pr.Number == 4 })
		if i < 0 || !population[i].first.Equal(oldReadyAt) || population[i].wait != 97*time.Hour {
			t.Fatalf("first readiness of #4 is missing or different in %+v, want %s and a 97-hour wait", population, oldReadyAt)
		}
		if four := collected.PullRequests[3]; !four.StackRead || four.Stack == nil || *four.Stack != (goalStack{Number: 41, Trunk: "main"}) || !collected.PullRequests[4].StackRead || collected.PullRequests[4].Stack != nil ||
			collected.PullRequests[0].StackRead || g.stackReads != 2 {
			t.Fatalf("collected %+v after %d stack reads; want #4 a layer of stack 41 on main and #6 in no stack, each read, and no other read", collected.PullRequests, g.stackReads)
		}
		for _, pr := range collected.PullRequests {
			i := slices.IndexFunc(fixture.PullRequests, func(f pullRequest) bool { return f.Number == pr.Number })
			if i < 0 || pr.MergedBy != fixture.PullRequests[i].MergedBy || pr.MergedByType != fixture.PullRequests[i].MergedByType {
				t.Fatalf("#%d recorded merged_by %q of type %q; GitHub's facts give %+v", pr.Number, pr.MergedBy, pr.MergedByType, fixture.PullRequests[max(i, 0)])
			}
		}
		if len(collected.Journal) != len(fixture.Journal) || len(collected.Landed) != 1 || collected.Landed[0].Staging != fixture.Stagings[0].ID || collected.Landed[0].Commit != landedC {
			t.Fatalf("collected journal %+v and landings %+v; want the %d rows once each and one landing of staging %s at %s", collected.Journal, collected.Landed, len(fixture.Journal), fixture.Stagings[0].ID, landedC)
		}
		if ev := collected.Landed[0].Evidence; ev.Run.Attempt != 1 || len(ev.FailedTargets) != 1 || ev.FailedTargets["31"] == nil {
			t.Fatalf("collected evidence %+v; want staging run 201's attempt 1 and its one failed-target file", ev)
		}
		if collected.MainHistory == nil || collected.MainHistory.Ref != "origin/main" || len(collected.MainHistory.Commits) != len(history)-6 || collected.MainHistory.ReadError != "" {
			t.Fatalf("recorded main history %+v; want origin/main's %d squash commits", collected.MainHistory, len(history)-6)
		}
		subjects := goalGitSubjectNumbers(t, repo)
		if last := collected.MainHistory.Commits[len(collected.MainHistory.Commits)-1]; subjects[last.SHA] != 91 {
			t.Fatalf("recorded main history ends at %+v; want the boundary, #91's commit, the last merged before the window", last)
		}
		for _, c := range collected.MainHistory.Commits {
			if !c.PullsRead || c.PullsError != "" || len(c.Pulls) != 1 || c.Pulls[0].Number != subjects[c.SHA] || c.Pulls[0].MergeCommitSHA != c.SHA {
				t.Fatalf("recorded commit %+v; want GitHub's answer of #%d with that merge commit", c, subjects[c.SHA])
			}
		}
		if g.pullsCalls != int64(len(history)-6) {
			t.Fatalf("%d commits read through commits/{sha}/pulls; want each of the %d once", g.pullsCalls, len(history)-6)
		}
		for _, want := range []string{"4 ready pull requests", "ready pull requests not merged: 1 at the start; at each day's end: 1, 1",
			"merges a day into main on main's first-parent history at origin/main, from 2026-12-09T05:00:00Z: 3, 0",
			"new failed test on main: //tests:new at input key " + goalNewTestKey + ", added by landed commit " + landedC,
			"merged in the window with no merge commit on main's first-parent history, outside the count: #6 into legion/ACME-1"} {
			if !strings.Contains(g.stdout, want) {
				t.Fatalf("stdout %s; want %q: #4 a ready stacked layer on main, #6 merged into another branch", g.stdout, want)
			}
		}
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"goal", "--actions-config", "testdata/staging/actions.json", "--main-record-workflow", ".github/workflows/ci-main-record.yaml", "--from-file", record}, &stdout, &stderr); code != 1 || stdout.String() != g.stdout {
			t.Fatalf("replay exit %d: %s%s; want exit 1 and the live report again", code, &stdout, &stderr)
		}
	})
	// The v155 run line names no --actions-config. A week whose group the build service tested is
	// read from Dispatch and passes without GitHub's Actions runs, and so does its replay.
	t.Run("a week the build service tested, with no Actions settings", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "goal-build.json")
		g := live(t, liveFault{buildTested: true}, "--record", record)
		want := "after staging " + fixture.Stagings[0].ID + "'s last merge, commit " + landedC + ", a full run tested the new main: the build service's run of main at " + landedC + ", launched 2026-12-09T07:00:30Z, passed"
		if g.code != 0 || !strings.Contains(g.stdout, want) || !strings.Contains(g.stdout, "group runs cancelled: 0 of 1 (0.0%)") || g.actionsReads != 0 {
			t.Fatalf("exit %d after %d GitHub Actions reads: %s; want exit 0, no Actions read, %q and one group run", g.code, g.actionsReads, g.report(), want)
		}
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"goal", "--from-file", record}, &stdout, &stderr); code != 0 || stdout.String() != g.stdout {
			t.Fatalf("replay exit %d: %s%s; want exit 0 and the live report again", code, &stdout, &stderr)
		}
	})
	// On the week the build service tested, which passes otherwise, #4's first readiness alone
	// makes the report UNKNOWN.
	for _, tc := range []struct {
		name, want string
		fault      liveFault
	}{
		{"pruned unread readiness still refuses",
			"UNKNOWN: #4's first ready record is unknown: the group of " + oldUnknownAt.Format(time.RFC3339) +
				" left it out fact_not_read, before its first ready record at " + oldReadyAt.Format(time.RFC3339),
			liveFault{unreadBeforeFirstReady: true, buildTested: true}},
		{"reopened after expiry still refuses", "UNKNOWN: #4's first readiness history expired before it reopened",
			liveFault{reopenedAfterExpiry: true, buildTested: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "goal.json")
			g := live(t, tc.fault, "--record", record)
			if g.code != 3 || !strings.Contains(g.stderr, tc.want) {
				t.Fatalf("live exit %d: %s; want UNKNOWN with %q", g.code, g.report(), tc.want)
			}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"goal", "--from-file", record}, &stdout, &stderr)
			if code != g.code || stderr.String() != g.stderr || stdout.String() != g.stdout {
				t.Fatalf("replay exit %d: %s%s; want the live report at exit %d:\n%s", code, &stdout, &stderr, g.code, g.report())
			}
		})
	}

	t.Run("unknown main ref", func(t *testing.T) {
		noRef := filepath.Join(t.TempDir(), "goal-no-ref.json")
		g := live(t, liveFault{}, "--main-ref", "origin/nothing", "--record", noRef)
		if g.code != 3 || !strings.Contains(g.stderr, "UNKNOWN: main's first-parent history at origin/nothing cannot be read") || strings.Contains(g.stdout, "PASS") {
			t.Fatalf("an unknown main ref: exit %d: %s; want exit 3 naming origin/nothing", g.code, g.report())
		}
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"goal", "--actions-config", "testdata/staging/actions.json", "--main-record-workflow", ".github/workflows/ci-main-record.yaml", "--from-file", noRef}, &stdout, &stderr); code != 3 || !strings.Contains(stderr.String(), "origin/nothing cannot be read") {
			t.Fatalf("its replay: exit %d: %s%s; want the same UNKNOWN", code, &stdout, &stderr)
		}
	})
	t.Run("saturated run slice", func(t *testing.T) {
		g := live(t, liveFault{saturated: true})
		if g.code != 3 || !strings.Contains(g.stderr, "1000-result limit") || strings.Contains(g.stdout, "PASS") {
			t.Fatalf("saturated slice exit=%d stdout=%s stderr=%s", g.code, g.stdout, g.stderr)
		}
	})
	t.Run("unreadable pull request", func(t *testing.T) {
		g := live(t, liveFault{pullFails: 2})
		if g.code != 3 || !strings.Contains(g.stderr, "UNKNOWN: #2 not read: GitHub GET /repos/acme/widgets/pulls/2: HTTP 500") || strings.Contains(g.stdout, "PASS") {
			t.Fatalf("#2's facts unreadable: exit=%d stdout=%s stderr=%s", g.code, g.stdout, g.stderr)
		}
	})
	// A group GitHub tested whose merges cannot all be placed still has no full run of main, so
	// outcome (a) fails beside the UNKNOWN of what cannot be read, and the run exits 1.
	partialGitHubFail := func(g goalReplay) bool {
		failures := g.faults("FAIL: ")
		return g.code == 1 && len(failures) == 1 && strings.HasPrefix(failures[0], "after staging "+fixture.Stagings[0].ID+"'s last merge, commit ") &&
			strings.HasSuffix(failures[0], goalGitHubFail("main")+"; the group merged #1, #2 of its 3 members")
	}
	t.Run("unreadable commit", func(t *testing.T) {
		g := live(t, liveFault{pullsFail: landedC})
		if !partialGitHubFail(g.goalReplay) ||
			!strings.Contains(g.stderr, "UNKNOWN: commit "+landedC[:12]+" (committed 2026-12-09T07:00:00Z) on main's first-parent history at origin/main: its pull request could not be read: GitHub GET /repos/acme/widgets/commits/"+landedC+"/pulls: HTTP 502") ||
			strings.Contains(g.stdout, "PASS") {
			t.Fatalf("#3's commit unreadable: exit=%d stdout=%s stderr=%s; want exit 1 with only the FAIL of the group GitHub tested", g.code, g.stdout, g.stderr)
		}
	})
	t.Run("all commits unreadable", func(t *testing.T) {
		g := live(t, liveFault{pullsFail: "*"})
		if g.code != 3 ||
			!strings.Contains(g.stderr, "UNKNOWN: main's first-parent history at origin/main holds no commit whose pull request merged before the window's start") ||
			g.pullsCalls != int64(len(history)-5) {
			t.Fatalf("every answer failing: exit=%d after %d commits/pulls reads (want the %d down to a week before the window) stdout=%s stderr=%s", g.code, g.pullsCalls, len(history)-5, g.stdout, g.stderr)
		}
	})
	// A group GitHub tested has no full run of main, so outcome (a) fails whatever can be read of
	// its evidence; what cannot be read leaves outcome (b) UNKNOWN, and the run exits 1.
	githubFail := "FAIL: after staging " + fixture.Stagings[0].ID + "'s last merge, commit " + landedC + ", " + goalGitHubFail("main")
	outcomeB := "UNKNOWN: outcome (b) of staging " + fixture.Stagings[0].ID + " is UNKNOWN: its merges #1, #2, #3 have no readable evidence: "
	t.Run("unreadable main records", func(t *testing.T) {
		g := live(t, liveFault{recordsFail: true})
		if g.code != 1 || !strings.Contains(g.stderr, githubFail) ||
			!strings.Contains(g.stderr, outcomeB+"the main records cannot be read: GitHub GET /repos/acme/widgets/actions/artifacts") ||
			!strings.Contains(g.stdout, "top-ranked 10%: ") || strings.Contains(g.stdout, "PASS") {
			t.Fatalf("main records unreadable: exit=%d stdout=%s stderr=%s; want exit 1 with %q", g.code, g.stdout, g.stderr, githubFail)
		}
	})
	t.Run("unreadable stack", func(t *testing.T) {
		g := live(t, liveFault{stackUnread: true})
		if g.code != 3 || !strings.Contains(g.stderr, "UNKNOWN: #4's stack not read: GitHub GraphQL: incomplete response") || strings.Contains(g.stdout, "PASS") {
			t.Fatalf("#4's stack unread: exit=%d stdout=%s stderr=%s", g.code, g.stdout, g.stderr)
		}
	})
	t.Run("unreadable staging run", func(t *testing.T) {
		g := live(t, liveFault{evidenceFails: true})
		if g.code != 1 || !strings.Contains(g.stderr, githubFail) || !strings.Contains(g.stderr, outcomeB) ||
			!strings.Contains(g.stderr, "/actions/runs/201/attempts/1: HTTP 404") || strings.Contains(g.stdout, "PASS") {
			t.Fatalf("staging run 201 unreadable: exit=%d stdout=%s stderr=%s; want exit 1 with %q", g.code, g.stdout, g.stderr, githubFail)
		}
		for _, want := range []string{"top-ranked 10%: ", "merges a day into main", "ready pull requests not merged: ", "group runs cancelled: "} {
			if !strings.Contains(g.stdout, want) {
				t.Fatalf("staging run 201 unreadable: stdout %s; want %q still printed", g.stdout, want)
			}
		}
	})
	t.Run("staging run retried", func(t *testing.T) {
		g := live(t, liveFault{rerun: true})
		if g.code != 1 || !strings.Contains(g.stderr, githubFail) ||
			!strings.Contains(g.stderr, outcomeB+"staging run 201's latest attempt is 2; the bot judged attempt 1, whose failed-target files a re-run may have deleted") ||
			strings.Contains(g.stdout, "PASS") {
			t.Fatalf("staging run 201 re-run: exit=%d stdout=%s stderr=%s; want exit 1 with %q", g.code, g.stdout, g.stderr, githubFail)
		}
		for _, want := range []string{"top-ranked 10%: ", "merges a day into main", "ready pull requests not merged: ", "group runs cancelled: "} {
			if !strings.Contains(g.stdout, want) {
				t.Fatalf("staging run 201 re-run: stdout %s; want %q still printed", g.stdout, want)
			}
		}
	})
	for _, tc := range []struct {
		name string
		fact time.Time
	}{
		{"null merge time", time.Time{}},
		{"merge time before window", fixture.From.Add(-time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := live(t, liveFault{mergedFact: &tc.fact})
			if !partialGitHubFail(g.goalReplay) || !strings.Contains(g.stderr, "UNKNOWN: #3 merge time is unreadable") || strings.Contains(g.stdout, "PASS") ||
				!strings.Contains(g.stdout, "the waits of the top-ranked 10% and the ready pull requests not merged: UNKNOWN (the population is UNKNOWN)") {
				t.Fatalf("#3 merged_at %v while the search lists it: exit=%d stdout=%s stderr=%s; want exit 1 with only the FAIL of the group GitHub tested", tc.fact, g.code, g.stdout, g.stderr)
			}
		})
	}
	for _, tc := range []struct{ path, left string }{
		{"/repos/acme/widgets/pulls/1", "5000"},
		{"/repos/acme/widgets/actions/workflows/ci.yaml/runs", "4999"},
		{"/repos/acme/widgets/actions/artifacts", "4999"},
		{"/repos/acme/widgets/actions/runs/700", "4999"},
		{"/repos/acme/widgets/commits/" + landedC + "/pulls", "4999"},
		{"/repos/acme/widgets/git/commits/" + landedC, "4999"},
		{"/repos/acme/widgets/actions/runs/201", "4999"},
		{"/repos/acme/widgets/actions/runs/201/attempts/1", "4999"},
		{"/repos/acme/widgets/actions/runs/201/attempts/1/jobs", "4999"},
		{"/repos/acme/widgets/actions/runs/201/artifacts", "4999"},
		{"/repos/acme/widgets/actions/artifacts/702/zip", "4999"},
	} {
		t.Run("core budget "+tc.path, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			fake.MoveAtEachArm(t)
			g := live(t, liveFault{clock: fake, lowOn: tc.path, lowLeft: tc.left, lowReset: fake.Now().Truncate(time.Second).Add(2 * time.Second)})
			if !g.lowServed || g.heldReads != 0 || !goalOnlyGitHubFails(g.goalReplay) || strings.Contains(g.report(), "stopped") {
				t.Errorf("%s left after %s: served %t, %d core reads before the reset, exit=%d (want 1, only the FAIL of a group GitHub tested); output %s", tc.left, tc.path, g.lowServed, g.heldReads, g.code, g.report())
			}
		})
	}
	for _, tc := range []struct {
		name        string
		left        int
		take        bool
		wantRefused int
	}{
		{"2 calls left", 2, false, 0},
		{"another session takes the calls left", 30, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			fake.MoveAtEachArm(t)
			g := live(t, liveFault{clock: fake, searchLeft: tc.left, searchReset: fake.Now().Truncate(time.Second).Add(2 * time.Second), takeSearch: tc.take})
			if !goalOnlyGitHubFails(g.goalReplay) || g.searchRefusals != tc.wantRefused {
				t.Errorf("%s: exit=%d (want 1, only the FAIL of a group GitHub tested), %d searches refused (want %d); output %s", tc.name, g.code, g.searchRefusals, tc.wantRefused, g.report())
			}
		})
	}
	for _, tc := range []struct {
		name  string
		reset time.Duration
		calls int64
		want  string
	}{
		{"commit reads refused for a rate limit for 2 hours", time.Minute, 4, "HTTP 403, refused for a rate limit 4 times"},
		{"commit reads refused for a rate limit that resets past the deadline", 45 * time.Minute, 1, "would pass merge-bot-check's 30-minute deadline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			fake.MoveAtEachArm(t)
			g := live(t, liveFault{clock: fake, pullsLimitReset: tc.reset})
			if g.code != 3 || g.pullsCalls != tc.calls || !strings.Contains(g.stderr, "UNKNOWN: GitHub GET /repos/acme/widgets/commits/") || !strings.Contains(g.stderr, tc.want) || strings.Contains(g.stdout, "PASS") {
				t.Errorf("exit=%d after %d commit reads; want 3 after %d, naming %q; output %s", g.code, g.pullsCalls, tc.calls, tc.want, g.report())
			}
		})
	}
	t.Run("token command renews expired tokens", func(t *testing.T) {
		command, tokenRuns := goalTokenScript(t)
		tokenRecord := filepath.Join(t.TempDir(), "goal-token.json")
		g := live(t, liveFault{tokenLife: 10}, "--github-token-command", command, "--record", tokenRecord)
		recorded, err := os.ReadFile(tokenRecord)
		if !goalOnlyGitHubFails(g.goalReplay) || err != nil || g.expired == 0 || int64(tokenRuns()) != g.expired+1 ||
			goalTokenValue.Match(recorded) || goalTokenValue.MatchString(g.report()) {
			t.Errorf("token command: exit=%d (want 1, only the FAIL of a group GitHub tested), record read %v, %d tokens for %d expiries (want one more), record holds a token %t; output %s",
				g.code, err, tokenRuns(), g.expired, goalTokenValue.Match(recorded), g.report())
		}
	})
}

// A live run for a second operator: another repository, another branch and another merge bot.
// The record must carry the settings its flags named, and the history it reads must be the ref
// the branch names, not a ref the checker holds.
func TestGoalLiveRecordsTheConfiguredBranchAndBot(t *testing.T) {
	const branch, bot = "release/stable", "widget-delivery[bot]"
	from := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	dir := goalGitRepoOn(t, branch, []struct {
		subject string
		at      time.Time
	}{{"the repository's start (#1)", from.Add(-30 * 24 * time.Hour)}, {"work (#2)", from.Add(time.Hour)}})
	t.Setenv("BUILD_WORKSPACE_DIRECTORY", dir)
	refused := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Forbidden"}`, http.StatusForbidden)
	}))
	defer refused.Close()
	t.Setenv("DISPATCH_URL", refused.URL)
	base := []string{"goal", "--actions-config", "testdata/staging/actions.json", "--main-record-workflow", ".github/workflows/ci-main-record.yaml",
		"--repo", "acme/widgets", "--from", from.Format(time.RFC3339), "--days", "2", "--github-api", refused.URL}
	record := filepath.Join(t.TempDir(), "goal.json")
	const fixtureToken = "fixture-token"
	base = append(base, "--github-token-command", "printf "+fixtureToken)
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), append(slices.Clone(base), "--branch", branch, "--bot-login", bot, "--record", record), &stdout, &stderr)
	if code != 3 || strings.Contains(stdout.String(), "PASS") {
		t.Fatalf("exit %d: %s%s; want exit 3, the stand-in refusing every GitHub read", code, &stdout, &stderr)
	}
	m := recordedJSON(t, record)
	if _, ok := m["job_minutes_file"]; ok {
		t.Errorf("live recording holds job_minutes_file %v; goal reads no job-minutes", m["job_minutes_file"])
	}
	recordBytes, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(recordBytes, []byte(fixtureToken)) {
		t.Error("live recording contains the credential command or its output")
	}
	history, _ := m["main_history"].(map[string]any)
	if m["branch"] != branch || m["bot_login"] != bot || history == nil || history["ref"] != "origin/"+branch {
		t.Fatalf("the record holds branch %v, bot %v and history %v; want %s, %s and the ref origin/%s its flags named",
			m["branch"], m["bot_login"], m["main_history"], branch, bot, branch)
	}
	// Without --branch, goal takes GitHub's default branch of the repository; without --bot-login,
	// the merge bot's logins come from the receipts of its merges.
	defaulted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/widgets" {
			_, _ = fmt.Fprintf(w, `{"full_name":"acme/widgets","default_branch":%q}`, branch)
			return
		}
		http.Error(w, `{"message":"Forbidden"}`, http.StatusForbidden)
	}))
	defer defaulted.Close()
	for _, tc := range []struct {
		name, bot string
		extra     []string
	}{
		{name: "no branch and no bot login"},
		{name: "no branch", bot: bot, extra: []string{"--bot-login", bot}},
		{name: "no bot login", extra: []string{"--branch", branch}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := filepath.Join(t.TempDir(), "goal.json")
			args := append(slices.Clone(base), "--github-api", defaulted.URL, "--record", saved)
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), append(args, tc.extra...), &stdout, &stderr); code != 3 || strings.Contains(stdout.String(), "PASS") {
				t.Fatalf("exit %d: %s%s; want exit 3, the stand-in refusing every read past the repository", code, &stdout, &stderr)
			}
			m := recordedJSON(t, saved)
			history, _ := m["main_history"].(map[string]any)
			bot, _ := m["bot_login"].(string)
			if m["branch"] != branch || bot != tc.bot || history == nil || history["ref"] != "origin/"+branch {
				t.Fatalf("the record holds branch %v, bot %v and history %v; want %s, %q and the ref origin/%s", m["branch"], m["bot_login"], m["main_history"], branch, tc.bot, branch)
			}
		})
	}
}
