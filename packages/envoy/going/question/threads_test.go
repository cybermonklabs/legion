package question

import (
	"fmt"
	"strings"
	"testing"
)

func manyComments(from, count int) string {
	var b strings.Builder
	for n := range count {
		if n > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"id":"c%d","author":{"kind":"user","id":"ana@example.com"},"body":"comment %d of the thread","created_at":"2026-11-02T09:00:00Z"}`, from+n, from+n)
	}
	return b.String()
}

func longThreadRun(written ...string) *fakeRun {
	run := ferryRun(written...)
	run.reads["/api/v2/issues/FERRY-7/comments?limit=100"] = fmt.Sprintf(`{"items":[%s],"total":243}`, manyComments(1, 100))
	run.reads["/api/v2/issues/FERRY-7/comments?limit=100&offset=143"] = fmt.Sprintf(`{"items":[%s],"total":243}`, manyComments(144, 100))
	return run
}

func TestALongThreadIsReadFromItsNewestEndAndSaysWhatIsLeftOut(t *testing.T) {
	run := longThreadRun("The thread of [FERRY-7](1) goes on.")
	run.yes = map[string]bool{aspectDiscussion: true}
	outcome := ask(t, run, "what does the thread on FERRY-7 say now")
	facts := factsOf(run)
	if !strings.Contains(facts, "FERRY-7 has 243 comments") || !strings.Contains(facts, "the newest 100") || !strings.Contains(facts, "143 older ones are not below") {
		t.Errorf("the facts do not say what was read and what was left out:\n%s", facts)
	}
	if !strings.Contains(facts, "comment 243 of the thread") {
		t.Errorf("the newest comment is not among the items given to the writer:\n%s", facts)
	}
	if strings.Contains(facts, "comment 1 of the thread\n") || strings.Contains(facts, "comment 100 of the thread") {
		t.Errorf("the oldest comments are among the items, so the thread was read from its old end:\n%s", facts)
	}
	_ = outcome
}

func TestAThreadWholeInOnePageIsReadOnce(t *testing.T) {
	run := ferryRun("[FERRY-7](1) holds one comment.")
	run.yes = map[string]bool{aspectDiscussion: true}
	ask(t, run, "what does the thread on FERRY-7 say")
	facts := factsOf(run)
	if strings.Contains(facts, "are not below") {
		t.Errorf("a thread of one page says rows were left out:\n%s", facts)
	}
	for _, frame := range run.frames {
		if frame.name == FrameStep && strings.Contains(frame.data, "the newest of them") {
			t.Errorf("a thread of one page was read twice: %s", frame.data)
		}
	}
}
