package main

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// ciRecordOnStream provisions the CI streams the server binds and is a Writer of pool's CI record on
// them: the merge window takes no head's checks from an older stream than its intake's.
func ciRecordOnStream(t *testing.T, natsURL string, pool *store.Pool) *cieventstest.Writer {
	t.Helper()
	envoybustest.ProvisionURL(t, natsURL, 1)
	envoybustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	conn := testnats.Connect(t, natsURL)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatalf("provision the CI evidence streams: %v", err)
	}
	stream, err := js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	return cieventstest.New(t, pool).OnStream(envoybustest.StreamEpoch(stream.Created))
}

func (h *mergeBotRuntime) recordCI(ci *cirecordtest.Store) {
	t := h.t
	record := ciRecordOnStream(t, h.nats, h.database.Pool)
	for _, p := range h.pulls {
		number := strconv.Itoa(p.Number)
		checks := []string{"ci-ok", "pr-title"}
		if p.BaseRef == "main" {
			checks = append(checks, "private-names")
		}
		for i, check := range checks {
			observation := contracts.CIObservation{Owner: runtimeOwner, Repo: runtimeName, Number: number, SHA: p.Head, CheckName: check, CheckRunID: uint64(p.Number*10 + i), Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano)}
			if check == "ci-ok" || check == "pr-title" {
				observation.AppID = contracts.GithubActionsAppID
			}
			if _, err := ci.Record(t.Context(), observation); err != nil {
				t.Fatal(err)
			}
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
			if _, err := ci.Record(t.Context(), contracts.CIObservation{Owner: runtimeOwner, Repo: runtimeName, Number: number, SHA: p.Head, AppID: strconv.FormatInt(app, 10),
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
