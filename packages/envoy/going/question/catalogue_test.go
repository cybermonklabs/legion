package question

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const accessRead = "GET /api/v2/projects/{key}/access"

type eachReads struct {
	catalogue goingapi.Catalogue
	keys      []string
	filled    int
}

func (r *eachReads) Catalogue() goingapi.Catalogue { return r.catalogue }

func (r *eachReads) Groups(covered string) map[string]string {
	return map[string]string{NoRead: covered, "projects": "The projects and who may see them."}
}

func (r *eachReads) Choose(_ context.Context, _ ReadSource, group agentloop.Decision, _ string, left []string) (string, error) {
	if group.Choice != "projects" || slices.Contains(left, accessRead) {
		return "", nil
	}
	return accessRead, nil
}

func (r *eachReads) Fill(context.Context, ReadSource, string, bool) ([]goingapi.Call, string, []string, error) {
	r.filled++
	calls := make([]goingapi.Call, len(r.keys))
	for at, key := range r.keys {
		calls[at] = goingapi.Call{Path: "/api/v2/projects/" + key + "/access"}
	}
	return calls, "", nil, nil
}

func eachCatalogue(t *testing.T) goingapi.Catalogue {
	t.Helper()
	catalogue, err := goingapi.New([]goingapi.Operation{
		{Name: accessRead, Method: "GET", Pattern: "/api/v2/projects/{key}/access", Group: "projects", Description: "Who may see the project and who changes that."},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

func TestACatalogueReadOfEachRecordKeepsToTheBoundOfItsLevel(t *testing.T) {
	keys := []string{"P1", "P2", "P3", "P4", "P5", "P6"}
	for _, c := range []struct {
		level string
		reads int
	}{{"fast", 1}, {"standard", 4}, {"deep", 6}, {"", 4}} {
		run := ferryRun("The projects are open to their members.")
		run.picks = map[string]string{pickReadGroup: "projects"}
		for _, key := range keys {
			run.reads["/api/v2/projects/"+key+"/access"] = fmt.Sprintf(`{"project":%q,"visibility":"public","owner":"ana@example.com"}`, key)
		}
		reads := &eachReads{catalogue: eachCatalogue(t), keys: keys}
		if _, err := Answer(t.Context(), run, Request{Words: "who may see each project", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: reads, Level: c.level}); err != nil {
			t.Fatal(err)
		}
		var made []string
		for _, path := range run.steps {
			if strings.HasSuffix(path, "/access") {
				made = append(made, path)
			}
		}
		if len(made) != c.reads {
			t.Errorf("level %q made %d reads of access %v, want %d", c.level, len(made), made, c.reads)
		}
		facts := factsOf(run)
		left := keys[c.reads:]
		said := strings.Contains(facts, fmt.Sprintf("The question asks about each of %d records, and Dispatch made the read for only %d of them", len(keys), c.reads))
		if len(left) != 0 && (!said || !strings.Contains(facts, "("+left[0]+")")) {
			t.Errorf("level %q does not say which of the projects it did not read:\n%s", c.level, facts)
		}
		if len(left) == 0 && said {
			t.Errorf("level %q read them all and says it did not:\n%s", c.level, facts)
		}
		if !strings.Contains(facts, `"project":"P1"`) && !strings.Contains(facts, "P1") {
			t.Errorf("level %q does not give the writer what it read:\n%s", c.level, facts)
		}
	}
}

func TestAQuestionGeneralKnowledgeAnswersMakesNoCatalogueRead(t *testing.T) {
	run := ferryRun("A ferry is a boat that carries people across water.")
	run.yes = map[string]bool{aspectGeneral: true}
	run.picks = map[string]string{pickReadGroup: "projects"}
	reads := &eachReads{catalogue: eachCatalogue(t), keys: []string{"P1"}}
	if _, err := Answer(t.Context(), run, Request{Words: "what is a ferry", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: reads, Level: "deep"}); err != nil {
		t.Fatal(err)
	}
	if reads.filled != 0 || len(run.steps) != 0 {
		t.Errorf("a question that general knowledge answers filled %d reads and saved the reads %v, want none", reads.filled, run.steps)
	}
	control := ferryRun("A ferry is a boat that carries people across water.")
	control.picks = map[string]string{pickReadGroup: "projects"}
	controlReads := &eachReads{catalogue: eachCatalogue(t), keys: []string{"P1"}}
	if _, err := Answer(t.Context(), control, Request{Words: "what is a ferry", Now: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC), Reads: controlReads, Level: "deep"}); err != nil {
		t.Fatal(err)
	}
	if _, asked := control.asked[pickReadGroup]; !asked || controlReads.filled != 1 {
		t.Errorf("the same question, not judged general, asked the group %t and filled %d reads, want the group asked and one read, so this test shows nothing", asked, controlReads.filled)
	}
	without := ferryRun("FERRY-7 is about the winter timetable.")
	ask(t, without, "what is FERRY-7 about")
	if _, asked := without.asked[pickReadGroup]; asked {
		t.Error("an answer with no Reads asked which group of reads to make")
	}
}
