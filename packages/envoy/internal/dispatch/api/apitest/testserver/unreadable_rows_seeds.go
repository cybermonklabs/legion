//go:build testhooks

package testserver

import (
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type unreadableRowShortWrite struct {
	Write UnreadableRowWrite
	Rows  apitest.UnreadableRowShortIDs
}

type UnreadableRowSeeds struct {
	T       *testing.T
	Rig     *PrivateProjectRig
	byRoute map[string]UnreadableRowWrite
}

func (s *UnreadableRowSeeds) Place(project string) apitest.UnreadableRowPlace {
	threads := s.Rig.Issue(s.T, project, "Rows a caller who may not read them writes to in "+project,
		map[string]any{"spec": "# Spec\n\nAlpha bravo charlie delta echo foxtrot golf hotel.\n"})
	apitest.UploadDocument(s.T, s.Rig.Handler, "/api/v1/issues/"+threads, "verification.md", apitest.TwoChecks)
	child := s.Rig.Issue(s.T, apitest.BrokerTestProject, "Records on the check of "+threads, map[string]any{"parent": threads})
	return apitest.UnreadableRowPlace{Project: project, Threads: threads, Child: child}
}

func (s *UnreadableRowSeeds) Comment(body string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		return SeededID(t, s.Rig.BrokerTokenRig, "comment", "/api/v1/issues/"+place.Threads+"/comments", map[string]any{"body": body}), ""
	}
}

func (s *UnreadableRowSeeds) Suggestion(word string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		return SeededID(t, s.Rig.BrokerTokenRig, "suggestion", "/api/v1/issues/"+place.Threads+"/comments", map[string]any{
			"body": "Say " + strings.ToUpper(word) + " instead.", "anchor": map[string]any{"artifact": "spec", "quote": word},
			"suggestion": map[string]string{"replace_with": strings.ToUpper(word)},
		}), ""
	}
}

func (s *UnreadableRowSeeds) ResolvedComment(body string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		id, _ := s.Comment(body)(t, place)
		apitest.RequireTaken(t, "resolve the comment "+id, s.Rig.AsPerson(t, http.MethodPost, "/api/v1/comments/"+id+"/resolve", map[string]any{}), http.StatusOK)
		return id, ""
	}
}

func (s *UnreadableRowSeeds) CommentBody(body string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		id, _ := s.Comment(body)(t, place)
		_, etag := CommentBodyRead(t, s.Rig.Handler, id)
		return id, etag
	}
}

func (s *UnreadableRowSeeds) Message(body string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		return SeededID(t, s.Rig.BrokerTokenRig, "message", "/api/v1/issues/"+place.Threads+"/messages", map[string]any{"body": body}), ""
	}
}

func (s *UnreadableRowSeeds) Result(onChild bool) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		issue := place.Threads
		if onChild {
			issue = place.Child
		}
		recorded := apitest.RecordResultAsSession(t, s.Rig.Handler, issue, apitest.BrokerTestSession, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
		if recorded.CheckIssueKey != place.Threads {
			t.Fatalf("the result %s recorded on %s is on the check of %s, want the check of %s", recorded.ID, issue, recorded.CheckIssueKey, place.Threads)
		}
		return recorded.ID, ""
	}
}

func (s *UnreadableRowSeeds) Question(words string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		return SeededID(t, s.Rig.BrokerTokenRig, "question", "/api/v1/issues/"+place.Threads+"/asks", map[string]any{
			"question": words, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}), ""
	}
}

func (s *UnreadableRowSeeds) ApprovalRequest(title string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		issue := apitest.CreatedIssue(t, "file "+title, s.Rig.AsPerson(t, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": place.Project, "title": title + " in " + place.Project, "spec": "# Spec\n\nA passage to approve.\n", "force": true,
		}))
		return OpenApprovalAsk(t, s.Rig.Handler, issue.PrimaryArtifactID), ""
	}
}

func (s *UnreadableRowSeeds) resolvedAsk(words string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		id, _ := s.Question(words)(t, place)
		apitest.RequireTaken(t, "resolve the ask "+id, s.Rig.AsPerson(t, http.MethodPost, "/api/v1/asks/"+id+"/resolve",
			map[string]any{"kind": "resolved", "reason": apitest.UnreadableRowReason}), http.StatusOK)
		return id, ""
	}
}

func (s *UnreadableRowSeeds) answeredAsk(words string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		id, _ := s.Question(words)(t, place)
		apitest.RequireTaken(t, "answer the ask "+id, s.Rig.AsPerson(t, http.MethodPost, "/api/v1/asks/"+id+"/answer",
			map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}), http.StatusOK)
		return id, ""
	}
}

func (s *UnreadableRowSeeds) retractedResult(onChild bool) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		id, _ := s.Result(onChild)(t, place)
		apitest.RequireTaken(t, "retract the result "+id, apitest.RetractAsSession(t, s.Rig.Handler, id, apitest.BrokerTestSession, apitest.UnreadableRowRetract), http.StatusCreated)
		return id, ""
	}
}

func (s *UnreadableRowSeeds) AcceptedSuggestion(word string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		id, _ := s.Suggestion(word)(t, place)
		apitest.RequireTaken(t, "accept the suggestion "+id, s.Rig.AsPerson(t, http.MethodPost, "/api/v1/comments/"+id+"/accept", map[string]any{}), http.StatusOK)
		return id, ""
	}
}

