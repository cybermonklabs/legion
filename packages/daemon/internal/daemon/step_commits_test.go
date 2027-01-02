package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/steprecord"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type commitsPut struct {
	Issue string
	ID    string
	Write report.StepCommitsWrite
}

type commitsDispatch struct {
	*stepRecordDispatch
	refuse  error
	mu      sync.Mutex
	routes  []string
	commits []commitsPut
}

func (d *commitsDispatch) wrote(route string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.routes = append(d.routes, route)
}

func (d *commitsDispatch) PutStep(ctx context.Context, key, id string, write report.StepWrite) error {
	d.wrote("step")
	return d.stepRecordDispatch.PutStep(ctx, key, id, write)
}

func (d *commitsDispatch) PutStepRating(ctx context.Context, key, id string, write report.StepRatingWrite) error {
	d.wrote("rating")
	return d.stepRecordDispatch.PutStepRating(ctx, key, id, write)
}

func (d *commitsDispatch) PutStepExperiment(ctx context.Context, key, id string, write report.StepExperimentWrite) error {
	d.wrote("experiment")
	return d.stepRecordDispatch.PutStepExperiment(ctx, key, id, write)
}

func (d *commitsDispatch) PutStepCommits(_ context.Context, key, id string, write report.StepCommitsWrite) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.routes = append(d.routes, "commits")
	d.commits = append(d.commits, commitsPut{Issue: key, ID: id, Write: write})
	return d.refuse
}

func (d *commitsDispatch) written() ([]string, []commitsPut) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.routes), slices.Clone(d.commits)
}

func newCommitsRig(t *testing.T, rec record.StepRecord, refuse error) (*stepRecordRig, *commitsDispatch) {
	t.Helper()
	rig := newStepRecordRigOf(t, rec, nil)
	client := &commitsDispatch{stepRecordDispatch: rig.client, refuse: refuse}
	rig.runner.dispatch = client
	return rig, client
}

func inAnExperiment(rec record.StepRecord) record.StepRecord {
	rec.StepExperiment = &record.StepExperiment{Experiment: "planning", Variant: "b"}
	return rec
}

func TestARecordWithCommitsWritesThemAfterTheRecord(t *testing.T) {
	t.Parallel()
	t.Run("the end of a review that names its commits", func(t *testing.T) {
		t.Parallel()
		rec := stepRecordOf()
		rig, client := newCommitsRig(t, rec, nil)
		rig.run()
		if left := rig.left(); left != 0 {
			t.Fatalf("rows left after Dispatch took the record and its commits = %d, want none", left)
		}
		routes, commits := client.written()
		if !slices.Equal(routes, []string{"step", "commits"}) {
			t.Fatalf("the routes written = %v, want the step route, then the commits route", routes)
		}
		want := []commitsPut{{Issue: stepIssue, ID: rec.ID, Write: report.StepCommitsWrite{StepIdentity: stepIdentityOf(rec),
			StartCommit: rec.StartCommit, EndCommit: rec.EndCommit}}}
		if !reflect.DeepEqual(commits, want) {
			t.Fatalf("the commits writes = %+v, want the one %+v", commits, want)
		}
	})

	t.Run("the start of a run that names its start commit alone", func(t *testing.T) {
		t.Parallel()
		rec := stepRecordOf()
		rec.EndCommit = nil
		rig, client := newCommitsRig(t, rec, nil)
		rig.run()
		if left := rig.left(); left != 0 {
			t.Fatalf("rows left after Dispatch took the record and its start commit = %d, want none", left)
		}
		routes, commits := client.written()
		want := []commitsPut{{Issue: stepIssue, ID: rec.ID, Write: report.StepCommitsWrite{StepIdentity: stepIdentityOf(rec), StartCommit: rec.StartCommit}}}
		if !slices.Equal(routes, []string{"step", "commits"}) || !reflect.DeepEqual(commits, want) {
			t.Fatalf("the routes written = %v with the commits %+v, want the step route, then the one write %+v", routes, commits, want)
		}
	})

	t.Run("a record in an experiment writes its pair after its commits", func(t *testing.T) {
		t.Parallel()
		rig, client := newCommitsRig(t, inAnExperiment(stepRecordOf()), nil)
		rig.run()
		if left := rig.left(); left != 0 {
			t.Fatalf("rows left after Dispatch took the record, its commits and its pair = %d, want none", left)
		}
		if routes, _ := client.written(); !slices.Equal(routes, []string{"step", "commits", "experiment"}) {
			t.Fatalf("the routes written = %v, want the step route, then the commits route, then the experiment route", routes)
		}
	})

	t.Run("control: a record that names no commit is written on the step route alone", func(t *testing.T) {
		t.Parallel()
		rec := stepRecordOf()
		rec.StartCommit, rec.EndCommit = nil, nil
		rig, client := newCommitsRig(t, rec, nil)
		rig.run()
		if left := rig.left(); left != 0 {
			t.Fatalf("rows left after Dispatch took the record = %d, want none", left)
		}
		if routes, _ := client.written(); !slices.Equal(routes, []string{"step"}) {
			t.Fatalf("the routes written = %v, want the step route alone", routes)
		}
	})
}

