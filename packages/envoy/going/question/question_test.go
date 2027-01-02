package question

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type shownFrame struct {
	name string
	data string
}

type fakeRun struct {
	judged     []int
	reads      map[string]string
	cut        map[string]bool
	statuses   map[string]int
	yes        map[string]bool
	written    []string
	pieces     int
	frames     []shownFrame
	inputs     []string
	step       int
	drawn      []going.RunBlock
	nouls      map[string]float64
	picks      map[string]string
	unanswered map[string]bool
	denied     string
	sure       float64
	asked      map[string]agentloop.Question
	faults     []error
	steps      map[int]string
	outside    map[string]string
	unread     map[string]error
	went       []OutsideRead
	systems    []string
	records    []string
	states     []string
	refused    map[string]string
	stated     []string
	statedSure float64
	inTurn     map[string][]string
	lists      []func(path string) (string, bool)
	eachReads  [][]string

	holding     bool
	held        []shownFrame
	dropped     int
	readFirst   chan struct{}
	readOnce    sync.Once
	judgedAlone bool

	limit   int
	calls   int
	decided [][]string
}

var errCallBudget = errors.New("the run has spent its model calls")

func (r *fakeRun) CallsLeft() (int, bool) {
	if r.limit == 0 {
		return 0, false
	}
	return max(r.limit-r.calls, 0), true
}

func (r *fakeRun) call() error {
	r.calls++
	if r.limit > 0 && r.calls > r.limit {
		return errCallBudget
	}
	return nil
}

func (r *fakeRun) Get(_ context.Context, label, path string) (Read, error) {
	if r.readFirst != nil {
		r.readOnce.Do(func() { close(r.readFirst) })
	}
	body, found := r.reads[path]
	if answers := r.inTurn[path]; len(answers) != 0 {
		body, found = answers[0], true
		r.inTurn[path] = answers[1:]
	}
	for _, list := range r.lists {
		if found {
			break
		}
		body, found = list(path)
	}
	status := cmp.Or(r.statuses[path], 200)
	if !found {
		body, status = `{"code":"NOT_FOUND"}`, 404
	}
	if r.holding {
		r.held = append(r.held, shownFrame{label, path})
		return Read{Status: status, Body: []byte(body), Cut: r.cut[path]}, nil
	}
	r.save(label, path)
	if why, held := r.refused[path]; held {
		return Read{Step: r.step, Unread: why}, nil
	}
	return Read{Step: r.step, Status: status, Body: []byte(body), Cut: r.cut[path]}, nil
}

func (r *fakeRun) GetEach(ctx context.Context, labels, paths []string) ([]Read, error) {
	r.eachReads = append(r.eachReads, paths)
	reads := make([]Read, len(paths))
	for at, path := range paths {
		read, err := r.Get(ctx, labels[at], path)
		if err != nil {
			return nil, err
		}
		reads[at] = read
	}
	return reads, nil
}

func (r *fakeRun) save(label, path string) {
	r.step++
	r.frames = append(r.frames, shownFrame{FrameStep, label})
	if r.steps == nil {
		r.steps = map[int]string{}
	}
	r.steps[r.step] = path
}

func (r *fakeRun) Hold() { r.holding = true }

func (r *fakeRun) Release(_ context.Context, keep bool) error {
	held := r.held
	r.holding, r.held = false, nil
	for _, read := range held {
		if !keep {
			r.dropped++
			continue
		}
		r.save(read.name, read.data)
	}
	return nil
}

func (r *fakeRun) denies(state json.RawMessage) bool {
	var held claimState
	_ = json.Unmarshal(state, &held)
	return slices.ContainsFunc(held.Claims, func(c claim) bool {
		return len(c.Held) == 0 || r.denied != "" && strings.Contains(c.Says, r.denied)
	})
}

func (r *fakeRun) Decide(_ context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	if err := r.call(); err != nil {
		return nil, err
	}
	r.decided = append(r.decided, slices.Sorted(maps.Keys(questions)))
	answers := map[string]agentloop.Decision{}
	if r.asked == nil {
		r.asked = map[string]agentloop.Question{}
	}
	maps.Copy(r.asked, questions)
	r.states = append(r.states, string(state))
	if _, looks := questions[aspectRecords]; looks && r.readFirst != nil {
		select {
		case <-r.readFirst:
		case <-time.After(time.Second):
			r.judgedAlone = true
		}
	}
	if slices.ContainsFunc(slices.Collect(maps.Keys(questions)), func(id string) bool { return id == claimAsk || strings.HasPrefix(id, claimAsk+":") }) {
		var held claimState
		_ = json.Unmarshal(state, &held)
		r.judged = append(r.judged, len(held.Claims))
	}
	for id, question := range questions {
		if r.unanswered[id] {
			continue
		}
		answer := agentloop.Decision{Type: question.Type}
		if question.Type == "noul" && r.yes[id] {
			answer.Noul = 1
		}
		if at, judged := strings.CutPrefix(id, sentenceAsk); judged {
			var held sentenceState
			_ = json.Unmarshal(state, &held)
			index, _ := strconv.Atoi(at)
			if index < len(held.Sentences) && !slices.ContainsFunc(r.records, func(word string) bool { return strings.Contains(held.Sentences[index], word) }) {
				answer.Noul = 1
			}
		}
		if id == claimAsk {
			answer.Choice, answer.Confidence = "same", 1
			if r.denies(state) {
				answer.Choice = claimOther
			}
			if picked := r.picks[id]; picked != "" {
				answer.Choice, answer.Confidence = picked, r.sure
			}
			answers[id] = answer
			continue
		}
		if at, judged := strings.CutPrefix(id, claimAsk+":"); judged {
			var held claimState
			_ = json.Unmarshal(state, &held)
			index, _ := strconv.Atoi(at)
			answer.Choice, answer.Confidence = "same", 1
			if index < len(held.Claims) && (len(held.Claims[index].Held) == 0 || r.denied != "" && strings.Contains(held.Claims[index].Says, r.denied)) {
				answer.Choice = claimOther
			}
			answers[id] = answer
			continue
		}
		if at, judged := strings.CutPrefix(id, plantedSaysAsk); judged {
			var held claimState
			_ = json.Unmarshal(state, &held)
			index, _ := strconv.Atoi(at)
			answer.Choice, answer.Confidence = "reports", 1
			if index < len(held.Sentences) && slices.ContainsFunc(r.stated, func(words string) bool { return strings.Contains(held.Sentences[index], words) }) {
				answer.Choice, answer.Confidence = plantedStates, cmp.Or(r.statedSure, 1)
			}
			answers[id] = answer
			continue
		}
		if noul, held := r.nouls[id]; held && question.Type == "noul" {
			answer.Noul = noul
		}
		if question.Type == "choice" {
			var options map[string]string
			_ = json.Unmarshal(question.Criteria, &options)
			if _, offered := options[r.picks[id]]; offered {
				answer.Choice = r.picks[id]
			}
			if strings.HasPrefix(id, meantPrefix) && answer.Choice == "" {
				answer.Choice = meantUnsaid
			}
			for _, usual := range []string{"none", "all", "any"} {
				if _, offered := options[usual]; offered && answer.Choice == "" {
					answer.Choice = usual
				}
			}
			for option := range options {
				if answer.Choice == "" {
					answer.Choice = option
				}
			}
		}
		answers[id] = answer
	}
	return answers, nil
}

func (r *fakeRun) Write(_ context.Context, system, input string, onText func(string) error) (string, error) {
	if err := r.call(); err != nil {
		return "", err
	}
	r.systems = append(r.systems, system)
	r.inputs = append(r.inputs, input)
	written := r.written[min(len(r.inputs), len(r.written))-1]
	size := max(1, r.pieces)
	for at := 0; at < len(written); at += size {
		if err := onText(written[at:min(at+size, len(written))]); err != nil {
			return "", err
		}
	}
	if len(r.inputs) <= len(r.faults) && r.faults[len(r.inputs)-1] != nil {
		return "", r.faults[len(r.inputs)-1]
	}
	return written, nil
}

func (r *fakeRun) Draw(_ context.Context, block going.RunBlock) (going.BlockData, error) {
	r.drawn = append(r.drawn, block)
	return going.BlockData{}, BlockRefusal{Reason: "no block in this test"}
}

func (r *fakeRun) Show(_ context.Context, frame string, data any) error {
	encoded, err := json.Marshal(data)
	r.frames = append(r.frames, shownFrame{frame, string(encoded)})
	return err
}

func (r *fakeRun) streamed() string {
	var text strings.Builder
	for _, frame := range r.frames {
		switch frame.name {
		case FrameReplace:
			text.Reset()
		case FrameText:
			var piece TextData
			_ = json.Unmarshal([]byte(frame.data), &piece)
			text.WriteString(piece.Text)
		}
	}
	return text.String()
}

func (r *fakeRun) named(name string) int {
	count := 0
	for _, frame := range r.frames {
		if frame.name == name {
			count++
		}
	}
	return count
}

const ferryIssue = `{"key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress","priority":1,"labels":[],"blocked_by":[],"created_at":"2026-11-01T09:00:00Z"}`

func ferryRun(written ...string) *fakeRun {
	return &fakeRun{
		reads: map[string]string{
			"/api/v2/issues/FERRY-7":                          ferryIssue,
			"/api/v2/issues/FERRY-7/comments?limit=100":       `{"items":[{"id":"c1","author":{"kind":"user","id":"ana@example.com"},"body":"The winter timetable starts with 3 sailings a day.","created_at":"2026-11-02T09:00:00Z"}],"total":1}`,
			"/api/v2/projects?limit=200&offset=0":             `{"items":[{"key":"FERRY","name":"Ferry"}],"total":1}`,
			"/api/v2/issues?limit=250&parent=FERRY-7":         `{"items":[],"total":0}`,
			"/api/v2/issues?limit=200&offset=0&project=FERRY": `{"items":[` + ferryIssue + `],"total":1}`,
		},
		written: written,
	}
}