func (s *UnreadableRowSeeds) RouteWrites() []UnreadableRowWrite {
	writes := []UnreadableRowWrite{
		{Route: "PATCH /api/v1/comments/{id}", Method: http.MethodPatch, Path: "/api/v1/comments/{id}",
			Body: map[string]any{"body": apitest.UnreadableRowEdited}, RefusedBody: map[string]any{"body": 7},
			Missing: apicode.NotFound, Seed: s.Comment("A remark the v1 edit names.")},
		{Route: "PATCH /api/v2/comments/{id}", Method: http.MethodPatch, Path: "/api/v2/comments/{id}",
			Body: map[string]any{"body": apitest.UnreadableRowEdited}, RefusedBody: map[string]any{"body": 7},
			Missing: apicode.CommentNotFound, Seed: s.Comment("A remark the v2 edit names.")},
		{Route: "PUT /api/v2/comments/{id}/body", Method: http.MethodPut, Path: "/api/v2/comments/{id}/body",
			Body: map[string]any{"body": apitest.UnreadableRowEdited}, RefusedBody: map[string]any{"body": 7},
			Missing: apicode.CommentNotFound, Seed: s.CommentBody("A remark the body's replacement names.")},
		{Route: "DELETE /api/v1/comments/{id}", Method: http.MethodDelete, Path: "/api/v1/comments/{id}",
			RefusedBody: map[string]any{"actor": 7}, Missing: apicode.NotFound, Seed: s.Comment("A remark the v1 delete names.")},
		{Route: "DELETE /api/v2/comments/{id}", Method: http.MethodDelete, Path: "/api/v2/comments/{id}",
			RefusedBody: map[string]any{"actor": 7}, Missing: apicode.CommentNotFound, Seed: s.Comment("A remark the v2 delete names.")},
		{Route: "POST /api/v1/comments/{id}/resolve", Method: http.MethodPost, Path: "/api/v1/comments/{id}/resolve",
			Body: map[string]any{}, RefusedBody: map[string]any{"actor": 7}, namesSession: true, delegation: true,
			Missing: apicode.NotFound, Seed: s.Comment("A remark the v1 resolve names.")},
		{Route: "PUT /api/v2/comments/{id}/state resolved", Method: http.MethodPut, Path: "/api/v2/comments/{id}/state",
			Body: map[string]any{"state": "resolved"}, RefusedBody: map[string]any{"state": "resolved", "actor": 7}, namesSession: true, delegation: true,
			Missing: apicode.CommentNotFound, Seed: s.Comment("A remark the v2 resolve names.")},
		{Route: "POST /api/v1/comments/{id}/accept", Method: http.MethodPost, Path: "/api/v1/comments/{id}/accept",
			Body: map[string]any{}, RefusedBody: map[string]any{"actor": 7},
			Missing: apicode.NotFound, Seed: s.Suggestion("bravo")},
		{Route: "PUT /api/v2/comments/{id}/state accepted", Method: http.MethodPut, Path: "/api/v2/comments/{id}/state",
			Body: map[string]any{"state": "accepted"}, RefusedBody: map[string]any{"state": "accepted", "actor": 7}, delegation: true,
			Missing: apicode.CommentNotFound, Seed: s.Suggestion("delta")},
		{Route: "POST /api/v1/comments/{id}/reject", Method: http.MethodPost, Path: "/api/v1/comments/{id}/reject",
			Body: map[string]any{}, RefusedBody: map[string]any{"actor": 7},
			Missing: apicode.NotFound, Seed: s.Suggestion("foxtrot")},
		{Route: "PUT /api/v2/comments/{id}/state rejected", Method: http.MethodPut, Path: "/api/v2/comments/{id}/state",
			Body: map[string]any{"state": "rejected"}, RefusedBody: map[string]any{"state": "rejected", "actor": 7}, delegation: true,
			Missing: apicode.CommentNotFound, Seed: s.Suggestion("hotel")},
		{Route: "POST /api/v1/comments/{id}/reopen", Method: http.MethodPost, Path: "/api/v1/comments/{id}/reopen",
			Body: map[string]any{}, RefusedBody: map[string]any{"actor": 7},
			Missing: apicode.NotFound, Seed: s.ResolvedComment("A remark the v1 reopen names.")},
		{Route: "PUT /api/v2/comments/{id}/state open", Method: http.MethodPut, Path: "/api/v2/comments/{id}/state",
			Body: map[string]any{"state": "open"}, RefusedBody: map[string]any{"state": "open", "actor": 7}, delegation: true,
			Missing: apicode.CommentNotFound, Seed: s.ResolvedComment("A remark the v2 reopen names.")},
		{Route: "PATCH /api/v1/messages/{id}", Method: http.MethodPatch, Path: "/api/v1/messages/{id}",
			Body: map[string]any{"body": apitest.UnreadableRowEdited}, RefusedBody: map[string]any{"body": 7},
			Missing: apicode.NotFound, Seed: s.Message("A note the v1 edit names.")},
		{Route: "PATCH /api/v2/messages/{id}", Method: http.MethodPatch, Path: "/api/v2/messages/{id}",
			Body: map[string]any{"body": apitest.UnreadableRowEdited}, RefusedBody: map[string]any{"body": 7},
			Missing: apicode.MessageNotFound, Seed: s.Message("A note the v2 edit names.")},
		{Route: "DELETE /api/v1/messages/{id}", Method: http.MethodDelete, Path: "/api/v1/messages/{id}",
			RefusedBody: map[string]any{"actor": 7}, Missing: apicode.NotFound, Seed: s.Message("A note the v1 delete names.")},
		{Route: "DELETE /api/v2/messages/{id}", Method: http.MethodDelete, Path: "/api/v2/messages/{id}",
			RefusedBody: map[string]any{"actor": 7}, Missing: apicode.MessageNotFound, Seed: s.Message("A note the v2 delete names.")},
		{Route: "POST /api/v1/results/{id}/retract", Method: http.MethodPost, Path: "/api/v1/results/{id}/retract",
			Body: map[string]any{"reason": apitest.UnreadableRowRetract}, RefusedBody: map[string]any{"reason": 7}, namesSession: true,
			Missing: apicode.ResultNotFound, Seed: s.Result(false)},
		{Route: "POST /api/v1/results/{id}/retract, recorded on the public child against its parent's check", Method: http.MethodPost, Path: "/api/v1/results/{id}/retract",
			Body: map[string]any{"reason": apitest.UnreadableRowRetract}, RefusedBody: map[string]any{"reason": 7}, namesSession: true,
			Missing: apicode.ResultNotFound, Seed: s.Result(true)},
		{Route: "PUT /api/v2/results/{id}/state retracted", Method: http.MethodPut, Path: "/api/v2/results/{id}/state",
			Body: map[string]any{"state": "retracted", "reason": apitest.UnreadableRowRetract}, RefusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			Missing: apicode.ResultNotFound, Seed: s.Result(false)},
		{Route: "PUT /api/v2/results/{id}/state retracted, recorded on the public child against its parent's check", Method: http.MethodPut, Path: "/api/v2/results/{id}/state",
			Body: map[string]any{"state": "retracted", "reason": apitest.UnreadableRowRetract}, RefusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			Missing: apicode.ResultNotFound, Seed: s.Result(true)},
		{Route: "PATCH /api/v1/asks/{id}", Method: http.MethodPatch, Path: "/api/v1/asks/{id}",
			Body: map[string]any{"question": "Which way, reworded through /api/v1?"}, RefusedBody: map[string]any{"question": 7}, namesSession: true,
			Missing: apicode.NotFound, Seed: s.Question("Which way does the v1 reword take?")},
		{Route: "PATCH /api/v2/asks/{id} question", Method: http.MethodPatch, Path: "/api/v2/asks/{id}",
			Body: map[string]any{"question": "Which way, reworded through /api/v2?"}, RefusedBody: map[string]any{"question": 7}, namesSession: true,
			Missing: apicode.AskNotFound, Seed: s.Question("Which way does the v2 reword take?")},
		{Route: "PUT /api/v1/asks/{id}/asked-of", Method: http.MethodPut, Path: "/api/v1/asks/{id}/asked-of",
			Body: map[string]any{"asked_of": apitest.BrokerTestPerson}, RefusedBody: map[string]any{"asked_of": 7}, PersonScope: true, PodDecision: true, restrictedLogin: true,
			Missing: apicode.NotFound, Seed: s.Question("Which way does the v1 hand-on take?")},
		{Route: "PATCH /api/v2/asks/{id} asked_of", Method: http.MethodPatch, Path: "/api/v2/asks/{id}",
			Body: map[string]any{"asked_of": apitest.BrokerTestPerson}, RefusedBody: map[string]any{"asked_of": 7}, bodyPersonScope: true,
			Missing: apicode.AskNotFound, Seed: s.Question("Which way does the v2 hand-on take?")},
		{Route: "POST /api/v1/asks/{id}/answer", Method: http.MethodPost, Path: "/api/v1/asks/{id}/answer",
			Body:        map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil},
			RefusedBody: map[string]any{"selected": "Yes", "expected_edited_at": nil}, PersonScope: true, approveOnly: true, PodDecision: true,
			Missing: apicode.NotFound, Seed: s.Question("Which way does the v1 answer take?")},
		{Route: "PUT /api/v2/asks/{id}/state answered", Method: http.MethodPut, Path: "/api/v2/asks/{id}/state",
			Body:        map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil},
			RefusedBody: map[string]any{"state": "answered", "selected": "Yes", "expected_edited_at": nil}, approveOnly: true, bodyPersonScope: true,
			Missing: apicode.AskNotFound, Seed: s.Question("Which way does the v2 answer take?")},
		{Route: "POST /api/v1/asks/{id}/resolve", Method: http.MethodPost, Path: "/api/v1/asks/{id}/resolve",
			Body: map[string]any{"kind": "resolved", "reason": apitest.UnreadableRowReason}, RefusedBody: map[string]any{"kind": "resolved", "reason": 7}, namesSession: true,
			Missing: apicode.NotFound, Seed: s.ApprovalRequest("The v1 resolve's approval request")},
		{Route: "PUT /api/v2/asks/{id}/state resolved", Method: http.MethodPut, Path: "/api/v2/asks/{id}/state",
			Body: map[string]any{"state": "resolved", "reason": apitest.UnreadableRowReason}, RefusedBody: map[string]any{"state": "resolved", "reason": 7}, namesSession: true,
			Missing: apicode.AskNotFound, Seed: s.ApprovalRequest("The v2 resolve's approval request")},
		{Route: "PUT /api/v2/asks/{id}/state retracted", Method: http.MethodPut, Path: "/api/v2/asks/{id}/state",
			Body: map[string]any{"state": "retracted", "reason": apitest.UnreadableRowReason}, RefusedBody: map[string]any{"state": "retracted", "reason": 7}, namesSession: true,
			Missing: apicode.AskNotFound, Seed: s.ApprovalRequest("The v2 retraction's approval request")},
		{Route: "POST /api/v1/asks/{id}/decline", Method: http.MethodPost, Path: "/api/v1/asks/{id}/decline",
			Body: map[string]any{"note": apitest.UnreadableRowDecline}, RefusedBody: map[string]any{"note": 7}, PersonScope: true, PodDecision: true,
			Missing: apicode.NotFound, Seed: s.Question("Which way does the v1 decline take?")},
		{Route: "PUT /api/v2/asks/{id}/state declined", Method: http.MethodPut, Path: "/api/v2/asks/{id}/state",
			Body: map[string]any{"state": "declined", "reason": apitest.UnreadableRowDecline}, RefusedBody: map[string]any{"state": "declined", "reason": 7}, bodyPersonScope: true,
			Missing: apicode.AskNotFound, Seed: s.Question("Which way does the v2 decline take?")},
	}
	s.byRoute = make(map[string]UnreadableRowWrite, len(writes))
	for _, write := range writes {
		s.byRoute[write.Route] = write
	}
	return writes
}

