package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

// The two servers part in one member of their answer alone. The evidence of each such request holds both
// whole answers and the rows that agree too, and a request that agrees has none.
func TestARequestThatDiffersKeepsBothWholeAnswersAndRows(t *testing.T) {
	t.Parallel()
	faulty := alike
	faulty.answers = func(id, made string) any { return map[string]any{"id": id, "made": made, "draft": true} }
	sides := [2]*sideServers{startNotes(t, t.Context(), alike), startNotes(t, t.Context(), faulty)}
	sides[head].which = head
	shapes, err := tableShapes(t.Context(), sides[base].pool)
	if err != nil {
		t.Fatal(err)
	}
	out, log := t.TempDir(), newRunLog(nil)
	log.Requests = notesRequests
	world := filepath.Join(out, "world-1")
	if err := os.Mkdir(world, 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(world, differingFile))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	r := &runner{cmp: newComparer(), client: newClient(), sides: sides, shapes: shapes, log: log, evidence: evidenceWriter(file)}
	if err := r.sendAll(t.Context(), notesRequests); err != nil {
		t.Fatal(err)
	}

	unbuilt := newRunLog(nil)
	unbuilt.Requests = notesRequests[:2]
	runs := []worldRun{{name: "unbuilt", log: unbuilt}, {name: "notes", log: log}}
	if err := joinEvidence(out, runs, func(k int) string { return filepath.Join(out, []string{"world-0", "world-1"}[k]) }); err != nil {
		t.Fatal(err)
	}
	kept := evidenceIn(t, out)
	var numbers, reported []int
	for _, one := range kept {
		numbers = append(numbers, one.Request)
	}
	for _, found := range joinRuns(runs).log.Differences {
		reported = append(reported, found.Request)
	}
	if !slices.Equal(numbers, []int{2, 4}) || !slices.Equal(numbers, reported) {
		t.Fatalf("evidence of requests %v, and the report's differences are of %v; want 2 and 4 in both", numbers, reported)
	}
	for _, one := range kept {
		if want := []parting{{Where: "body /draft", Base: absent, Head: "true"}}; !slices.Equal(one.Differences, want) || one.World != "notes" || one.Mount != "POST /notes" {
			t.Errorf("request %d: %+v of %s in %s, want %+v of POST /notes in notes", one.Request, one.Differences, one.Mount, one.World, want)
		}
		for which, did := range map[side]sideEvidence{base: one.Base, head: one.Head} {
			if did.Sent == nil || did.Answer == nil {
				t.Fatalf("request %d: the %s was sent %+v and answered %+v, want both kept", one.Request, which, did.Sent, did.Answer)
			}
			var answered struct{ ID, Made string }
			if err := json.Unmarshal(did.Answer.Body, &answered); err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(did.Changes, func(written change) bool { return written.Table == "notes" })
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

func TestTheJoinedEvidenceKeepsEveryDigitOfANumber(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	const row = `"changes":[{"table":"counters","op":"INSERT","new":{"n":9007199254740993,"text":"a < b"}}]`
	line := `{"request":0,"world":"writes","mount":"PUT /n","caller":"cookie","differences":[],"base":{` + row + `},"head":{` + row + `}}` + "\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, differingFile), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := joinEvidence(out, []worldRun{{name: "writes", log: newRunLog(nil)}}, func(int) string { return dir }); err != nil {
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
