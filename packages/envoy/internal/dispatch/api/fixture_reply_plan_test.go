package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The plan tests use synthetic origins, keys and ids only.
const (
	planSourceOrigin = "https://source.example"
	planCopyOrigin   = "https://copy.example"
)

// replyPlan is a planned copy of one comment parent (body) and the replies, whole lists, texts
// and copy lists a test adds, as envoy-dispatch fixture-reply-check reads it.
type replyPlan struct {
	parentSource, parentCopy string
	plan                     map[string]any
}

func newReplyPlan(body string) *replyPlan {
	source, copied := uuid.NewString(), uuid.NewString()
	return &replyPlan{parentSource: source, parentCopy: copied, plan: map[string]any{
		"source_origins": []string{planSourceOrigin},
		"copy_origins":   []string{planCopyOrigin},
		"ids":            []map[string]string{{"kind": "comment", "source": source, "target": copied}},
		"parents": []map[string]any{{
			"kind": "comment", "source_id": source, "source_body": body, "source_sha256": fixtureDigest([]byte(body)),
		}},
		"replies": []any{}, "whole_lists": []any{}, "texts": []any{}, "copy_lists": []any{},
	}}
}

func (p *replyPlan) reply(blockID, excerpt string) *replyPlan {
	p.plan["replies"] = append(p.plan["replies"].([]any), map[string]any{
		"kind": "comment", "source_id": uuid.NewString(), "reply_block": fixtureReplyBlockOf("comment", p.parentSource, blockID, excerpt),
	})
	return p
}

func (p *replyPlan) wholeList(answer any) *replyPlan {
	p.plan["whole_lists"] = append(p.plan["whole_lists"].([]any), map[string]any{"kind": "comment", "source_id": p.parentSource, "answer": answer})
	return p
}

func (p *replyPlan) copyList(answer any) *replyPlan {
	p.plan["copy_lists"] = append(p.plan["copy_lists"].([]any), map[string]any{"kind": "comment", "source_id": p.parentSource, "answer": answer})
	return p
}

func (p *replyPlan) text(label, value string) *replyPlan {
	p.plan["texts"] = append(p.plan["texts"].([]any), map[string]any{"label": label, "text": value})
	return p
}

func (p *replyPlan) check(t *testing.T) FixtureReplyCheckReport {
	t.Helper()
	input, err := json.Marshal(p.plan)
	if err != nil {
		t.Fatal(err)
	}
	report, err := CheckFixtureReplies(input)
	if err != nil {
		t.Fatalf("check the plan: %v", err)
	}
	return report
}

// blockListAnswer is a GET /api/v2/comments/{id}/body answer of id holding blocks, each an id
// and its text.
func blockListAnswer(id string, blocks ...string) map[string]any {
	listed := []map[string]any{}
	for index := 0; index+1 < len(blocks); index += 2 {
		listed = append(listed, map[string]any{"id": blocks[index], "from": 0, "to": 0, "text": blocks[index+1]})
	}
	return map[string]any{"id": id, "body": "", "indexed": true, "blocks": listed}
}

func onlyReply(t *testing.T, report FixtureReplyCheckReport) fixtureReplyResult {
	t.Helper()
	if len(report.Replies) != 1 {
		t.Fatalf("replies = %+v, want one", report.Replies)
	}
	return report.Replies[0]
}

// One copied block with the reply's excerpt is the reply's block under the copy's id, remapped
// where the source's id differs. Control: answer the source's id (chooseFixtureReplyBlock), and
// the b7 row answers b7.
func TestFixtureReplyPlanAnswersTheCopysIDOfTheOneMatch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		source   string
		remapped bool
	}{{"b2", false}, {"b7", true}} {
		report := newReplyPlan("First paragraph.\n\n"+quotedTwice).reply(row.source, quotedTwice).check(t)
		got := onlyReply(t, report)
		want := fixtureReplyResult{SourceID: got.SourceID, Status: "matched", SourceBlockID: row.source, CopyBlockID: "b2", Remapped: row.remapped}
		if got != want || report.Stopped() {
			t.Fatalf("reply = %+v, want %+v (stopped %t)", got, want, report.Stopped())
		}
		if report.Counts.Matched != 1 || report.Counts.Remapped != map[bool]int{false: 0, true: 1}[row.remapped] {
			t.Fatalf("counts = %+v", report.Counts)
		}
	}
}

