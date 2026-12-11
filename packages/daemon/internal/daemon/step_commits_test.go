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

	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// commitsPut is one write of a step record's commits route as Dispatch received it: the record's
// write, out of which the client sends the run's identity, and the commits.
type commitsPut struct {
	Issue   string
	ID      string
	Write   dispatch.StepWrite
	Commits dispatch.StepCommits
}

// commitsDispatch is Dispatch as the record lane meets it (stepRecordDispatch) with the record's
// commits route beside its step, rating and experiment routes: it keeps each write of the commits
// route, and the order the four routes were written in. refuse is what the commits route answers;
// nil is the commits Dispatch stored.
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

func (d *commitsDispatch) PutStep(ctx context.Context, key, id string, write dispatch.StepWrite) error {
	d.wrote("step")
	return d.stepRecordDispatch.PutStep(ctx, key, id, write)
}

func (d *commitsDispatch) PutStepRating(ctx context.Context, key, id string, write dispatch.StepWrite, rating dispatch.PlanRating) error {
	d.wrote("rating")
	return d.stepRecordDispatch.PutStepRating(ctx, key, id, write, rating)
}

func (d *commitsDispatch) PutStepExperiment(ctx context.Context, key, id string, write dispatch.StepWrite, experiment dispatch.StepExperiment) error {
	d.wrote("experiment")
	return d.stepRecordDispatch.PutStepExperiment(ctx, key, id, write, experiment)
}

func (d *commitsDispatch) PutStepCommits(_ context.Context, key, id string, write dispatch.StepWrite, commits dispatch.StepCommits) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.routes = append(d.routes, "commits")
	d.commits = append(d.commits, commitsPut{Issue: key, ID: id, Write: write, Commits: commits})
	return d.refuse
}

func (d *commitsDispatch) written() ([]string, []commitsPut) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.routes), slices.Clone(d.commits)
}

// newCommitsRig is the step record rig with rec queued and Dispatch's commits route beside its
// other routes, answering refuse to every write of the commits.
func newCommitsRig(t *testing.T, rec record.StepRecord, refuse error) (*stepRecordRig, *commitsDispatch) {
	t.Helper()
	rig := newStepRecordRigOf(t, rec, nil)
	client := &commitsDispatch{stepRecordDispatch: rig.client, refuse: refuse}
	rig.runner.dispatch = client
	return rig, client
}

// inAnExperiment is rec as the record of an issue a draw put in an experiment: it names the
// experiment and the variant, which go to Dispatch on the record's experiment route.
func inAnExperiment(rec record.StepRecord) record.StepRecord {
	rec.StepExperiment = &record.StepExperiment{Experiment: "planning", Variant: "b"}
	return rec
}