// CheckInWrites are the writes of an issue's check-in, which hide a row as the other routes that
// declare HidesRow do and are named by the issue's key.
func (s *UnreadableRowSeeds) CheckInWrites() []UnreadableRowWrite {
	return []UnreadableRowWrite{
		{Route: "PUT /api/v2/issues/{key}/check-in", Method: http.MethodPut, Path: "/api/v2/issues/{key}/check-in",
			Body: map[string]any{"interval_hours": 4}, PersonScope: true, Missing: apicode.IssueNotFound, Seed: s.CheckIn("The changed check-in's issue")},
		{Route: "DELETE /api/v2/issues/{key}/check-in", Method: http.MethodDelete, Path: "/api/v2/issues/{key}/check-in",
			PersonScope: true, Missing: apicode.IssueNotFound, Seed: s.CheckIn("The removed check-in's issue")},
	}
}

// CheckIn seeds an issue of its own, since an issue holds one check-in, with a check-in that the
// person turns on, and names that issue.
func (s *UnreadableRowSeeds) CheckIn(title string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		issue := s.Rig.Issue(t, place.Project, title+" in "+place.Project, map[string]any{"spec": "# Spec\n\nAn issue with a check-in.\n"})
		thread := SeededID(t, s.Rig.BrokerTokenRig, "comment", "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Report here."})
		apitest.RequireTaken(t, "turn on the check-in of "+issue, s.Rig.AsPerson(t, http.MethodPut, "/api/v2/issues/"+issue+"/check-in",
			map[string]any{"thread_id": thread, "session_id": apitest.BrokerTestSession}), http.StatusCreated)
		return issue, ""
	}
}