// More than one copied block with the reply's excerpt waits on the parent's whole list, and the
// list decides by position: every source id maps to the copy's id at its place. Control: take
// the first match (chooseFixtureReplyBlock), and the pending row answers b1.
func TestFixtureReplyPlanDecidesDuplicatesByTheWholeListsPosition(t *testing.T) {
	t.Parallel()
	body := "Same words.\n\nSame words."
	pending := newReplyPlan(body).reply("b5", "Same words.")
	report := pending.check(t)
	if got := onlyReply(t, report); got.Status != "pending_whole_list" || got.CopyBlockID != "" || !report.Stopped() || report.Counts.Pending != 1 {
		t.Fatalf("reply = %+v, counts %+v, want pending_whole_list", got, report.Counts)
	}
	report = pending.wholeList(blockListAnswer(pending.parentSource, "b4", "Same words.", "b5", "Same words.")).check(t)
	got := onlyReply(t, report)
	if got.Status != "matched" || got.CopyBlockID != "b2" || !got.Remapped || report.Stopped() {
		t.Fatalf("reply = %+v, want b5 matched as b2", got)
	}
	want := []fixtureBlockMapping{{Source: "b4", Copy: "b1"}, {Source: "b5", Copy: "b2"}}
	if len(report.WholeLists) != 1 || report.WholeLists[0].Status != "matched" || !reflect.DeepEqual(report.WholeLists[0].Blocks, want) {
		t.Fatalf("whole lists = %+v, want %v", report.WholeLists, want)
	}
}

// Each failure of the whole-list match is a named stop of the list and of the replies it decides.
// Each row's control is the check its stop names: drop it, and the row matches.
func TestFixtureReplyPlanStopsEachWholeListThatDoesNotMatch(t *testing.T) {
	t.Parallel()
	body := "Line one\nline two.\n\nSame words.\n\nSame words."
	rows := []struct {
		name, block string
		answer      func(id string) any
		stop        string
	}{
		{"not indexed", "b5", func(id string) any {
			answer := blockListAnswer(id, "b1", "Line one\nline two.", "b4", "Same words.", "b5", "Same words.")
			answer["indexed"] = false
			return answer
		}, wholeListEmpty},
		{"no blocks", "b5", func(id string) any { return blockListAnswer(id) }, wholeListEmpty},
		{"another comment", "b5", func(string) any {
			return blockListAnswer(uuid.NewString(), "b1", "Line one\nline two.", "b4", "Same words.", "b5", "Same words.")
		}, wholeListInvalid},
		{"an id named twice", "b5", func(id string) any {
			return blockListAnswer(id, "b1", "Line one\nline two.", "b5", "Same words.", "b5", "Same words.")
		}, wholeListInvalid},
		{"no indexed member", "b5", func(id string) any {
			answer := blockListAnswer(id, "b1", "Line one\nline two.", "b4", "Same words.", "b5", "Same words.")
			delete(answer, "indexed")
			return answer
		}, wholeListInvalid},
		{"not an object", "b5", func(string) any { return []string{"b1"} }, wholeListInvalid},
		{"one block fewer", "b5", func(id string) any {
			return blockListAnswer(id, "b4", "Same words.", "b5", "Same words.")
		}, wholeListDiffers},
		{"other text", "b5", func(id string) any {
			return blockListAnswer(id, "b1", "Line one line two.", "b4", "Same words.", "b5", "Same words.")
		}, wholeListDiffers},
		{"the reply's id absent", "b6", func(id string) any {
			return blockListAnswer(id, "b1", "Line one\nline two.", "b4", "Same words.", "b5", "Same words.")
		}, wholeListIDAbsent},
		{"a position that is no match", "b1", func(id string) any {
			return blockListAnswer(id, "b1", "Line one\nline two.", "b4", "Same words.", "b5", "Same words.")
		}, replyStopNotAMatch},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			plan := newReplyPlan(body)
			plan.reply(row.block, "Same words.").wholeList(row.answer(plan.parentSource))
			report := plan.check(t)
			got := onlyReply(t, report)
			if got.Status != "stop" || got.Stop != row.stop || got.CopyBlockID != "" || !report.Stopped() || report.Counts.Stops[row.stop] == 0 {
				t.Fatalf("reply = %+v, counts %+v, want stop %s", got, report.Counts, row.stop)
			}
		})
	}
}

