package join

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func recordedLine(name string, to ...FactCite) FactLine {
	var l FactLine
	l.ID = "recorded:nats-stop|" + listenerP + "|listener-2.log|back|" + name
	l.Kind, l.Gates, l.Name = "recorded:nats-stop", []string{"recorded:nats-stop"}, name
	l.From, l.To = "thing:nats", listenerP
	l.Programs.To = listenerP
	words := "the listener publishes what it served once NATS is back"
	l.Words = &words
	l.Ends.From = []FactCite{{Name: `NATS came back: nats-server logged "Server is ready" at T+723.1 s`, Artifact: "listener-2.log"}}
	l.Ends.To = to
	return l
}

func codeAt(line int) FactCite {
	return FactCite{File: "packages/envoy/cmd/listener/request_record.go", Line: line, Col: 29, Symbol: "(*main.requestRecord).write"}
}

func openCite(why string, candidates int) FactCite {
	return FactCite{Name: "open: the log shows this; the code line is not resolved", Open: why, Candidates: candidates}
}

func itemOf(l FactLine) SampleItem {
	it := SampleItem{ID: l.ID, Kind: l.Kind, Thing: l.Name, Gates: l.Gates}
	it.From, it.Roles.From = lineSide(l.Programs.From, l.From, l.Ends.From)
	it.To, it.Roles.To = lineSide(l.Programs.To, l.To, l.Ends.To)
	it.Seen = &SampleSeen{Name: l.Name, Coupling: l.Coupling, Words: l.Words}
	it.Seen.Roles.From, it.Seen.Roles.To = it.Roles.From, it.Roles.To
	return it
}

func state(s string) *string { return &s }

func recordedVerdict(endsTo string, failed ...string) Verdict {
	return Verdict{Verdict: map[bool]string{true: "right", false: "wrong"}[endsTo == "RIGHT"], Real: "REAL", EndsFrom: "RIGHT", EndsTo: endsTo, Failed: failed,
		Fields: map[string]*string{"name": state("RIGHT"), "words": state("RIGHT")}, Why: "fixture"}
}

type round struct {
	what     string
	before   []FactLine
	verdicts []Verdict
}

func gateRounds(today []FactLine, rounds ...round) GateEntry {
	var reads []roundRead
	for _, r := range rounds {
		b := &SampleBundle{Key: "recorded:nats-stop", Population: len(today), PopulationDigest: "sha256:fixture"}
		rec := &Review{Key: "recorded:nats-stop", PopulationDigest: "sha256:fixture"}
		for i, l := range r.before {
			b.Items = append(b.Items, itemOf(l))
			v := r.verdicts[i]
			v.ID = l.ID
			rec.Verdicts = append(rec.Verdicts, v)
		}
		reads = append(reads, roundRead{rec: rec, b: b, round: 1, what: r.what})
	}
	g := GateEntry{Key: "recorded:nats-stop", Review: &GateReview{Round: 1}}
	return gateByBundle(g, reads, func(*SampleBundle) []FactLine { return today }, func(s string) string { return s }, len(today), 0)
}

func gateOne(before FactLine, v Verdict, today FactLine) GateEntry {
	return gateRounds([]FactLine{today}, round{"review round 1", []FactLine{before}, []Verdict{v}})
}

