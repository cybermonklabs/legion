package join

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	issueName  = "GET /api/v1/issues/{key}"
	thingsName = "GET /api/v1/things"
)

func twoHTTPLines(f *fixture, e *e2e) {
	f.row("http", at("packages/envoy/internal/api/issues.go", 3, modE+"/internal/api.routes"),
		to(at("packages/envoy/internal/api/issues.go", 12, modE+"/internal/api.getThing")), via("http", "packages/envoy/cmd/dispatch", thingsName, "serve"))
	f.row("http", at("packages/daemon/internal/client/client.go", 15, modD+"/internal/client.Things"), open("the client"), via("http", "dispatch", thingsName, "call"))
	e.byFunction = map[string][]string{modE + "/internal/api.getThing": {dispatchP}, modD + "/internal/client.Things": {launcherP}}
}

func movedCall(f *fixture, e *e2e) {
	call := at("packages/daemon/internal/client/client.go", 6, modD+"/internal/client.Get")
	call["expr"] = "client.Get(ctx, key)"
	f.rows[e.rowIndex["call"]]["from"] = to(call)
}

func verdictRight() Verdict {
	return Verdict{Verdict: "right", Real: "REAL", EndsFrom: "RIGHT", EndsTo: "RIGHT", Failed: []string{}, Why: "fixture", Evidence: []string{"a.go:1"}}
}

func verdictFalse() Verdict {
	return Verdict{Verdict: "wrong", Real: "FALSE", EndsFrom: "RIGHT", EndsTo: "RIGHT", Failed: []string{"real"}, Why: "fixture", Evidence: []string{"a.go:1"}}
}