func ask(t *testing.T, run *fakeRun, words string) Outcome {
	t.Helper()
	outcome, err := Answer(t.Context(), run, Request{Words: words, Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}

func TestAnAnswerLinksTheItemsItReadByTheirAddress(t *testing.T) {
	run := ferryRun("[FERRY-7](1) has a winter timetable of 3 sailings a day, per [a comment](2). See also [the wiki](https://example.com/wiki) and ![a picture](1).")
	run.pieces = 3
	outcome := ask(t, run, "what does FERRY-7 say about winter")
	want := "[FERRY-7](dispatch://FERRY-7) has a winter timetable of 3 sailings a day, per [a comment](dispatch://FERRY-7/comment/c1). See also the wiki and a picture."
	if outcome.Answer != want {
		t.Fatalf("the answer is\n%s\nwant\n%s", outcome.Answer, want)
	}
	if got := run.streamed(); got != want {
		t.Fatalf("the streamed text is\n%s\nwant\n%s", got, want)
	}
	if replaced := run.named(FrameReplace); replaced != 0 {
		t.Fatalf("the stream took back its text %d times, want each piece shown once", replaced)
	}
	for _, frame := range run.frames {
		if frame.name == FrameText && strings.Contains(frame.data, "](1)") {
			t.Fatalf("a text frame shows a link the server had not resolved: %s", frame.data)
		}
	}
	if len(outcome.Items) != 2 || outcome.Items[0].Href != "dispatch://FERRY-7" || outcome.Items[1].Href != "dispatch://FERRY-7/comment/c1" {
		t.Fatalf("the reply's items are %+v, want the issue and the comment it links", outcome.Items)
	}
	if run.named(FrameStep) == 0 || run.named(FrameReply) != 1 {
		t.Fatalf("the run showed %d steps and %d replies, want its reads and one reply", run.named(FrameStep), run.named(FrameReply))
	}
}

func TestANumberNoItemHoldsIsRefusedAndTheAnswerWrittenAgain(t *testing.T) {
	run := ferryRun("[FERRY-7](1) has 5 sailings a day.", "[FERRY-7](1) has 3 sailings a day.")
	outcome := ask(t, run, "how many sailings does FERRY-7 plan")
	if outcome.Answer != "[FERRY-7](dispatch://FERRY-7) has 3 sailings a day." {
		t.Fatalf("the answer is %q, want the second, whose number a comment holds", outcome.Answer)
	}
	if len(run.inputs) != 2 || !strings.Contains(run.inputs[1], "the number 5") {
		t.Fatalf("the model was asked %d times; the second input does not name the refused number", len(run.inputs))
	}
	if taken := run.takenBack(); len(taken) > 0 || run.streamed() != outcome.Answer {
		t.Fatalf("the stream took back %q and shows %q, want the answer and no word of the refused draft", taken, run.streamed())
	}
}

func TestANoAnswerThatNoItemBearsOnIsOneSentence(t *testing.T) {
	const written = NoAnswer + ": nothing in it mentions a ferry cafe."
	run := ferryRun(written)
	run.reads["/api/v2/search-results?limit=10&q=who+runs+the+ferry+cafe"] = `{"items":[{"kind":"issue","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress"},"id":"FERRY-7","snippet":"Ferry timetable","href":"/issues/FERRY-7"}]}`
	outcome := ask(t, run, "who runs the ferry cafe")
	if outcome.Answer != written || len(run.inputs) != 1 {
		t.Fatalf("the answer is %q after %d drafts, want the one sentence kept from the first draft", outcome.Answer, len(run.inputs))
	}
}

func TestAQuestionAboutAnIssueReadsWhatItsWordsAsk(t *testing.T) {
	run := ferryRun("[FERRY-7](1).")
	run.yes = map[string]bool{aspectDiscussion: true}
	ask(t, run, "summarise the thread on FERRY-7")
	var labels []string
	for _, frame := range run.frames {
		if frame.name == FrameStep {
			labels = append(labels, frame.data)
		}
	}
	for _, want := range []string{"Read FERRY-7", "Read the comments of FERRY-7", "Read the asks of FERRY-7", "Read the messages of FERRY-7"} {
		if !strings.Contains(strings.Join(labels, "|"), want) {
			t.Errorf("the steps are %v, want %q among them", labels, want)
		}
	}
	if !strings.Contains(run.inputs[0], "3 sailings a day") {
		t.Errorf("the model was not given the comment the thread holds:\n%s", run.inputs[0])
	}
	if strings.Contains(strings.Join(labels, "|"), "history") {
		t.Errorf("a question about a thread read the issue's history: %v", labels)
	}
}

func TestATimeIsWrittenAsAPersonWritesItWithTheYearOnlyWhenItIsAnotherYear(t *testing.T) {
	for _, row := range []struct {
		now  time.Time
		want string
	}{
		{time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC), "by ana@example.com at 2 November, 09:00 UTC:"},
		{time.Date(2027, 1, 4, 12, 0, 0, 0, time.UTC), "by ana@example.com at 2 November 2026, 09:00 UTC:"},
	} {
		run := ferryRun("[FERRY-7](1).")
		run.yes = map[string]bool{aspectDiscussion: true}
		if _, err := Answer(t.Context(), run, Request{Words: "summarise the thread on FERRY-7", Now: row.now}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(run.inputs[0], row.want) || strings.Contains(run.inputs[0], "2026-11-02T09:00:00Z") {
			t.Errorf("on %s the model was not given the comment's time as %q:\n%s", row.now.Format(time.DateOnly), row.want, run.inputs[0])
		}
	}
}

func TestAClockTimeTheDraftGivesWithNoZoneTakesTheZoneEverySourceGivesIt(t *testing.T) {
	run := ferryRun(`At 11:30 p95 was 380 ms on [FERRY-7](1), and bo@example.com rolled it back at 10:05. The comment reads "380 ms at 11:30", and [380 ms at 11:30](1).`)
	run.reads["/api/v2/issues/FERRY-7/comments?limit=100"] = `{"items":[{"id":"c1","author":{"kind":"user","id":"bo@example.com"},` +
		`"body":"p95 is 380 ms at 11:30Z. I rolled it back at 10:05.","created_at":"2026-11-18T11:30:00Z"}],"total":1}`
	run.yes = map[string]bool{aspectDiscussion: true}
	outcome, err := Answer(t.Context(), run, Request{Words: "where is FERRY-7", Issue: "FERRY-7", Path: "/issues/FERRY-7", Now: noon})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"At 11:30 UTC p95 was 380 ms", "rolled it back at 10:05.", `"380 ms at 11:30"`, "[380 ms at 11:30]("} {
		if !strings.Contains(outcome.Answer, want) {
			t.Errorf("the answer does not hold %q:\n%s", want, outcome.Answer)
		}
	}
}

func TestAClockTimeTakesAZoneOnlyWhereEverySourceGivesItTheSameZone(t *testing.T) {
	sources := []string{"p95 is 380 ms at 11:30Z.", "created 18 November, 11:30 UTC", `{"time":"2026-11-18T11:30:00Z"}`, "I rolled it back at 10:05.", "Rollback done at 10:05Z.",
		"deploy at 09:15 UTC", "deploy at 09:15+01:00", "window opens 22:00 CET"}
	for written, want := range map[string]string{
		"p95 was 380 ms at 11:30.":           "p95 was 380 ms at 11:30 UTC.",
		"p95 was 380 ms at 11:30 UTC.":       "p95 was 380 ms at 11:30 UTC.",
		"p95 was 380 ms at 11:30Z.":          "p95 was 380 ms at 11:30Z.",
		"nothing happened at 12:45.":         "nothing happened at 12:45.",
		"it was rolled back at 10:05.":       "it was rolled back at 10:05.",
		"the deploy was at 09:15.":           "the deploy was at 09:15.",
		"the window opens at 22:00.":         "the window opens at 22:00.",
		"it wrote “at 11:30” and \"11:30\".": "it wrote “at 11:30” and \"11:30\".",
		"see [the 11:30 reading](3).":        "see [the 11:30 reading](3).",
		"at 11:30 am it was 380 ms.":         "at 11:30 am it was 380 ms.",
		"from 11:30-12:00 it held.":          "from 11:30-12:00 it held.",
	} {
		if got := zoneTimes(written, sources); got != want {
			t.Errorf("%q is written as %q, want %q", written, got, want)
		}
	}
}

func TestATimeTheAnswerTakesFromItsSourcesCarriesItsInstantAndSaysHowLongAgoUnlessTheWordsAskWhen(t *testing.T) {
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	sources := []string{"30 December, 08:30 UTC status changed by chen", "created 2 March 2025, 10:05 UTC"}
	for _, tc := range []struct {
		written, want string
		exact         bool
	}{
		{"It moved on 30 December, 08:30 UTC.", "It moved [30 December, 08:30 UTC](dispatch-time:2026-12-30T08:30:00Z?ago).", false},
		{"It moved (30 December, 08:30 UTC).", "It moved ([30 December, 08:30 UTC](dispatch-time:2026-12-30T08:30:00Z?ago)).", false},
		{"On 30 December, 08:30 UTC, chen moved it.", "On [30 December, 08:30 UTC](dispatch-time:2026-12-30T08:30:00Z), chen moved it.", false},
		{"It waited until 30 December, 08:30 UTC.", "It waited until [30 December, 08:30 UTC](dispatch-time:2026-12-30T08:30:00Z).", false},
		{"It moved on **30 December, 08:30 UTC**.", "It moved **[30 December, 08:30 UTC](dispatch-time:2026-12-30T08:30:00Z?ago)**.", false},
		{"It waited until **30 December, 08:30 UTC**.", "It waited until **[30 December, 08:30 UTC](dispatch-time:2026-12-30T08:30:00Z)**.", false},
		{"It moved on 30 December, 08:30 UTC and on 30 December, 08:30 UTC.", "It moved [30 December, 08:30 UTC](dispatch-time:2026-12-30T08:30:00Z?ago) and " +
			"[30 December, 08:30 UTC](dispatch-time:2026-12-30T08:30:00Z?ago).", false},
		{"It moved on 30 December, 08:30 UTC.", "It moved on [30 December, 08:30 UTC](dispatch-time:2026-12-30T08:30:00Z).", true},
		{"It was made on 2 March 2025, 10:05 UTC.", "It was made [2 March 2025, 10:05 UTC](dispatch-time:2025-03-02T10:05:00Z?ago).", false},
		{"It closed on 29 December, 07:00 UTC.", "It closed on 29 December, 07:00 UTC.", false},
		{"See [30 December, 08:30 UTC](dispatch://DEMO-7).", "See [30 December, 08:30 UTC](dispatch://DEMO-7).", false},
		{"It wrote \"30 December, 08:30 UTC\".", "It wrote \"30 December, 08:30 UTC\".", false},
	} {
		if got := timeLinks(tc.written, sources, now, tc.exact); got != tc.want {
			t.Errorf("%q (exact %t) is written as %q, want %q", tc.written, tc.exact, got, tc.want)
		}
	}
}

func (r *fakeRun) takenBack() []string {
	var shown strings.Builder
	var taken []string
	for _, frame := range r.frames {
		switch frame.name {
		case FrameReplace:
			if shown.Len() > 0 {
				taken = append(taken, shown.String())
			}
			shown.Reset()
		case FrameText:
			var piece TextData
			_ = json.Unmarshal([]byte(frame.data), &piece)
			shown.WriteString(piece.Text)
		}
	}
	return taken
}

func TestAnAnswerShowsATimeAsTheLinkItEndsAsAndTakesNoWordBack(t *testing.T) {
	const written = "The timetable changed on 2 November, 09:00 UTC. It has 3 sailings a day, says [a comment](2)."
	want := "The timetable changed [2 November, 09:00 UTC](dispatch-time:2026-11-02T09:00:00Z?ago). It has 3 sailings a day, says [a comment](dispatch://FERRY-7/comment/c1)."
	run := ferryRun(written)
	run.pieces = 7
	outcome := ask(t, run, "what changed in the FERRY-7 timetable on 2 November, 09:00 UTC")
	if outcome.Answer != want {
		t.Fatalf("the answer is\n%s\nwant\n%s", outcome.Answer, want)
	}
	if taken := run.takenBack(); len(taken) > 0 || run.streamed() != want {
		t.Fatalf("the stream took back %q and shows %q, want each word shown once as the answer ends", taken, run.streamed())
	}
}

func TestAnAnswerThatLeavesOutWhoHoldsTheIssueAddsAParagraphAndTakesNoWordBack(t *testing.T) {
	run := ferryRun("[FERRY-7](1) is in progress. It follows the winter timetable.", "Ana holds it: it is with ana@example.com.")
	run.reads["/api/v2/issues/FERRY-7"] = strings.Replace(ferryIssue, `"status":"in_progress"`, `"status":"in_progress","assignee":"ana@example.com"`, 1)
	run.pieces = 5
	outcome := ask(t, run, "what is the state of FERRY-7")
	want := "[FERRY-7](dispatch://FERRY-7) is in progress. It follows the winter timetable.\n\nAna holds it: it is with ana@example.com."
	if outcome.Answer != want {
		t.Fatalf("the answer is\n%s\nwant\n%s", outcome.Answer, want)
	}
	if taken := run.takenBack(); len(taken) > 0 || run.streamed() != want {
		t.Fatalf("the stream took back %q and shows %q, want the answer and then its added paragraph", taken, run.streamed())
	}
	if len(run.inputs) != 2 || !strings.Contains(run.inputs[1], "which the person already reads, is:\n\n[FERRY-7](1) is in progress. It follows the winter timetable.") ||
		!strings.Contains(run.inputs[1], "It leaves out that FERRY-7 is with ana@example.com.") {
		t.Fatalf("the writer was asked %d times; the last input does not give the shown answer and what it leaves out:\n%s", len(run.inputs), run.inputs[len(run.inputs)-1])
	}
}

func TestATitleWrittenBesideTheChipThatShowsItIsLeftOut(t *testing.T) {
	titles := map[string]string{"dispatch://DEMO-7": "Board: drag to reorder columns"}
	for written, want := range map[string]string{
		"[DEMO-7](dispatch://DEMO-7) (Board: drag to reorder columns) is in review.":    "[DEMO-7](dispatch://DEMO-7) is in review.",
		"[DEMO-7](dispatch://DEMO-7): board: drag to reorder columns, in review.":       "[DEMO-7](dispatch://DEMO-7), in review.",
		"[DEMO-7](dispatch://DEMO-7) \u201cBoard: drag to reorder columns\u201d waits.": "[DEMO-7](dispatch://DEMO-7) waits.",
		"[DEMO-7](dispatch://DEMO-7) (the board work) is in review.":                    "[DEMO-7](dispatch://DEMO-7) (the board work) is in review.",
		"[DEMO-8](dispatch://DEMO-8) (Board: drag to reorder columns) is in review.":    "[DEMO-8](dispatch://DEMO-8) (Board: drag to reorder columns) is in review.",
		"Board: drag to reorder columns ([DEMO-7](dispatch://DEMO-7)) is in review.":    "[DEMO-7](dispatch://DEMO-7) is in review.",
		"The new board: drag to reorder columns ([DEMO-7](dispatch://DEMO-7)) waits.":   "The new [DEMO-7](dispatch://DEMO-7) waits.",
		"Reboard: drag to reorder columns ([DEMO-7](dispatch://DEMO-7)) waits.":         "Reboard: drag to reorder columns ([DEMO-7](dispatch://DEMO-7)) waits.",
	} {
		if got := untitled(written, titles); got != want {
			t.Errorf("%q is written as %q, want %q", written, got, want)
		}
	}
}

func TestAWeekInABlocksRowsIsGivenAsTheDayAPersonWrites(t *testing.T) {
	rows := []map[string]any{{"week": "2026-09-28", "issues": 2}}
	if got, want := rowsText(rows, time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)), "issues 2, week 28 September"; got != want {
		t.Fatalf("the rows read %q, want %q", got, want)
	}
}