// An end made open keeps a passing verdict; a moved end, or another site, loses it.
func TestNarrowingKeepsAPassAcrossAnOpenedEnd(t *testing.T) {
	before := recordedLine("served-publish-send", codeAt(275))
	right := recordedVerdict("RIGHT")
	unchanged := gateOne(before, right, before)
	if !unchanged.Passed {
		t.Fatalf("control: the unchanged line does not pass: %s", unchanged.Why)
	}
	opened := gateOne(before, right, recordedLine("served-publish-send", openCite(openCandidates, 2)))
	if !opened.Passed || !strings.Contains(opened.Why, "lost a claim since") {
		t.Errorf("an end made open: passed %v (%s); want it to keep its pass", opened.Passed, opened.Why)
	}
	noWords := recordedLine("served-publish-send", codeAt(275))
	noWords.Words = nil
	if g := gateOne(before, right, noWords); !g.Passed {
		t.Errorf("a field removed: passed %v (%s); want it to keep its pass", g.Passed, g.Why)
	}
	for name, today := range map[string]FactLine{
		"an end moved":                recordedLine("served-publish-send", codeAt(276)),
		"an end moved and one opened": recordedLine("served-publish-send", codeAt(276), openCite(openCandidates, 2)),
		"another site":                recordedLine("served-publish-send", FactCite{File: "packages/envoy/cmd/listener/other.go", Line: 9, Col: 2, Symbol: "main.other"}),
	} {
		if g := gateOne(before, right, today); g.Passed || !strings.HasPrefix(g.Why, "changed:") {
			t.Errorf("%s: passed %v (%s); want it changed", name, g.Passed, g.Why)
		}
	}
	two := recordedLine("served-publish-send", codeAt(275), codeAt(280))
	if g := gateOne(two, right, recordedLine("served-publish-send", codeAt(290))); g.Passed || !strings.HasPrefix(g.Why, "changed:") {
		t.Errorf("two ends, one moved and one gone: passed %v (%s); want it changed", g.Passed, g.Why)
	}
	if g := gateOne(two, right, recordedLine("served-publish-send", codeAt(280))); !g.Passed {
		t.Errorf("two ends, one left: passed %v (%s); want it to keep its pass", g.Passed, g.Why)
	}
	renamed := recordedLine("served-publish-sent", codeAt(275))
	if g := gateOne(before, right, renamed); !g.Passed || fieldPassed(g, "name") {
		t.Errorf("a different name: passed %v, name shown %v (%s); want the name not shown", g.Passed, fieldPassed(g, "name"), g.Why)
	}
}

func fieldPassed(g GateEntry, field string) bool {
	for _, f := range g.Fields {
		if f.Field == field {
			return f.Passed
		}
	}
	return false
}

// Option 2: a failing verdict whose one failed claim is the end now open for several candidates
// counts as right; the same line with anything more found wrong does not.
func TestNarrowingOpenedWrongEnd(t *testing.T) {
	before := recordedLine("served-publish-send", codeAt(275))
	opened := recordedLine("served-publish-send", openCite(openCandidates, 2), openCite(openCandidates, 2))
	if g := gateOne(before, recordedVerdict("WRONG", "ends_to"), opened); !g.Passed || !strings.Contains(g.Why, "made open since") {
		t.Fatalf("the wrong end made open for several candidates: passed %v (%s); want it right", g.Passed, g.Why)
	}
	secondClaim := recordedVerdict("WRONG", "ends_to", "name")
	nameWrong := recordedVerdict("WRONG", "ends_to", "name")
	nameWrong.Fields["name"] = state("WRONG")
	wordsUnread := recordedVerdict("WRONG", "ends_to")
	wordsUnread.Fields["words"] = nil
	otherEnd := recordedVerdict("WRONG", "ends_to")
	otherEnd.EndsFrom = "INCOMPLETE"
	falseLine := recordedVerdict("WRONG", "ends_to")
	falseLine.Real = "FALSE"
	for name, tc := range map[string]struct {
		v     Verdict
		today FactLine
	}{
		"a second failed claim":           {secondClaim, opened},
		"a field wrong":                   {nameWrong, opened},
		"a claimed field not read":        {wordsUnread, opened},
		"the other end not right":         {otherEnd, opened},
		"not real":                        {falseLine, opened},
		"open for another reason":         {recordedVerdict("WRONG", "ends_to"), recordedLine("served-publish-send", openCite("the log names no request", 2))},
		"one candidate":                   {recordedVerdict("WRONG", "ends_to"), recordedLine("served-publish-send", openCite(openCandidates, 1))},
		"the wrong end moved, not opened": {recordedVerdict("WRONG", "ends_to"), recordedLine("served-publish-send", codeAt(276))},
		"the right end opened instead": {recordedVerdict("WRONG", "ends_to"), func() FactLine {
			l := recordedLine("served-publish-send", codeAt(275))
			l.Ends.From = []FactCite{openCite(openCandidates, 2)}
			return l
		}()},
	} {
		if g := gateOne(before, tc.v, tc.today); g.Passed {
			t.Errorf("%s: passed (%s); want it not right", name, g.Why)
		}
	}
	if g := gateOne(before, recordedVerdict("WRONG", "ends_to"), before); g.Passed || !strings.Contains(g.Why, "not real or not right at an end") {
		t.Errorf("unchanged wrong line: passed %v (%s)", g.Passed, g.Why)
	}
}

