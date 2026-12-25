package specgraph

import (
	"slices"
	"testing"
	"time"
)

func TestARunOfProductionOrTheGraphCountsAtTheCommitOfItsTest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		check      Check
		runCommit  string
		want       CheckState
		statements string
	}{
		{"production, the pass ran the test of c1", checkStateProductionProgram, "c1",
			CheckState{State: "unknown", Reason: "subject_moved"}, "unknown"},
		{"control: production, the pass ran the test of c2", checkStateProductionProgram, "c2",
			CheckState{State: "true", Reason: "passed", From: "d2"}, "met"},
		{"the graph, the pass ran the test of c1", checkStateGraphProgram, "c1",
			CheckState{State: "unknown", Reason: "subject_moved"}, "unknown"},
		{"control: the graph, the pass ran the test of c2", checkStateGraphProgram, "c2",
			CheckState{State: "true", Reason: "passed", From: "tx1"}, "met"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCheckCase(t)
			s.programBase(row.check)
			s.Results = append(s.Results, programResult(row.check, ResultRun, OutcomePass, row.runCommit, time.Hour),
				programResult(row.check, ResultFailingExample, OutcomeFail, "c2", 65*time.Minute))
			want := row.want
			want.ID = row.check.ID
			deriveAlone(t, s, want, row.statements)
		})
	}
}

func TestEachLegOfAProgramCheckOfProductionKeepsItsResult(t *testing.T) {
	t.Parallel()
	q := checkStateProductionProgram
	run := func(leg string, outcome Outcome, after time.Duration) Result {
		return Result{Check: q.ID, Kind: ResultRun, Outcome: outcome, Deploy: "d2", Job: q.Test.Job, Leg: leg, TestCommit: "c2", At: checkStateRun.Add(after)}
	}
	for _, row := range []struct {
		name       string
		runs       []Result
		want       CheckState
		statements string
		movedOn    bool
	}{
		{"control: leg linux and leg arm pass", []Result{run("linux", OutcomePass, time.Hour), run("arm", OutcomePass, time.Hour)},
			CheckState{State: "true", Reason: "passed", From: "d2"}, "met", false},
		{"leg linux passes after leg arm failed", []Result{run("arm", OutcomeFail, time.Hour), run("linux", OutcomePass, 2*time.Hour)},
			CheckState{State: "unknown", Reason: "disagree", Disagree: true}, "unknown", false},
		{"leg linux passes, and the run of leg arm ended with no result", []Result{run("linux", OutcomePass, time.Hour)},
			CheckState{State: "unknown", Reason: "ci_fault", Detail: "arm"}, "unknown", false},
		{"the subject is c3, and every run read the test of c2", []Result{run("linux", OutcomePass, time.Hour), run("arm", OutcomePass, time.Hour)},
			CheckState{State: "unknown", Reason: "subject_moved"}, "unknown", true},
		{"control: in leg arm a newer pass replaces a failure, and leg linux passes", []Result{
			run("arm", OutcomeFail, time.Hour), run("arm", OutcomePass, 2*time.Hour), run("linux", OutcomePass, 2*time.Hour)},
			CheckState{State: "true", Reason: "passed", From: "d2"}, "met", false},
		{"control: both legs fail", []Result{run("linux", OutcomeFail, time.Hour), run("arm", OutcomeFail, time.Hour)},
			CheckState{State: "false", Reason: "failed", From: "d2"}, "not_met", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCheckCase(t)
			s.add(q)
			s.commit("c2", "c1", "docs/x.md")
			s.Subject = Point{Commit: "c2", Deploy: "d2"}
			if row.movedOn {
				s.commit("c3", "c2", "docs/x.md")
				s.Subject.Commit = "c3"
			}
			s.JobRuns = []JobRun{{Job: q.Test.Job, Leg: "linux", Commit: "c2", Ended: true}, {Job: q.Test.Job, Leg: "arm", Commit: "c2", Ended: true}}
			s.Results = append(append(s.Results, row.runs...), Result{Check: q.ID, Kind: ResultFailingExample, Outcome: OutcomeFail, TestCommit: "c2",
				At: checkStateRun.Add(5 * time.Minute), FaultAuthor: "author-b", TestAuthors: []string{"author-a"}})
			want := row.want
			want.ID = q.ID
			deriveAlone(t, s, want, row.statements)
		})
	}
}

func deriveAlone(t *testing.T, s *checkCase, want CheckState, statements string) {
	t.Helper()
	s.remove(checkStateCheck.ID)
	state := derive(t, s.input())
	if i := slices.IndexFunc(state.Checks, func(c CheckState) bool { return c.ID == want.ID }); i < 0 || state.Checks[i] != want {
		t.Errorf("the checks: %+v\nwant %+v", state.Checks, want)
	}
	for _, id := range []string{checkStateLeaf.ID, checkStateTop.ID} {
		if i := slices.IndexFunc(state.Statements, func(st StatementState) bool { return st.ID == id }); i < 0 || state.Statements[i].State != statements {
			t.Errorf("statement %s in %+v: want %s", id, state.Statements, statements)
		}
	}
}