func TestASessionsTitleIsOneNameLinkedWholeToItsPage(t *testing.T) {
	session := "The [Planner of FERRY-7](/agents/s-1/live) is live."
	for written, want := range map[string]string{
		"The Planner of [FERRY-7](1) is live.":                    session,
		"The Planner of FERRY-7 is live.":                         session,
		"The [Planner of FERRY-7](9) is live.":                    session,
		"See [what the Planner of FERRY-7 wrote](1), it is live.": "See [what the Planner of FERRY-7 wrote](dispatch://FERRY-7), it is live.",
	} {
		run := ferryRun(written)
		run.pieces = len("The Planner of FE")
		run.yes = map[string]bool{aspectWork: true}
		run.reads["/api/v2/agents?limit=200&sort=session_id"] = `{"items":[{"session_id":"s-1","title":"Planner of FERRY-7","state":"live","last_seen":1763467140000}],"total":1}`
		outcome := ask(t, run, "what is the planner doing on FERRY-7")
		if outcome.Answer != want {
			t.Errorf("%q is answered as %q, want %q", written, outcome.Answer, want)
		}
		if run.streamed() != want || run.named(FrameReplace) != 0 {
			t.Errorf("%q streams as %q with %d replace frames, want %q with none", written, run.streamed(), run.named(FrameReplace), want)
		}
		if last := outcome.Items[len(outcome.Items)-1]; want == session && (last.Kind != "session" || last.ID != "s-1") {
			t.Errorf("the reply's items are %+v, want the session among them", outcome.Items)
		}
	}
}

func wanting(line string, probability float64, change func(*Asked)) *Asked {
	written := map[string]float64{writtenAsks: 0.9, writtenTitle: 0.04, writtenReport: 0.03, writtenFact: 0.02, writtenName: 0.01}
	read := &Asked{Wants: map[string]float64{LineAsk: 0, LineDo: 0, LineFile: 0, LineSearch: 0}, Written: written, Acts: 0.1, Finds: 0.05, More: 0.1, Many: 0.05}
	read.Wants[line] = probability
	for other := range read.Wants {
		if other != line {
			read.Wants[other] = (1 - probability) / 3
		}
	}
	if change != nil {
		change(read)
	}
	return read
}

func TestTheFirstLineIsTheLineTheWordsWantWithinTheBoundsOfFile(t *testing.T) {
	create, change := &Writes{Create: true}, &Writes{Change: true}
	for name, row := range map[string]struct {
		reading Reading
		line    string
		decided bool
	}{
		"one new issue alone":  {Reading{Writes: create, Asked: wanting(LineFile, 0.9, nil)}, LineFile, true},
		"file at its bound":    {Reading{Writes: create, Asked: wanting(LineFile, 0.5, nil)}, LineFile, true},
		"file under its bound": {Reading{Writes: create, Asked: wanting(LineFile, 0.45, nil)}, LineDo, true},
		"file and a request or title at its bound": {Reading{Writes: create, Asked: wanting(LineFile, 0.9, func(a *Asked) {
			a.Written[writtenAsks], a.Written[writtenTitle], a.Written[writtenReport] = 0.3, 0.1, 0.4
		})}, LineDo, true},
		"file and a request or title over its bound": {Reading{Writes: create, Asked: wanting(LineFile, 0.9, func(a *Asked) {
			a.Written[writtenAsks], a.Written[writtenTitle], a.Written[writtenReport] = 0.32, 0.1, 0.4
		})}, LineFile, true},
		"file and a doubt of more":                    {Reading{Writes: create, Asked: wanting(LineFile, 0.9, func(a *Asked) { a.More = 0.5 })}, LineDo, true},
		"file and a change in the writes":             {Reading{Writes: change, Asked: wanting(LineFile, 0.9, nil)}, LineDo, true},
		"file and words to find":                      {Reading{Writes: create, Asked: wanting(LineFile, 0.9, func(a *Asked) { a.Finds = 0.5 })}, LineSearch, true},
		"file and words that are a name":              {Reading{Writes: create, Asked: wanting(LineFile, 0.9, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenName] = 0.2, 0.71 })}, LineSearch, true},
		"file and words that are a report":            {Reading{Writes: create, Asked: wanting(LineFile, 0.9, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenReport] = 0.02, 0.89 })}, LineSearch, true},
		"file and a report that changes an item":      {Reading{Writes: change, Asked: wanting(LineFile, 0.9, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenReport] = 0.02, 0.89 })}, LineDo, true},
		"file and words neither a request nor title":  {Reading{Writes: create, Asked: wanting(LineFile, 0.9, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenFact] = 0.3, 0.6 })}, LineDo, true},
		"a title that wants do":                       {Reading{Writes: &Writes{}, Asked: wanting(LineDo, 0.8, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenTitle] = 0.4, 0.51 })}, LineFile, true},
		"a title of several issues":                   {Reading{Writes: &Writes{}, Asked: wanting(LineDo, 0.8, func(a *Asked) { a.Written[writtenTitle], a.Many = 0.9, 0.5 })}, LineDo, true},
		"a title that changes an item":                {Reading{Writes: change, Asked: wanting(LineDo, 0.8, func(a *Asked) { a.Written[writtenTitle] = 0.9 })}, LineDo, true},
		"a title of words to find":                    {Reading{Writes: create, Asked: wanting(LineFile, 0.6, func(a *Asked) { a.Written[writtenTitle], a.Finds = 0.9, 0.9 })}, LineSearch, true},
		"a title at its bound":                        {Reading{Writes: &Writes{}, Asked: wanting(LineAsk, 0.8, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenTitle] = 0.5, 0.5 })}, LineAsk, true},
		"a name that wants do":                        {Reading{Writes: &Writes{}, Asked: wanting(LineDo, 0.7, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenName] = 0.1, 0.8 })}, LineSearch, true},
		"a name that wants do and a new issue":        {Reading{Writes: create, Asked: wanting(LineDo, 0.7, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenName] = 0.1, 0.8 })}, LineDo, true},
		"file as likely as do":                        {Reading{Writes: create, Asked: wanting(LineFile, 0.45, func(a *Asked) { a.Wants[LineDo] = 0.45 })}, LineDo, true},
		"do":                                          {Reading{Writes: &Writes{}, Asked: wanting(LineDo, 0.7, nil)}, LineDo, true},
		"an answer":                                   {Reading{Writes: change, Asked: wanting(LineAsk, 0.7, nil)}, LineAsk, true},
		"an answer to words that are an instruction":  {Reading{Writes: &Writes{}, Asked: wanting(LineAsk, 0.7, func(a *Asked) { a.Acts, a.Wants[LineDo] = 0.65, 0.25 })}, LineDo, true},
		"an answer to an instruction do does not fit": {Reading{Writes: &Writes{}, Asked: wanting(LineAsk, 0.7, func(a *Asked) { a.Acts, a.Wants[LineDo] = 0.9, 0.2 })}, LineAsk, true},
		"an answer to words that may instruct":        {Reading{Writes: &Writes{}, Asked: wanting(LineAsk, 0.7, func(a *Asked) { a.Acts, a.Wants[LineDo] = 0.6, 0.25 })}, LineAsk, true},
		"a thing to find":                             {Reading{Writes: create, Asked: wanting(LineSearch, 0.7, nil)}, LineSearch, true},
		"words that find":                             {Reading{Finds: true}, LineSearch, true},
		"no writes":                                   {Reading{Asked: wanting(LineFile, 0.9, nil)}, LineAsk, false},
		"nothing asked":                               {Reading{Writes: create}, LineAsk, false},
	} {
		if line, decided := FirstLine(row.reading); line != row.line || decided != row.decided {
			t.Errorf("%s gives %s (decided %v), want %s (decided %v)", name, line, decided, row.line, row.decided)
		}
	}
}

