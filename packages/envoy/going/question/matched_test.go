package question

import (
	"strings"
	"testing"
	"time"
)

func TestAQuestionWhoseWordsASearchedTitleHoldsReadsDispatchThoughItSoundsGeneral(t *testing.T) {
	const ferryHit = `{"items":[{"kind":"issue","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress"},"id":"FERRY-7","snippet":"Ferry timetable","href":"/issues/FERRY-7"}],"total":1}`
	for _, c := range []struct {
		name, words, project string
		reads                bool
	}{
		{"every content word in the title", "how does the winter timetable of the ferry work?", "", true},
		{"the title on the page's project", "how does the winter timetable of the ferry work?", "FERRY", true},
		{"two of three words, with a plural", "ferry timetables in spring", "", true},
		{"one shared word", "how do I write a winter poem", "", false},
		{"two of four words", "what makes a winter ferry crossing rough", "", false},
		{"the title of another project than the page's", "how does the winter timetable of the ferry work?", "BOAT", false},
	} {
		run := ferryRun("A timetable lists when each ferry leaves.")
		run.yes = map[string]bool{aspectGeneral: true}
		run.reads[searchFor(c.words)] = ferryHit
		if _, err := Answer(t.Context(), run, Request{Words: c.words, Project: c.project, Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		read := run.step > 0 && len(run.inputs) > 0 && strings.Contains(run.inputs[0], "FERRY-7")
		if read != c.reads {
			t.Errorf("%s: %q read Dispatch %v (%d steps), want %v", c.name, c.words, read, run.step, c.reads)
		}
	}
}