// A step record's commits go to Dispatch on the record's commits route, after the record's own
// write and before the experiment and the variant: a record naming either is written on the step
// route, then on the commits route, with the record's identity and its value of each, then, where
// it names its experiment, on the experiment route, and a record naming none is written on the
// step route alone. Every field of the record that is no field of the step write, its id and the
// two embedded values each route of its own carries aside (PlanRating, StepExperiment), is a field
// of the commits write under the same name, so a commit added to the record and left out of the
// commits write fails here. Its red is the commits write taken out of the run (outbox.run): the
// routes written are then the step route alone.
func TestARecordWithCommitsWritesThemAfterTheRecord(t *testing.T) {
	t.Parallel()
	recordType := reflect.TypeFor[record.StepRecord]()
	writeType, commitsType := reflect.TypeFor[dispatch.StepWrite](), reflect.TypeFor[dispatch.StepCommits]()
	ownRoute := map[string]bool{"ID": true, "PlanRating": true, "StepExperiment": true}
	for i := range recordType.NumField() {
		field := recordType.Field(i)
		if _, written := writeType.FieldByName(field.Name); written || ownRoute[field.Name] {
			continue
		}
		mirror, ok := commitsType.FieldByName(field.Name)
		if !ok || field.Type != reflect.TypeFor[*string]() || mirror.Type != reflect.TypeFor[string]() {
			t.Errorf("record.StepRecord's %s (%s) is no field of the step write, and dispatch.StepCommits holds it as %s (present: %t), want a string of the same name",
				field.Name, field.Type, mirror.Type, ok)
		}
	}
	for i := range commitsType.NumField() {
		if _, ok := recordType.FieldByName(commitsType.Field(i).Name); !ok {
			t.Errorf("dispatch.StepCommits' %s is no field of record.StepRecord", commitsType.Field(i).Name)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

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
		puts := rig.client.received()
		if len(commits) != 1 || commits[0].Issue != stepIssue || commits[0].ID != rec.ID || !reflect.DeepEqual(commits[0].Write, puts[0].Write) {
			t.Fatalf("the commits writes = %+v, want one of record %s under %s carrying the record's write %+v", commits, rec.ID, stepIssue, puts[0].Write)
		}
		written, value := reflect.ValueOf(commits[0].Commits), reflect.ValueOf(rec)
		for i := range commitsType.NumField() {
			name := commitsType.Field(i).Name
			want := value.FieldByName(name)
			if want.IsNil() {
				t.Fatalf("the fixture names no %s, so a write that dropped it would pass", name)
			}
			if got := written.Field(i).String(); got != want.Elem().String() {
				t.Errorf("the commits write's %s = %q, want the record's %q", name, got, want.Elem().String())
			}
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

// A Dispatch older than the commits route takes the record's own write and answers the commits
// write with its router's 404 NOT_FOUND "no route for …". The row waits rather than fails or
// drops: each run sends the record again, which changes nothing Dispatch holds, and then the
// commits, and keeps the row, logged as a wait and never as an error or a drop. Once Dispatch
// serves the route, the next run writes the commits and ends the row. The stand-in answers as the
// router does, through the daemon's real HTTP client, so the client's reading of that body is what
// decides, and the body the route takes is read as Dispatch reads it.
func TestARecordsCommitsWaitForADispatchThatHasNoRouteForThem(t *testing.T) {
	t.Parallel()
	rig := newStepRecordRig(t, nil)
	rig.runner.log = slog.New(slog.NewJSONHandler(rig.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	stepRoute := "/api/v1/issues/" + stepIssue + "/steps/" + stepRecordID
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
				"code": "NOT_FOUND", "error": "no route for " + req.Method + " " + req.URL.Path, "hint": "GET /api/v1 lists every route",
			})
		}
	}))
	t.Cleanup(server.Close)
	rig.runner.dispatch = dispatch.New(server.URL, dispatch.BearerTransport("agent-token", nil))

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

// Dispatch refuses a record's commits for good where its commits route answers every attempt the
// same way (fault.DispatchRecord): a commit that is not 40 lowercase hexadecimal digits (400
// STEP_INPUT), or a writer the route refuses (403 STEP_WRITER). Dispatch holds the record by then,
// so the refusal costs it neither its experiment nor its variant: the run sends the pair after the
// refusal, the row ends with one boundary_refused notice to the issue's architect, and the one
// warning logged is the commits' own (stepCommitsDroppedLine), naming the record and Dispatch's
// refusal, never the line of a record Dispatch does not hold (stepRefusedLine), and no attempt is
// logged as failed. Its red is the refusal returned at once,
// as any other failure of the commits is: the pair is then never sent, and the row ends on the
// record's line. The controls: a commits write that fails in a way a retry may repair (503) keeps
// the row, with the pair still to send at its next run; and a record Dispatch refuses its own
// write of ends on the record's line, with neither its commits nor its pair sent.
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
			if left := rig.left(); left != 1 {
				t.Fatalf("rows left after Dispatch refused the commits for good = %d, want only its notice: no retry changes the answer", left)
			}
			checkQueuedBoundaryNotices(t, rig.pool, stepIssue, "publish_step_record", refusal.Code)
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
