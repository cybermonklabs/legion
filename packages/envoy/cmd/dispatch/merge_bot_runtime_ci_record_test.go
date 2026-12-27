package main

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

const runtimeActionsApp = 15368

type runtimeSuite struct {
	ID int64 `json:"id"`
}

type runtimeCIRun struct {
	Name, Conclusion     string
	App                  int64
	NoWorkflowRun, Rerun bool
}

func (h *mergeBotRuntime) recordCI(ci *cistore.Store) {
	t := h.t
	var record *cieventstest.Writer
	if h.scenario.EventCI {
		bustest.ProvisionURL(t, h.nats, 1)
		bustest.ProvisionStream(t, []string{h.nats}, testnatsstream.Settings{})
		conn := testnats.Connect(t, h.nats)
		defer conn.Close()
		js, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
			t.Fatalf("provision the CI evidence streams: %v", err)
		}
		stream, err := js.StreamInfo(cievidence.CopiesStream)
		if err != nil {
			t.Fatal(err)
		}
		record = cieventstest.New(t, h.database.Pool).OnStream(bus.StreamEpoch(stream.Created))
		cieventstest.ServeForTest(t, h.database.Pool)
	}
	for _, p := range h.pulls {
		number := strconv.Itoa(p.Number)
		checks := []string{"ci-ok", "pr-title"}
		if p.BaseRef == "main" {
			checks = append(checks, "private-names")
		}
		for i, check := range checks {
			observation := contracts.CIObservation{Owner: runtimeOwner, Repo: runtimeName, Number: number, SHA: p.Head, CheckName: check, CheckRunID: uint64(p.Number*10 + i), Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			held := runtimeCheck{ID: int64(observation.CheckRunID), Name: check, Head: p.Head, Status: "completed", Conclusion: "success", Number: p.Number}
			if check == "ci-ok" || check == "pr-title" {
				observation.AppID = contracts.GithubActionsAppID
				held.App.ID = runtimeActionsApp
			}
			if err := ci.Record(t.Context(), observation); err != nil {
				t.Fatal(err)
			}
			h.checks = append(h.checks, held)
		}
		if record == nil {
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
				if err := ci.Record(t.Context(), contracts.CIObservation{Owner: runtimeOwner, Repo: runtimeName, Number: number, SHA: p.Head, AppID: strconv.FormatInt(app, 10),
					CheckName: contracts.CheckNameKey(run.Name), CheckRunID: uint64(id), SuiteID: strconv.FormatInt(suite, 10), Status: "completed", Conclusion: run.Conclusion,
					ObservedAt: completed, StartedAt: started.Format(time.RFC3339Nano), CompletedAt: completed}); err != nil {
					t.Fatal(err)
				}
				if app == runtimeActionsApp && !run.NoWorkflowRun {
					if err := ci.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{Owner: runtimeOwner, Repo: runtimeName, Number: number, SHA: p.Head, SuiteID: strconv.FormatInt(suite, 10),
						Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: strconv.FormatInt(suite, 10), Attempt: attempt,
						RunStartedAt: started.Add(-time.Second).Format(time.RFC3339Nano)}); err != nil {
						t.Fatal(err)
					}
				}
				check := runtimeCheck{ID: id, Name: run.Name, Head: p.Head, Status: "completed", Conclusion: run.Conclusion, Suite: &runtimeSuite{ID: suite}, Number: p.Number}
				check.App.ID = app
				h.checks = append(h.checks, check)
			}
			continue
		}
		var runs []cieventstest.Run
		checksStarted := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
		checksSuite := cieventstest.Suite{Repo: runtimeRepo, SHA: p.Head, ID: int64(p.Number * 1000), AppID: runtimeActionsApp, RunID: int64(p.Number * 1000),
			Count: len(checks), StartedAt: checksStarted.Add(-time.Second)}
		for i, check := range checks {
			runs = append(runs, cieventstest.Run{Repo: runtimeRepo, SHA: p.Head, Name: check, ID: int64(p.Number*10 + i), SuiteID: checksSuite.ID,
				AppID: runtimeActionsApp, Conclusion: "success", StartedAt: checksStarted, CompletedAt: checksStarted.Add(30 * time.Second)})
		}
		suites := []cieventstest.Suite{checksSuite}
		var started time.Time
		for i, run := range h.scenario.CIRuns[p.Number] {
			id := int64(p.Number*10 + len(checks) + i)
			app := run.App
			if app == 0 {
				app = runtimeActionsApp
			}
			switch {
			case run.Rerun && len(suites) == 1:
				t.Fatalf("#%d's first CI run is a Rerun, which needs a run before it", p.Number)
			case run.Rerun:
				started = started.Add(2 * time.Minute)
			default:
				started = time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
				suites = append(suites, cieventstest.Suite{Repo: runtimeRepo, SHA: p.Head, ID: id, AppID: app, RunID: id, NoWorkflowRun: run.NoWorkflowRun})
			}
			suite := &suites[len(suites)-1]
			suite.Count++
			suite.StartedAt = started.Add(-time.Second)
			completed := started.Add(30 * time.Second)
			if err := ci.Record(t.Context(), contracts.CIObservation{Owner: runtimeOwner, Repo: runtimeName, Number: number, SHA: p.Head, AppID: strconv.FormatInt(app, 10),
				CheckName: contracts.CheckNameKey(run.Name), CheckRunID: uint64(id), SuiteID: strconv.FormatInt(suite.ID, 10), Status: "completed", Conclusion: run.Conclusion,
				ObservedAt: completed.Format(time.RFC3339Nano), StartedAt: started.Format(time.RFC3339Nano), CompletedAt: completed.Format(time.RFC3339Nano)}); err != nil {
				t.Fatal(err)
			}
			check := runtimeCheck{ID: id, Name: run.Name, Head: p.Head, Status: "completed", Conclusion: run.Conclusion, Suite: &runtimeSuite{ID: suite.ID}}
			check.App.ID = app
			h.checks = append(h.checks, check)
			runs = append(runs, cieventstest.Run{Repo: runtimeRepo, SHA: p.Head, Name: run.Name, ID: id, SuiteID: suite.ID, AppID: app,
				Conclusion: run.Conclusion, StartedAt: started, CompletedAt: completed})
		}
		if slices.Contains(h.scenario.NoRecordRow, p.Number) {
			continue
		}
		record.Runs(runs...)
		for _, suite := range suites {
			record.Suite(suite)
		}
	}
	for _, number := range h.scenario.Overflowed {
		p := h.pulls[number-1]
		overflowed := false
		for i := 0; i < 200 && !overflowed; i++ {
			err := ci.Record(t.Context(), contracts.CIObservation{Owner: strings.ToUpper(runtimeOwner), Repo: strings.ToUpper(runtimeName), Number: strconv.Itoa(number), SHA: p.Head,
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
		if h.checks[i].Number == number && h.checks[i].Name == name {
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