func (e *e2e) reviewRound(key string, round int, supplement bool, when string, verdictOf func(SampleItem) Verdict) SampleBundle {
	e.t.Helper()
	out := filepath.Join(e.reviews, "bundles", fmt.Sprintf("%s-r%d", key, round))
	reviews := e.reviews
	args := []string{"--facts", e.facts, "--key", key, "--seed", "00", "--n", "20", "--repo", e.repo}
	if supplement {
		reviews = filepath.Join(e.reviews, "supplemental")
		out = filepath.Join(reviews, "bundles", fmt.Sprintf("%s-r%d-lines", key, round))
		args = append(args, "--each-program", "from")
	}
	if err := os.MkdirAll(reviews, 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := mainSample(append(args, "--reviews", reviews, "--out", out)); err != nil {
		e.t.Fatal(err)
	}
	var b SampleBundle
	if err := readJSON(filepath.Join(out, "sample-"+key+".json"), &b); err != nil {
		e.t.Fatal(err)
	}
	var rec Review
	if err := readJSON(filepath.Join(out, "review-"+key+".template.json"), &rec); err != nil {
		e.t.Fatal(err)
	}
	rec.By, rec.At, rec.Reviewed, rec.Verdicts = "FixtureAgent.Gate (openai/model-fixture)", when, len(b.Items), nil
	for _, it := range b.Items {
		v := verdictOf(it)
		v.ID = it.ID
		rec.Verdicts = append(rec.Verdicts, v)
	}
	path := filepath.Join(e.reviews, fmt.Sprintf("%s-r%d.json", key, round))
	if supplement {
		path = b.VerdictFile
	}
	if err := writeJSON(path, rec); err != nil {
		e.t.Fatal(err)
	}
	return b
}

func lineFrom(f *FactsFile, program string) *FactLine {
	for i := range f.Lines {
		if strings.HasPrefix(f.Lines[i].From, program+"|") {
			return &f.Lines[i]
		}
	}
	return nil
}

func heldWrong(f *FactsFile) []HeldConnection {
	var out []HeldConnection
	for _, h := range f.HeldConnections {
		if strings.HasPrefix(h.Why, heldFoundWrong+": ") {
			out = append(out, h)
		}
	}
	return out
}

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A line with a wrong verdict stays out, and its neighbour with a right verdict stays in.
func TestVerdictHoldKeepsAWrongLineOff(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
	issue := lineFrom(e.mustRun(), legiondP)
	if issue == nil {
		t.Fatal("no issue line before the review")
	}
	e.reviewRound("http", 1, false, "2027-01-01T01:00:00Z", func(it SampleItem) Verdict {
		if isIssue(it) {
			return verdictFalse()
		}
		return verdictRight()
	})
	f := e.mustRun()
	if lineFrom(f, legiondP) != nil || lineFrom(f, launcherP) == nil {
		t.Fatalf("issue line drawn %v, things line drawn %v: want only the things line", lineFrom(f, legiondP) != nil, lineFrom(f, launcherP) != nil)
	}
	held := heldWrong(f)
	if len(held) != 1 || held[0].From == nil || *held[0].From != issue.From || held[0].To == nil || *held[0].To != issue.To ||
		!strings.Contains(held[0].Why, "review round http r1") || !slices.Contains(held[0].Gates, "http") {
		t.Errorf("held as found wrong: %+v, want the issue line from %s to %s", held, issue.From, issue.To)
	}
	if count(f, "held: "+heldFoundWrong) != 2 {
		t.Errorf("rows held as found wrong: %d, want 2; counts %+v", count(f, "held: "+heldFoundWrong), f.Counts)
	}
	if g := gateOf(f, "http"); g.Passed || !strings.Contains(g.Why, "not real or not right at an end") {
		t.Errorf("http gate %+v", g)
	}
}

// A wrong verdict on an older judged hash does not hold the changed line.
func TestVerdictHoldLiftsWhenTheLineChanged(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
	e.mustRun()
	e.reviewRound("http", 1, false, "2027-01-01T01:00:00Z", func(it SampleItem) Verdict {
		if isIssue(it) {
			return verdictFalse()
		}
		return verdictRight()
	})
	if f := e.mustRun(); lineFrom(f, legiondP) != nil {
		t.Fatal("the issue line is drawn before its code changed")
	}
	moved := newE2E(t, "client.Get(ctx, key)", twoHTTPLines, movedCall)
	copyDir(t, e.reviews, moved.reviews)
	f := moved.mustRun()
	if lineFrom(f, legiondP) == nil || len(heldWrong(f)) != 0 {
		t.Errorf("after the call moved: issue line drawn %v, held as found wrong %+v; want it drawn and nothing held", lineFrom(f, legiondP) != nil, heldWrong(f))
	}
	if g := gateOf(f, "http"); g.Passed || !strings.Contains(g.Why, "changed") {
		t.Errorf("http gate after the call moved %+v", g)
	}
}

// A newer right verdict on the same judged hash lifts an older wrong one; an older right verdict
// does not. Newer is by the record's time, not by its round.
func TestVerdictHoldNewestVerdictDecides(t *testing.T) {
	for _, tc := range []struct {
		name, rightAt string
		held          bool
	}{
		{"a newer right verdict", "2027-01-01T02:00:00Z", false},
		{"an older right verdict", "2027-01-01T00:30:00Z", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
			e.mustRun()
			e.reviewRound("http", 1, false, "2027-01-01T01:00:00Z", func(it SampleItem) Verdict {
				if isIssue(it) {
					return verdictFalse()
				}
				return verdictRight()
			})
			e.reviewRound("http", 2, false, tc.rightAt, func(SampleItem) Verdict { return verdictRight() })
			f := e.mustRun()
			if held := lineFrom(f, legiondP) == nil; held != tc.held || len(heldWrong(f)) != map[bool]int{true: 1, false: 0}[tc.held] {
				t.Errorf("issue line held %v (held connections %+v), want held %v", held, heldWrong(f), tc.held)
			}
		})
	}
}

