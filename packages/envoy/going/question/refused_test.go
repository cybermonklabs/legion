package question

import (
	"strings"
	"testing"
)

func TestAReadThatIsRefusedForAnyReasonIsSaidAndTheAnswerGoesOn(t *testing.T) {
	const comments = "/api/v2/issues/FERRY-7/comments?limit=100"
	const label = "Read the comments of FERRY-7"
	for _, c := range []struct {
		reason, unread string
		status         int
		said           string
	}{
		{reason: "unknown", unread: "Dispatch does not serve this read", said: "Dispatch does not serve this read"},
		{reason: "too large", unread: "its answer is too large to read", said: "its answer is too large to read"},
		{reason: "busy", status: 503, said: "Dispatch was too busy to answer it"},
		{reason: "a fault of the server", status: 500, said: "Dispatch could not answer it now"},
		{reason: "no access", status: 403, said: "you may not read it"},
		{reason: "not found", status: 404},
	} {
		run := ferryRun("[FERRY-7](1) is about the winter timetable.")
		run.reads[comments] = `{"code":"REFUSED","secret":"words of the refusal"}`
		if c.status != 0 {
			run.statuses = map[string]int{comments: c.status}
		}
		if c.unread != "" {
			run.refused = map[string]string{comments: c.unread}
		}
		ask(t, run, "what does FERRY-7 say about winter")
		input := factsOf(run)
		if !strings.Contains(input, "Ferry timetable for winter") {
			t.Errorf("%s: the answer did not go on with what else it read:\n%s", c.reason, input)
		}
		said := `This read did not answer: "` + label + `", because ` + c.said + "."
		if c.said != "" && !strings.Contains(input, said) {
			t.Errorf("%s: the writer is not told %q:\n%s", c.reason, said, input)
		}
		if c.said == "" && strings.Contains(input, "This read did not answer") {
			t.Errorf("%s: a read of nothing there is said as one that did not answer:\n%s", c.reason, input)
		}
		if strings.Contains(input, "words of the refusal") || strings.Contains(input, "3 sailings") {
			t.Errorf("%s: the writer is given what the refused read answered:\n%s", c.reason, input)
		}
		if steps := run.named(FrameStep); steps == 0 || !strings.Contains(strings.Join(stepLabels(run), "\n"), label) {
			t.Errorf("%s: the refused read shows no step: %v", c.reason, stepLabels(run))
		}
	}
}

func stepLabels(run *fakeRun) []string {
	var labels []string
	for _, frame := range run.frames {
		if frame.name == FrameStep {
			labels = append(labels, frame.data)
		}
	}
	return labels
}