func (s *UnreadableRowSeeds) As(route, row string, seed apitest.UnreadableRowSeed) UnreadableRowWrite {
	write, found := s.byRoute[route]
	if !found {
		s.T.Fatalf("no write of %s", route)
	}
	write.Route, write.Seed = route+", "+row, seed
	return write
}

func (s *UnreadableRowSeeds) Seed(writes []UnreadableRowWrite, place apitest.UnreadableRowPlace) []apitest.UnreadableRowSeeded {
	rows := make([]apitest.UnreadableRowSeeded, len(writes))
	for index, write := range writes {
		rows[index].Id, rows[index].IfMatch = write.Seed(s.T, place)
	}
	return rows
}

func (s *UnreadableRowSeeds) Rows(writes []UnreadableRowWrite, private, public apitest.UnreadableRowPlace) []apitest.UnreadableRowPlaces {
	podPlace := s.Place(apitest.PrivateTestProject)
	rows := make([]apitest.UnreadableRowPlaces, len(writes))
	for index, write := range writes {
		rows[index].Private.Id, rows[index].Private.IfMatch = write.Seed(s.T, private)
		rows[index].Public.Id, rows[index].Public.IfMatch = write.Seed(s.T, public)
		rows[index].Pod.Id, rows[index].Pod.IfMatch = write.Seed(s.T, podPlace)
	}
	return rows
}

func (s *UnreadableRowSeeds) Stored(private apitest.UnreadableRowPlace) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded) {
	var writes []UnreadableRowWrite
	for _, route := range []string{
		"POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/resolve", "POST /api/v1/asks/{id}/decline",
		"PUT /api/v2/asks/{id}/state answered", "PUT /api/v2/asks/{id}/state resolved", "PUT /api/v2/asks/{id}/state retracted",
		"PUT /api/v2/asks/{id}/state declined",
	} {
		writes = append(writes,
			s.As(route, "of an ask resolved already", s.resolvedAsk("Which way, settled before "+route+"?")),
			s.As(route, "of an ask answered already", s.answeredAsk("Which way, answered before "+route+"?")))
	}
	for _, route := range []string{"PATCH /api/v1/asks/{id}", "PATCH /api/v2/asks/{id} question", "PUT /api/v1/asks/{id}/asked-of", "PATCH /api/v2/asks/{id} asked_of"} {
		writes = append(writes, s.As(route, "of an ask no longer open", s.resolvedAsk("Which way, closed before "+route+"?")))
	}
	for _, route := range []string{"POST /api/v1/results/{id}/retract", "PUT /api/v2/results/{id}/state retracted"} {
		writes = append(writes, s.As(route, "of a result retracted already", s.retractedResult(false)))
	}
	return writes, s.Seed(writes, private)
}