func (s *checkCase) productionProgram(testCommit string) {
	s.t.Helper()
	q := checkStateProductionProgram
	s.add(q)
	s.commit("c2", "c1", "docs/x.md")
	s.Subject = Point{Commit: "c2", Deploy: "d2"}
	run := productionRun(q, "d2", OutcomePass, checkStateRun.Add(time.Hour))
	run.TestCommit = "c2"
	fault := Result{Check: q.ID, Kind: ResultFailingExample, Outcome: OutcomeFail, TestCommit: testCommit,
		At: checkStateRun.Add(65 * time.Minute), FaultAuthor: "author-b", TestAuthors: []string{"author-a"}}
	s.Results = append(s.Results, run, fault)
}

func (s *checkCase) programBase(q Check) {
	s.t.Helper()
	s.add(q)
	s.tieLikeC(q.ID)
	s.commit("c2", "c1", "docs/x.md")
	s.Subject = Point{Commit: "c2", Deploy: "d2", GraphTx: "tx1"}
}

func (s *checkCase) programPass(q Check, runCommit, faultCommit string) {
	s.t.Helper()
	s.programBase(q)
	s.Results = append(s.Results, programResult(q, ResultRun, OutcomePass, runCommit, time.Hour),
		programResult(q, ResultFailingExample, OutcomeFail, faultCommit, 65*time.Minute))
}

func programResult(q Check, kind ResultKind, outcome Outcome, testCommit string, after time.Duration) Result {
	r := Result{Check: q.ID, Kind: kind, Outcome: outcome, TestCommit: testCommit, At: checkStateRun.Add(after)}
	if kind == ResultFailingExample {
		r.FaultAuthor, r.TestAuthors = "author-b", []string{"author-a"}
		return r
	}
	r.Job = q.Test.Job
	return readAt(q, r, "d2", "tx1")
}

func readAt(q Check, r Result, deploy, graphTx string) Result {
	if q.Subject == SubjectGraph {
		r.GraphTx = graphTx
	} else {
		r.Deploy = deploy
	}
	return r
}

func passReadAnotherSubject(q Check, refused bool) func(c *checkCase) {
	return func(c *checkCase) {
		c.programBase(q)
		c.Results = append(c.Results, readAt(q, programResult(q, ResultRun, OutcomePass, "c1", time.Hour), "d1", "tx2"))
		c.JobRuns = []JobRun{{Job: q.Test.Job, Commit: "c2", Ended: true}}
		if refused {
			c.Uncited = map[string]map[string]string{"c1": {q.ID: "test-not-in-code"}}
		}
	}
}

func productionRun(c Check, deploy string, outcome Outcome, at time.Time) Result {
	r := Result{Check: c.ID, Kind: ResultRun, Outcome: outcome, Deploy: deploy, At: at}
	if c.Test != nil {
		r.Job = c.Test.Job
	}
	return r
}

func newestRunFailsAtC1(p Check) func(c *checkCase) {
	return func(c *checkCase) {
		c.add(p)
		c.Subject = Point{Commit: "c9", Deploy: "d2"}
		fail := productionRun(p, "d2", OutcomeFail, checkStateRun.Add(3*time.Hour))
		fail.TestCommit = "c1"
		c.Results = append(c.Results,
			productionRun(p, "d2", OutcomePass, checkStateRun.Add(2*time.Hour)), fail,
			Result{Check: p.ID, Kind: ResultFailingExample, Outcome: OutcomeFail, At: checkStateRun.Add(125 * time.Minute)})
		c.Uncited = map[string]map[string]string{"c1": {p.ID: "test-not-in-code"}}
	}
}

func newestFaultMissedAtC1(p Check) func(c *checkCase) {
	return func(c *checkCase) {
		c.add(p)
		c.Subject = Point{Commit: "c9", Deploy: "d2"}
		c.Results = append(c.Results,
			productionRun(p, "d2", OutcomePass, checkStateRun.Add(2*time.Hour)),
			Result{Check: p.ID, Kind: ResultFailingExample, Outcome: OutcomeFail, At: checkStateRun.Add(125 * time.Minute)},
			Result{Check: p.ID, Kind: ResultFailingExample, Outcome: OutcomePass, TestCommit: "c1", At: checkStateRun.Add(130 * time.Minute)})
		c.Uncited = map[string]map[string]string{"c1": {p.ID: "test-not-in-code"}}
	}
}

func newestGraphRunFailsAtC1(g Check) func(c *checkCase) {
	return func(c *checkCase) {
		c.add(g)
		c.Subject = Point{Commit: "c9", Deploy: "d2", GraphTx: "tx1"}
		c.Results = append(c.Results,
			Result{Check: g.ID, Kind: ResultRun, Outcome: OutcomePass, GraphTx: "tx1", At: checkStateRun.Add(2 * time.Hour)},
			Result{Check: g.ID, Kind: ResultRun, Outcome: OutcomeFail, GraphTx: "tx1", TestCommit: "c1", At: checkStateRun.Add(3 * time.Hour)},
			Result{Check: g.ID, Kind: ResultFailingExample, Outcome: OutcomeFail, At: checkStateRun.Add(125 * time.Minute)})
		c.Uncited = map[string]map[string]string{"c1": {g.ID: "test-not-in-code"}}
	}
}
