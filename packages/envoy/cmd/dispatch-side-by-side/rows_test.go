package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var tableKeys = map[string]tableShape{
	"comments":         {Key: []string{"id"}},
	"issue_followers":  {Key: []string{"issue_key", "session"}},
	"issues":           {Key: []string{"key"}},
	"events":           {Key: []string{"id"}, Serial: map[string]string{"id": "events.id"}},
	"issue_last_event": {Key: []string{"issue_key"}, Serial: map[string]string{"event_id": "events.id"}},
}

func row(fields ...any) map[string]any {
	values := map[string]any{}
	for k := 0; k < len(fields); k += 2 {
		values[fields[k].(string)] = fields[k+1]
	}
	return values
}

func TestAColumnAWriteStoresAnotherValueInIsNamedByTableAndColumn(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := run.rows(0, tableKeys,
		[]change{{Table: "comments", Op: "INSERT", New: row("id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "body", "hello", "author", "alice")}},
		[]change{{Table: "comments", Op: "INSERT", New: row("id", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902", "body", "hello", "author", "bob")}})
	want := []difference{{Request: 0, Where: "table comments column author", Row: "id=5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", Base: `"alice"`, Head: `"bob"`}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAnInsertTheHeadLeavesOutIsNamedByTable(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := run.rows(0, tableKeys,
		[]change{
			{Table: "issue_followers", Op: "INSERT", New: row("issue_key", "ACME-1", "session", "ses_a")},
			{Table: "issue_followers", Op: "INSERT", New: row("issue_key", "ACME-1", "session", "ses_b")},
		},
		[]change{{Table: "issue_followers", Op: "INSERT", New: row("issue_key", "ACME-1", "session", "ses_a")}})
	want := []difference{
		{Request: 0, Where: "table issue_followers", Base: "inserted", Head: absent, Row: "issue_key=ACME-1 session=ses_b"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestRowsPairWhateverOrderEachSideWroteThemIn(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := run.rows(0, tableKeys,
		[]change{
			{Table: "comments", Op: "INSERT", New: row("id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "body", "first")},
			{Table: "comments", Op: "INSERT", New: row("id", "c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b", "body", "second")},
		},
		[]change{
			{Table: "comments", Op: "INSERT", New: row("id", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902", "body", "second")},
			{Table: "comments", Op: "INSERT", New: row("id", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "body", "first")},
		})
	if len(got) != 0 {
		t.Fatalf("got %+v, want no difference", got)
	}
	if paired := run.ids["5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01"]; paired != "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d" {
		t.Fatalf("the base's first comment is paired with %q, want the head's comment of the same body", paired)
	}
}

// Each side writes a document's two blocks, and a pending backlink naming each block, in the order
// of its random block ids. The backlinks, alike but for those ids, sort first; the blocks differ in
// their position and type, which pair them and teach the ids that pair the backlinks.
func TestRowsAlikeButForIDsPairOnceAnotherTableTeachesTheirIDs(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	const heading, paragraph = "11b62dac-039d-4140-b0f0-7d8f0729c4c8", "9cd44c6f-1b00-4630-a138-d1ccf716880a"
	const headHeading, headParagraph = "6c123686-4aae-4ba9-af6a-c4e8465e3a5f", "390d9ccc-31cf-42e2-99e9-0051eda78a87"
	shapes := map[string]tableShape{
		"backlink_pending": {Key: []string{"id"}, Serial: map[string]string{"id": "backlink_pending.id"}},
		"document_blocks":  {Key: []string{"block_id"}},
	}
	got := run.rows(0, shapes,
		[]change{
			{Table: "backlink_pending", Op: "INSERT", New: row("id", float64(75), "key", "TOUR1-1/spec#"+heading)},
			{Table: "backlink_pending", Op: "INSERT", New: row("id", float64(76), "key", "TOUR1-1/spec#"+paragraph)},
			{Table: "document_blocks", Op: "INSERT", New: row("block_id", heading, "position", float64(0), "type", "heading")},
			{Table: "document_blocks", Op: "INSERT", New: row("block_id", paragraph, "position", float64(1), "type", "paragraph")},
		},
		[]change{
			{Table: "backlink_pending", Op: "INSERT", New: row("id", float64(75), "key", "TOUR1-1/spec#"+headParagraph)},
			{Table: "backlink_pending", Op: "INSERT", New: row("id", float64(76), "key", "TOUR1-1/spec#"+headHeading)},
			{Table: "document_blocks", Op: "INSERT", New: row("block_id", headParagraph, "position", float64(1), "type", "paragraph")},
			{Table: "document_blocks", Op: "INSERT", New: row("block_id", headHeading, "position", float64(0), "type", "heading")},
		})
	if len(got) != 0 {
		t.Fatalf("got %+v, want no difference", got)
	}
	if paired := run.ids[heading]; paired != headHeading {
		t.Fatalf("the base's heading block is paired with %q, want the head's heading block", paired)
	}
}

func TestAColumnOnTheLeftOutListIsNotComparedAndTheReportNamesIt(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	shapes := map[string]tableShape{"related_checks": {Name: "related_checks", Key: []string{"id"}}}
	got := run.rows(0, shapes,
		[]change{{Table: "related_checks", Op: "INSERT", New: row("id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", "keyword_ms", float64(3), "total_ms", float64(3), "query", "tour")}},
		[]change{{Table: "related_checks", Op: "INSERT", New: row("id", "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902", "keyword_ms", float64(8), "total_ms", float64(8), "query", "tour")}})
	if len(got) != 0 {
		t.Fatalf("got %+v, want no difference: the durations each server measured are left out", got)
	}
	other := run.rows(0, shapes,
		[]change{{Table: "related_checks", Op: "INSERT", New: row("id", "c3f1a2b4-5d6e-4f70-8a9b-0c1d2e3f4a5b", "keyword_ms", float64(3), "query", "tour")}},
		[]change{{Table: "related_checks", Op: "INSERT", New: row("id", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "keyword_ms", float64(3), "query", "tours")}})
	if len(other) != 1 || other[0].Where != "table related_checks column query" {
		t.Fatalf("got %+v, want the query, which the list does not leave out", other)
	}
	var named []string
	for _, item := range newReport(nil, nil, &runLog{}, scope{}).LeftOut {
		named = append(named, item.What)
	}
	if !slices.Contains(named, "column related_checks.keyword_ms") || !slices.Contains(named, "column doc_updates.update") {
		t.Fatalf("the report leaves out %v, want each column of the list named", named)
	}
}

func TestASegmentedColumnComparesAllButItsTimesAndTransactionIDs(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	inputs := func(at time.Time, transaction, title string) string {
		return fmt.Sprintf("%d.%06d:ACME-1:%s:-:-:dd445a86:%s", at.Unix(), at.Nanosecond()/1000, transaction, title)
	}
	shapes := map[string]tableShape{"search_coverage_issues": {Name: "search_coverage_issues", Key: []string{"key"}}}
	same := run.rows(0, shapes,
		[]change{{Table: "search_coverage_issues", Op: "INSERT", New: row("key", "ACME-1", "inputs", inputs(runStart.Add(500*time.Millisecond), "8889", "A toured: issue"))}},
		[]change{{Table: "search_coverage_issues", Op: "INSERT", New: row("key", "ACME-1", "inputs", inputs(runStart.Add(2500*time.Millisecond), "8895", "A toured: issue"))}})
	if len(same) != 0 {
		t.Fatalf("got %+v, want no difference: the time lies in request 0 on each side, and the transaction ids are left out", same)
	}
	other := run.rows(0, shapes,
		[]change{{Table: "search_coverage_issues", Op: "INSERT", New: row("key", "ACME-1", "inputs", inputs(runStart.Add(500*time.Millisecond), "8889", "A toured: issue"))}},
		[]change{{Table: "search_coverage_issues", Op: "INSERT", New: row("key", "ACME-1", "inputs", inputs(runStart.Add(2500*time.Millisecond), "8895", "A toured issue"))}})
	if len(other) != 1 || !strings.HasPrefix(other[0].Where, "table search_coverage_issues column inputs") {
		t.Fatalf("got %+v, want the inputs, whose title differs", other)
	}
}

func TestAnUpdateIsComparedOnTheColumnsEitherSideChanged(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	same := run.rows(0, tableKeys,
		[]change{{Table: "issues", Op: "UPDATE",
			Old: row("key", "ACME-1", "status", "open", "touched", "2026-12-26T09:00:00+00:00"),
			New: row("key", "ACME-1", "status", "closed", "touched", "2026-12-27T10:00:00.5+00:00")}},
		[]change{{Table: "issues", Op: "UPDATE",
			Old: row("key", "ACME-1", "status", "open", "touched", "2026-12-26T09:00:00+00:00"),
			New: row("key", "ACME-1", "status", "closed", "touched", "2026-12-27T10:00:02.5+00:00")}})
	if len(same) != 0 {
		t.Fatalf("the same update: got %+v, want no difference", same)
	}
	got := run.rows(0, tableKeys,
		[]change{{Table: "issues", Op: "UPDATE", Old: row("key", "ACME-2", "status", "open", "title", "x"), New: row("key", "ACME-2", "status", "closed", "title", "x")}},
		[]change{{Table: "issues", Op: "UPDATE", Old: row("key", "ACME-2", "status", "open", "title", "x"), New: row("key", "ACME-2", "status", "open", "title", "y")}})
	want := []difference{
		{Request: 0, Where: "table issues column status", Row: "key=ACME-2", Base: `"closed"`, Head: `"open"`},
		{Request: 0, Where: "table issues column title", Row: "key=ACME-2", Base: `"x"`, Head: `"y"`},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("an update that sets another column: got %+v, want %+v", got, want)
	}
}

func event(id int, owner, key string, seq int, kind, payload string) change {
	values := row("id", id, "seq", seq, "type", kind, "payload", payload, "issue_key", nil, "artifact_id", nil, "project_key", nil)
	values[owner] = key
	return change{Table: "events", Op: "INSERT", New: values}
}

func TestAnEventTheHeadDropsIsNamedByItsTypeNumberAndOwner(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := run.rows(0, tableKeys,
		[]change{
			event(41, "issue_key", "ACME-1", 4, "comment.created", `{"body":"hello"}`),
			event(42, "issue_key", "ACME-1", 5, "issue.updated", `{"title":"x"}`),
		},
		[]change{event(41, "issue_key", "ACME-1", 4, "comment.created", `{"body":"hello"}`)})
	want := []difference{{Request: 0, Where: "event issue.updated #5 of issue ACME-1", Base: "written", Head: absent}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAnEventsChangedPayloadIsNamedByTheEventAndColumn(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := run.rows(0, tableKeys,
		[]change{event(41, "artifact_id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", 2, "artifact.updated", `{"version":3}`)},
		[]change{event(41, "artifact_id", "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", 2, "artifact.updated", `{"version":4}`)})
	want := []difference{{Request: 0, Where: "event artifact.updated #2 of document 5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01 column payload",
		Base: `"{\"version\":3}"`, Head: `"{\"version\":4}"`}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAnEventNumberedOtherwiseIsNamed(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := run.rows(0, tableKeys,
		[]change{event(41, "project_key", "ACME", 7, "project.updated", `{}`)},
		[]change{event(41, "project_key", "ACME", 8, "project.updated", `{}`)})
	want := []difference{
		{Request: 0, Where: "event project.updated #7 of project ACME", Base: "written", Head: absent},
		{Request: 0, Where: "event project.updated #8 of project ACME", Base: absent, Head: "written"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// A statement that inserts the keys of a set in no order of its own numbers them by each side's random ids,
// so the report names the table whose order is held to nothing. Its rows are compared all the same.
func TestTheRowsOfATableTheServerFillsInNoOrderAreComparedWithoutIt(t *testing.T) {
	t.Parallel()
	for table, column := range map[string]string{"backlink_pending": "key", "backlink_marks": "target_id"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			shapes := map[string]tableShape{table: {Name: table, Key: []string{"id"}, Serial: map[string]string{"id": table + ".id"}}}
			wrote := func(names ...string) []change {
				var rows []change
				for k, name := range names {
					rows = append(rows, change{Table: table, Op: "INSERT", Xact: "700", New: row("id", k+1, column, name)})
				}
				return rows
			}
			both := wrote("issue:A-1", "issue:A-2")
			namedOnly(t, onePlainRequest().rows(0, shapes, both, wrote("issue:A-2", "issue:A-1")))
			namedOnly(t, onePlainRequest().rows(0, shapes, both, wrote("issue:A-2", "issue:A-9")), "table "+table+" column "+column)
			namedOnly(t, onePlainRequest().rows(0, shapes, both, wrote("issue:A-2")), "table "+table)
			namedOnly(t, onePlainRequest().rows(0, shapes, both, wrote("issue:A-2", "issue:A-1", "issue:A-1")), "table "+table)
			if summary := newReport(nil, []string{table}, newRunLog(nil), scope{}).markdown(); !strings.Contains(summary, "- the order of the rows of table "+table+": ") {
				t.Errorf("the report does not name the table whose order is held to nothing:\n%s", summary)
			}
		})
	}
}

// Each owner numbers its own events, so the numbers of two events that one transaction wrote for two
// owners say nothing of which came first. Their ids do, and a reader of the feed gets them in that
// order. Two transactions can commit in either order, so the events of two are held to none.
func TestTwoEventsATransactionWroteInTheOtherOrderAreNamed(t *testing.T) {
	t.Parallel()
	wrote := func(removedIn, addedIn string, removed, added int) []change {
		events := []change{event(removed, "issue_key", "ACME-1", 4, "issue.child_removed", `{}`), event(added, "issue_key", "ACME-2", 7, "issue.child_added", `{}`)}
		events[0].Xact, events[1].Xact = removedIn, addedIn
		return events
	}
	got := onePlainRequest().rows(0, tableKeys, wrote("700", "700", 41, 42), wrote("900", "900", 52, 51))
	want := []difference{{Request: 0, Where: "event issue.child_added #7 of issue ACME-2 column id",
		Base: "after issue.child_removed #4 of issue ACME-1", Head: "before issue.child_removed #4 of issue ACME-1"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if shifted := onePlainRequest().rows(0, tableKeys, wrote("700", "700", 41, 42), wrote("900", "900", 51, 52)); len(shifted) != 0 {
		t.Fatalf("the same order under later ids: got %+v, want no difference", shifted)
	}
	if apart := onePlainRequest().rows(0, tableKeys, wrote("700", "701", 41, 42), wrote("901", "900", 52, 51)); len(apart) != 0 {
		t.Fatalf("two transactions that committed in the other order: got %+v, want no difference", apart)
	}
}

// graph_tuples numbers its rows as it takes them, and that number matches through the map too, so the order
// one transaction wrote two rows in is held as an event's is.
func TestTwoRowsATransactionWroteInTheOtherOrderAreNamed(t *testing.T) {
	t.Parallel()
	shapes := map[string]tableShape{"graph_tuples": {Name: "graph_tuples", Key: []string{"seq"}, Serial: map[string]string{"seq": "graph_tuples.seq"}}}
	wrote := func(state, answer int) []change {
		return []change{{Table: "graph_tuples", Op: "INSERT", Xact: "700", New: row("seq", state, "kind", "state")},
			{Table: "graph_tuples", Op: "INSERT", Xact: "700", New: row("seq", answer, "kind", "answer")}}
	}
	namedOnly(t, onePlainRequest().rows(0, shapes, wrote(1, 2), wrote(5, 6)))
	got := onePlainRequest().rows(0, shapes, wrote(1, 2), wrote(6, 5))
	want := []difference{{Request: 0, Where: "table graph_tuples column seq", Row: "seq=2", Base: `after {"kind":"state"}`, Head: `before {"kind":"state"}`}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestASerialNumberMatchesThroughTheMapOnceAnEarlierRowShiftedIt(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	shifted := run.rows(0, tableKeys,
		[]change{
			event(41, "issue_key", "ACME-1", 4, "comment.created", `{}`),
			{Table: "issue_last_event", Op: "UPDATE", Old: row("issue_key", "ACME-1", "event_id", 40), New: row("issue_key", "ACME-1", "event_id", 41)},
		},
		[]change{
			event(42, "issue_key", "ACME-1", 4, "comment.created", `{}`),
			{Table: "issue_last_event", Op: "UPDATE", Old: row("issue_key", "ACME-1", "event_id", 40), New: row("issue_key", "ACME-1", "event_id", 42)},
		})
	if len(shifted) != 0 {
		t.Fatalf("an event numbered one later on the head, and the row that names it: got %+v, want no difference", shifted)
	}
	got := run.rows(0, tableKeys,
		[]change{{Table: "issue_last_event", Op: "UPDATE", Old: row("issue_key", "ACME-2", "event_id", 40), New: row("issue_key", "ACME-2", "event_id", 41)}},
		[]change{{Table: "issue_last_event", Op: "UPDATE", Old: row("issue_key", "ACME-2", "event_id", 40), New: row("issue_key", "ACME-2", "event_id", 43)}})
	want := []difference{{Request: 0, Where: "table issue_last_event column event_id", Row: "issue_key=ACME-2", Base: "41", Head: "43"}}
	if !slices.Equal(got, want) {
		t.Fatalf("a row that names another event: got %+v, want %+v", got, want)
	}
}

func TestALeftOutTableIsNotCompared(t *testing.T) {
	t.Parallel()
	run := onePlainRequest()
	got := run.rows(0, tableKeys,
		[]change{{Table: "duty_holds", Op: "UPDATE", Old: row("name", "dispatch-outbox", "holder", "a"), New: row("name", "dispatch-outbox", "holder", "b")}},
		nil)
	if len(got) != 0 {
		t.Fatalf("got %+v, want no difference", got)
	}
}