func (s *UnreadableRowSeeds) Reverse(private, public apitest.UnreadableRowPlace) ([]UnreadableRowWrite, [][2]apitest.UnreadableRowSeeded) {
	reverseChild := s.Rig.Issue(s.T, apitest.PrivateTestProject, "Records on the check of "+public.Threads, map[string]any{"parent": public.Threads})
	reverseResult := func(t *testing.T, _ apitest.UnreadableRowPlace) (string, string) {
		recorded := apitest.RecordResultAsSession(t, s.Rig.Handler, reverseChild, apitest.BrokerTestSession, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
		if recorded.CheckIssueKey != public.Threads {
			t.Fatalf("the result %s recorded on %s is on the check of %s, want the check of %s", recorded.ID, reverseChild, recorded.CheckIssueKey, public.Threads)
		}
		return recorded.ID, ""
	}
	const onPrivateIssue = "recorded on a private issue against a public issue's check"
	writes := []UnreadableRowWrite{
		s.As("POST /api/v1/results/{id}/retract", onPrivateIssue, reverseResult),
		s.As("PUT /api/v2/results/{id}/state retracted", onPrivateIssue, reverseResult),
	}
	rows := make([][2]apitest.UnreadableRowSeeded, len(writes))
	for index, write := range writes {
		for at := range rows[index] {
			rows[index][at].Id, rows[index][at].IfMatch = write.Seed(s.T, private)
		}
	}
	return writes, rows
}

func unreadableRowApproved(write UnreadableRowWrite) UnreadableRowWrite {
	write.Body = maps.Clone(write.Body)
	write.Body["selected"] = []string{docs.ApprovalOptionApprove}
	return write
}

func (s *UnreadableRowSeeds) Approve(private apitest.UnreadableRowPlace) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded) {
	writes := []UnreadableRowWrite{
		unreadableRowApproved(s.As("POST /api/v1/asks/{id}/answer", "of an approval request, approved", s.ApprovalRequest("The v1 approve-only answer's approval request"))),
		unreadableRowApproved(s.As("PUT /api/v2/asks/{id}/state answered", "of an approval request, approved", s.ApprovalRequest("The v2 approve-only answer's approval request"))),
		s.As("POST /api/v1/asks/{id}/resolve", "of an approval request", s.ApprovalRequest("The v1 approve-only resolve's approval request")),
		s.As("PUT /api/v2/asks/{id}/state resolved", "of an approval request", s.ApprovalRequest("The v2 approve-only resolve's approval request")),
	}
	return writes, s.Seed(writes, private)
}

func unreadableRowBlank(write UnreadableRowWrite, member string) UnreadableRowWrite {
	write.Body = maps.Clone(write.Body)
	write.Body[member] = "   "
	return write
}

func (s *UnreadableRowSeeds) Order(private apitest.UnreadableRowPlace) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded) {
	writes := []UnreadableRowWrite{
		unreadableRowBlank(s.As("PUT /api/v2/results/{id}/state retracted", "with a blank reason", s.Result(false)), "reason"),
		unreadableRowBlank(s.As("PATCH /api/v1/comments/{id}", "with a blank body", s.Comment("A remark the v1 blank edit names.")), "body"),
		unreadableRowBlank(s.As("PATCH /api/v2/comments/{id}", "with a blank body", s.Comment("A remark the v2 blank edit names.")), "body"),
		unreadableRowBlank(s.As("PATCH /api/v1/messages/{id}", "with a blank body", s.Message("A note the v1 blank edit names.")), "body"),
		unreadableRowBlank(s.As("PATCH /api/v2/messages/{id}", "with a blank body", s.Message("A note the v2 blank edit names.")), "body"),
		s.As("PUT /api/v2/comments/{id}/state open", "of a thread open already", s.Comment("A remark open already.")),
		s.As("PUT /api/v2/comments/{id}/state resolved", "of a suggestion accepted already", s.AcceptedSuggestion("charlie")),
	}
	return writes, s.Seed(writes, private)
}

func (s *UnreadableRowSeeds) Answered(private apitest.UnreadableRowPlace) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded) {
	writes := []UnreadableRowWrite{
		s.As("POST /api/v1/asks/{id}/answer", "of a question answered already", s.answeredAsk("Which way, answered before the v1 answers of no reader?")),
		s.As("PUT /api/v2/asks/{id}/state answered", "of a question answered already", s.answeredAsk("Which way, answered before the v2 answers of no reader?")),
	}
	return writes, s.Seed(writes, private)
}

