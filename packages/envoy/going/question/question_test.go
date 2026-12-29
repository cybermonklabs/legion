package question

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

type shownFrame struct {
	name string
	data string
}

type fakeRun struct {
	reads    map[string]string
	statuses map[string]int
	yes      map[string]bool
	written  []string
	pieces   int
	frames   []shownFrame
	inputs   []string
	step     int
	drawn    []going.RunBlock
	nouls    map[string]float64
}

func (r *fakeRun) Get(_ context.Context, label, path string) (Read, error) {
	r.step++
	r.frames = append(r.frames, shownFrame{FrameStep, label})
	body, held := r.reads[path]
	if !held {
		return Read{Step: r.step, Status: 404, Body: []byte(`{"code":"NOT_FOUND"}`)}, nil
	}
	return Read{Step: r.step, Status: cmp.Or(r.statuses[path], 200), Body: []byte(body)}, nil
}

func (r *fakeRun) Decide(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	answers := map[string]agentloop.Decision{}
	for id, question := range questions {
		answer := agentloop.Decision{Type: question.Type}
		if question.Type == "noul" && r.yes[id] {
			answer.Noul = 1
		}
		if noul, held := r.nouls[id]; held && question.Type == "noul" {
			answer.Noul = noul
		}
		if question.Type == "choice" {
			var options map[string]string
			_ = json.Unmarshal(question.Criteria, &options)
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

func (r *fakeRun) Write(_ context.Context, _, input string, onText func(string) error) (string, error) {
	r.inputs = append(r.inputs, input)
	written := r.written[min(len(r.inputs), len(r.written))-1]
	size := max(1, r.pieces)
	for at := 0; at < len(written); at += size {
		if err := onText(written[at:min(at+size, len(written))]); err != nil {
			return "", err
		}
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
			"/api/v2/projects?limit=200":                      `{"items":[{"key":"FERRY","name":"Ferry"}],"total":1}`,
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
	if run.named(FrameReplace) != 1 || run.streamed() != outcome.Answer {
		t.Fatalf("the stream sent %d replace frames and shows %q, want one replace and then the answer", run.named(FrameReplace), run.streamed())
	}
}

func TestSayingDispatchHoldsNoAnswerWithoutTheClosestItemsIsRefused(t *testing.T) {
	run := ferryRun(NoAnswer+".", NoAnswer+". I looked.")
	run.reads["/api/v2/search-results?limit=10&q=who+runs+the+ferry+cafe"] = `{"items":[{"kind":"issue","owner":{"kind":"issue","key":"FERRY-7","title":"Ferry timetable for winter","status":"in_progress"},"id":"FERRY-7","snippet":"Ferry timetable","href":"/issues/FERRY-7"}]}`
	outcome := ask(t, run, "who runs the ferry cafe")
	if !strings.HasPrefix(outcome.Answer, NoAnswer) || !strings.Contains(outcome.Answer, "](dispatch://FERRY-7)") {
		t.Fatalf("the answer is %q, want the no-answer that links the closest item", outcome.Answer)
	}
	if len(run.inputs) != 2 || !strings.Contains(run.inputs[1], "links none of the closest items") {
		t.Fatalf("the model was asked %d times, want a second time with the refusal", len(run.inputs))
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
		run.reads["/api/v1/agents"] = `[{"session_id":"s-1","title":"Planner of FERRY-7","state":"live","last_seen":1763467140000}]`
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

func TestTheFirstLineFollowsWhatTheWordsAskAndIsAskWithoutTheAnswerItNeeds(t *testing.T) {
	yes, no := true, false
	for _, row := range []struct {
		reading Reading
		line    string
		decided bool
	}{
		{Reading{Writes: &Writes{Change: true}}, LineDo, true},
		{Reading{Writes: &Writes{Change: true, Create: true}, Asks: &yes}, LineDo, true},
		{Reading{Writes: &Writes{Create: true}, Asks: &yes}, LineDo, true},
		{Reading{Writes: &Writes{Create: true}, Asks: &no}, LineFile, true},
		{Reading{Writes: &Writes{Create: true}}, LineFile, true},
		{Reading{Writes: &Writes{}, Asks: &yes}, LineAsk, true},
		{Reading{Writes: &Writes{}, Asks: &no}, LineSearch, true},
		{Reading{Writes: &Writes{}}, LineAsk, false},
		{Reading{Asks: &no}, LineAsk, false},
	} {
		if line, decided := FirstLine(row.reading); line != row.line || decided != row.decided {
			t.Errorf("writes %+v and asks %v give %s (decided %v), want %s (decided %v)", row.reading.Writes, row.reading.Asks, line, decided, row.line, row.decided)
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

func TestABlocksTitleHoldsNoNumberWhileItsFactKeepsTheDaysAndTheParent(t *testing.T) {
	a := newAnswer(nil, Request{Words: "weekly closed issues from 26 October to 22 November 2025", Now: time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)})
	for _, c := range []struct {
		name, parent, scope string
		found               decisions
		described, title    string
	}{
		{name: "a span of named days", scope: "OPS", found: decisions{pickShape: {Choice: shapeTable}, pickGroup: {Choice: "closed_week"},
			pickSpan: {Choice: "from_2025-10-26_to_2025-11-22"}, pickStatus: {Choice: "done"}, pickWhen: {Choice: "closed"}},
			described: "issues closed from 26 October 2025 to 22 November 2025 of OPS", title: "Issues from October to November of OPS per week"},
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

func TestAReadThatIsRefusedEndsTheAnswerAndAReadOfNothingDoesNot(t *testing.T) {
	refused := ferryRun("unused")
	refused.reads["/api/v2/projects?limit=200"] = `{"code":"INVALID_LIMIT","error":"limit must be one integer from 1 to 200"}`
	refused.statuses = map[string]int{"/api/v2/projects?limit=200": 400}
	_, err := Answer(t.Context(), refused, Request{Words: "what is FERRY-7 about", Now: time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)})
	if err == nil || !strings.Contains(err.Error(), "answered status 400") {
		t.Errorf("a read refused with 400 gives the error %v, want the answer to end with the refusal", err)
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
		{"see [FERRY-7](1) now", "see [FERRY-7](dispatch://FERRY-7) now"},
		{"see [a] and more", "see [a] and more"},
	} {
		if got := l.all(row.written[:l.holdFrom(row.written)]); got != row.shown {
			t.Errorf("%q streams as %q, want %q", row.written, got, row.shown)
		}
	}
}