// An end-only fault holds the line; a field-only fault does not.
func TestVerdictHoldEndFaultHoldsFieldFaultDoesNot(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
	e.mustRun()
	e.reviewRound("http", 1, false, "2027-01-01T01:00:00Z", func(it SampleItem) Verdict {
		v := verdictRight()
		v.Verdict = "wrong"
		if isIssue(it) {
			v.EndsTo, v.Failed = "WRONG", []string{"ends_to"}
			return v
		}
		wrong := "WRONG"
		v.Fields, v.Failed = map[string]*string{"name": &wrong}, []string{"name"}
		return v
	})
	f := e.mustRun()
	if lineFrom(f, legiondP) != nil || len(heldWrong(f)) != 1 {
		t.Errorf("end-only fault: issue line drawn %v, held %+v; want it held", lineFrom(f, legiondP) != nil, heldWrong(f))
	}
	var things *HeldConnection
	for _, h := range heldWrong(f) {
		if h.From != nil && strings.HasPrefix(*h.From, launcherP) {
			things = &h
		}
	}
	if things != nil || !slices.ContainsFunc(f.Lines, func(l FactLine) bool { return l.From != "" && strings.HasPrefix(l.From, launcherP) }) {
		t.Errorf("field-only fault: the things line is held (%+v) or not in the lines", things)
	}
}

// The line supplement is read with its round: the key fails when the supplement finds a line
// false, and fails while the supplement's bundle has no record.
func TestGateReadsTheLineSupplement(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
	e.mustRun()
	e.reviewRound("http", 1, false, "2027-01-01T01:00:00Z", func(SampleItem) Verdict { return verdictRight() })
	if g := gateOf(e.mustRun(), "http"); !g.Passed {
		t.Fatalf("control: round 1 alone does not pass: %s", g.Why)
	}
	b := e.reviewRound("http", 1, true, "2027-01-01T02:00:00Z", func(it SampleItem) Verdict {
		if isIssue(it) {
			return verdictFalse()
		}
		return verdictRight()
	})
	f := e.mustRun()
	if g := gateOf(f, "http"); g.Passed || !strings.Contains(g.Why, "and its line supplement") {
		t.Errorf("the supplement found a line false: http gate %+v", g)
	}
	if lineFrom(f, legiondP) != nil || len(heldWrong(f)) != 1 || !strings.Contains(heldWrong(f)[0].Why, "line supplement http-r1.json") {
		t.Errorf("the issue line: drawn %v, held %+v; want it held by the line supplement", lineFrom(f, legiondP) != nil, heldWrong(f))
	}
	if err := os.Remove(b.VerdictFile); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(e.mustRun(), "http"); g.Passed || !strings.Contains(g.Why, "line supplement of review round 1 has no record") {
		t.Errorf("a supplement bundle with no record: http gate %+v", g)
	}
}

// A round drawn after the hold reads the key without the held line (its bundle's held_wrong):
// its population is the lines on the page, and the held line stays held.
func TestGateRoundDrawnAfterTheHold(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
	e.mustRun()
	e.reviewRound("http", 1, false, "2027-01-01T01:00:00Z", func(it SampleItem) Verdict {
		if isIssue(it) {
			return verdictFalse()
		}
		return verdictRight()
	})
	if f := e.mustRun(); len(heldWrong(f)) != 1 {
		t.Fatalf("the issue line is not held after round 1: %+v", f.HeldConnections)
	}
	b := e.reviewRound("http", 2, false, "2027-01-01T02:00:00Z", func(SampleItem) Verdict { return verdictRight() })
	if b.Population != 1 || len(b.HeldWrong) != 1 {
		t.Fatalf("round 2 drew from %d lines, held_wrong %v; want 1 line and the held issue line", b.Population, b.HeldWrong)
	}
	f := e.mustRun()
	g := gateOf(f, "http")
	if !g.Passed || g.Rows != 1 || g.RowsShown != 1 || !strings.Contains(g.Why, "1 of its lines are held, as a check found each wrong") {
		t.Errorf("http gate after round 2: %+v", g)
	}
	if lineFrom(f, legiondP) != nil || len(heldWrong(f)) != 1 {
		t.Errorf("the issue line: drawn %v, held %+v; want it still held", lineFrom(f, legiondP) != nil, heldWrong(f))
	}
}