func (s *UnreadableRowSeeds) Keyed(private apitest.UnreadableRowPlace) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded, []string) {
	unlistedComment := func(body string) apitest.UnreadableRowSeed {
		return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
			created := s.Rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues/"+place.Threads+"/comments", map[string]any{"body": body}, "", ""), apitest.UnlistedPerson))
			apitest.RequireTaken(t, "the unlisted person's comment", created, http.StatusCreated)
			return apitest.DecodeBody[model.Comment](t, created).ID, ""
		}
	}
	const repeated = "repeated under its key once its caller no longer reads it"
	writes := []UnreadableRowWrite{
		s.As("PATCH /api/v1/comments/{id}", repeated, unlistedComment("A remark the unlisted person edits under a key through /api/v1.")),
		s.As("PATCH /api/v2/comments/{id}", repeated, unlistedComment("A remark the unlisted person edits under a key through /api/v2.")),
		s.As("POST /api/v1/comments/{id}/resolve", repeated, s.Comment("A remark resolved under a key through /api/v1.")),
		s.As("PUT /api/v2/comments/{id}/state resolved", repeated, s.Comment("A remark resolved under a key through /api/v2.")),
		s.As("POST /api/v1/comments/{id}/reopen", repeated, s.ResolvedComment("A remark reopened under a key through /api/v1.")),
		s.As("PUT /api/v2/comments/{id}/state open", repeated, s.ResolvedComment("A remark reopened under a key through /api/v2.")),
		s.As("PATCH /api/v1/asks/{id}", repeated, s.Question("Which way, reworded under a key through /api/v1?")),
		s.As("PATCH /api/v2/asks/{id} question", repeated, s.Question("Which way, reworded under a key through /api/v2?")),
		s.As("POST /api/v1/asks/{id}/answer", repeated, s.Question("Which way, answered under a key through /api/v1?")),
		s.As("POST /api/v1/asks/{id}/resolve", repeated, s.Question("Which way, resolved under a key through /api/v1?")),
		s.As("POST /api/v1/asks/{id}/decline", repeated, s.Question("Which way, declined under a key through /api/v1?")),
	}
	rows := make([]apitest.UnreadableRowSeeded, len(writes))
	keys := make([]string, len(writes))
	for index, write := range writes {
		rows[index].Id, rows[index].IfMatch = write.Seed(s.T, private)
		keys[index] = uuid.NewString()
		first := apitest.WithPerson(apitest.BrokerRequest(s.T, write.Method, strings.Replace(write.Path, "{id}", rows[index].Id, 1), write.Body, "", ""), apitest.UnlistedPerson)
		first.Header.Set(contracts.IdempotencyKeyHeader, keys[index])
		apitest.RequireTaken(s.T, write.Route+": the first request, while its caller reads the project", s.Rig.Serve(first), http.StatusOK)
	}
	return writes, rows, keys
}

func (s *UnreadableRowSeeds) KeyedApprove(private apitest.UnreadableRowPlace) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded) {
	writes := []UnreadableRowWrite{
		unreadableRowApproved(s.As("POST /api/v1/asks/{id}/answer", "of an approval request, approved under a key", s.ApprovalRequest("The v1 keyed approve-only answer's approval request"))),
		unreadableRowApproved(s.As("PUT /api/v2/asks/{id}/state answered", "of an approval request, approved under a key", s.ApprovalRequest("The v2 keyed approve-only answer's approval request"))),
	}
	return writes, s.Seed(writes, private)
}

func (s *UnreadableRowSeeds) Shared(public apitest.UnreadableRowPlace) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded) {
	const otherSession = "of a readable result, by a session that neither recorded it nor holds its claim"
	writes := []UnreadableRowWrite{
		s.As("POST /api/v1/results/{id}/retract", otherSession, s.Result(false)),
		s.As("PUT /api/v2/results/{id}/state retracted", otherSession, s.Result(false)),
	}
	return writes, s.Seed(writes, public)
}

func (s *UnreadableRowSeeds) SharedHidden(private apitest.UnreadableRowPlace) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded) {
	const (
		onPublicIssue          = "recorded on a public issue against the private project's check, by a session that neither recorded it nor holds its claim"
		retractedOnPublicIssue = "recorded on a public issue against the private project's check, retracted already, by a session that neither recorded it nor holds its claim"
		retractedOfHidden      = "of the private project, retracted already, by a session that neither recorded it nor holds its claim"
	)
	var writes []UnreadableRowWrite
	for _, route := range []string{"POST /api/v1/results/{id}/retract", "PUT /api/v2/results/{id}/state retracted"} {
		writes = append(writes, s.As(route, onPublicIssue, s.Result(true)), s.As(route, retractedOnPublicIssue, s.retractedResult(true)),
			s.As(route, retractedOfHidden, s.retractedResult(false)))
	}
	return writes, s.Seed(writes, private)
}

func (s *UnreadableRowSeeds) DirectMessage(t *testing.T, _ apitest.UnreadableRowPlace) (string, string) {
	sent := s.Rig.AsPerson(t, http.MethodPost, "/api/v1/agents/"+apitest.UnreadableRowRecipient+"/messages", map[string]any{"body": "A direct message to the session.", "delivery": "btw"})
	apitest.RequireTaken(t, "the owner's direct message", sent, http.StatusCreated)
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, sent).ID, ""
}

func (s *UnreadableRowSeeds) partylessMessage(t *testing.T, _ apitest.UnreadableRowPlace) (string, string) {
	id := uuid.NewString()
	apitest.SeedExec(t, s.Rig.Database, "a direct message with no node", `insert into messages (id, issue_key, author, body, target) values ($1::uuid, $2, $3::jsonb, $4, $5)`,
		id, nil, apitest.UnreadableRowOwnerAuthor, "A direct message an older build wrote.", "session:"+apitest.UnreadableRowRecipient)
	return id, ""
}