// The answer's texts take the copy's one line ending before they are compared, and a single match
// the whole list places elsewhere stops. Control: compare the answer's texts as written
// (matchWholeList's pmdoc.LineFeeds), and the first case stops WHOLE_LIST_DIFFERS.
func TestFixtureReplyPlanRewritesLineEndingsAndHoldsASingleMatchToTheList(t *testing.T) {
	t.Parallel()
	plan := newReplyPlan("Line one\nline two.\n\nOther words.")
	plan.reply("b2", "Other words.").wholeList(blockListAnswer(plan.parentSource, "b1", "Line one\r\nline two.", "b2", "Other words."))
	if got := onlyReply(t, plan.check(t)); got.Status != "matched" || got.CopyBlockID != "b2" {
		t.Fatalf("reply = %+v, want matched as b2", got)
	}
	plan = newReplyPlan("Line one\nline two.\n\nOther words.")
	plan.reply("b2", "Other words.").wholeList(blockListAnswer(plan.parentSource, "b2", "Line one\nline two.", "b1", "Other words."))
	if got := onlyReply(t, plan.check(t)); got.Stop != replyStopNotAMatch {
		t.Fatalf("reply = %+v, want %s", got, replyStopNotAMatch)
	}
}

// A message's whole list is its blocks route's answer, whose item is never read.
func TestFixtureReplyPlanReadsAMessagesBlocksWithoutItsItem(t *testing.T) {
	t.Parallel()
	body := "Same words.\n\nSame words."
	source, copied, replyID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	plan := map[string]any{
		"source_origins": []string{planSourceOrigin}, "copy_origins": []string{planCopyOrigin},
		"ids":     []map[string]string{{"kind": "message", "source": source, "target": copied}},
		"parents": []map[string]any{{"kind": "message", "source_id": source, "source_body": body, "source_sha256": fixtureDigest([]byte(body))}},
		"replies": []any{map[string]any{"kind": "message", "source_id": replyID, "reply_block": fixtureReplyBlockOf("message", source, "b3", "Same words.")}},
		"whole_lists": []any{map[string]any{"kind": "message", "source_id": source, "answer": map[string]any{
			"item": "an item the check never reads", "indexed": true, "blocks": []map[string]any{
				{"id": "b3", "type": "paragraph", "text": "Same words.", "ref": "r", "from": 0, "to": 11, "embedding": "none"},
				{"id": "b4", "type": "paragraph", "text": "Same words.", "ref": "r", "from": 13, "to": 24, "embedding": "none"},
			},
		}}},
		"texts": []any{}, "copy_lists": []any{},
	}
	input, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	report, err := CheckFixtureReplies(input)
	if err != nil {
		t.Fatal(err)
	}
	if got := onlyReply(t, report); got.Status != "matched" || got.CopyBlockID != "b1" || !got.Remapped {
		t.Fatalf("reply = %+v, want b3 matched as b1", got)
	}
}

