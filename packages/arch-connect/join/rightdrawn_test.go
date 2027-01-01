package join

import (
	"path/filepath"
	"strings"
	"testing"
)

type rightReport struct {
	FoundRight int             `json:"found_right"`
	Drawn      int             `json:"drawn"`
	Lines      []RightNotDrawn `json:"lines"`
}

func (e *e2e) right() rightReport {
	e.t.Helper()
	p := filepath.Join(e.work, "right.json")
	if _, err := e.runWith("--right-out", p); err != nil {
		e.t.Fatal(err)
	}
	var r rightReport
	if err := readJSON(p, &r); err != nil {
		e.t.Fatal(err)
	}
	return r
}

func rightOf(r rightReport, name string) *RightNotDrawn {
	for i := range r.Lines {
		if r.Lines[i].Name == name {
			return &r.Lines[i]
		}
	}
	return nil
}

func renamedCall(f *fixture, e *e2e) {
	f.rows[e.rowIndex["call"]]["via"].([]map[string]any)[0]["name"] = "GET /api/v1/nothing"
}

func calledFromShim(f *fixture, e *e2e) {
	e.byFunction[modD+"/internal/client.Get"] = []string{shimP}
}

func issueWrongInRound2(e *e2e) {
	e.reviewRound("http", 1, false, "2027-01-01T01:00:00Z", func(SampleItem) Verdict { return verdictRight() })
	e.reviewRound("http", 2, false, "2027-01-01T02:00:00Z", func(it SampleItem) Verdict {
		if isIssue(it) {
			return verdictFalse()
		}
		return verdictRight()
	})
}

func TestRightNotDrawn(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
	e.mustRun()
	e.reviewRound("http", 1, false, "2027-01-01T01:00:00Z", func(SampleItem) Verdict { return verdictRight() })
	if r := e.right(); r.FoundRight != 2 || r.Drawn != 2 || len(r.Lines) != 0 {
		t.Fatalf("both right and drawn: found right %d, drawn %d, listed %+v; want 2, 2 and none", r.FoundRight, r.Drawn, r.Lines)
	}
	e.reviewRound("http", 2, false, "2027-01-01T02:00:00Z", func(it SampleItem) Verdict {
		if isIssue(it) {
			return verdictFalse()
		}
		return verdictRight()
	})
	r := e.right()
	if i := rightOf(r, issueName); i == nil || i.State != rightVerdictChange || !strings.Contains(i.Why, "review round http r2") {
		t.Errorf("issue line after a newer false verdict: %+v; want %q by round 2", i, rightVerdictChange)
	}
	if th := rightOf(r, thingsName); th == nil || th.State != rightKeyNotPassed || !strings.Contains(th.Why, "gate key http does not pass") || len(th.RightBy) != 2 {
		t.Errorf("things line when its key fails: %+v; want %q, found right by both rounds", th, rightKeyNotPassed)
	}

	moved := newE2E(t, "client.Get(ctx, key)", twoHTTPLines, movedCall)
	base := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
	base.mustRun()
	base.reviewRound("http", 1, false, "2027-01-01T01:00:00Z", func(SampleItem) Verdict { return verdictRight() })
	copyDir(t, base.reviews, moved.reviews)
	r = moved.right()
	if i := rightOf(r, issueName); i == nil || i.State != rightEndsChanged || !strings.Contains(i.Why, "client.go:5:") || !strings.Contains(i.Why, "no row ends there today") ||
		!strings.Contains(i.Why, "today's lines of the same kind") || len(i.Today) != 1 {
		t.Errorf("issue line after its call moved: %+v; want %q with the end and the moved line", i, rightEndsChanged)
	}
	moved.reviewRound("http", 2, false, "2027-01-01T02:00:00Z", func(SampleItem) Verdict { return verdictRight() })
	r = moved.right()
	if i := rightOf(r, issueName); i == nil || i.State != rightChangedDrawn || r.Drawn != 2 {
		t.Errorf("issue line after its call moved and round 2 drew it: %+v, drawn %d; want %q and both round-2 lines drawn", i, r.Drawn, rightChangedDrawn)
	}

	served := newE2E(t, "client.Get(ctx, key)", twoHTTPLines, calledFromShim)
	copyDir(t, base.reviews, served.reviews)
	r = served.right()
	if i := rightOf(r, issueName); i == nil || i.State != rightEndsChanged || len(i.Today) != 1 {
		t.Errorf("issue line called from another program: %+v; want %q with the new line", i, rightEndsChanged)
	}

	gone := newE2E(t, "client.Get(ctx, key)", twoHTTPLines, renamedCall)
	copyDir(t, base.reviews, gone.reviews)
	r = gone.right()
	if i := rightOf(r, issueName); i == nil || i.State != rightNoLine || !strings.Contains(i.Why, "client.go:5:") || !strings.Contains(i.Why, "is held:") {
		t.Errorf("issue line that no longer joins: %+v; want %q with its row held", i, rightNoLine)
	}

	wrongThenMoved := newE2E(t, "client.Get(ctx, key)", twoHTTPLines, movedCall)
	wrongBase := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
	wrongBase.mustRun()
	issueWrongInRound2(wrongBase)
	copyDir(t, wrongBase.reviews, wrongThenMoved.reviews)
	r = wrongThenMoved.right()
	if i := rightOf(r, issueName); i == nil || i.State != rightVerdictChange || !strings.Contains(i.Why, "no line today has what was judged") {
		t.Errorf("issue line found right, then false, then moved: %+v; want %q", i, rightVerdictChange)
	}

	onlyWrong := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
	onlyWrong.mustRun()
	onlyWrong.reviewRound("http", 1, false, "2027-01-01T01:00:00Z", func(it SampleItem) Verdict {
		if isIssue(it) {
			return verdictFalse()
		}
		return verdictRight()
	})
	if r := onlyWrong.right(); r.FoundRight != 1 || rightOf(r, issueName) != nil {
		t.Errorf("issue line only found false: found right %d, listed %+v; want 1 found right and the issue line not listed", r.FoundRight, rightOf(r, issueName))
	}
}