func TestFileIsTheSecondLineForWordsThatMayBeANewIssueButAreNotFiled(t *testing.T) {
	create, change := &Writes{Create: true}, &Writes{Change: true}
	for name, row := range map[string]struct {
		reading Reading
		second  bool
	}{
		"a report of a fault":               {Reading{Writes: create, Asked: wanting(LineFile, 0.9, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenReport] = 0.02, 0.89 })}, true},
		"a title read as a request":         {Reading{Writes: &Writes{}, Asked: wanting(LineDo, 0.8, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenTitle] = 0.8, 0.13 })}, true},
		"a title and a report at most 0.15": {Reading{Writes: &Writes{}, Asked: wanting(LineDo, 0.8, func(a *Asked) { a.Written[writtenAsks], a.Written[writtenTitle] = 0.8, 0.1 })}, false},
		"words that want file and are done": {Reading{Writes: create, Asked: wanting(LineFile, 0.45, nil)}, true},
		"words that are filed":              {Reading{Writes: create, Asked: wanting(LineFile, 0.9, nil)}, false},
		"a title that changes an item":      {Reading{Writes: change, Asked: wanting(LineDo, 0.8, func(a *Asked) { a.Written[writtenTitle] = 0.9 })}, false},
		"a title of words to find":          {Reading{Writes: create, Asked: wanting(LineSearch, 0.6, func(a *Asked) { a.Written[writtenTitle], a.Finds = 0.9, 0.9 })}, false},
		"a change":                          {Reading{Writes: &Writes{}, Asked: wanting(LineDo, 0.8, nil)}, false},
		"words that find":                   {Reading{Finds: true}, false},
		"nothing asked":                     {Reading{Writes: create}, false},
	} {
		if second := FileSecond(row.reading); second != row.second {
			t.Errorf("%s gives File second %v, want %v", name, second, row.second)
		}
	}
}

func TestOnePhraseInQuotationMarksIsWordsToFind(t *testing.T) {
	for words, quoted := range map[string]bool{
		`"connection reset by peer"`:                                     true,
		`issue titled "remove legacy auth middleware"`:                   true,
		`“Delete stale preview environments”`:                            true,
		`"archive stale sandbox issues automatically" ticket`:            true,
		`the issue called "Add retry to webhook delivery"`:               false,
		`rename DEMO-26 to "Board: remember the last filter"`:            false,
		`Split DEMO-6 into two issues: “Keyboard: move”, “Keyboard: go”`: false,
		`close DEMO-4`: false,
	} {
		if Quoted(words) != quoted {
			t.Errorf("Quoted(%s) = %v, want %v", words, !quoted, quoted)
		}
	}
}

func TestADayTheWordsNameIsASpanTheListingCanPick(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	a := newAnswer(nil, Request{Words: "issues closed per week in OPS from 26 October to 22 November 2025, and since 2026-11-02", Now: now})
	spans := a.spans()
	from, held := spans["from_2025-10-26_to_2025-11-22"]
	if !held || !from.since.Equal(time.Date(2025, 10, 26, 0, 0, 0, 0, time.UTC)) || !from.before.Equal(time.Date(2025, 11, 23, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("the span from 26 October to 22 November 2025 is %+v (held %v)", from, held)
	}
	if from.title != "from 26 October 2025 to 22 November 2025" {
		t.Errorf("the span's title is %q", from.title)
	}
	if since, held := spans["since_2026-11-02"]; !held || !since.since.Equal(time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("the span since 2026-11-02 is %+v (held %v)", since, held)
	}
	if days := namedDays("since 30 December", now); len(days) != 1 || days[0].Year() != 2025 {
		t.Errorf("30 December with no year, asked on 29 December 2026, is %v, want the one in 2025", days)
	}
}

func TestAQuestionReadsADayAsAPlanReadsIt(t *testing.T) {
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	spans := newAnswer(nil, Request{Words: "who closed issues on 3 Dec", Now: now}).spans()
	if on, held := spans["on_2026-12-03"]; !held || !on.since.Equal(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("the words name 3 Dec, asked on 29 December 2026, and the span of that day is %+v (held %v), want 3 December 2026", on, held)
	}
	for words, want := range map[string][]time.Time{
		"closed Dec. 3rd":                     {time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)},
		"closed on the 3rd of December":       {time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)},
		"closed between 1 and 3 Sept":         {time.Date(2026, 9, 3, 0, 0, 0, 0, time.UTC)},
		"from 26 October to 22 November 2025": {time.Date(2025, 10, 26, 0, 0, 0, 0, time.UTC), time.Date(2025, 11, 22, 0, 0, 0, 0, time.UTC)},
		"from 26 December to 3 January 2026":  {time.Date(2025, 12, 26, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)},
		"mark 3 as done":                      {},
	} {
		if got := namedDays(words, now); !slices.Equal(got, want) {
			t.Errorf("namedDays(%q) = %v, want %v", words, got, want)
		}
	}
}

func TestABlocksTitleHoldsNoNumberWhileItsFactKeepsTheDaysAndTheParent(t *testing.T) {
	a := newAnswer(nil, Request{Words: "weekly closed issues from 26 October to 22 November 2025", Now: time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)})
	for _, c := range []struct {
		name, parent, scope string
		found               decisions
		described, title    string
	}{
		{name: "a span of named days", scope: "OPS", found: decisions{pickShape: {Choice: shapeTable}, pickGroup: {Choice: "closed_week"},
			pickSpan: {Choice: "from_2025-10-26_to_2025-11-22"}, pickStatus: {Choice: "done"}, pickWhen: {Choice: "closed"}},
			described: "issues closed from 26 October 2025 to 22 November 2025 of OPS", title: "Issues closed from October to November of OPS per week"},
		{name: "the sub-issues of an issue", parent: "DEMO-1", found: decisions{pickShape: {Choice: shapeTable}, pickGroup: {Choice: "status"}, pickStatus: {Choice: "any"}},
			described: "issues under DEMO-1", title: "Sub-issues by status"},
	} {
		l := a.shapeListing(c.found, false, c.scope, c.parent)
		spec, err := json.Marshal(going.RunBlock{Kind: going.BlockTable, Title: l.title, Steps: []going.StepRef{{Step: 1, Call: 1}}, Chain: l.chain})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := going.ParseRunBlock(spec); err != nil {
			t.Errorf("%s: the block titled %q is refused: %v", c.name, l.title, err)
		}
		if l.title != c.title {
			t.Errorf("%s: the block's title is %q, want %q", c.name, l.title, c.title)
		}
		if l.described[0] != c.described {
			t.Errorf("%s: the fact counts %q, want %q", c.name, l.described[0], c.described)
		}
	}
}

func TestAListingKeepsToAProjectOnlyWhenTheWordsOrThePageNameIt(t *testing.T) {
	projects := []projectRead{{Key: "DEMO", Name: "Demo board"}, {Key: "OPS", Name: "Operations"}}
	for _, c := range []struct {
		words, project, earlier, want string
	}{
		{words: "open issues assigned to femi", want: ""},
		{words: "open issues assigned to femi in demo", want: "DEMO"},
		{words: "open issues on the Demo board", want: "DEMO"},
		{words: "open issues assigned to femi", project: "DEMO", want: "DEMO"},
		{words: "and the P1s?", earlier: "open issues in DEMO", want: "DEMO"},
		{words: "is DEMO-12 done", want: ""},
	} {
		request := Request{Words: c.words, Project: c.project}
		if c.earlier != "" {
			request.Earlier = []Turn{{Words: c.earlier}}
		}
		a := newAnswer(nil, request)
		a.projects, a.look.scope = projects, "DEMO"
		if got := a.scope(); got != c.want {
			t.Errorf("%q on project %q: scope %q, want %q", c.words, c.project, got, c.want)
		}
	}
}