// The strict excerpt test stands before and after the whole list: a removed or deleted block, no
// match, and an excerpt the copy's origins cut otherwise each stop. Control: drop the copy-origins
// comparison (chooseFixtureReplyBlock), and the origins row matches.
func TestFixtureReplyPlanStopsTheStrictCheck(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 470) + " " + planSourceOrigin + "/issues/COPY-1 and words past the cut."
	sourceExcerpt := refs.BlockExcerpt(long, text.ServerOrigins(planSourceOrigin, nil, nil))
	if sourceExcerpt == refs.BlockExcerpt(long, text.ServerOrigins(planCopyOrigin, nil, nil)) {
		t.Fatal("the long block's excerpt is the same under both origins")
	}
	for _, row := range []struct {
		name, body, block, excerpt, stop string
		change                           func(block map[string]any)
	}{
		{"no match", "First paragraph.", "b1", "Words the copy does not hold.", replyStopNoMatch, nil},
		{"removed", "First paragraph.", "b1", "First paragraph.", replyStopRemoved, func(block map[string]any) { block["removed"] = true }},
		{"deleted", "First paragraph.", "b1", "", replyStopDeleted, func(block map[string]any) { block["deleted_at"] = "2026-03-05T09:30:00Z" }},
		{"copy origins", long, "b1", sourceExcerpt, replyStopOrigins, nil},
		{"lone quote", "First paragraph.", "b1", "First paragraph.", replyStopInput, func(block map[string]any) { block["quote"] = "First" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan := newReplyPlan(row.body).reply(row.block, row.excerpt)
			if row.change != nil {
				row.change(plan.plan["replies"].([]any)[0].(map[string]any)["reply_block"].(map[string]any))
			}
			if got := onlyReply(t, plan.check(t)); got.Status != "stop" || got.Stop != row.stop {
				t.Fatalf("reply = %+v, want stop %s", got, row.stop)
			}
		})
	}
}

// A reply under an ask maps by the approved row's part id to the id the copy's fresh index gives
// that part, and a part the row does not name stops.
func TestFixtureReplyPlanMapsAskPartsByTheApprovedRow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		block, status, copied string
	}{{"b6", "matched", "b3"}, {"b2", "matched", "b2"}, {"b9", "stop", ""}} {
		source, copied := uuid.NewString(), uuid.NewString()
		excerpt := map[string]string{"b2": "REST", "b6": "gRPC", "b9": "gRPC"}[row.block]
		input, err := json.Marshal(map[string]any{
			"source_origins": []string{planSourceOrigin}, "copy_origins": []string{planCopyOrigin},
			"ids": []map[string]string{{"kind": "ask", "source": source, "target": copied}},
			"parents": []map[string]any{{"kind": "ask", "source_id": source, "ask": map[string]any{
				"id": source, "kind": "question", "question": "Which transport?", "state": "open", "multiple": false,
				"options": []map[string]any{{"id": "b2", "label": "REST"}, {"id": "b6", "label": "gRPC"}},
			}}},
			"replies":     []any{map[string]any{"kind": "comment", "source_id": uuid.NewString(), "reply_block": fixtureReplyBlockOf("ask", source, row.block, excerpt)}},
			"whole_lists": []any{}, "texts": []any{}, "copy_lists": []any{},
		})
		if err != nil {
			t.Fatal(err)
		}
		report, err := CheckFixtureReplies(input)
		if err != nil {
			t.Fatal(err)
		}
		got := onlyReply(t, report)
		if got.Status != row.status || got.CopyBlockID != row.copied || row.status == "stop" && got.Stop != replyStopAskPart {
			t.Fatalf("part %s: %+v, want %s %s", row.block, got, row.status, row.copied)
		}
	}
}

// The copy's own block list of an indexed parent equals the prediction, id and text, block for
// block, or stops. Control: compare ids alone (compareCopyList), and the text row is equal.
func TestFixtureReplyPlanComparesTheCopysOwnIDsWithThePrediction(t *testing.T) {
	t.Parallel()
	body := "First paragraph.\n\nSecond paragraph."
	for _, row := range []struct {
		name   string
		answer func(p *replyPlan) any
		stop   string
	}{
		{"equal", func(p *replyPlan) any {
			return blockListAnswer(p.parentCopy, "b1", "First paragraph.", "b2", "Second paragraph.")
		}, ""},
		{"other ids", func(p *replyPlan) any {
			return blockListAnswer(p.parentCopy, "b1", "First paragraph.", "b3", "Second paragraph.")
		}, copyListDiffers},
		{"other text", func(p *replyPlan) any {
			return blockListAnswer(p.parentCopy, "b1", "First paragraph.", "b2", "Second paragraph, edited.")
		}, copyListDiffers},
		{"one block more", func(p *replyPlan) any {
			return blockListAnswer(p.parentCopy, "b1", "First paragraph.", "b2", "Second paragraph.", "b3", "Third.")
		}, copyListDiffers},
		{"owed its index", func(p *replyPlan) any { return blockListAnswer(p.parentCopy) }, copyListEmpty},
		{"the source comment", func(p *replyPlan) any {
			return blockListAnswer(p.parentSource, "b1", "First paragraph.", "b2", "Second paragraph.")
		}, copyListInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan := newReplyPlan(body)
			report := plan.copyList(row.answer(plan)).check(t)
			if len(report.CopyLists) != 1 || report.CopyLists[0].Stop != row.stop || (row.stop == "") != (report.CopyLists[0].Status == "equal") {
				t.Fatalf("copy lists = %+v, want stop %q", report.CopyLists, row.stop)
			}
			if report.Stopped() != (row.stop != "") {
				t.Fatalf("stopped = %t for stop %q", report.Stopped(), row.stop)
			}
		})
	}
}