func TestARecordsCommitsWaitForADispatchThatHasNoRouteForThem(t *testing.T) {
	t.Parallel()
	rig := newStepRecordRig(t, nil)
	rig.runner.log = slog.New(slog.NewJSONHandler(rig.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	stepRoute := "/api/v2/issues/" + stepIssue + "/steps/" + stepRecordID
	commitsRoute := stepRoute + "/commit-set"

	var mu sync.Mutex
	routed, steps, asked := false, 0, 0
	var landed map[string]json.RawMessage
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodPut && req.URL.Path == stepRoute:
			steps++
			_ = json.NewEncoder(w).Encode(map[string]string{"id": stepRecordID})
		case req.Method == http.MethodPut && req.URL.Path == commitsRoute && routed:
			asked++
			if err := json.NewDecoder(req.Body).Decode(&landed); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": stepRecordID})
		default:
			if req.URL.Path == commitsRoute {
				asked++
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"code": "NO_ROUTE", "error": "no route for " + req.Method + " " + req.URL.Path, "hint": "GET /api/v2 lists every route",
			})
		}
	}))
	t.Cleanup(server.Close)
	rig.runner.dispatch = dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("agent-token", nil))

	const tries = 3
	for try := 1; try <= tries; try++ {
		rig.run()
		var attempts int
		if err := rig.pool.QueryRow(context.Background(), `select attempts from outbox where kind = $1 and issue = $2`,
			string(record.OutboxKindStepRecord), stepIssue).Scan(&attempts); err != nil {
			t.Fatalf("after try %d, read the row: %v (the row is gone, though Dispatch has no commits route)", try, err)
		}
		if attempts != try {
			t.Fatalf("after try %d the row has %d attempts, want %d: the row kept for its next run", try, attempts, try)
		}
		mu.Lock()
		gotSteps, gotAsked := steps, asked
		mu.Unlock()
		if gotSteps != try || gotAsked != try {
			t.Fatalf("after try %d the stand-in took %d step writes and was asked for the commits %d times, want %d of each",
				try, gotSteps, gotAsked, try)
		}
	}

	mu.Lock()
	routed = true
	mu.Unlock()
	rig.run()
	if left := rig.left(); left != 0 {
		t.Fatalf("after Dispatch served the commits route the issue has %d rows left, want none", left)
	}
	mu.Lock()
	body := landed
	mu.Unlock()
	for name, want := range map[string]string{
		"start_commit": `"1111111111111111111111111111111111111111"`, "end_commit": `"2222222222222222222222222222222222222222"`,
		"task": `"default"`, "step": "4", "kind": `"step"`, "role": `"reviewer"`, "generation": "1",
	} {
		if got := string(body[name]); got != want {
			t.Errorf("the commits write names %s as %q, want %s", name, got, want)
		}
	}
	rig.waitedNeverFailed(stepRefusedLine, []string{"INFO", "DEBUG", "DEBUG"})
}

func TestACommitsRefusalForGoodStillSendsTheVariant(t *testing.T) {
	t.Parallel()
	for _, refusal := range []*dispatch.Error{
		{Status: http.StatusBadRequest, Code: steprecord.CodeInput, Message: "start_commit is not 40 lowercase hexadecimal digits"},
		{Status: http.StatusForbidden, Code: steprecord.CodeWriter, Message: "this route takes writes from the daemon's own session alone"},
	} {
		t.Run(refusal.Code, func(t *testing.T) {
			t.Parallel()
			rig, client := newCommitsRig(t, inAnExperiment(stepRecordOf()), refusal)
			rig.run()
			if left := rig.left(); left != 0 {
				t.Fatalf("rows left after Dispatch refused the commits for good = %d, want none: no retry changes the answer", left)
			}
			if routes, _ := client.written(); !slices.Equal(routes, []string{"step", "commits", "experiment"}) {
				t.Fatalf("the routes written = %v, want the step route, the commits route, then the experiment route all the same", routes)
			}
			rig.endedWithOneWarning(stepCommitsDroppedLine, "step", stepRecordID, refusal)
			if said := loggedLines(t, rig.logs.String(), stepRefusedLine); len(said) != 0 {
				t.Fatalf("logged %q %d times, want never: Dispatch holds the record", stepRefusedLine, len(said))
			}
		})
	}

	t.Run("control: a commits failure a retry may repair keeps the row and the pair", func(t *testing.T) {
		t.Parallel()
		rig, client := newCommitsRig(t, inAnExperiment(stepRecordOf()), &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "come back later"})
		rig.run()
		if left := rig.left(); left != 1 {
			t.Fatalf("rows left after a commits failure a retry may repair = %d, want the row kept for its retry", left)
		}
		if routes, _ := client.written(); !slices.Equal(routes, []string{"step", "commits"}) {
			t.Fatalf("the routes written = %v, want the step route and the commits route, the pair still to send", routes)
		}
		if warned := loggedLines(t, rig.logs.String(), `"level":"WARN"`); len(warned) != 0 {
			t.Fatalf("logged %d warnings, want none for a row kept for its retry: %s", len(warned), rig.logs.String())
		}
	})

	t.Run("control: a record Dispatch refuses its own write of ends on the record's line", func(t *testing.T) {
		t.Parallel()
		refusal := &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "no such issue"}
		rig := newStepRecordRigOf(t, inAnExperiment(stepRecordOf()), func(int) error { return refusal })
		client := &commitsDispatch{stepRecordDispatch: rig.client}
		rig.runner.dispatch = client
		rig.run()
		if routes, _ := client.written(); !slices.Equal(routes, []string{"step"}) {
			t.Fatalf("the routes written = %v, want the step route alone", routes)
		}
		rig.endedWithOneWarning(stepRefusedLine, "step", stepRecordID, refusal)
	})
}