func TestAnAskListingReadsTheAsksOfTheProjectInPagesTheRouteTakes(t *testing.T) {
	run := ferryRun("There is one ask, [on FERRY-7](2).")
	run.nouls = map[string]float64{aspectAskListing: 0.9, aspectListing: 0.6}
	run.reads["/api/v2/asks?limit=200&offset=0&state=all"] = `{"items":[{"id":"a1","issue_key":"FERRY-7","state":"open","question":"Which day does the winter timetable start?","waiting_on_person":"ana@example.com","created_at":"2026-11-03T09:00:00Z"}],"total":1}`
	if _, err := Answer(t.Context(), run, Request{Words: "open asks", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	if len(run.inputs) == 0 || !strings.Contains(run.inputs[0], "Number of asks: 1.") {
		t.Errorf("the writer was given %q, want the number of asks", run.inputs)
	}
}

func TestARefusedReadIsSaidAndTheAnswerGoesOnAndAReadOfNothingIsNotSaid(t *testing.T) {
	refused := ferryRun("FERRY-7 is about the winter timetable.")
	refused.reads["/api/v2/projects?limit=200&offset=0"] = `{"code":"INVALID_LIMIT","error":"limit must be one integer from 1 to 200"}`
	refused.statuses = map[string]int{"/api/v2/projects?limit=200&offset=0": 400}
	if _, err := Answer(t.Context(), refused, Request{Words: "what is FERRY-7 about", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatalf("a read refused with 400 ends the answer with %v, want an answer without it", err)
	}
	if facts := factsOf(refused); !strings.Contains(facts, `This read did not answer: "Read the projects", because Dispatch refused it.`) || strings.Contains(facts, "INVALID_LIMIT") {
		t.Errorf("the writer is told %q, want the refused read named without its body", facts)
	}
	gone := ferryRun(NoAnswer + ".")
	gone.reads["/api/v2/issues/FERRY-9"] = `{"code":"ISSUE_NOT_FOUND"}`
	gone.statuses = map[string]int{"/api/v2/issues/FERRY-9": 404}
	if _, err := Answer(t.Context(), gone, Request{Words: "what is FERRY-9 about", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}); err != nil {
		t.Errorf("an issue that is not there ends the answer with %v, want an answer that says so", err)
	}
}

func TestAGroupingOfOneGroupIsTheItemsThemselves(t *testing.T) {
	rows := []map[string]any{
		{"key": "DEMO-13", "title": "Quote commas", "status": "todo", "assignee": "femi@example.com", "priority": 2.0, "created_at": "2026-11-02T09:00:00Z"},
		{"key": "OPS-4", "title": "Nightly backup", "status": "in_progress", "assignee": "femi@example.com", "priority": 0.0, "created_at": "2026-11-20T09:00:00Z",
			"claim": map[string]any{"actor": map[string]any{"origin": map[string]any{"session_title": "Implementer of OPS-4"}}}},
	}
	for _, c := range []struct {
		name, shape, group string
		grouped            bool
		title              string
	}{
		{name: "a table of one assignee", shape: shapeTable, group: "assignee", title: "Issues assigned to femi@example.com"},
		{name: "a table by status", shape: shapeTable, group: "status", grouped: true},
		{name: "a chart of one assignee", shape: shapeChart, group: "assignee", grouped: true},
		{name: "a table of two projects", shape: shapeTable, group: "project", grouped: true},
		{name: "a table of one month", shape: shapeTable, group: "created_month"},
		{name: "a chart of one month", shape: shapeChart, group: "created_month", grouped: true},
		{name: "a table of one claim holder or none", shape: shapeTable, group: "claim", grouped: true},
	} {
		run := &fakeRun{}
		a := newAnswer(run, Request{Words: "open issues assigned to femi", Now: time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)})
		l := a.shapeListing(decisions{pickShape: {Choice: c.shape}, pickGroup: {Choice: c.group}, pickStatus: {Choice: "any"},
			pickAssignee: {Choice: "femi@example.com"}}, false, "", "")
		l.rows, l.steps = rows, []int{1}
		if err := a.show(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		grouped := slices.ContainsFunc(run.drawn, func(block going.RunBlock) bool {
			return slices.ContainsFunc(block.Chain, func(step going.Transform) bool { return step.Op == going.TransformGroup })
		})
		if grouped != c.grouped {
			t.Errorf("%s: a grouped block is drawn: %t, want %t (%+v)", c.name, grouped, c.grouped, run.drawn)
		}
		if c.title != "" && (len(run.drawn) != 1 || run.drawn[0].Title != c.title || !slices.Contains(run.drawn[0].Columns, "key")) {
			t.Errorf("%s: drew %+v, want one table of the items titled %q", c.name, run.drawn, c.title)
		}
	}
}

func TestAsksAreListedWhenTheirReadingIsTheStrongerOne(t *testing.T) {
	for _, c := range []struct {
		look firstLook
		want bool
	}{
		{firstLook{askListing: true, askListingNoul: 0.9}, true},
		{firstLook{askListing: true, askListingNoul: 0.9, listing: true, listingNoul: 0.6}, true},
		{firstLook{askListing: true, askListingNoul: 0.6, listing: true, listingNoul: 0.9}, false},
		{firstLook{listing: true, listingNoul: 0.9}, false},
	} {
		if got := c.look.listsAsks(); got != c.want {
			t.Errorf("%+v lists asks: %t, want %t", c.look, got, c.want)
		}
	}
}

func TestTheStreamHoldsBackALinkUntilTheServerCanResolveIt(t *testing.T) {
	l := &linker{refs: map[string]string{"1": "dispatch://FERRY-7"}, hrefs: map[string]bool{"dispatch://FERRY-7": true}}
	for _, row := range []struct{ written, shown string }{
		{"see [FERRY-7](1", "see "},
		{"see [FERRY", "see "},
		{"see [FERRY-7]", "see "},
		{"see ![a", "see "},
		{"see <b", "see "},
		{"see [FERRY-7](1) now", "see [FERRY-7](dispatch://FERRY-7) "},
		{"see [a] and more", "see [a] and "},
		{"see https://evil.example/a", "see "},
	} {
		if got, _ := l.all(row.written[:l.holdFrom(row.written)]); got != row.shown {
			t.Errorf("%q streams as %q, want %q", row.written, got, row.shown)
		}
	}
}

func TestAListingThatAsksWhichIssuesShowsThemAndOneThatAsksHowManyCountsThem(t *testing.T) {
	rows := make([]map[string]any, 0, listedMax+3)
	for n := range listedMax + 3 {
		status := "todo"
		if n%2 == 0 {
			status = "done"
		}
		rows = append(rows, map[string]any{"key": fmt.Sprintf("OPS-%d", n+1), "title": "Backups", "status": status, "assignee": "femi@example.com", "priority": 0.0})
	}
	for _, c := range []struct {
		name, shape, group string
		items              bool
		rows               int
		want               string
	}{
		{name: "which, read as a table by status", shape: shapeTable, group: "status", items: true, rows: 4, want: "items"},
		{name: "which, read as a list by status", shape: shapeList, group: "status", items: true, rows: 4, want: "items"},
		{name: "which, read as one number", shape: shapeNumber, group: "none", items: true, rows: 4, want: "items"},
		{name: "which, more than a table holds", shape: shapeTable, group: "status", items: true, rows: listedMax + 3, want: "items"},
		{name: "how many by status", shape: shapeTable, group: "status", rows: 4, want: "groups"},
		{name: "how many", shape: shapeNumber, group: "none", rows: 4, want: "number"},
		{name: "which, as a chart by status", shape: shapeChart, group: "status", items: true, rows: 4, want: "groups"},
	} {
		run := &fakeRun{}
		a := newAnswer(run, Request{Words: "the P0s of OPS", Now: time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)})
		found := decisions{pickShape: {Choice: c.shape}, pickGroup: {Choice: c.group}, pickStatus: {Choice: "any"}, pickAssignee: {Choice: "any"}}
		if c.items {
			found[pickItems] = agentloop.Decision{Noul: 1}
		}
		l := a.shapeListing(found, false, "", "")
		l.rows, l.steps, l.source = rows[:c.rows], []int{1}, listed{whole: true}
		if err := a.show(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		if len(run.drawn) != 1 {
			t.Fatalf("%s: drew %+v, want one block", c.name, run.drawn)
		}
		block, got := run.drawn[0], "number"
		switch {
		case slices.ContainsFunc(block.Chain, func(step going.Transform) bool { return step.Op == going.TransformGroup }):
			got = "groups"
		case slices.Contains(block.Columns, "key"):
			got = "items"
		}
		if got != c.want {
			t.Errorf("%s: drew the %s (%+v), want the %s", c.name, got, block, c.want)
		}
		more := slices.ContainsFunc(a.facts, func(fact string) bool { return strings.Contains(fact, "and 3 more are not in it") })
		if more != (c.rows > listedMax) {
			t.Errorf("%s: a fact says how many more the table leaves out: %t, want %t (%q)", c.name, more, c.rows > listedMax, a.facts)
		}
	}
}

type drawingRun struct{ *fakeRun }

func (r drawingRun) Draw(_ context.Context, block going.RunBlock) (going.BlockData, error) {
	spec, err := json.Marshal(block)
	if err != nil {
		return going.BlockData{}, err
	}
	parsed, err := going.ParseRunBlock(spec)
	if err != nil {
		return going.BlockData{}, BlockRefusal{Reason: err.Error()}
	}
	saved := make([]going.Result, len(block.Steps))
	for at, ref := range block.Steps {
		saved[at] = going.Result{Step: ref.Step, Call: ref.Call, Tool: "dispatch", Status: 200, Body: []byte(r.reads[r.steps[ref.Step]])}
	}
	data, err := parsed.Draw(saved)
	if err != nil {
		return going.BlockData{}, BlockRefusal{Reason: err.Error()}
	}
	return data, nil
}

func TestEveryGroupThatAQuestionNamesIsDrawnFromTheRowsOfTheAPI(t *testing.T) {
	at := func(month time.Month, day int) *time.Time {
		return new(time.Date(2026, month, day, 9, 0, 0, 0, time.UTC))
	}
	held := []displaymodel.IssueSummary{
		{Key: "OPS-1", Title: "Quote commas", Status: "todo", Priority: new(2), Labels: []string{"ui"}, Parent: new("OPS-9"), Assignee: new("gus@example.com"),
			Claim: &model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "s-2", Origin: &model.ActorOrigin{SessionTitle: "Second agent"}}}, CreatedAt: *at(time.November, 11), ClosedAt: at(time.November, 12)},
		{Key: "FERRY-3", Title: "Harbour light", Status: "in_progress", Priority: new(1), Labels: []string{"bug"}, Parent: new("OPS-8"), Assignee: new("ana@example.com"),
			Claim: &model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "s-1", Origin: &model.ActorOrigin{SessionTitle: "First agent"}}}, CreatedAt: *at(time.October, 1), ClosedAt: at(time.October, 2)},
		{Key: "OPS-2", Title: "Nightly backup", Status: "todo", Labels: []string{}, CreatedAt: *at(time.November, 11), ClosedAt: at(time.November, 12)},
	}
	untitled := slices.Clone(held)
	untitled[0].Claim = &model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "s-2"}}
	untitled[1].Claim = &model.IssueClaim{Actor: model.Actor{Kind: "user", ID: "ana@example.com"}}
	bare := []displaymodel.IssueSummary{{Key: "OPS-1", Title: "Quote commas", Status: "todo", Labels: []string{}, CreatedAt: *at(time.November, 11)},
		{Key: "FERRY-3", Title: "Harbour light", Status: "in_progress", Labels: []string{}, CreatedAt: *at(time.October, 1)}}
	asked := []model.Ask{
		{ID: "a-1", IssueKey: new("OPS-1"), Question: "Which berth?", State: "open", WaitingOnPerson: "gus@example.com"},
		{ID: "a-2", IssueKey: new("FERRY-3"), Question: "Which pier?", State: "answered", WaitingOnPerson: "ana@example.com"},
		{ID: "a-3", IssueKey: new("OPS-2"), Question: "Which day?", State: "open"},
	}
	bareAsks := []model.Ask{{ID: "a-1", IssueKey: new("OPS-1"), Question: "Which berth?", State: "open"}, {ID: "a-2", IssueKey: new("FERRY-3"), Question: "Which pier?", State: "answered"}}
	type rowSet struct {
		name  string
		rows  any
		count int
	}
	issueGroups := slices.DeleteFunc(slices.Collect(maps.Keys(groupings)), func(group string) bool { return strings.HasPrefix(group, "ask_") })
	for _, kind := range []struct {
		noun, path, aspect, key string
		groups                  []string
		sets                    []rowSet
	}{
		{"issues", "/api/v2/issues?limit=200&offset=0", aspectListing, "key", issueGroups,
			[]rowSet{{"rows that hold it", held, 3}, {"rows whose claims have no session title", untitled, 3}, {"rows that hold only what every issue has", bare, 2}, {"no rows", []displaymodel.IssueSummary{}, 0}}},
		{"asks", "/api/v2/asks?limit=200&offset=0&state=all", aspectAskListing, "issue_key", []string{"project", "ask_state", "ask_waiting_on"},
			[]rowSet{{"rows that hold it", asked, 3}, {"rows that hold only what every ask has", bareAsks, 2}, {"no rows", []model.Ask{}, 0}}},
	} {
		for _, group := range kind.groups {
			grouping := groupings[group]
			for _, wish := range []struct {
				words string
				items bool
			}{{"list all " + kind.noun + " " + grouping.words, true}, {"how many " + kind.noun + " are there " + grouping.words, false}} {
				for _, set := range kind.sets {
					saved, err := json.Marshal(map[string]any{"items": set.rows, "total": set.count})
					if err != nil {
						t.Fatal(err)
					}
					run := opsRun(3, "The table lists the "+kind.noun+".")
					run.reads[kind.path] = string(saved)
					run.yes = map[string]bool{kind.aspect: true}
					run.picks = map[string]string{pickShape: shapeTable, pickGroup: group, pickLabel: "any", pickAssignee: "any", pickStatus: "any", pickWaitingOn: "any"}
					answered, err := Answer(t.Context(), drawingRun{run}, Request{Words: wish.words, Now: noon})
					if err != nil {
						t.Errorf("%q over %s ends with %v", wish.words, set.name, err)
						continue
					}
					if facts := factsOf(run); strings.Contains(facts, "could not draw") {
						t.Errorf("%q over %s asks for a table that is refused:\n%.900s", wish.words, set.name, facts)
					}
					if set.count < 3 {
						if set.count == 0 && len(answered.Blocks) != 0 {
							t.Errorf("%q over %s draws %+v, want no table", wish.words, set.name, answered.Blocks)
						}
						continue
					}
					if len(answered.Blocks) != 1 {
						t.Errorf("%q over %s draws %d tables, want one", wish.words, set.name, len(answered.Blocks))
						continue
					}
					first, column := answered.Blocks[0].Rows[0], groupColumn(group, grouping)
					if wish.items {
						column = grouping.field
					}
					if (first[kind.key] != nil) != wish.items || first[column] == nil {
						t.Errorf("%q over %s draws the first row %v, want the %s: %v, and the column %s", wish.words, set.name, first, kind.noun, wish.items, column)
					}
					for shown := range first {
						if strings.Contains(shown, ".") {
							t.Errorf("%q over %s heads a column %q", wish.words, set.name, shown)
						}
					}
					if wish.items && group != "status" && first[kind.key] != "FERRY-3" || wish.items && group == "status" && first["status"] != "in_progress" {
						t.Errorf("%q lists %v first, want the one of the first group", wish.words, first)
					}
				}
			}
		}
	}
}

