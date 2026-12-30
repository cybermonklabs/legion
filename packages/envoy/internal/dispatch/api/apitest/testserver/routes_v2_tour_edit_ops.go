//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("edit-ops", comparedAlone(editOpTourSteps)) }

// editOpTourSteps send each edit operation but an insert and a delete of a block, on /api/v2 and, in
// its Setup, on /api/v1: with no anchor in the document, with an open question and comment anchored in
// what it changes, and with both settled. So a difference says whether the operation or the anchor
// makes it. Each with anchors is sent again with a precondition on the document's content: such an
// edit is checked and written another way (docs.ApplyOps). Then one edit names each member of an edit
// that these leave out.
func editOpTourSteps() []TourStep {
	type operation struct {
		name    string
		op      func(table string) map[string]any
		removes bool
		summary string
	}
	operations := []operation{
		{name: "a cell reworded", op: func(string) map[string]any { return map[string]any{"op": "replace", "find": "lazy", "with": "sleepy"} }},
		{name: "a row taken out", removes: true, op: func(table string) map[string]any {
			return map[string]any{"op": "delete_row", "block": table, "index": 1}
		}},
		{name: "a column taken out", removes: true, op: func(table string) map[string]any {
			return map[string]any{"op": "delete_column", "block": table, "index": 1}
		}},
		{name: "a block moved", op: func(string) map[string]any {
			return map[string]any{"op": "move", "block": "way", "after": "The last words."}
		}},
		{name: "a block given another type", op: func(string) map[string]any {
			return map[string]any{"op": "retype", "block": "way", "type": "requirement"}
		}},
	}
	members := []operation{
		{name: "a line inserted before a block", op: func(string) map[string]any {
			return map[string]any{"op": "insert", "before": "block:way", "markdown": "A line before the callout."}
		}},
		{name: "a line inserted into a block", op: func(string) map[string]any {
			return map[string]any{"op": "insert", "into": "block:way", "markdown": "Then it turns north."}
		}},
		{name: "the second of three like words replaced", op: func(string) map[string]any {
			return map[string]any{"op": "replace", "find": "The", "with": "That", "occurrence": 1}
		}},
		{name: "a block given other attributes", op: func(string) map[string]any {
			return map[string]any{"op": "retype", "block": "way", "type": "callout", "attributes": map[string]any{"kind": "note", "title": "The way back"}}
		}},
		{name: "a cell reworded in a version with a summary", summary: "The dog sleeps.", op: func(string) map[string]any {
			return map[string]any{"op": "replace", "find": "lazy", "with": "sleepy"}
		}},
	}
	step := func(operation operation, anchors string, conditional bool) TourStep {
		name, status := operation.name, http.StatusOK
		if anchors != "" {
			name += " " + anchors
		}
		if conditional {
			name += " at a token of the document"
		}
		if operation.removes && anchors == "with open anchors" {
			status = http.StatusBadRequest
		}
		body := func(t *testing.T, tour *RouteTour) (document string, body map[string]any) {
			t.Helper()
			document, table := editedTourDocument(t, tour, anchors)
			body = map[string]any{"ops": []map[string]any{operation.op(table)}}
			if operation.summary != "" {
				body["summary"] = operation.summary
			}
			if conditional {
				body["precondition"] = map[string]any{"document": apitest.ReadDocumentPrecondition(t, tour.Handler, document).Token}
			}
			return document, body
		}
		return TourStep{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Name: name, Status: status,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				t.Helper()
				older, sent := body(t, tour)
				apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v1/artifacts/"+older+"/edits", sent, status)
				document, sent := body(t, tour)
				return TourRequest{Path: map[string]string{"id": document}, Body: sent, As: TourPerson("alice")}
			},
		}
	}
	var steps []TourStep
	for _, operation := range operations {
		steps = append(steps, step(operation, "", false))
		for _, anchors := range []string{"with open anchors", "with settled anchors"} {
			steps = append(steps, step(operation, anchors, false), step(operation, anchors, true))
		}
	}
	for _, operation := range members {
		steps = append(steps, step(operation, "", false))
	}
	return steps
}

// editedTourDocument answers a spec that holds editedTourSpec, and its table's block.
func editedTourDocument(t *testing.T, tour *RouteTour, anchors string) (document, table string) {
	t.Helper()
	alice, session := apitest.OutsidePerson("alice"), apitest.OutsideSession(apitest.TourSession)
	issue := apitest.CreateOutsideIssue(t, tour.Handler, tour.Project(t), "A spec whose blocks are edited", apitest.EditedTourSpec)
	AwaitSettled(t, tour.Database, issue.Spec)
	if anchors != "" {
		on := func(quote string) map[string]any { return map[string]any{"artifact": "spec", "quote": quote} }
		var asks, comments []string
		for _, quote := range []string{"brown fox", "goes west"} {
			asked := session.Must(t, tour.Handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks",
				map[string]any{"question": "Why " + quote + "?", "anchor": on(quote)}, http.StatusCreated)
			asks = append(asks, IdOf(t, "the anchored question", asked))
		}
		for _, quote := range []string{"The quick", "lazy dog"} {
			written := alice.Must(t, tour.Handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments",
				map[string]any{"body": "Say more about " + quote + ".", "anchor": on(quote)}, http.StatusCreated)
			comments = append(comments, IdOf(t, "the anchored comment", written))
		}
		if anchors == "with settled anchors" {
			for _, ask := range asks {
				tour.Answer(t, ask, "As it stands.")
			}
			for _, comment := range comments {
				alice.Must(t, tour.Handler, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", map[string]any{}, http.StatusOK)
			}
		}
		AwaitSettled(t, tour.Database, issue.Spec)
	}
	for _, block := range apitest.OutsideRead[[]model.ArtifactBlock](t, tour.Handler, "/api/v1/artifacts/"+issue.Spec+"/blocks") {
		if block.Type == "table" {
			return issue.Spec, block.ID
		}
	}
	t.Fatalf("the spec %s holds no table", issue.Spec)
	return "", ""
}