// Every link with a `#b-` part, whatever its form, and every whole-document reference is listed;
// a block link is verified only where its parent's whole list matched, its id maps to itself and
// it pins nothing. Control: verify a link without the whole list (fixtureLinkScanner.unverified),
// and the unmatched row is verified.
func TestFixtureReplyPlanListsAndClassifiesEveryBlockLink(t *testing.T) {
	t.Parallel()
	plan := newReplyPlan("Kept words.\n\nMoved words.\n\nKept words, again.")
	plan.wholeList(blockListAnswer(plan.parentSource, "b1", "Kept words.", "b5", "Moved words.", "b3", "Kept words, again."))
	other := uuid.NewString()
	links := []struct {
		raw, status, reason, form string
	}{
		{"dispatch://COPY-1/comment/" + plan.parentCopy + "#b-b1", "verified", "", "dispatch"},
		{"dispatch://COPY-1/comment/" + plan.parentSource + "#b-b3", "verified", "", "dispatch"},
		{"dispatch://COPY-1/comment/" + plan.parentCopy + "#b-b5", "unverified", linkIDRemapped, "dispatch"},
		{"dispatch://COPY-1/comment/" + plan.parentCopy + "#b-b2", "unverified", linkIDAbsent, "dispatch"},
		{"dispatch://COPY-1/comment/" + plan.parentCopy + "#b-b1@v2", "unverified", linkBlockPin, "dispatch"},
		{"dispatch://COPY-1/comment/" + other + "#b-b1", "unverified", linkTargetUnmatched, "dispatch"},
		{"dispatch://COPY-1/spec#b-b1", "unverified", linkTargetUnmatched, "dispatch"},
		{"dispatch://COPY-1/artifact/notes@v3#b-b1", "unverified", linkNotParsed, "dispatch"},
		{"https://elsewhere.example/page#b-b1", "unverified", linkNotParsed, "url"},
		{"#b-b1", "unverified", linkNotParsed, "relative"},
		{"dispatch://COPY-1/spec", "reference", "", "dispatch"},
		{planSourceOrigin + "/issues/COPY-1/artifacts/notes?v=3", "reference", "", "url"},
		{"/issues/COPY-1/artifacts/notes", "reference", "", "relative"},
	}
	var body strings.Builder
	body.WriteString("A text that links ")
	for _, link := range links {
		body.WriteString("[here](" + link.raw + ") and ")
	}
	body.WriteString("a word#b-b9 and dispatch://COPY-1/comment/" + other + " and https://elsewhere.example/plain.")
	report := plan.text("COPY-1 comment x", body.String()).check(t)
	got := map[string]fixtureLinkResult{}
	for _, link := range report.Links {
		got[link.Raw] = link
	}
	for _, want := range links {
		link, found := got[want.raw]
		if !found || link.Status != want.status || link.Reason != want.reason || link.Form != want.form || link.Label != "COPY-1 comment x" {
			t.Errorf("%s: %+v, want %s %s %s", want.raw, link, want.status, want.reason, want.form)
		}
	}
	if word := got["word#b-b9"]; word.Status != "unverified" || word.Reason != linkNotParsed || word.BlockID != "b9" || word.Form != "relative" {
		t.Errorf("a #b- word: %+v", word)
	}
	if len(report.Links) != len(links)+1 {
		t.Errorf("links = %d, want %d: a link with neither a block nor a document is listed", len(report.Links), len(links)+1)
	}
	verified := got["dispatch://COPY-1/comment/"+plan.parentCopy+"#b-b1"]
	if verified.Kind != "block" || verified.Item != "comment" || verified.IssueKey != "COPY-1" || verified.ID != plan.parentCopy || verified.BlockID != "b1" {
		t.Errorf("a verified link reads %+v", verified)
	}
	if pinned := got["dispatch://COPY-1/comment/"+plan.parentCopy+"#b-b1@v2"]; pinned.BlockPin != 2 {
		t.Errorf("a pinned link reads %+v", pinned)
	}
	if spec := got["dispatch://COPY-1/spec"]; spec.Kind != "artifact" || spec.IssueKey != "COPY-1" || spec.ID != "spec" {
		t.Errorf("a spec reference reads %+v", spec)
	}
	if versioned := got[planSourceOrigin+"/issues/COPY-1/artifacts/notes?v=3"]; versioned.DocumentVersion != 3 || versioned.Host != "source.example" || versioned.Origin != "source" || versioned.ID != "notes" {
		t.Errorf("a versioned dashboard reference reads %+v", versioned)
	}
	if foreign := got["https://elsewhere.example/page#b-b1"]; foreign.Host != "elsewhere.example" || foreign.Origin != "" || foreign.BlockID != "b1" {
		t.Errorf("a foreign block link reads %+v", foreign)
	}
	if relative := got["/issues/COPY-1/artifacts/notes"]; relative.Kind != "artifact" || relative.ID != "notes" {
		t.Errorf("a relative document reference reads %+v", relative)
	}
	if report.Counts.Links != 11 || report.Counts.UnverifiedLinks != 9 || report.Counts.References != 3 {
		t.Errorf("counts = %+v", report.Counts)
	}
	if offset := strings.Index(body.String(), links[0].raw); verified.Offset != offset {
		t.Errorf("offset = %d, want %d", verified.Offset, offset)
	}
}