func (e *e2e) runWith(extra ...string) (*FactsFile, error) {
	args := append([]string{"--banned", testBanned, "--join", e.joined, "--repo", e.repo, "--reviews", e.reviews, "--out", e.facts, "--candidates", e.cand, "--division", e.div}, extra...)
	if err := mainFacts(args); err != nil {
		return nil, err
	}
	var f FactsFile
	if err := readJSON(e.facts, &f); err != nil {
		e.t.Fatal(err)
	}
	return &f, nil
}

func short(id string) string { return strings.TrimPrefix(id, "sha256:")[:12] }

// judged-record converts a sweep and a verdict list, each keyed by 12-hex id prefixes, into
// verdicts by judged hash. The sweep holds a wrong line and a line wrong at its from end; a newer
// right re-judge lifts the wrong one (as for c1a95be88e66 and fa5bdfdc0e39), an older one does
// not; a second read that finds the from end wrong keeps the token-style line held, with two
// wrong verdicts. A line supplement with no bundle must have a judged record of its own bytes.
func TestJudgedRecordSweepAndRejudge(t *testing.T) {
	const sweepAt, rejudgeAt, before = "2027-01-01T01:32:28Z", "2027-01-01T04:13:23Z", "2027-01-01T00:00:00Z"
	e := newE2E(t, "client.Get(ctx, key)", twoHTTPLines)
	f := e.mustRun()
	issue, things := lineFrom(f, legiondP), lineFrom(f, launcherP)
	if issue == nil || things == nil {
		t.Fatal("fixture lines missing")
	}
	named := filepath.Join(e.work, "facts-named.json")
	copyDir(t, e.facts, named)
	factsSHA, err := sha256File(named)
	if err != nil {
		t.Fatal(err)
	}
	judged, sup := filepath.Join(e.work, "judged"), filepath.Join(e.reviews, "supplemental")
	for _, d := range []string{judged, sup} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p string, v any) {
		if err := writeJSON(p, v); err != nil {
			t.Fatal(err)
		}
	}
	batch, sweep := filepath.Join(e.work, "batch.json"), filepath.Join(e.work, "verdicts.json")
	write(batch, []map[string]string{{"line": short(issue.ID), "sender_program": legiondP}, {"line": short(things.ID), "sender_program": launcherP}})
	write(sweep, map[string]any{"wrong": map[string]string{short(issue.ID): "reach"}, "wrong_end": map[string]string{short(things.ID): "the refresh end is not in the sender"}})
	convert := func(verdicts, name string, more ...string) error {
		return mainJudgedRecord(append([]string{"--lines", named, "--verdicts", verdicts, "--name", name, "--out", filepath.Join(judged, name+".json")}, more...))
	}
	if err := convert(sweep, "sweep", "--by", "FixtureAgent sweep", "--at", sweepAt, "--batch", "FixtureAgent.Sweep="+batch); err != nil {
		t.Fatal(err)
	}
	f, err = e.runWith("--judged", judged)
	if err != nil {
		t.Fatal(err)
	}
	if len(heldWrong(f)) != 2 || lineFrom(f, legiondP) != nil || lineFrom(f, launcherP) != nil || !strings.Contains(heldWrong(f)[0].Why, "judged record sweep") {
		t.Fatalf("after the sweep: held %+v; want both lines held by the sweep", heldWrong(f))
	}
	rejudge := filepath.Join(sup, "rejudge.json")
	fromWrong := Verdict{ID: short(things.ID), Verdict: "wrong", Real: "REAL", EndsFrom: "WRONG", EndsTo: "RIGHT", Failed: []string{"ends.from[0].program"}, Why: "fixture"}
	list := func(at string) map[string]any {
		right := verdictRight()
		right.ID = short(issue.ID)
		return map[string]any{"by": "a reviewer model", "at": at, "facts_sha256": factsSHA, "verdicts": []Verdict{right, fromWrong}}
	}
	write(rejudge, list(rejudgeAt))
	if _, err := e.runWith("--judged", judged); err == nil || !strings.Contains(err.Error(), "has no bundle and no judged record") {
		t.Errorf("a supplement with no bundle and no judged record: error %v", err)
	}
	if err := convert(rejudge, "rejudge"); err != nil {
		t.Fatal(err)
	}
	heldOut := filepath.Join(e.work, "held-wrong.json")
	if f, err = e.runWith("--judged", judged, "--held-out", heldOut); err != nil {
		t.Fatal(err)
	}
	if lineFrom(f, legiondP) == nil || lineFrom(f, launcherP) != nil || len(heldWrong(f)) != 1 || !strings.Contains(heldWrong(f)[0].Why, "judged record rejudge") {
		t.Errorf("after the newer re-judge: issue drawn %v, things drawn %v, held %+v; want the issue line lifted and the things line held by the re-judge", lineFrom(f, legiondP) != nil, lineFrom(f, launcherP) != nil, heldWrong(f))
	}
	var out struct {
		Lines []HeldWrongEntry `json:"lines"`
	}
	if err := readJSON(heldOut, &out); err != nil {
		t.Fatal(err)
	}
	for _, v := range out.Lines[:min(1, len(out.Lines))] {
		for _, hv := range v.Verdicts {
			if hv.EndsFrom != "WRONG" || hv.EndsTo == "WRONG" {
				t.Errorf("the verdict on the things line from %s: from %s, to %s; want its from end (its sender) wrong", hv.Source, hv.EndsFrom, hv.EndsTo)
			}
		}
	}
	if len(out.Lines) != 1 || out.Lines[0].ID != things.ID || out.Lines[0].WrongVerdict != 2 || len(out.Lines[0].Verdicts) != 2 {
		t.Errorf("held-wrong file: %+v; want the things line with 2 wrong verdicts", out.Lines)
	}
	write(rejudge, list(before))
	if err := convert(rejudge, "rejudge"); err != nil {
		t.Fatal(err)
	}
	if f, err = e.runWith("--judged", judged); err != nil || lineFrom(f, legiondP) != nil {
		t.Errorf("an older right re-judge: err %v, issue line drawn %v; want it held", err, f != nil && lineFrom(f, legiondP) != nil)
	}
	write(rejudge, list(rejudgeAt))
	if _, err := e.runWith("--judged", judged); err == nil || !strings.Contains(err.Error(), "changed since its judged record was made") {
		t.Errorf("a supplement changed after conversion: error %v", err)
	}
	other := filepath.Join(e.work, "other.json")
	l := list(rejudgeAt)
	l["facts_sha256"] = strings.Repeat("0", 64)
	write(other, l)
	if err := convert(other, "other"); err == nil || !strings.Contains(err.Error(), "names facts sha256") {
		t.Errorf("a verdict list of another facts file: error %v", err)
	}
}

