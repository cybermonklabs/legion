package join

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRound(t *testing.T, dir string, lines []FactLine) {
	t.Helper()
	pop, digest := Population(lines, "websocket")
	b := SampleBundle{Key: "websocket", Population: len(pop), PopulationDigest: digest}
	rec := Review{Key: "websocket", Round: 1, Seed: "00", PopulationDigest: digest}
	for _, l := range pop {
		it := SampleItem{ID: l.ID, Kind: l.Kind, Thing: l.Name}
		if l.Coupling != nil {
			it.Coupling = *l.Coupling
		}
		it.From, it.Roles.From = lineSide(l.Programs.From, l.From, l.Ends.From)
		it.To, it.Roles.To = lineSide(l.Programs.To, l.To, l.Ends.To)
		it.Seen = &SampleSeen{Name: l.Name, Coupling: l.Coupling, Words: l.Words}
		it.Seen.Roles.From, it.Seen.Roles.To = it.Roles.From, it.Roles.To
		b.Items = append(b.Items, it)
		rec.Verdicts = append(rec.Verdicts, Verdict{ID: l.ID, Verdict: "right"})
	}
	bdir := filepath.Join(dir, "bundles", "websocket-r1")
	if err := os.MkdirAll(bdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(bdir, "sample-websocket.json"), b); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "websocket-r1.json"), rec); err != nil {
		t.Fatal(err)
	}
}

func reviewedLines() []FactLine {
	a, b := progLine("a"), progLine("b")
	b.To = "prog:c|pkg:c|fn:serve"
	a.Ends.From[0].Via.How = "how 1"
	b.Ends.From[0].Via.How = "how 1"
	return []FactLine{a, b}
}

// A how fix after the review moves the line ids but not what the review judged: the key keeps
// its pass, and only the words field (via how) loses its verdict.
func TestHowChangeKeepsThePassAndDropsWords(t *testing.T) {
	dir := t.TempDir()
	writeRound(t, dir, reviewedLines())
	today := reviewedLines()
	for i := range today {
		today[i].ID += " after the how fix"
		today[i].Ends.From[0].Via.How = "how 2"
	}
	g, err := GateFor("websocket", today, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !g.Passed || !strings.Contains(g.Why, "line ids moved since") {
		t.Fatalf("gate after a how fix: %+v", g)
	}
	got := map[string]bool{}
	for _, fg := range g.Fields {
		got[fg.Field] = fg.Passed
	}
	if got["words"] || !got["waits"] || !got["role"] || !got["name"] {
		t.Errorf("fields after a how fix %+v, want only words dropped", g.Fields)
	}
}

// An end that moves after the review makes the key stale.
func TestEndChangeMakesTheKeyStale(t *testing.T) {
	dir := t.TempDir()
	writeRound(t, dir, reviewedLines())
	today := reviewedLines()
	today[1].Ends.To[0].Line = 3
	today[1].ID += " moved"
	g, err := GateFor("websocket", today, dir)
	if err != nil {
		t.Fatal(err)
	}
	if g.Passed || !strings.Contains(g.Why, fmt.Sprintf("changed: 1 of the %d lines review round 1 read changed an end since", len(today))) {
		t.Errorf("gate after an end moved: %+v", g)
	}
}

// The bundle is read from the written facts, whose symbols the scrubber rewrote; today's lines
// are compared through the same text, so an unchanged line is found.
func TestScrubbedBundleFindsTodaysLine(t *testing.T) {
	dir := t.TempDir()
	scrubbed := reviewedLines()
	for i := range scrubbed {
		scrubbed[i].Ends.From[0].Symbol = "packages/x.dial"
	}
	writeRound(t, dir, scrubbed)
	today := reviewedLines()
	for i := range today {
		today[i].Ends.From[0].Symbol = "github.com/acme/x.dial"
	}
	text := strings.NewReplacer("github.com/acme/", "packages/").Replace
	if g, err := GateForText("websocket", today, dir, text); err != nil || !g.Passed {
		t.Errorf("gate through the facts text: %+v %v", g, err)
	}
	if g, _ := GateFor("websocket", today, dir); g.Passed {
		t.Errorf("control: without the text, the scrubbed bundle should not match today's lines: %+v", g)
	}
}