func TestAsksThatAreAskedForByAGroupAreListedInTheirGroups(t *testing.T) {
	const berth = `{"id":"a-1","issue_key":"OPS-1","state":"open","question":"Which berth?","waiting_on_person":"gus@example.com"}`
	const pier = `{"id":"a-2","issue_key":"FERRY-3","state":"answered","question":"Which pier?"}`
	const day = `{"id":"a-3","issue_key":"FERRY-4","state":"open","question":"Which day?","waiting_on_person":"ana@example.com"}`
	for _, c := range []struct{ words, group, items, title, columns, order string }{
		{"list all asks by state", "ask_state", berth + "," + pier + "," + day, "Asks by state", "issue_key question state waiting_on_person", "FERRY-3 FERRY-4 OPS-1"},
		{"list all asks by project", "project", berth + "," + pier + "," + day, "Asks by project", "issue_key question state waiting_on_person project", "FERRY-3 FERRY-4 OPS-1"},
		{"list all asks by the person they wait on", "ask_waiting_on", berth + "," + pier + "," + day, "Asks by the person they wait on", "issue_key question state waiting_on_person", "FERRY-4 OPS-1 FERRY-3"},
		{"list all asks by state", "ask_state", berth + "," + day, "Asks", "issue_key question state waiting_on_person", "FERRY-4 OPS-1"},
		{"list all asks by the person they wait on", "ask_waiting_on", pier, "Asks", "issue_key question state", "FERRY-3"},
	} {
		run := opsRun(3, "The table lists the asks.")
		run.reads["/api/v2/asks?limit=200&offset=0&state=all"] = `{"items":[` + c.items + `],"total":` + fmt.Sprint(strings.Count(c.items, `"id"`)) + `}`
		run.yes = map[string]bool{aspectAskListing: true}
		run.picks = map[string]string{pickShape: shapeTable, pickGroup: c.group, pickStatus: "any", pickWaitingOn: "any"}
		answered, err := Answer(t.Context(), drawingRun{run}, Request{Words: c.words, Now: noon})
		if err != nil || len(answered.Blocks) != 1 {
			t.Errorf("%q draws %d tables, error %v, want one", c.words, len(answered.Blocks), err)
			continue
		}
		table := answered.Blocks[0]
		var spec struct {
			Columns []string `json:"columns"`
		}
		if err := json.Unmarshal(table.Spec, &spec); err != nil {
			t.Fatal(err)
		}
		keys := make([]string, len(table.Rows))
		for at, row := range table.Rows {
			keys[at] = fmt.Sprint(row["issue_key"])
		}
		if got, columns := strings.Join(keys, " "), strings.Join(spec.Columns, " "); got != c.order || columns != c.columns || table.Title != c.title {
			t.Errorf("%q lists %s under %q with the columns %s, want %s under %q with %s", c.words, got, table.Title, columns, c.order, c.title, c.columns)
		}
	}
}

func TestACountThatLeavesOutTheIssuesOfNoGroupSaysWhichItCounts(t *testing.T) {
	const issues = `{"items":[{"key":"OPS-1","title":"Quote commas","status":"todo","labels":[],"assignee":null,"priority":null,"parent":null,"created_at":"2026-11-11T09:00:00Z","closed_at":null},` +
		`{"key":"OPS-2","title":"Nightly backup","status":"done","labels":[],"assignee":null,"priority":null,"parent":%s,"created_at":"2026-11-12T09:00:00Z","closed_at":%s}],"total":2}`
	for _, c := range []struct{ group, parent, closed, want string }{
		{"parent", `"OPS-9"`, "null", "Number of issues that have a parent: 1."},
		{"parent", "null", "null", "Number of issues that have a parent: 0."},
		{"closed_week", "null", `"2026-11-13T09:00:00Z"`, "Number of issues that are closed: 1."},
		{"closed_month", "null", "null", "Number of issues that are closed: 0."},
		{"created_week", "null", "null", "Number of issues: 2."},
		{"status", "null", "null", "Number of issues: 2."},
	} {
		run := opsRun(2, "Dispatch holds issues.")
		run.reads["/api/v2/issues?limit=200&offset=0"] = fmt.Sprintf(issues, c.parent, c.closed)
		run.yes = map[string]bool{aspectListing: true}
		run.picks = map[string]string{pickShape: shapeTable, pickGroup: c.group, pickLabel: "any", pickAssignee: "any", pickStatus: "any"}
		if _, err := Answer(t.Context(), drawingRun{run}, Request{Words: "how many issues are there " + groupings[c.group].words, Now: noon}); err != nil {
			t.Errorf("%s: %v", c.group, err)
			continue
		}
		if facts := factsOf(run); !strings.Contains(facts, c.want) {
			t.Errorf("%s: the facts do not say %q:\n%.700s", c.group, c.want, facts)
		}
	}
}

func TestIssuesThatAreAskedForByAGroupAreListedInTheirGroups(t *testing.T) {
	rows := []map[string]any{
		{"key": "OPS-1", "title": "Quote commas", "status": "todo", "priority": nil, "assignee": "gus@example.com", "labels": []any{"bug"}},
		{"key": "OPS-2", "title": "Nightly backup", "status": "todo", "priority": nil, "assignee": nil, "labels": []any{"bug"}},
		{"key": "FERRY-3", "title": "Harbour light", "status": "todo", "priority": nil, "assignee": "ana@example.com", "labels": []any{"alert", "bug"}},
		{"key": "FERRY-4", "title": "Second ferry", "status": "todo", "priority": nil, "assignee": "gus@example.com", "labels": []any{"alert", "bug"}},
	}
	saved, err := json.Marshal(map[string]any{"items": rows, "total": len(rows)})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ words, group, shape, title, column, order string }{
		{"list all issues grouped by assignee", "assignee", shapeTable, "Issues by assignee", "assignee", "FERRY-3 FERRY-4 OPS-1 OPS-2"},
		{"which issues are open, per project", "project", "none", "Issues by project", "project", "FERRY-3 FERRY-4 OPS-1 OPS-2"},
		{"list the issues by label", "label", shapeTable, "Issues by label", "labels", "FERRY-3 FERRY-4 OPS-1 OPS-2"},
		{"list the issues by status", "status", shapeTable, "Issues", "status", "FERRY-3 FERRY-4 OPS-1 OPS-2"},
	} {
		run := &fakeRun{}
		a := newAnswer(run, Request{Words: c.words, Now: noon})
		l := a.shapeListing(decisions{pickShape: {Choice: c.shape}, pickGroup: {Choice: c.group}, pickStatus: {Choice: "any"}, pickAssignee: {Choice: "any"}}, false, "", "")
		l.rows, l.steps, l.source = rows, []int{1}, listed{whole: true}
		if err := a.show(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		if len(run.drawn) != 1 {
			t.Fatalf("%q drew %+v, want one table", c.words, run.drawn)
		}
		spec, err := json.Marshal(run.drawn[0])
		if err != nil {
			t.Fatal(err)
		}
		block, err := going.ParseRunBlock(spec)
		if err != nil {
			t.Fatalf("%q: the table is refused: %v", c.words, err)
		}
		table, err := block.Draw([]going.Result{{Step: 1, Call: 1, Tool: "dispatch", Status: 200, Body: saved}})
		if err != nil {
			t.Errorf("%q: the table is not drawn: %v", c.words, err)
			continue
		}
		keys := make([]string, len(table.Rows))
		for at, row := range table.Rows {
			keys[at] = fmt.Sprint(row["key"])
		}
		if got := strings.Join(keys, " "); got != c.order || table.Title != c.title || table.Rows[0][c.column] == nil {
			t.Errorf("%q lists %s under %q, and its first row is %v; want %s under %q with a %s", c.words, got, table.Title, table.Rows[0], c.order, c.title, c.column)
		}
	}
}

