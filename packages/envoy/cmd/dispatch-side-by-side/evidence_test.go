package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/comparison"
)

func evidenceIn(t *testing.T, dir string) []evidence {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(dir, differingFile))
	if err != nil {
		t.Fatal(err)
	}
	var kept []evidence
	for line := range strings.Lines(string(text)) {
		var one evidence
		if err := json.Unmarshal([]byte(line), &one); err != nil {
			t.Fatalf("read the evidence %s: %v", line, err)
		}
		kept = append(kept, one)
	}
	return kept
}

func sendKept(t *testing.T, left, right notesServer, dir string) *runLog {
	t.Helper()
	sides := [2]*sideServers{startNotes(t, t.Context(), left), startNotes(t, t.Context(), right)}
	sides[comparison.Head].which = comparison.Head
	shapes, err := tableShapes(t.Context(), sides[comparison.Base].pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, differingFile))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	log := newRunLog(nil)
	log.Requests = notesRequests
	r := &runner{cmp: newComparer(), client: newClient(), sides: sides, shapes: shapes, log: log, evidence: evidenceWriter(file)}
	if err := r.sendAll(t.Context(), notesRequests); err != nil {
		t.Fatal(err)
	}
	log.TimeForms = r.cmp.TimeForms()
	return log
}

// The two servers part in one member of their answer alone. The evidence of each such request holds both
// whole answers and the rows that agree too, and a request that agrees has none.
func TestARequestThatDiffersKeepsBothWholeAnswersAndRows(t *testing.T) {
	t.Parallel()
	faulty := alike
	faulty.answers = func(id, made string) any { return map[string]any{"id": id, "made": made, "draft": true} }
	out := t.TempDir()
	world := filepath.Join(out, "world-1")
	log := sendKept(t, alike, faulty, world)

	unbuilt := newRunLog(nil)
	unbuilt.Requests = notesRequests[:2]
	runs := []worldRun{{name: "unbuilt", log: unbuilt}, {name: "notes", log: log}}
	whole := joinRuns(runs)
	if err := joinEvidence(out, runs, whole.timeForms, func(k int) string { return filepath.Join(out, []string{"world-0", "world-1"}[k]) }); err != nil {
		t.Fatal(err)
	}
	kept := evidenceIn(t, out)
	var numbers, reported []int
	for _, one := range kept {
		numbers = append(numbers, one.Request)
	}
	for _, found := range whole.log.Differences {
		reported = append(reported, found.Request)
	}
	if !slices.Equal(numbers, []int{2, 4}) || !slices.Equal(numbers, reported) {
		t.Fatalf("evidence of requests %v, and the report's differences are of %v; want 2 and 4 in both", numbers, reported)
	}
	for _, one := range kept {
		if want := []parting{{Where: "body /draft", Base: comparison.Absent, Head: "true"}}; !slices.Equal(one.Differences, want) || one.World != "notes" || one.Mount != "POST /notes" {
			t.Errorf("request %d: %+v of %s in %s, want %+v of POST /notes in notes", one.Request, one.Differences, one.Mount, one.World, want)
		}
		for which, did := range map[comparison.Side]sideEvidence{comparison.Base: one.Base, comparison.Head: one.Head} {
			if did.Sent == nil || did.Answer == nil {
				t.Fatalf("request %d: the %s was sent %+v and answered %+v, want both kept", one.Request, which, did.Sent, did.Answer)
			}
			var answered struct{ ID, Made string }
			if err := json.Unmarshal(did.Answer.Body, &answered); err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(did.Changes, func(written comparison.Change) bool { return written.Table == "notes" })
			if did.Sent.Target != "/notes" || did.Answer.Status != 201 || at < 0 || did.Changes[at].New["id"] != answered.ID || did.Changes[at].New["author"] != "alice" {
				t.Errorf("request %d: the %s was sent %s, answered %d %s and wrote %+v; want the whole answer and the row of the note it names",
					one.Request, which, did.Sent.Target, did.Answer.Status, did.Answer.Body, did.Changes)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(world, differingFile)); !os.IsNotExist(err) {
		t.Errorf("the world's own evidence is still there (%v), want the joined file alone", err)
	}
}

// The one server drafts each note and finishes it in the same transaction. No row, event or answer then
// differs, and the evidence holds both sides' writes, or a reader could not see what the report lets pass.
func TestARowWrittenInOtherStepsKeepsBothSidesWrites(t *testing.T) {
	t.Parallel()
	drafting := alike
	drafting.drafts = true
	dir := t.TempDir()
	log := sendKept(t, alike, drafting, dir)
	if len(log.Differences) != 0 || len(log.Rewritten) != 2 {
		t.Fatalf("differences %+v, let pass %+v; want the two notes let pass and no difference", log.Differences, log.Rewritten)
	}
	kept := evidenceIn(t, dir)
	if len(kept) != 2 || kept[0].Request != 0 || kept[1].Request != 2 {
		t.Fatalf("evidence %+v, want a line for each of the requests 0 and 2", kept)
	}
	for _, one := range kept {
		if !one.Rewritten || one.Differences == nil || len(one.Differences) != 0 {
			t.Errorf("request %d: rewritten %t with the differences %+v, want it marked and an empty list", one.Request, one.Rewritten, one.Differences)
		}
		for which, want := range map[comparison.Side][]any{comparison.Base: {"alice"}, comparison.Head: {"draft of alice", "alice"}} {
			var authors []any
			for _, written := range map[comparison.Side]sideEvidence{comparison.Base: one.Base, comparison.Head: one.Head}[which].Changes {
				if written.Table == "notes" {
					authors = append(authors, written.New["author"])
				}
			}
			if !slices.Equal(authors, want) {
				t.Errorf("request %d: the %s wrote the note's author as %v, want %v", one.Request, which, authors, want)
			}
		}
	}
}

// How finely a side writes its times shows over the whole run, so the difference is found once each world's
// evidence is written. The joined evidence holds the request that it is charged to all the same.
func TestATimesFormKeepsTheEvidenceOfTheRequestItIsChargedTo(t *testing.T) {
	t.Parallel()
	coarse := alike
	var thousandths int
	coarse.answers = func(id, made string) any {
		at, _ := time.Parse(time.RFC3339Nano, made)
		at = at.Truncate(time.Millisecond)
		if at.Nanosecond() == thousandths {
			at = at.Add(time.Millisecond)
		}
		thousandths = at.Nanosecond()
		return map[string]string{"id": id, "made": at.Format("2006-01-02T15:04:05.999-07:00")}
	}
	out := t.TempDir()
	world := filepath.Join(out, "world-0")
	runs := []worldRun{{name: "notes", log: sendKept(t, alike, coarse, world)}}
	whole := joinRuns(runs)
	if err := joinEvidence(out, runs, whole.timeForms, func(int) string { return world }); err != nil {
		t.Fatal(err)
	}
	found, kept := whole.log.Differences, evidenceIn(t, out)
	if len(found) != 1 || found[0].Where != "body /made" {
		t.Fatalf("differences %+v, want one at body /made", found)
	}
	if len(kept) != 1 || kept[0].Request != found[0].Request || !slices.Equal(kept[0].Differences, []parting{partingOf(found[0])}) || kept[0].Base.Answer == nil || kept[0].Head.Answer == nil {
		t.Errorf("evidence %+v, want both answers of request %d alone, with the difference %+v", kept, found[0].Request, found[0])
	}
}

// The ends of all worlds share one number in the report, and what a side writes there belongs to its own world.
func TestATimesFormAtAWorldsEndStandsInThatWorldsEvidenceAlone(t *testing.T) {
	t.Parallel()
	out, worlds := t.TempDir(), []string{"notes", "checks"}
	twice := [2][]string{{"2026-12-31T10:00:00.123456Z", "2026-12-31T10:00:01.234567Z"}, {"2026-12-31T10:00:00.123Z", "2026-12-31T10:00:01.234Z"}}
	once := [2][]string{twice[comparison.Base][:1], twice[comparison.Head][:1]}
	var runs []worldRun
	for k, world := range worlds {
		if err := os.MkdirAll(filepath.Join(out, world), 0o755); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf(`{"request":1,"world":%q,"mount":"","caller":"","differences":[],"time_form":true,"base":{},"head":{}}`+"\n", world)
		if err := os.WriteFile(filepath.Join(out, world, differingFile), []byte(line), 0o644); err != nil {
			t.Fatal(err)
		}
		log := newRunLog(nil)
		log.Requests = make([]sidebyside.Request, 1)
		log.TimeForms = []comparison.TimeForm{{Place: "table " + world + " column at", Request: 1, Digits: [2]int{6, 3}, Times: [][2][]string{twice, once}[k]}}
		runs = append(runs, worldRun{name: world, log: log})
	}
	whole := joinRuns(runs)
	if err := joinEvidence(out, runs, whole.timeForms, func(k int) string { return filepath.Join(out, worlds[k]) }); err != nil {
		t.Fatal(err)
	}
	if found := whole.log.Differences; len(found) != 1 || found[0].Request != 2 || found[0].Where != "table notes column at" {
		t.Fatalf("differences %+v, want one of the notes at request 2, after both worlds' requests", found)
	}
	if kept := evidenceIn(t, out); len(kept) != 1 || kept[0].World != "notes" || kept[0].Request != 2 || len(kept[0].Differences) != 1 {
		t.Errorf("evidence %+v, want the end of notes alone, with its difference", kept)
	}
}

func TestTheJoinedEvidenceDropsARequestWhoseTimesFormPassed(t *testing.T) {
	t.Parallel()
	out, dir := t.TempDir(), t.TempDir()
	line := func(request int, marks string) string {
		return fmt.Sprintf(`{"request":%d,"world":"writes","mount":"PUT /n","caller":"cookie","differences":[],%s,"base":{},"head":{}}`+"\n", request, marks)
	}
	const formed = `"time_form":true`
	if err := os.WriteFile(filepath.Join(dir, differingFile), []byte(line(0, formed)+line(1, formed)+line(2, `"rewritten":true,`+formed)), 0o644); err != nil {
		t.Fatal(err)
	}
	log := newRunLog(nil)
	log.Requests = make([]sidebyside.Request, 3)
	cut := comparison.Difference{Request: 1, Where: "body /at", Base: "6 digits", Head: "3 digits"}
	if err := joinEvidence(out, []worldRun{{name: "writes", log: log}}, []comparison.Difference{cut}, func(int) string { return dir }); err != nil {
		t.Fatal(err)
	}
	kept := evidenceIn(t, out)
	if len(kept) != 2 || kept[0].Request != 1 || !slices.Equal(kept[0].Differences, []parting{partingOf(cut)}) || kept[1].Request != 2 || len(kept[1].Differences) != 0 || kept[0].TimeForm || kept[1].TimeForm {
		t.Errorf("evidence %+v, want request 1 with the difference and request 2 for its rewritten rows, neither marked", kept)
	}
}

func TestTheJoinedEvidenceKeepsEveryDigitOfANumber(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	const row = `"changes":[{"table":"counters","op":"INSERT","new":{"n":9007199254740993,"text":"a < b"}}]`
	line := `{"request":0,"world":"writes","mount":"PUT /n","caller":"cookie","differences":[],"base":{` + row + `},"head":{` + row + `}}` + "\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, differingFile), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := joinEvidence(out, []worldRun{{name: "writes", log: newRunLog(nil)}}, nil, func(int) string { return dir }); err != nil {
		t.Fatal(err)
	}
	joined, err := os.ReadFile(filepath.Join(out, differingFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(joined), row) != 2 {
		t.Errorf("the joined line is %s, want both sides' rows as they were, %s", joined, row)
	}
}