func TestFixtureReplyPlanReportsEachDocumentSlug(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		raw, document string
	}{
		{"dispatch://COPY-1/spec", "spec"},
		{"dispatch://COPY-1/artifact/notes#b-b1", "notes"},
		{planSourceOrigin + "/issues/COPY-1/artifacts/notes?v=3", "notes"},
		{"/issues/COPY-1/artifacts/notes", "notes"},
	} {
		t.Run(row.raw, func(t *testing.T) {
			report := newReplyPlan("Parent words.").text("scope scan", "[read]("+row.raw+")").check(t)
			if len(report.Links) != 1 {
				t.Fatalf("links = %+v, want one document reference", report.Links)
			}
			if link := report.Links[0]; link.Document != row.document || link.IssueKey != "COPY-1" {
				t.Fatalf("document target = %+v, want COPY-1/%s", link, row.document)
			}
		})
	}
}

// An input the command cannot read is an error, never a report.
func TestFixtureReplyPlanRefusesAnInputItCannotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(plan map[string]any)
	}{
		{"an unknown member", func(plan map[string]any) { plan["extra"] = true }},
		{"no copy origins", func(plan map[string]any) { plan["copy_origins"] = []string{} }},
		{"no texts", func(plan map[string]any) { delete(plan, "texts") }},
		{"a parent the map lacks", func(plan map[string]any) { plan["ids"] = []map[string]string{} }},
		{"a parent named twice", func(plan map[string]any) {
			plan["parents"] = append(plan["parents"].([]map[string]any), plan["parents"].([]map[string]any)[0])
		}},
		{"a list of an unknown parent", func(plan map[string]any) {
			plan["whole_lists"] = []any{map[string]any{"kind": "comment", "source_id": uuid.NewString(), "answer": map[string]any{}}}
		}},
		{"a list of an ask", func(plan map[string]any) {
			plan["copy_lists"] = []any{map[string]any{"kind": "ask", "source_id": uuid.NewString(), "answer": map[string]any{}}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan := newReplyPlan("First paragraph.")
			row.change(plan.plan)
			input, err := json.Marshal(plan.plan)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := CheckFixtureReplies(input); err == nil {
				t.Fatal("the input was read")
			}
		})
	}
	if _, err := CheckFixtureReplies([]byte(`{} {}`)); err == nil {
		t.Fatal("two values were read")
	}
}
