package main

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// runtimeActionsApp is GitHub Actions' App, which creates the runs of the repository's workflows
// and which main's ruleset requires CI's checks from.
const runtimeActionsApp = 15368

// runtimeSuite is the check suite GitHub lists a check run in.
type runtimeSuite struct {
	ID int64 `json:"id"`
}

// runtimeCIRun is a check run named Name that completed with Conclusion at a pull request's head,
// which the listener's CI record there holds and GitHub lists, in a check suite of its own: by App,
// GitHub Actions' where it is 0, whose workflow_run delivery the record folded unless Unfolded
// says it never reached the listener. A Rerun is instead a run of attempt 2 of the suite of the
// run before it, started after that attempt, whose own workflow_run delivery the record folds:
// where the run before it is Unfolded, the record holds the later attempt and none of the earlier.
type runtimeCIRun struct {
	Name, Conclusion string
	App              int64
	Unfolded, Rerun  bool
}

// recordCI writes each pull request's CI record at its head through the listener's store, as the
// listener writes GitHub's webhooks: ci-ok and pr-title by GitHub Actions and, on main,
// private-names with no App, each a success with no suite; then each of its CIRuns as a
// check_run delivery with its App and suite, and the suite's workflow_run delivery of its attempt
// unless the run says it never came, each of which the GitHub stand-in lists too. Last, each pull
// request the scenario overflows gets runs under the repository's name in capitals until the store
// refuses one past the record's bound and writes that record overflowed.
func (h *mergeBotRuntime) recordCI(ci *cistore.Store) {
	t := h.t
	owner, name := runtimeOwner, runtimeName
	for _, p := range h.pulls {
		number := strconv.Itoa(p.Number)
		checks := []string{"ci-ok", "pr-title"}
		if p.BaseRef == "main" {
			checks = append(checks, "private-names")
		}
		for i, check := range checks {
			observation := contracts.CIObservation{Owner: owner, Repo: name, Number: number, SHA: p.Head, CheckName: check, CheckRunID: uint64(p.Number*10 + i), Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			if check == "ci-ok" || check == "pr-title" {
				observation.AppID = contracts.GithubActionsAppID
			}
			if err := ci.Record(t.Context(), observation); err != nil {
				t.Fatal(err)
			}
		}
		var suite int64
		var started time.Time
		for i, run := range h.scenario.CIRuns[p.Number] {
			id := int64(p.Number*10 + len(checks) + i)
			attempt := 1
			if run.Rerun {
				attempt, started = 2, started.Add(2*time.Minute)
			} else {
				suite, started = id, time.Now().UTC().Add(-10*time.Minute)
			}
			app := run.App
			if app == 0 {
				app = runtimeActionsApp
			}
			completed := started.Add(30 * time.Second).Format(time.RFC3339Nano)
			if err := ci.Record(t.Context(), contracts.CIObservation{Owner: owner, Repo: name, Number: number, SHA: p.Head, AppID: strconv.FormatInt(app, 10),
				CheckName: contracts.CheckNameKey(run.Name), CheckRunID: uint64(id), SuiteID: strconv.FormatInt(suite, 10), Status: "completed", Conclusion: run.Conclusion,
				ObservedAt: completed, StartedAt: started.Format(time.RFC3339Nano), CompletedAt: completed}); err != nil {
				t.Fatal(err)
			}
			if app == runtimeActionsApp && !run.Unfolded {
				if err := ci.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{Owner: owner, Repo: name, Number: number, SHA: p.Head, SuiteID: strconv.FormatInt(suite, 10),
					Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: strconv.FormatInt(suite, 10), Attempt: attempt,
					RunStartedAt: started.Add(-time.Second).Format(time.RFC3339Nano)}); err != nil {
					t.Fatal(err)
				}
			}
			check := runtimeCheck{ID: id, Name: run.Name, Head: p.Head, Status: "completed", Conclusion: run.Conclusion, Suite: &runtimeSuite{ID: suite}}
			check.App.ID = app
			h.checks = append(h.checks, check)
		}
	}
	for _, number := range h.scenario.Overflowed {
		p := h.pulls[number-1]
		overflowed := false
		for i := 0; i < 200 && !overflowed; i++ {
			err := ci.Record(t.Context(), contracts.CIObservation{Owner: strings.ToUpper(owner), Repo: strings.ToUpper(name), Number: strconv.Itoa(number), SHA: p.Head,
				CheckName: fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), CheckRunID: uint64(100000 + i), Status: "completed", Conclusion: "success",
				ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)})
			overflowed = errors.Is(err, bus.ErrTooLarge)
			if err != nil && !overflowed {
				t.Fatal(err)
			}
		}
		if !overflowed {
			t.Fatalf("200 runs of #%d under %s fit its record, want one refused past the record's bound", number, strings.ToUpper(runtimeRepo))
		}
	}
}

// listingsAt is how many times the GitHub stand-in was asked to list the check runs of one of
// heads, whatever the query names (a check's name, a filter, a page): the read a results read of a
// check CI proves makes at each head it lists (githubapp.CommitCheckRuns).
func (h *mergeBotRuntime) listingsAt(heads []string) int {
	listed := 0
	for _, request := range h.recorder.all() {
		path, _, _ := strings.Cut(request.URL, "?")
		_, commit, found := strings.Cut(path, "/commits/")
		sha, listing := strings.CutSuffix(commit, "/check-runs")
		if request.Method == http.MethodGet && found && listing && slices.Contains(heads, sha) {
			listed++
		}
	}
	return listed
}

func (h *mergeBotRuntime) failRecordedRun(number int, name string) contracts.CIObservation {
	h.t.Helper()
	h.mu.Lock()
	var run runtimeCheck
	for i := range h.checks {
		if h.checks[i].Head == h.pulls[number-1].Head && h.checks[i].Name == name && h.checks[i].ID/10 == int64(number) {
			run = h.checks[i]
			break
		}
	}
	h.mu.Unlock()
	if run.ID == 0 || run.Suite == nil {
		h.t.Fatalf("no recorded %s run of #%d", name, number)
	}
	written := contracts.CIObservation{Owner: runtimeOwner, Repo: runtimeName, Number: strconv.Itoa(number), SHA: run.Head,
		AppID: strconv.FormatInt(run.App.ID, 10), CheckName: contracts.CheckNameKey(name), CheckRunID: uint64(run.ID),
		SuiteID: strconv.FormatInt(run.Suite.ID, 10), Status: "completed", Conclusion: "failure",
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := h.ci.Record(h.t.Context(), written); err != nil {
		h.t.Fatalf("write the folded record's failed run: %v", err)
	}
	return written
}