// A key passes only when its round and the round's line supplement pass, and together they read
// at least min(20, the round's population) distinct lines.
func TestGateRoundAndSupplementTogether(t *testing.T) {
	var today []FactLine
	for i := range 3 {
		today = append(today, recordedLine(fmt.Sprintf("line-%d", i), codeAt(300+i)))
	}
	right := []Verdict{recordedVerdict("RIGHT"), recordedVerdict("RIGHT")}
	main := round{"review round 1", today[:2], right}
	if g := gateRounds(today, main); g.Passed || !strings.Contains(g.Why, "read 2 lines, and the key needs 3") {
		t.Errorf("a round that read 2 of 3 lines: passed %v (%s); want it to need 3", g.Passed, g.Why)
	}
	sup := round{"the line supplement of review round 1", today[1:], right}
	if g := gateRounds(today, main, sup); !g.Passed || g.Review.Right != 4 {
		t.Errorf("round and supplement read 3 distinct lines: passed %v, right %d (%s)", g.Passed, g.Review.Right, g.Why)
	}
	same := round{"the line supplement of review round 1", today[:2], right}
	if g := gateRounds(today, main, same); g.Passed {
		t.Errorf("a supplement that read the round's own lines: passed (%s); want 2 distinct lines read", g.Why)
	}
	wrong := round{"the line supplement of review round 1", today[1:], []Verdict{recordedVerdict("RIGHT"), {Verdict: "wrong", Real: "FALSE", EndsFrom: "RIGHT", EndsTo: "RIGHT", Why: "fixture"}}}
	if g := gateRounds(today, main, wrong); g.Passed || !strings.Contains(g.Why, "and its line supplement") {
		t.Errorf("the supplement found a line false: passed %v (%s)", g.Passed, g.Why)
	}
	incomplete := round{"the line supplement of review round 1", today[1:], []Verdict{recordedVerdict("RIGHT"), recordedVerdict("INCOMPLETE")}}
	if g := gateRounds(today, main, incomplete); g.Passed {
		t.Errorf("the supplement found an end incomplete: passed (%s); INCOMPLETE is not right", g.Why)
	}
}

// Recorded lines of one log event and one program whose code ends are all open share a judged
// hash; each bundle item narrows to the line that keeps its id (its row key).
func TestNarrowingOpenedRecordedRowsKeepTheirRow(t *testing.T) {
	a, b := recordedLine("client-errors", codeAt(331)), recordedLine("wake-gave-up", codeAt(282))
	right := recordedVerdict("RIGHT")
	today := []FactLine{recordedLine("client-errors", openCite(openCandidates, 2)), recordedLine("wake-gave-up", openCite(openCandidates, 2))}
	if LineJudgedHash(today[0]) != LineJudgedHash(today[1]) {
		t.Fatal("fixture: the two opened lines should share a judged hash")
	}
	g := gateRounds(today, round{"review round 1", []FactLine{a, b}, []Verdict{right, right}})
	if !g.Passed || !strings.Contains(g.Why, "2 lines read lost a claim since") {
		t.Errorf("two opened rows of one log event: passed %v (%s); want each carried to its own row", g.Passed, g.Why)
	}
	other := recordedLine("private-projects-unread", openCite(openCandidates, 2))
	if i := narrowing(itemOf(a), append(slices.Clone(today), other)); i != 0 {
		t.Errorf("narrowing of client-errors among three opened rows: %d, want 0", i)
	}
	if i := narrowing(itemOf(recordedLine("stopped-itself", codeAt(380))), today); i != -1 {
		t.Errorf("an item whose row is gone, among two opened rows: %d, want -1", i)
	}
}

// A round's bundle is found in the folder named by the key's words ("process-outside-starter-r1"),
// and a bundle of another key stops the read.
func TestReviewBundleFolderByWords(t *testing.T) {
	dir := t.TempDir()
	key := "process [outside starter]"
	p := filepath.Join(dir, "bundles", "process-outside-starter-r1", "sample-"+key+".json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(p, SampleBundle{Key: key, Population: 66}); err != nil {
		t.Fatal(err)
	}
	if b, err := reviewBundle(dir, key, 1); err != nil || b == nil || b.Population != 66 {
		t.Errorf("bundle in process-outside-starter-r1: %+v, %v; want it read", b, err)
	}
	if err := writeJSON(p, SampleBundle{Key: "process", Population: 66}); err != nil {
		t.Fatal(err)
	}
	if _, err := reviewBundle(dir, key, 1); err == nil || !strings.Contains(err.Error(), "is the bundle of key") {
		t.Errorf("a bundle of another key: error %v", err)
	}
}
