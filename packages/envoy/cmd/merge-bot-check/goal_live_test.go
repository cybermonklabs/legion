package main

import (
	"bytes"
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
)

func TestGoalLiveSelectsHistoricalExactTreeEvidence(t *testing.T) {
	fixture := goalWeekRecord(t)
	goalKnownFailure(fixture)
	fixture.Runs = nil
	for i := range 1400 {
		fixture.Runs = append(fixture.Runs, workflowRun{ID: int64(5000 + i), Event: "merge_group", HeadSHA: "landed-c", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: fixture.From.Add(time.Duration(i/700)*24*time.Hour + time.Hour)})
	}
	weekBeforeRun := workflowRun{ID: 4000, Event: "merge_group", HeadSHA: "earlier-c", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: fixture.From.Add(-3 * 24 * time.Hour)}
	// Runs of ci.yaml that are no group run: a pull request's in each week and a push to main in the
	// window. The cancelled rule counts group runs only.
	otherRuns := []workflowRun{
		{ID: 3999, Event: "pull_request", HeadBranch: "feature", HeadSHA: "pr-a", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: fixture.From.Add(-2 * 24 * time.Hour)},
		{ID: 9000, Event: "pull_request", HeadBranch: "feature", HeadSHA: "pr-b", Attempt: 1, Status: "completed", Conclusion: "cancelled", CreatedAt: fixture.From.Add(2 * time.Hour)},
		{ID: 9001, Event: "push", HeadBranch: "main", HeadSHA: "landed-c", Attempt: 1, Status: "completed", Conclusion: "success", CreatedAt: fixture.From.Add(3 * time.Hour)},
	}
	// #4, ranked lowest, was created two days before the window and is ready all through it, left
	// out beyond_size, and does not merge: the collection reads its facts, and reads the groups back
	// to the day before its creation, where the earliest group, older, is at or before it. It is a
	// layer of stack 41, based on the layer below's branch, whose trunk is main, which GitHub's
	// stack object gives: its merge target is main.
	fixture.PullRequests = append(fixture.PullRequests, pullRequest{Number: 4, Head: goalHead(4), Base: "legion/ACME-0", Stack: &goalStack{Number: 41, Trunk: "main"}, CreatedAt: time.Date(2026, 12, 7, 3, 0, 0, 0, time.UTC)})
	// #6, merged into another branch in the window with no merge commit on main: GitHub's merged
	// search lists it, and it is in no group, so it is outside the count and no candidate.
	stackedAt := fixture.From.Add(4 * time.Hour)
	fixture.PullRequests = append(fixture.PullRequests, pullRequest{Number: 6, Head: goalHead(6), Base: "legion/ACME-1", CreatedAt: fixture.From.Add(-time.Hour), MergedAt: &stackedAt, MergeCommitSHA: "elsewhere-6"})
	waiting := goalLeftOut{Number: 4, Head: goalHead(4), Reason: "beyond_size", Rank: goalRankOf(4, 3, "a3")}
	for i := range fixture.Groups {
		fixture.Groups[i].LeftOut = append(fixture.Groups[i].LeftOut, waiting)
		fixture.Groups[i].Judgement++
	}
	fixture.Groups = append([]groupRecord{{ID: "older", PassAt: time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC), Judgement: 1, Members: []goalMember{}, LeftOut: []goalLeftOut{}}}, fixture.Groups...)
	// goal runs in a checkout whose origin/main holds a squash commit for each merge the stand-in's
	// searches list, the week before's and the window's, and a tip past the window's end. Below the
	// week before: #88, merged 30 seconds before its start, within the walk's minute of slack, so no
	// boundary; #89, merged two hours before it, the walk's boundary; and #87, nine days before the
	// window, which the walk never reads. Its root commit is a month older, past the walk's floor.
	type commit = struct {
		subject string
		at      time.Time
	}
	history := []commit{{"the repository's start", fixture.From.Add(-30 * 24 * time.Hour)}, {"older work (#87)", fixture.From.Add(-9 * 24 * time.Hour)},
		{"the day before (#89)", fixture.From.Add(-goalWeek - 2*time.Hour)}, {"at the edge (#88)", fixture.From.Add(-goalWeek - 30*time.Second)}}
	for i, number := range fixture.MergedBefore {
		history = append(history, commit{fmt.Sprintf("earlier work (#%d)", number), fixture.From.Add(-goalWeek + time.Duration(i+1)*time.Hour)})
	}
	for _, pr := range fixture.PullRequests {
		if goalMerged(pr, fixture.From, fixture.From.Add(2*24*time.Hour)) && pr.Base == "main" {
			history = append(history, commit{fmt.Sprintf("work (#%d)", pr.Number), *pr.MergedAt})
		}
	}
	// Main reached the window's merges in their number order: #3, the staging's last member, last.
	slices.SortStableFunc(history, func(a, b commit) int { return a.at.Compare(b.at) })
	history = append(history, commit{"a direct push", fixture.From.Add(3 * 24 * time.Hour)})
	repo := goalGitRepo(t, history)
	t.Setenv("BUILD_WORKSPACE_DIRECTORY", repo)
	// Each merge into main's merge commit is its squash commit in the repository: the facts, the
	// journal's layers and the stand-in's answers name those commits. The stand-in answers
	// GET /repos/{repo}/commits/{sha}/pulls with the pull request each commit merged.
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
	// #1's merge was intended the evening before it was confirmed, so the journal serves its unit on
	// both days and the collection keeps it once.
	fixture.Journal[0].IntendedAt = fixture.Journal[0].IntendedAt.Add(-8 * time.Hour)
	runs := append(append(slices.Clone(fixture.Runs), weekBeforeRun), otherRuns...)
	jobs := slices.Clone(fixture.Landed[0].Evidence.Jobs)
	jobs[0].CheckRunURL = "https://api.github.com/repos/acme/widgets/check-runs/99"

	type liveFault struct {
		// pullsFail, when set, is a commit whose commits/pulls route answers 502, or "*" for every commit.
		pullsFail string
		// pullFails, when set, is the pull request whose facts the stand-in answers 500.
		pullFails int
		// mergedFact, when set, is #3's merged_at in its own facts while GitHub's merged search still
		// lists it in the window.
		mergedFact *time.Time
		// stackUnread, when set, makes GraphQL answer an error for #4's stack.
		stackUnread bool
		// evidenceFails, when set, makes the staging run 201's attempt 1 answer 404,
		// rerun makes the run's latest attempt 2, and recordsFail makes the main-record listing answer
		// 500.
		evidenceFails, rerun, recordsFail bool
		saturated                         bool
		// lowOn, when set, is the GitHub path whose first response says lowLeft calls of the core
		// budget remain, at or under goalBudgetFloor, until its reset at lowReset; heldReads counts the
		// core reads that reach the stand-in after that response and before the reset.
		lowOn, lowLeft string
		lowReset       time.Time
		searchLeft     int
		searchReset    time.Time
		takeSearch     bool
		// tokenLife, when set, is how many GitHub requests each token from --github-token-command serves
		// before it expires: a request with an expired token, or with none, draws a 401, which expired
		// counts.
		tokenLife int64
	}
	type liveReading struct {
		goalReplay
		// pullsCalls counts the commits read through GET /repos/{repo}/commits/{sha}/pulls.
		pullsCalls int64
		// stackReads counts the stacks read through GraphQL.
		stackReads         int64
		heldReads, expired int64
		lowServed          bool
		searchRefusals     int
	}
	// Share only the read-only fixture. Each invocation has its own HTTP server, counters and
	// budgets so no failure, request or token from one case can affect the next.
	live := func(t *testing.T, fault liveFault, extra ...string) liveReading {
		t.Helper()
		var pullsCalls, stackReads, heldReads, expired atomic.Int64
		var lowServed atomic.Bool
		// The stand-in sends GitHub's rate headers as GitHub does: the search budget's, a limit of 30,
		// on /search/issues (goalSearchBudget), and the core budget's on every other GitHub read, with a
		// reset an hour on.
		var search goalSearchBudget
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
			// Each GitHub read names REST API version 2022-11-28, whose pull requests carry
			// merge_commit_sha; a later version leaves the key out of every pull request.
			if version := r.Header.Get("X-GitHub-Api-Version"); !strings.HasPrefix(path, "/api/v2/") && version != "2022-11-28" {
				t.Errorf("GitHub read %s names API version %q, not 2022-11-28", r.URL, version)
			}
			if life := fault.tokenLife; life > 0 && !strings.HasPrefix(path, "/api/v2/") {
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
			case !strings.HasPrefix(path, "/api/v2/"):
				if lowServed.Load() && time.Now().Before(fault.lowReset) {
					heldReads.Add(1)
				}
				w.Header().Set("X-RateLimit-Resource", "core")
				w.Header().Set("X-RateLimit-Limit", "15000")
				w.Header().Set("X-RateLimit-Remaining", "14000")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
				if fault.lowOn == path && !lowServed.Load() {
					w.Header().Set("X-RateLimit-Remaining", fault.lowLeft)
					w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(fault.lowReset.Unix(), 10))
					lowServed.Store(true)
				}
			}
			switch {
			case path == "/search/issues":
				// One day of merges: merged:<start>..<last second>, inclusive; base:main leaves out a
				// merge into another branch, as GitHub does.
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
				if start.Equal(fixture.From.Add(-goalWeek)) {
					for _, number := range fixture.MergedBefore {
						items = append(items, map[string]int{"number": number})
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
				// GitHub's stack object on a pull request: null for one in no stack.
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
				// The merged pull request whose merge commit the first-parent commit is, as GitHub
				// answers it; a commit no pull request merged answers none.
				pullsCalls.Add(1)
				sha := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/acme/widgets/commits/"), "/pulls")
				if fault.pullsFail != "" && (fault.pullsFail == sha || fault.pullsFail == "*") {
					http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
					return
				}
				pulls := []map[string]any{}
				if m, ok := commitPulls[sha]; ok {
					pulls = append(pulls, map[string]any{"number": m.number, "merged_at": m.at, "merge_commit_sha": sha, "base": map[string]string{"ref": m.base}})
					if m.number == 1 {
						// An open pull request whose head holds the commit too, which goal leaves out.
						pulls = append(pulls, map[string]any{"number": 4, "merged_at": nil, "merge_commit_sha": nil, "base": map[string]string{"ref": "legion/ACME-0"}})
					}
				}
				_ = json.NewEncoder(w).Encode(pulls)
			case path == "/api/v2/merge-bot/groups":
				groups := []groupRecord{}
				for _, g := range fixture.Groups {
					if g.PassAt.Format(time.DateOnly) == r.URL.Query().Get("day") {
						groups = append(groups, g)
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"groups": groups})
			case path == "/api/v2/merge-bot/staging":
				stagings := []stagingRead{}
				for _, s := range fixture.Stagings {
					if s.StartedAt.Format(time.DateOnly) == r.URL.Query().Get("day") {
						stagings = append(stagings, s)
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"stagings": stagings})
			case path == "/api/v2/merge-bot/journal":
				// A unit is served on each day the bot wrote it, intended, posted or confirmed, as the
				// route serves it.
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
				_, _ = fmt.Fprint(w, `{"artifacts":[{"id":701,"name":"main-record","created_at":"2026-12-09T00:00:00Z","workflow_run":{"id":700}}]}`)
			case path == "/repos/acme/widgets/actions/runs/700":
				_, _ = fmt.Fprint(w, `{"id":700,"path":".github/workflows/ci-main-record.yaml","head_branch":"main","head_repository":{"full_name":"acme/widgets"},"conclusion":"success"}`)
			// Staging run 201: the bot judged attempt 1, the fixture's evidence. With rerun set, a re-run
			// made attempt 2 the run's latest, and attempt 1's failed-target files may be gone.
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
				_ = json.NewEncoder(w).Encode(map[string]any{"jobs": jobs})
			case path == "/repos/acme/widgets/actions/runs/201/artifacts":
				_, _ = fmt.Fprint(w, `{"artifacts":[{"id":702,"name":"bazel-failed-99"}]}`)
			case path == "/repos/acme/widgets/actions/artifacts/701/zip":
				zipJSON(t, w, "main-record.json", fixture.Landed[0].Publications[0].Data)
			case path == "/repos/acme/widgets/actions/artifacts/702/zip":
				zipJSON(t, w, "failed-targets.json", fixture.Landed[0].Evidence.FailedTargets["31"])
			case path == "/repos/acme/widgets/git/commits/"+landedC, path == "/repos/acme/widgets/git/commits/staged-c":
				_, _ = fmt.Fprint(w, `{"tree":{"sha":"tree-c"}}`)
			case strings.HasPrefix(original[strings.TrimPrefix(path, "/repos/acme/widgets/git/commits/")], "landed-"):
				// An earlier merge of the staging holds part of its tree, not the tested one.
				_, _ = fmt.Fprintf(w, `{"tree":{"sha":"tree-%s"}}`, original[strings.TrimPrefix(path, "/repos/acme/widgets/git/commits/")])
			default:
				t.Errorf("unexpected request %s", r.URL)
				http.NotFound(w, r)
			}
		}))
		defer server.Close()
		t.Setenv("DISPATCH_URL", server.URL)
		var stdout, stderr bytes.Buffer
		args := []string{"goal", "--repo", "acme/widgets", "--from", fixture.From.Format(time.RFC3339), "--days", "2", "--github-api", server.URL}
		code := run(t.Context(), append(args, extra...), &stdout, &stderr)
		return liveReading{
			goalReplay: goalReplay{code: code, stdout: stdout.String(), stderr: stderr.String()},
			pullsCalls: pullsCalls.Load(), stackReads: stackReads.Load(), heldReads: heldReads.Load(),
			expired: expired.Load(), lowServed: lowServed.Load(), searchRefusals: search.refusals(),
		}
	}
	// The job-minutes come from job-minutes.sh's file for the run's two windows, read and recorded
	// whole; a file that cannot be read is UNKNOWN in the report and gates nothing.
	minutes := filepath.Join(t.TempDir(), "job-minutes.json")
	minutesFile := goalJobMinutesFor(&goalRecord{Repo: "acme/widgets", From: fixture.From, Days: 2}, nil)
	if err := os.WriteFile(minutes, minutesFile, 0o600); err != nil {
		t.Fatal(err)
	}
	const weekBeforeMinutes, windowMinutes = "runner job-minutes, the week before: 600 over 20 runs", "runner job-minutes, the window: 900 over 30 runs"
	t.Run("historical exact-tree evidence", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "goal.json")
		g := live(t, liveFault{}, "--job-minutes-file", minutes, "--record", record)
		if g.code != 0 {
			t.Fatalf("exit %d: %s", g.code, g.report())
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
		// The merged searches carry no base: #6, merged into another branch, is listed and its facts
		// read. GraphQL gives the stacks of the two based off main whose merge commits main's history
		// does not hold: #4, a layer of stack 41 on main, and #6, in no stack.
		numbers := make([]int, len(collected.PullRequests))
		for i, pr := range collected.PullRequests {
			numbers[i] = pr.Number
		}
		if !slices.Equal(numbers, []int{1, 2, 3, 4, 6}) || !slices.Equal(collected.MergedBefore, fixture.MergedBefore) || len(collected.Groups) != 3 || collected.Groups[0].ID != "older" || len(collected.Stagings) != 1 {
			t.Fatalf("collected pull requests %+v, merged the week before %v, groups %+v and %d stagings; want the 4 merged and #4, %v, older, prior and ready, and 1",
				collected.PullRequests, collected.MergedBefore, collected.Groups, len(collected.Stagings), fixture.MergedBefore)
		}
		if four := collected.PullRequests[3]; !four.StackRead || four.Stack == nil || *four.Stack != (goalStack{Number: 41, Trunk: "main"}) || !collected.PullRequests[4].StackRead || collected.PullRequests[4].Stack != nil ||
			collected.PullRequests[0].StackRead || g.stackReads != 2 {
			t.Fatalf("collected %+v after %d stack reads; want #4 a layer of stack 41 on main and #6 in no stack, each read, and no other read", collected.PullRequests, g.stackReads)
		}
		// goal reads who merged each pull request from the facts it fetches: each recorded merged_by and
		// merged_by_type are GitHub's merged_by.login and merged_by.type.
		for _, pr := range collected.PullRequests {
			i := slices.IndexFunc(fixture.PullRequests, func(f pullRequest) bool { return f.Number == pr.Number })
			if i < 0 || pr.MergedBy != fixture.PullRequests[i].MergedBy || pr.MergedByType != fixture.PullRequests[i].MergedByType {
				t.Fatalf("#%d recorded merged_by %q of type %q; GitHub's facts give %+v", pr.Number, pr.MergedBy, pr.MergedByType, fixture.PullRequests[max(i, 0)])
			}
		}
		// The journal's rows are recorded once each, and the landing is linked through them to its
		// staging: the staging's last merge, #3's commit, carries the evidence.
		if len(collected.Journal) != len(fixture.Journal) || len(collected.Landed) != 1 || collected.Landed[0].Staging != fixture.Stagings[0].ID || collected.Landed[0].Commit != landedC {
			t.Fatalf("collected journal %+v and landings %+v; want the %d rows once each and one landing of staging %s at %s", collected.Journal, collected.Landed, len(fixture.Journal), fixture.Stagings[0].ID, landedC)
		}
		// The evidence is staging run 201's attempt 1, the attempt the bot judged.
		if ev := collected.Landed[0].Evidence; ev.Run.Attempt != 1 || len(ev.FailedTargets) != 1 || ev.FailedTargets["31"] == nil {
			t.Fatalf("collected evidence %+v; want staging run 201's attempt 1 and its one failed-target file", ev)
		}
		// The walk reads every commit from the newest committed before the window's end down to its
		// boundary, #89's commit, which merged two hours before the week before: #88 above it, within
		// the minute of slack, but neither #87 nor the root below it, nor the direct push past the
		// window's end.
		if collected.MainHistory == nil || collected.MainHistory.Ref != "origin/main" || len(collected.MainHistory.Commits) != len(history)-3 || collected.MainHistory.ReadError != "" {
			t.Fatalf("recorded main history %+v; want origin/main's %d squash commits", collected.MainHistory, len(history)-3)
		}
		subjects := goalGitSubjectNumbers(t, repo)
		if last := collected.MainHistory.Commits[len(collected.MainHistory.Commits)-1]; subjects[last.SHA] != 89 {
			t.Fatalf("recorded main history ends at %+v; want the boundary, #89's commit", last)
		}
		// Each of those commits is read once through GET /repos/{repo}/commits/{sha}/pulls, and carries
		// the pull request whose merge commit it is.
		for _, c := range collected.MainHistory.Commits {
			if !c.PullsRead || c.PullsError != "" || len(c.Pulls) != 1 || c.Pulls[0].Number != subjects[c.SHA] || c.Pulls[0].MergeCommitSHA != c.SHA {
				t.Fatalf("recorded commit %+v; want GitHub's answer of #%d with that merge commit", c, subjects[c.SHA])
			}
		}
		if g.pullsCalls != int64(len(history)-3) {
			t.Fatalf("%d commits read through commits/{sha}/pulls; want each of the %d once", g.pullsCalls, len(history)-3)
		}
		for _, want := range []string{"4 ready pull requests", "ready and not merged: 1 at the start, 1 at the end",
			"merges into main on main's first-parent history at origin/main: 2 in the week before, 3 in the window",
			"merged in the window with no merge commit on main's first-parent history, outside the count: #6 into legion/ACME-1"} {
			if !strings.Contains(g.stdout, want) {
				t.Fatalf("stdout %s; want %q: #4 a ready stacked layer on main, #6 merged into another branch", g.stdout, want)
			}
		}
		var recordedMinutes bytes.Buffer
		if err := json.Compact(&recordedMinutes, collected.JobMinutes); err != nil || !bytes.Equal(recordedMinutes.Bytes(), minutesFile) || !strings.Contains(g.stdout, weekBeforeMinutes) || !strings.Contains(g.stdout, windowMinutes) {
			t.Fatalf("recorded job-minutes %s, stdout %s; want the file whole and each week's figure", collected.JobMinutes, g.stdout)
		}
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"goal", "--from-file", record}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), weekBeforeMinutes) || !strings.Contains(stdout.String(), windowMinutes) {
			t.Fatalf("replay exit %d: %s%s; want each week's figure from the recorded file", code, &stdout, &stderr)
		}
	})

	t.Run("missing job-minutes file", func(t *testing.T) {
		g := live(t, liveFault{}, "--job-minutes-file", minutes+".missing")
		if g.code != 0 || !strings.Contains(g.stdout, "runner job-minutes, the window: UNKNOWN (--job-minutes-file "+minutes+".missing cannot be read") {
			t.Fatalf("a missing job-minutes file: exit %d: %s; want exit 0 and the job-minutes UNKNOWN", g.code, g.report())
		}
	})
	t.Run("unknown main ref", func(t *testing.T) {
		// A main ref the checkout does not hold makes the run UNKNOWN naming it, and so does its replay.
		noRef := filepath.Join(t.TempDir(), "goal-no-ref.json")
		g := live(t, liveFault{}, "--job-minutes-file", minutes, "--main-ref", "origin/nothing", "--record", noRef)
		if g.code != 3 || !strings.Contains(g.stderr, "UNKNOWN: main's first-parent history at origin/nothing cannot be read") || strings.Contains(g.stdout, "PASS") {
			t.Fatalf("an unknown main ref: exit %d: %s; want exit 3 naming origin/nothing", g.code, g.report())
		}
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"goal", "--from-file", noRef}, &stdout, &stderr); code != 3 || !strings.Contains(stderr.String(), "origin/nothing cannot be read") {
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
		// A pull request whose facts cannot be read makes the collection UNKNOWN naming it, never a
		// verdict on the others.
		g := live(t, liveFault{pullFails: 2})
		if g.code != 3 || !strings.Contains(g.stderr, "UNKNOWN: #2 not read: GitHub GET /repos/acme/widgets/pulls/2: HTTP 500") || strings.Contains(g.stdout, "PASS") {
			t.Fatalf("#2's facts unreadable: exit=%d stdout=%s stderr=%s", g.code, g.stdout, g.stderr)
		}
	})
	t.Run("unreadable commit", func(t *testing.T) {
		// A first-parent commit whose pull request cannot be read leaves merges a day unplaced: the run
		// is UNKNOWN naming the commit, never a count without it.
		g := live(t, liveFault{pullsFail: landedC})
		if g.code != 3 ||
			!strings.Contains(g.stderr, "UNKNOWN: commit "+landedC[:12]+" (committed 2026-12-09T07:00:00Z) on main's first-parent history at origin/main: its pull request could not be read: GitHub GET /repos/acme/widgets/commits/"+landedC+"/pulls: HTTP 502") ||
			strings.Contains(g.stdout, "PASS") {
			t.Fatalf("#3's commit unreadable: exit=%d stdout=%s stderr=%s", g.code, g.stdout, g.stderr)
		}
	})
	t.Run("all commits unreadable", func(t *testing.T) {
		// With every commits/pulls answer failing the walk finds no boundary: it stops at the root,
		// committed before its floor a week before the week before, unread, and the history is UNKNOWN.
		g := live(t, liveFault{pullsFail: "*"})
		if g.code != 3 ||
			!strings.Contains(g.stderr, "UNKNOWN: main's first-parent history at origin/main holds no commit whose pull request merged before the week before's start") ||
			g.pullsCalls != int64(len(history)-2) {
			t.Fatalf("every answer failing: exit=%d after %d commits/pulls reads (want the %d above the root) stdout=%s stderr=%s", g.code, g.pullsCalls, len(history)-2, g.stdout, g.stderr)
		}
	})
	t.Run("unreadable main records", func(t *testing.T) {
		// A main-record listing that cannot be read is given to the landing: its week's failed-test
		// rule is UNKNOWN naming it, and the run goes on.
		g := live(t, liveFault{recordsFail: true})
		if g.code != 3 ||
			!strings.Contains(g.stderr, "have no readable evidence: the main records cannot be read: GitHub GET /repos/acme/widgets/actions/artifacts") ||
			!strings.Contains(g.stdout, "top-ranked 10%: ") {
			t.Fatalf("main records unreadable: exit=%d stdout=%s stderr=%s", g.code, g.stdout, g.stderr)
		}
	})
	t.Run("unreadable stack", func(t *testing.T) {
		// A pull request based off main whose stack GraphQL cannot answer leaves its merge target
		// unknown: the run is UNKNOWN naming it.
		g := live(t, liveFault{stackUnread: true})
		if g.code != 3 || !strings.Contains(g.stderr, "UNKNOWN: #4's stack not read: GitHub GraphQL: incomplete response") || strings.Contains(g.stdout, "PASS") {
			t.Fatalf("#4's stack unread: exit=%d stdout=%s stderr=%s", g.code, g.stdout, g.stderr)
		}
	})
	t.Run("unreadable staging run", func(t *testing.T) {
		// A landing whose staging run cannot be read (HTTP 404) leaves the week's failed-test rule
		// UNKNOWN naming it, and the collection goes on: the median, the floor, the backlog and the
		// cancellations are judged and printed still.
		g := live(t, liveFault{evidenceFails: true})
		if g.code != 3 ||
			!strings.Contains(g.stderr, "UNKNOWN: the week's failed-test rule is UNKNOWN: staging "+fixture.Stagings[0].ID+"'s merges #1, #2, #3 have no readable evidence: ") ||
			!strings.Contains(g.stderr, "/actions/runs/201/attempts/1: HTTP 404") || strings.Contains(g.stdout, "PASS") {
			t.Fatalf("staging run 201 unreadable: exit=%d stdout=%s stderr=%s", g.code, g.stdout, g.stderr)
		}
		for _, want := range []string{"top-ranked 10%: ", "merges a day: ", "ready and not merged: ", "group runs cancelled: "} {
			if !strings.Contains(g.stdout, want) {
				t.Fatalf("staging run 201 unreadable: stdout %s; want %q still printed", g.stdout, want)
			}
		}
	})
	t.Run("staging run retried", func(t *testing.T) {
		// A staging run whose latest attempt is not 1, attempt 1 failed and a re-run passed, leaves the
		// week's failed-test rule UNKNOWN naming it, since GitHub deletes a re-run job's earlier
		// artifacts; the other rules are judged and printed still.
		g := live(t, liveFault{rerun: true})
		if g.code != 3 ||
			!strings.Contains(g.stderr, "have no readable evidence: staging run 201's latest attempt is 2; the bot judged attempt 1, whose failed-target files a re-run may have deleted") ||
			strings.Contains(g.stdout, "PASS") {
			t.Fatalf("staging run 201 re-run: exit=%d stdout=%s stderr=%s", g.code, g.stdout, g.stderr)
		}
		for _, want := range []string{"top-ranked 10%: ", "merges a day: ", "ready and not merged: ", "group runs cancelled: "} {
			if !strings.Contains(g.stdout, want) {
				t.Fatalf("staging run 201 re-run: stdout %s; want %q still printed", g.stdout, want)
			}
		}
	})
	// GitHub's merged search lists #3 in the window while its own facts give no merge time in it:
	// merged_at null, or an hour before the window. Each is UNKNOWN naming #3, never a verdict
	// that drops it or reads it as not merged.
	for _, tc := range []struct {
		name string
		fact time.Time
	}{
		{"null merge time", time.Time{}},
		{"merge time before window", fixture.From.Add(-time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := live(t, liveFault{mergedFact: &tc.fact})
			if g.code != 3 || !strings.Contains(g.stderr, "UNKNOWN: #3 merge time is unreadable") || strings.Contains(g.stderr, "FAIL") || strings.Contains(g.stdout, "PASS") ||
				!strings.Contains(g.stdout, "R10's population rules are not judged: the population is UNKNOWN") {
				t.Fatalf("#3 merged_at %v while the search lists it: exit=%d stdout=%s stderr=%s", tc.fact, g.code, g.stdout, g.stderr)
			}
		})
	}
	// Each bulk GitHub read holds at the shared core budget: once one response of it says 4999 calls
	// remain, or exactly 5000, at or under goalBudgetFloor, no core read reaches the stand-in until
	// the reset that response names, 2 seconds on. Then the run goes on, reads everything and passes.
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
			g := live(t, liveFault{lowOn: tc.path, lowLeft: tc.left, lowReset: time.Now().Truncate(time.Second).Add(2 * time.Second)}, "--job-minutes-file", minutes)
			if !g.lowServed || g.heldReads != 0 || g.code != 0 || strings.Contains(g.report(), "stopped") || !strings.Contains(g.stdout, windowMinutes) {
				t.Errorf("%s left after %s: served %t, %d core reads before the reset, exit=%d (want 0); output %s", tc.left, tc.path, g.lowServed, g.heldReads, g.code, g.report())
			}
		})
	}
	// The searches keep to GitHub's search budget, which every session on the identity shares. With
	// 2 calls left before its reset, the third search waits for the reset rather than being refused;
	// when another session takes the calls left after the first search, the second is refused and
	// sent again after the reset. Both runs pass. A search response's calls left, 30 at most, never
	// stop the core reads.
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
			g := live(t, liveFault{searchLeft: tc.left, searchReset: time.Now().Truncate(time.Second).Add(2 * time.Second), takeSearch: tc.take})
			if g.code != 0 || g.searchRefusals != tc.wantRefused {
				t.Errorf("%s: exit=%d (want 0), %d searches refused (want %d); output %s", tc.name, g.code, g.searchRefusals, tc.wantRefused, g.report())
			}
		})
	}
	t.Run("token command renews expired tokens", func(t *testing.T) {
		// With --github-token-command every GitHub request carries the token the command gave, and a
		// token that has served 10 requests expires with a 401: the run takes a new token from the
		// command each time, sends the refused request again and passes, and neither its output nor its
		// record holds a token.
		command, tokenRuns := goalTokenScript(t)
		tokenRecord := filepath.Join(t.TempDir(), "goal-token.json")
		g := live(t, liveFault{tokenLife: 10}, "--job-minutes-file", minutes, "--github-token-command", command, "--record", tokenRecord)
		recorded, err := os.ReadFile(tokenRecord)
		if g.code != 0 || err != nil || g.expired == 0 || int64(tokenRuns()) != g.expired+1 ||
			goalTokenValue.Match(recorded) || goalTokenValue.MatchString(g.report()) || !strings.Contains(g.stdout, windowMinutes) {
			t.Errorf("token command: exit=%d (want 0), record read %v, %d tokens for %d expiries (want one more), record holds a token %t; output %s",
				g.code, err, tokenRuns(), g.expired, goalTokenValue.Match(recorded), g.report())
		}
	})
}