func TestAGroupingThatTheWordsNameGivesWayOnlyWhereTheyAskForTheIssues(t *testing.T) {
	rows := []map[string]any{
		{"key": "OPS-1", "title": "Backups", "status": "todo", "assignee": "femi@example.com"},
		{"key": "OPS-2", "title": "Alerts", "status": "todo", "assignee": "ana@example.com"},
	}
	const table = "table of open issues by assignee"
	for _, c := range []struct {
		words string
		noul  float64
		group string
		items bool
	}{
		{table, 0.5, "assignee", false},
		{table, 0.55, "assignee", false},
		{table, 0.86, "assignee", false},
		{table, 0.55, "none", true},
		{"open bugs per person", 0.8, "assignee", false},
		{"open work by claim holder", 0.8, "assignee", false},
		{"show me the open bugs by priority", 0.81, "assignee", false},
		{"list the open issues by assignee", 0.95, "assignee", true},
		{"list the open issues by assignee", 0.55, "assignee", true},
		{"what is left, by assignee", 0.9, "assignee", true},
		{"name the open issues of each person", 0.88, "assignee", true},
		{"open issues sorted by priority", 0.9, "assignee", true},
		{"which issues are open, per person", 0.7, "assignee", true},
		{"which bugs are open, per priority", 0.24, "assignee", true},
		{"list all open bugs grouped by assignee", 0.35, "assignee", true},
		{"which P1 issues are open, by project", 0.3, "assignee", true},
		{"what is the number of open bugs by priority", 0.8, "assignee", false},
		{"how many open bugs does each person have by priority", 0.8, "assignee", false},
		{"list the number of open bugs by priority", 0.8, "assignee", false},
		{"list bug counts by assignee", 0.7, "assignee", false},
		{"which person has the open bugs", 0.3, "assignee", false},
		{"open bugs in OPS", 0.94, "assignee", true},
		{"bugs filed by ana", 0.9, "assignee", true},
		{"open issues held by this agent", 0.9, "assignee", true},
	} {
		run := &fakeRun{}
		a := newAnswer(run, Request{Words: c.words, Now: noon})
		l := a.shapeListing(decisions{pickShape: {Choice: shapeTable}, pickGroup: {Choice: c.group}, pickStatus: {Choice: "any"}, pickAssignee: {Choice: "any"}, pickItems: {Noul: c.noul}}, false, "", "")
		l.rows, l.steps, l.source = rows, []int{1}, listed{whole: true}
		if err := a.show(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		if len(run.drawn) != 1 || slices.Contains(run.drawn[0].Columns, "key") != c.items {
			t.Errorf("%q, a wish for the issues of %.2f, grouped by %s, drew %+v; want the issues: %v", c.words, c.noul, c.group, run.drawn, c.items)
		}
	}
}

func TestAListingKeepsToTheIssuesOfTheAgentSessionTheWordsName(t *testing.T) {
	rows := []map[string]any{
		{"key": "OPS-2", "title": "Queue latency alert", "status": "in_progress", "priority": 1.0, "route": "session:session-oncall-01"},
		{"key": "OPS-4", "title": "Nightly backup", "status": "in_progress", "priority": 0.0,
			"claim": map[string]any{"actor": map[string]any{"kind": "session", "id": "session-impl-02", "origin": map[string]any{"session_title": "Implementer of OPS-4"}}}},
		{"key": "OPS-6", "title": "Disk usage alert", "status": "todo", "priority": 1.0, "route": "session:session-oncall-01"},
		{"key": "DEMO-3", "title": "Back-links", "status": "todo", "priority": 2.0, "route": "session:session-architect-01"},
		{"key": "DEMO-9", "title": "Dark mode", "status": "todo", "priority": 3.0},
	}
	a := newAnswer(&fakeRun{}, Request{Words: "which issues route to this agent", Path: "/agents/session-oncall-01/live", Now: time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)})
	a.roster = []rosterRow{{SessionID: "session-oncall-01", Title: "On-call agent of OPS", State: "live"}}
	var offered map[string]string
	if question, held := a.listingQuestions(rows, false)[pickAgent]; !held || json.Unmarshal(question.Criteria, &offered) != nil {
		t.Fatalf("the listing asks no agent session to keep to: %+v", question)
	}
	for option, words := range map[string]string{"any": "", "route:session-oncall-01": `"On-call agent of OPS"`, "claim:session-impl-02": `"Implementer of OPS-4"`, "route:session-architect-01": "session-architect-01"} {
		if !strings.Contains(offered[option], words) {
			t.Errorf("the agent session option %s reads %q, want it to hold %q (%v)", option, offered[option], words, offered)
		}
	}
	if len(offered) != 5 {
		t.Errorf("offered %v, want any, other and the three sessions the rows route to or that hold a claim", offered)
	}
	for agent, want := range map[string][]string{"route:session-oncall-01": {"OPS-2", "OPS-6"}, "claim:session-impl-02": {"OPS-4"}} {
		run := &fakeRun{}
		a.run, a.facts, a.cites, a.cited = run, nil, nil, map[string]int{}
		l := a.shapeListing(decisions{pickShape: {Choice: shapeList}, pickGroup: {Choice: "none"}, pickStatus: {Choice: "any"}, pickAssignee: {Choice: "any"},
			pickAgent: {Choice: agent}, pickItems: {Noul: 1}}, false, "", "")
		l.rows, l.steps = rows, []int{1}
		if err := a.show(t.Context(), l); err != nil {
			t.Fatal(err)
		}
		if len(run.drawn) != 1 {
			t.Fatalf("%s: drew %+v, want one table of the issues", agent, run.drawn)
		}
		kept, err := run.drawn[0].Chain.Run(rows)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, row := range kept {
			keys = append(keys, row["key"].(string))
		}
		if !slices.Equal(keys, want) {
			t.Errorf("%s: the table keeps %v, want %v", agent, keys, want)
		}
	}
	a.cites, a.cited = nil, map[string]int{}
	a.citeRows(rows, false)
	routed := slices.ContainsFunc(a.cites, func(cited citation) bool {
		return cited.ID == "OPS-2" && strings.Contains(cited.text, `updates go to the agent session "On-call agent of OPS" (session-oncall-01)`)
	})
	if !routed {
		t.Errorf("the item of OPS-2 does not say where its events route: %+v", a.cites)
	}
}

func TestTheStateOfWorkHoldsTheOpenAsksThatWaitOnItsIssues(t *testing.T) {
	run := &fakeRun{reads: map[string]string{
		"/api/v2/issues?limit=200&offset=0&project=OPS": `{"total":2,"items":[
			{"key":"OPS-4","title":"Nightly backup","status":"in_progress","created_at":"2026-11-01T09:00:00Z",
			 "claim":{"actor":{"kind":"session","id":"session-impl-02","origin":{"session_title":"Implementer of OPS-4"}},"at":"2026-11-17T08:00:00Z"}},
			{"key":"OPS-5","title":"Flaky restore test","status":"todo","created_at":"2026-11-01T09:00:00Z"}]}`,
		"/api/v2/issues/OPS-4/messages?limit=50": `{"items":[]}`,
		"/api/v2/asks?limit=200&offset=0&project=OPS&state=all": `{"total":3,"items":[
			{"id":"a03","issue_key":"OPS-4","question":"May the nightly job start at 03:00?","state":"open","created_at":"2026-11-18T09:30:00Z"},
			{"id":"a04","issue_key":"OPS-4","question":"May I skip the attachments bucket?","state":"answered","created_at":"2026-11-16T09:30:00Z"},
			{"id":"a06","issue_key":"OPS-5","question":"May I mark the test as flaky?","state":"open","created_at":"2026-11-18T09:30:00Z"}]}`,
	}}
	a := newAnswer(run, Request{Words: "state of the backups work", Project: "OPS", Path: "/projects/OPS", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)})
	a.projects = []projectRead{{Key: "OPS", Name: "Operations"}}
	a.look.scope = "OPS"
	if err := a.readWork(t.Context()); err != nil {
		t.Fatal(err)
	}
	var asks []string
	for _, cited := range a.cites {
		if cited.Kind == "ask" {
			asks = append(asks, cited.ID)
		}
	}
	if !slices.Equal(asks, []string{"a03"}) {
		t.Errorf("the state of the work holds the asks %v, want only a03, the open ask on the issue an agent works on", asks)
	}
}

func TestAnAnswerThatSaysNothingIsHeldIsFirstCheckedAgainstTheItemsRead(t *testing.T) {
	for _, c := range []struct {
		name      string
		answers   bool
		want      string
		writes    int
		toldFacts bool
	}{
		{name: "an item answers", answers: true, want: "The triage agent is idle: it [said so](dispatch://OPS-31/comment/c1).", writes: 2, toldFacts: true},
		{name: "no item answers", want: NoAnswer + ". [OPS-21](dispatch://OPS-21) is in triage.", writes: 1},
	} {
		run := &fakeRun{pieces: 3, yes: map[string]bool{}, written: []string{NoAnswer + ". [OPS-21](1) is in triage.", "The triage agent is idle: it [said so](2)."}}
		if c.answers {
			run.yes[answersAsk+"1"], run.yes[answersAsk+"2"] = true, true
		}
		a := newAnswer(run, Request{Words: "is the triage agent busy", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)})
		a.cite(Item{Kind: "issue", ID: "OPS-21", Title: "Noisy CPU alert", Href: "dispatch://OPS-21"}, "issue OPS-21 · triage · Noisy CPU alert")
		a.cite(Item{Kind: "comment", ID: "c1", Title: "a comment on OPS-31", Href: "dispatch://OPS-31/comment/c1"}, "comment on OPS-31, in part: Idle. I last triaged OPS-31 at 08:15Z.")
		outcome, err := a.write(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if outcome.Answer != c.want || len(run.inputs) != c.writes {
			t.Errorf("%s: answered %q after %d writes, want %q after %d", c.name, outcome.Answer, len(run.inputs), c.want, c.writes)
		}
		if told := strings.Contains(run.inputs[0], "the items [2] say something that answers the question"); told != c.toldFacts {
			t.Errorf("%s: the writer is told which items answer: %t, want %t", c.name, told, c.toldFacts)
		}
		var shown strings.Builder
		for _, frame := range run.frames {
			if frame.name == FrameText {
				shown.WriteString(frame.data)
			}
		}
		if c.answers && (strings.Contains(shown.String(), "holds no") || run.named(FrameReplace) != 0) {
			t.Errorf("%s: the person saw %q and %d replaces before the check, want no words that nothing is held", c.name, shown.String(), run.named(FrameReplace))
		}
	}
}