func isIssue(it SampleItem) bool { return it.From.Program == legiondP }

// A round record with no bundle is read by line id only when its ids hash the lines' ends: a
// recorded line's id is its row key, so such a record stops the read.
func TestVerdictsWithoutABundleNeedHashedIDs(t *testing.T) {
	for _, tc := range []struct {
		key, id string
		ok      bool
	}{
		{"http", "sha256:" + strings.Repeat("a", 64), true},
		{"recorded:nats-stop", "recorded:nats-stop|" + listenerP + "|listener-2.log|back|served-publish-send", false},
	} {
		dir := t.TempDir()
		rec := Review{Key: tc.key, By: "fixture", At: "2027-01-01T01:00:00Z", Verdicts: []Verdict{{ID: tc.id, Verdict: "wrong", Real: "FALSE", Why: "fixture"}}}
		if err := writeJSON(filepath.Join(dir, tc.key+"-r1.json"), rec); err != nil {
			t.Fatal(err)
		}
		ix, err := readVerdicts(dir, nil)
		switch {
		case tc.ok && (err != nil || len(ix.byID[tc.id]) != 1):
			t.Errorf("%s: err %v; want its verdict read by id", tc.key, err)
		case !tc.ok && (err == nil || !strings.Contains(err.Error(), "does not hash the line's ends")):
			t.Errorf("%s: err %v; want the read stopped", tc.key, err)
		}
	}
}