func (s *UnreadableRowSeeds) FileOf(session string) string {
	var file string
	if err := s.Rig.Database.Pool.QueryRow(s.T.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'notes-png', 'notes.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, session).Scan(&file); err != nil {
		s.T.Fatalf("store a file of %s's conversation: %v", session, err)
	}
	apitest.SeedExec(s.T, s.Rig.Database, "the file's version", `insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 1, '\x89504e47'::bytea, 'image/png', 4, repeat('0', 64), jsonb_build_array(jsonb_build_object('kind', 'session', 'id', $2::text)))`, file, session)
	return file
}

func (s *UnreadableRowSeeds) writeFileComment(t *testing.T, file, id string) {
	apitest.SeedExec(t, s.Rig.Database, "a comment on a conversation's file", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
		id, file, apitest.UnreadableRowOwnerAuthor, "A remark on the conversation's file.")
}

func (s *UnreadableRowSeeds) writeFileAsk(t *testing.T, file, id string) {
	apitest.SeedExec(t, s.Rig.Database, "an ask on a conversation's file", `insert into asks (id, artifact_id, author, question, options) values ($1::uuid, $2::uuid, $3::jsonb, $4, $5::jsonb)`,
		id, file, apitest.UnreadableRowOwnerAuthor, "Which way, on the conversation's file?", `[{"label":"Yes"},{"label":"No"}]`)
	apitest.SeedExec(t, s.Rig.Database, "the ask's opening event", `insert into events (artifact_id, seq, type, actor, payload, notify)
		values ($1::uuid, (select coalesce(max(seq), 0) + 1 from events where artifact_id = $1::uuid), 'ask.opened', $2::jsonb, jsonb_build_object('id', $3::text), false)`,
		file, apitest.UnreadableRowOwnerAuthor, id)
}

func (s *UnreadableRowSeeds) commentOn(file string) apitest.UnreadableRowSeed {
	return func(t *testing.T, _ apitest.UnreadableRowPlace) (string, string) {
		id := uuid.NewString()
		s.writeFileComment(t, file, id)
		return id, ""
	}
}

func (s *UnreadableRowSeeds) commentBodyOn(file string) apitest.UnreadableRowSeed {
	return func(t *testing.T, place apitest.UnreadableRowPlace) (string, string) {
		id, _ := s.commentOn(file)(t, place)
		_, etag := CommentBodyRead(t, s.Rig.Handler, id)
		return id, etag
	}
}

func (s *UnreadableRowSeeds) askOn(file string) apitest.UnreadableRowSeed {
	return func(t *testing.T, _ apitest.UnreadableRowPlace) (string, string) {
		id := uuid.NewString()
		s.writeFileAsk(t, file, id)
		return id, ""
	}
}

func (s *UnreadableRowSeeds) NoProject(private apitest.UnreadableRowPlace, file string) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded) {
	const noParties = "of a direct message with no parties"
	var writes []UnreadableRowWrite
	for _, route := range apitest.UnreadableRowMessageRoutes {
		writes = append(writes, s.As(route, apitest.UnreadableRowBetweenParties, s.DirectMessage), s.As(route, noParties, s.partylessMessage))
	}
	fileComment := s.commentOn(file)
	for _, route := range apitest.UnreadableRowCommentRoutes {
		writes = append(writes, s.As(route, "of a comment "+apitest.UnreadableRowOnFile, fileComment))
	}
	writes = append(writes, s.As("PUT /api/v2/comments/{id}/body", "of a comment "+apitest.UnreadableRowOnFile, s.commentBodyOn(file)))
	fileAsk := s.askOn(file)
	for _, route := range apitest.UnreadableRowAskRoutes {
		writes = append(writes, s.As(route, "of an ask "+apitest.UnreadableRowOnFile, fileAsk))
	}
	return writes, s.Seed(writes, private)
}

func (s *UnreadableRowSeeds) Control(private apitest.UnreadableRowPlace, file string) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded) {
	writes := []UnreadableRowWrite{
		s.As("PATCH /api/v1/messages/{id}", apitest.UnreadableRowBetweenParties+", by the session", s.DirectMessage),
		s.As("PATCH /api/v1/comments/{id}", "of a comment "+apitest.UnreadableRowOnFile+", by the conversation's session", s.commentOn(file)),
		s.As("PATCH /api/v1/asks/{id}", "of an ask "+apitest.UnreadableRowOnFile+", by the conversation's session", s.askOn(file)),
	}
	return writes, s.Seed(writes, private)
}