func TestAGeneralQuestionIsAnsweredFromWhatTheModelKnows(t *testing.T) {
	const written = "The CAP theorem says that a replicated store keeps at most 2 of 3 guarantees: consistency, availability and partition tolerance. Eric Brewer stated it in 2000."
	run := ferryRun(written)
	run.yes = map[string]bool{aspectGeneral: true}
	if outcome := ask(t, run, "explain the CAP theorem"); outcome.Answer != written || len(run.inputs) != 1 {
		t.Fatalf("the answer is %q after %d drafts, want the first draft kept:\n%s", outcome.Answer, len(run.inputs), written)
	}
	if run.step != 0 {
		t.Errorf("a question that general knowledge alone answers made %d reads, want none: %v", run.step, run.steps)
	}
}

func TestTheFirstReadsRunBesideTheLookAtWhatTheQuestionAsks(t *testing.T) {
	run := ferryRun("FERRY-7 is late.")
	run.yes, run.readFirst = map[string]bool{aspectRecords: true}, make(chan struct{})
	if _, err := Answer(t.Context(), run, Request{Words: "why is FERRY-7 late", Issue: "FERRY-7", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	if run.judgedAlone {
		t.Fatal("no read started before the look at what the question asks was answered")
	}
	if run.steps[1] != "/api/v2/issues/FERRY-7" || run.dropped != 0 {
		t.Errorf("a question about Dispatch kept %v and dropped %d reads, want the page's issue kept first and none dropped", run.steps, run.dropped)
	}
}

func TestAGeneralQuestionDropsTheReadsThatRanBesideTheLook(t *testing.T) {
	const written = "CRDT stands for conflict-free replicated data type: data that replicas change apart and merge without conflicts."
	run := ferryRun(written)
	run.yes = map[string]bool{aspectGeneral: true}
	outcome, err := Answer(t.Context(), run, Request{Words: "what does CRDT stand for", Issue: "FERRY-7", Path: "/issues/FERRY-7", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Answer != written || run.dropped == 0 {
		t.Fatalf("the answer is %q after %d dropped reads, want the draft kept and the reads that ran beside the look dropped", outcome.Answer, run.dropped)
	}
	if run.step != 0 || slices.ContainsFunc(run.frames, func(f shownFrame) bool { return f.name == FrameStep }) {
		t.Errorf("a dropped read shows as a step: %d steps, frames %v", run.step, run.frames)
	}
	if strings.Contains(run.inputs[0], "FERRY-7") {
		t.Errorf("the writer was given what a dropped read held:\n%s", run.inputs[0])
	}
}

func TestARunJudgesItsLineBesideTheFirstReads(t *testing.T) {
	run := ferryRun("FERRY-7 is late.")
	read := make(chan struct{})
	run.yes, run.readFirst = map[string]bool{aspectRecords: true}, read
	besideRead := false
	settle := &Settle{Read: func(context.Context, map[string]agentloop.Decision) (Settled, error) {
		select {
		case <-read:
			besideRead = true
		case <-time.After(time.Second):
		}
		return Settled{Answers: true}, nil
	}}
	if _, err := Answer(t.Context(), run, Request{Words: "why is FERRY-7 late", Issue: "FERRY-7", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC), Settle: settle}); err != nil {
		t.Fatal(err)
	}
	if !besideRead {
		t.Fatal("no first read started while the run judged its line")
	}
	if run.steps[1] != "/api/v2/issues/FERRY-7" || run.dropped != 0 {
		t.Errorf("a run that answers kept %v and dropped %d reads, want the page's issue kept first and none dropped", run.steps, run.dropped)
	}
}

func TestWordsThatAskOnlyForAChangeShowAndWriteNothing(t *testing.T) {
	run := ferryRun("FERRY-7 is late.")
	run.yes = map[string]bool{aspectRecords: true}
	settle := &Settle{Read: func(context.Context, map[string]agentloop.Decision) (Settled, error) {
		return Settled{ThenPlan: true}, nil
	}}
	_, err := Answer(t.Context(), run, Request{Words: "close FERRY-7", Issue: "FERRY-7", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC), Settle: settle})
	if !errors.Is(err, ErrUnasked) {
		t.Fatalf("an answer to words that ask only for a change ended with %v, want ErrUnasked", err)
	}
	if run.dropped == 0 || run.step != 0 || len(run.frames) != 0 || len(run.inputs) != 0 {
		t.Errorf("it dropped %d reads and left %d steps, frames %v and %d drafts, want the first reads dropped and nothing shown or written", run.dropped, run.step, run.frames, len(run.inputs))
	}
}

func TestAnAnswerThatAPlanFollowsSaysSo(t *testing.T) {
	run := ferryRun("FERRY-7 is late.")
	run.yes = map[string]bool{aspectRecords: true}
	settle := &Settle{Read: func(context.Context, map[string]agentloop.Decision) (Settled, error) {
		return Settled{Answers: true, ThenPlan: true}, nil
	}}
	if _, err := Answer(t.Context(), run, Request{Words: "why is FERRY-7 late, and close it", Issue: "FERRY-7", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC), Settle: settle}); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(run.frames, func(f shownFrame) bool { return f.name == FrameReply && strings.Contains(f.data, `"then":"plan"`) }) {
		t.Errorf("the answer's frames %v hold no reply that a plan follows", run.frames)
	}
}

func TestAGeneralAnswerAloneSaysNothingOfDispatch(t *testing.T) {
	const general = "CRDT stands for conflict-free replicated data type: data that replicas change apart and merge without conflicts."
	run := ferryRun(general+" "+NoAnswer+".", general)
	run.yes = map[string]bool{aspectGeneral: true}
	if outcome := ask(t, run, "what does CRDT stand for"); outcome.Answer != general || len(run.inputs) != 2 {
		t.Fatalf("the answer is %q after %d drafts, want the draft that says Dispatch holds no answer refused and the next kept", outcome.Answer, len(run.inputs))
	}
}

func TestAGeneralAnswerGivesNoFactOfDispatchThatNoItemHolds(t *testing.T) {
	const general = "Eventual consistency means that replicas agree once writes stop."
	for _, c := range []struct{ name, made, refusal string }{
		{"an issue that no item names", general + " FERRY-42 is about it.", "FERRY-42"},
		{"a count that no item gives", general + " FERRY has 12 open issues about it.", "the number 12"},
	} {
		run := ferryRun(c.made, general)
		run.yes, run.records = map[string]bool{aspectGeneral: true, aspectRecords: true}, []string{"FERRY"}
		outcome := ask(t, run, "what is eventual consistency, and which FERRY issue is about it")
		if outcome.Answer != general || len(run.inputs) != 2 || !strings.Contains(run.inputs[1], c.refusal) {
			t.Errorf("%s: the answer is %q after %d drafts, want the first draft refused for %q and the second kept", c.name, outcome.Answer, len(run.inputs), c.refusal)
		}
		if run.step == 0 {
			t.Errorf("%s: a question that also asks of Dispatch read nothing", c.name)
		}
	}
}

func TestAFollowUpToAGeneralAnswerIsReadWithTheEarlierTurns(t *testing.T) {
	const written = "Two CRDTs in wide use are a grow-only counter, which only adds, and an observed-remove set, which Riak has shipped since 2013."
	earlier := Turn{Words: "what does CRDT stand for", Answer: "CRDT stands for conflict-free replicated data type: data that replicas change apart and merge without conflicts."}
	run := ferryRun(written)
	run.yes = map[string]bool{aspectGeneral: true}
	outcome, err := Answer(t.Context(), run, Request{Words: "give me two examples of it", Earlier: []Turn{earlier}, Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if outcome.Answer != written || len(run.inputs) != 1 || !strings.Contains(run.inputs[0], earlier.Answer) {
		t.Fatalf("the answer is %q after %d drafts, want the first draft kept, written with the earlier answer", outcome.Answer, len(run.inputs))
	}
	if !slices.ContainsFunc(run.states, func(state string) bool {
		return strings.Contains(state, earlier.Words) && strings.Contains(state, "give me two examples")
	}) {
		t.Errorf("no typed judgment read the follow-up with its earlier turn: %q", run.states)
	}
}

func TestTheAskedQuestionsReadTheHighestQuestionOfMoreAndNothingWhenOneIsUnanswered(t *testing.T) {
	t.Parallel()
	answers := func() map[string]agentloop.Decision {
		found := map[string]agentloop.Decision{}
		for id, asked := range AsksQuestions() {
			if asked.Type == "choice" {
				found[id] = agentloop.Decision{Type: "choice", Choice: LineFile, Probabilities: map[string]float64{LineFile: 0.9, LineDo: 0.1}}
				continue
			}
			found[id] = agentloop.Decision{Type: "noul", Noul: 0.05}
		}
		return found
	}
	read := ReadAsked(answers())
	if read == nil || read.Wants[LineFile] != 0.9 || read.More != 0.05 {
		t.Fatalf("the answers read as %+v, want file at 0.9 and more at 0.05", read)
	}
	for _, id := range []string{"several", "from", "also", "other"} {
		doubtful := answers()
		doubtful[id] = agentloop.Decision{Type: "noul", Noul: 0.45}
		many := map[string]float64{"several": 0.45, "from": 0.45}[id]
		if read := ReadAsked(doubtful); read == nil || read.More != 0.45 || read.Many != max(many, 0.05) {
			t.Errorf("%q at 0.45 reads as %+v, want more at 0.45 and many at %v", id, read, max(many, 0.05))
		}
	}
	for id := range AsksQuestions() {
		unread := answers()
		delete(unread, id)
		if read := ReadAsked(unread); (read == nil) != (id != asksID && id != Drafts) {
			t.Errorf("without an answer to %q the answers read as %+v", id, read)
		}
	}
	for _, id := range []string{wantsID, writtenID} {
		noChance := answers()
		noChance[id] = agentloop.Decision{Type: "choice", Choice: LineFile}
		if read := ReadAsked(noChance); read != nil {
			t.Errorf("a choice %s without its probabilities reads as %+v, want no answer", id, read)
		}
	}
}