func (s *UnreadableRowSeeds) Sessions() {
	apitest.SeedExec(s.T, s.Rig.Database, "the filled session pairs", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(s.T, s.Rig.Database, "the sessions' pairs", `insert into session_projects (session_id, project_key) values ($1, $3), ($2, $3)`,
		apitest.UnreadableRowSesPub, apitest.UnreadableRowSesPubOwner, apitest.BrokerTestProject)
	apitest.SeedExec(s.T, s.Rig.Database, "the sessions' ties", `insert into session_owners (session_id, login) values ($1, $3), ($2, $4)`,
		apitest.UnreadableRowSesPub, apitest.UnreadableRowSesPubOwner, apitest.UnlistedPerson, apitest.BrokerTestPerson)
	apitest.SeedExec(s.T, s.Rig.Database, "the projects that the owner's session was let into", `insert into agent_sessions (id, project_key, target_project_keys) values ($1, $2, array[$2::text, $3::text])`,
		apitest.UnreadableRowSesPubOwner, apitest.BrokerTestProject, apitest.PrivateTestProject)
	SeedMember(s.T, s.Rig.Database, s.Rig.Deps, apitest.ListedPerson, "full", "")
}

func (s *UnreadableRowSeeds) writePartiedMessage(t *testing.T, id, author string, parties ...string) {
	actor := `{"kind":"user","id":"` + author + `"}`
	apitest.SeedExec(t, s.Rig.Database, "a direct message", `insert into messages (id, issue_key, author, body, target) values ($1::uuid, $2, $3::jsonb, $4, $5)`,
		id, nil, actor, "A direct message between a person and a session.", parties[len(parties)-1])
	apitest.SeedExec(t, s.Rig.Database, "the direct message's node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
		values ('message', $1, 'message', 'project', 'live', now(), $2::jsonb, 0, $3::text[])`, id, actor, parties)
}

func (s *UnreadableRowSeeds) partiedMessage(author string, parties ...string) apitest.UnreadableRowSeed {
	return func(t *testing.T, _ apitest.UnreadableRowPlace) (string, string) {
		id := uuid.NewString()
		s.writePartiedMessage(t, id, author, parties...)
		return id, ""
	}
}

func (s *UnreadableRowSeeds) Admitted(private apitest.UnreadableRowPlace) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded) {
	const ofAdmitted = "whose conversation every open viewer reads"
	admittedMessage := s.partiedMessage(apitest.UnreadableRowRestricted, "person:"+apitest.UnreadableRowRestricted, "session:"+apitest.UnreadableRowSesPub)
	admittedFile := s.FileOf(apitest.UnreadableRowSesPub)
	var writes []UnreadableRowWrite
	for _, route := range apitest.UnreadableRowMessageRoutes {
		writes = append(writes, s.As(route, "of a direct message "+ofAdmitted, admittedMessage))
	}
	for _, route := range apitest.UnreadableRowCommentRoutes {
		writes = append(writes, s.As(route, "of a comment on a file "+ofAdmitted, s.commentOn(admittedFile)))
	}
	writes = append(writes, s.As("PUT /api/v2/comments/{id}/body", "of a comment on a file "+ofAdmitted, s.commentBodyOn(admittedFile)))
	for _, route := range apitest.UnreadableRowAskRoutes {
		writes = append(writes, s.As(route, "of an ask on a file "+ofAdmitted, s.askOn(admittedFile)))
	}
	return writes, s.Seed(writes, private)
}

func (s *UnreadableRowSeeds) RefusedParty(private apitest.UnreadableRowPlace) ([]UnreadableRowWrite, []apitest.UnreadableRowSeeded, UnreadableRowWrite, apitest.UnreadableRowSeeded) {
	const ofRefusedParty = "of a direct message whose person party may not read its session"
	refusedPartyMessage := s.partiedMessage(apitest.UnlistedPerson, "person:"+apitest.UnlistedPerson, "session:"+apitest.UnreadableRowSesPubOwner)
	var writes []UnreadableRowWrite
	for _, route := range apitest.UnreadableRowMessageRoutes {
		writes = append(writes, s.As(route, ofRefusedParty, refusedPartyMessage))
	}
	rows := s.Seed(writes, private)
	control := s.As("PATCH /api/v1/messages/{id}", ofRefusedParty+", by the owner, who sees the private project", refusedPartyMessage)
	var controlRow apitest.UnreadableRowSeeded
	controlRow.Id, controlRow.IfMatch = control.Seed(s.T, private)
	return writes, rows, control, controlRow
}

func (s *UnreadableRowSeeds) Short(public apitest.UnreadableRowPlace, file string) []unreadableRowShortWrite {
	shortRows := func(seed apitest.UnreadableRowSeed, hide func(t *testing.T, id string)) apitest.UnreadableRowShortIDs {
		readable, _ := seed(s.T, public)
		rows := apitest.UnreadableRowShortIDs{Readable: readable, Hidden: apitest.ChosenID(readable[:8], 1)}
		hide(s.T, rows.Hidden)
		return rows
	}
	shortMessage := shortRows(s.Message("A note a short id names."), func(t *testing.T, id string) {
		s.writePartiedMessage(t, id, apitest.BrokerTestPerson, "person:"+apitest.BrokerTestPerson, "session:"+apitest.UnreadableRowConversation)
	})
	shortComment := shortRows(s.Comment("A remark a short id names."), func(t *testing.T, id string) { s.writeFileComment(t, file, id) })
	shortAsk := shortRows(s.resolvedAsk("Which way, named by a short id?"), func(t *testing.T, id string) { s.writeFileAsk(t, file, id) })
	return []unreadableRowShortWrite{
		{s.As("PATCH /api/v1/messages/{id}", "named by a short id", nil), shortMessage},
		{s.As("PATCH /api/v2/messages/{id}", "named by a short id", nil), shortMessage},
		{s.As("PATCH /api/v1/comments/{id}", "named by a short id", nil), shortComment},
		{s.As("PATCH /api/v2/comments/{id}", "named by a short id", nil), shortComment},
		{s.As("PATCH /api/v1/asks/{id}", "named by a short id", nil), shortAsk},
		{s.As("PATCH /api/v2/asks/{id} question", "named by a short id", nil), shortAsk},
	}
}
