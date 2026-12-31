//go:build testhooks

package testserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type AsOfWorld struct {
	Parent, child, other                                      string
	spec, notes, verification, Removed, handbook, withdrawn   string
	withdrawnDraft                                            string
	notesSlug, handbookSlug, uploadSlug                       string
	threadRoot, longComment                                   string
	delivered, editedMessage                                  string
	approval                                                  string
	since                                                     string
	Deleted                                                   map[string]string
	openQuestion, handbookAsk, deletedComment, deletedMessage string
	resolved                                                  string
	Hidden                                                    string
	parentOwner                                               model.SearchOwner
}

func SeedAsOfWorld(t *testing.T, handler http.Handler, database *store.Store) *AsOfWorld {
	t.Helper()
	w := &AsOfWorld{Deleted: map[string]string{}, since: apitest.DatabaseClock(t, database).Add(-time.Hour).Format(time.RFC3339)}

	for key, name := range map[string]string{apitest.AsOfProject: "The as-of world", apitest.AsOfOtherProject: "The other project"} {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": name}, "alice")
	}
	apitest.AsOfWrite(t, handler, http.MethodPut, "/api/v1/projects/"+apitest.AsOfProject+"/default-assignee", map[string]any{"assignee": "alice"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPut, "/api/v1/projects/"+apitest.AsOfOtherProject+"/default-assignee", map[string]any{"assignee": "bob"}, "alice")
	apitest.PublishGatedSteps(t, handler, apitest.AsOfProject, []string{model.GatedStepCriteria, model.GatedStepSpec})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": apitest.AsOfKeptPriority, "title": "Keep the record"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": apitest.AsOfAddedPriority, "title": "Answer the past"}, "alice")

	w.other = apitest.AsOfIssue(t, handler, map[string]any{
		"project": apitest.AsOfOtherProject, "title": "The other project's blocker", "spec": "The blocker's spec.\n",
	}).Key
	parent := apitest.AsOfIssue(t, handler, map[string]any{
		"project": apitest.AsOfProject, "title": "Read the past as it was", "labels": []string{"history"},
		"spec": "# Spec\n\nThe parent's spec, as first written.\n", "advances": []string{apitest.AsOfKeptPriority},
	})
	w.Parent, w.spec = parent.Key, parent.PrimaryArtifactID
	w.parentOwner = model.SearchOwner{Kind: "issue", Key: parent.Key, Title: "Read the past as it was", Status: "triage"}
	w.child = apitest.AsOfIssue(t, handler, map[string]any{
		"project": apitest.AsOfProject, "title": "A child that waits on the blocker", "parent": w.Parent,
		"blocked_by": []string{w.other}, "labels": []string{"child"},
	}).Key
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.Parent,
		map[string]any{"external_links": []map[string]string{{"url": apitest.AsOfExternalURL}}}, "alice")
	apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.child+"/claim", map[string]any{})

	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "The spec's second paragraph.\n"}},
		"summary": "The second version of the spec",
	}, "alice")
	w.withdrawnDraft = apitest.AsOfUpload(t, handler, "/api/v1/issues/"+w.child, "draft.md", "# Draft\n\nA draft withdrawn before the cut.\n").ID
	apitest.MarkDeleted(t, database, w.withdrawnDraft, 1)
	notes := apitest.AsOfUpload(t, handler, "/api/v1/issues/"+w.Parent, "notes.md", "# Notes\n\nThe notes as first written.\n")
	apitest.AsOfUpload(t, handler, "/api/v1/issues/"+w.Parent, "notes.md", "# Notes\n\nThe notes as written again before the cut.\n")
	w.notes, w.notesSlug = notes.ID, notes.Slug
	w.verification = apitest.AsOfUpload(t, handler, "/api/v1/issues/"+w.Parent, "verification.md", apitest.TwoChecks).ID
	recordedResult := RecordResult(t, handler, w.Parent, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{
		"surface": "cli", "run": "go test ./...", "observed": "ok",
	}))
	if recordedResult.Code != http.StatusCreated {
		t.Fatalf("record the check's result: status=%d body=%s", recordedResult.Code, recordedResult.Body.String())
	}
	w.Removed = apitest.AsOfUpload(t, handler, "/api/v1/issues/"+w.Parent, "Scratch", "").ID

	w.threadRoot = apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/comments",
		map[string]any{"body": "The " + apitest.AsOfSearchWord + " keeps its first log."}, "alice")).ID
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/comments",
		map[string]any{"body": "Bob answers the first log.", "reply_to": w.threadRoot}, "bob")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+w.threadRoot,
		map[string]any{"body": "The " + apitest.AsOfSearchWord + " keeps its first log, corrected before the cut."}, "alice")
	paragraph := strings.Repeat("ledger ", 3000)
	w.longComment = apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/comments",
		map[string]any{"body": "A long comment.\n\n" + paragraph + "\n\n" + paragraph}, "alice")).ID
	w.deletedComment = apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/comments",
		map[string]any{"body": "A note its author withdraws later: zebrafinch."}, "alice")).ID
	w.Deleted[w.deletedComment] = "zebrafinch"

	delivered := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/messages", map[string]any{
		"body": "Please check the past reads.", "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw",
	}, "alice"))
	if len(delivered.Deliveries) != 1 {
		t.Fatalf("the targeted message's deliveries = %+v, want one attempt", delivered.Deliveries)
	}
	if attempt := SettledMessageDelivery(t, database, delivered.ID, 1); attempt.State != "sent" {
		t.Fatalf("the targeted message's attempt = %+v, want sent", attempt)
	}
	w.delivered = delivered.ID
	if reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+w.delivered+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.AsOfListenerSession}, "attempt": 1, "body": "Checked: the past reads hold.",
	}); reply.Code != http.StatusCreated {
		t.Fatalf("the session's reply: status=%d body=%s", reply.Code, reply.Body.String())
	}
	w.editedMessage = apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/messages",
		map[string]any{"body": "The draft as first written: a sandpiper."}, "alice")).ID
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+w.editedMessage,
		map[string]any{"body": "The draft as edited before the cut: a " + apitest.AsOfEditedMessageWord + "."}, "alice")
	w.deletedMessage = apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/messages",
		map[string]any{"body": "A message its author withdraws later: kingfisher."}, "alice")).ID
	w.Deleted[w.deletedMessage] = "kingfisher"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/messages",
		map[string]any{"body": "Bob quotes it before it goes.", "in_reply_to": w.deletedMessage}, "bob")

	options := []map[string]string{{"label": "Yes"}, {"label": "No"}}
	question := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/asks",
		map[string]any{"question": "Read the issue first?", "options": options})).ID
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+question+"/answer", map[string]any{"selected": []string{"Yes"}}, "alice")
	w.openQuestion = apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/asks",
		map[string]any{"question": "Which cut do the reads test against?"})).ID
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+w.openQuestion,
		map[string]any{"snoozed_until": apitest.DatabaseClock(t, database).Add(48 * time.Hour).Format(time.RFC3339)}, "alice")
	summary := map[string]any{"summary": "Reads the past as it was."}
	requested := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/approval-requests", maps.Clone(summary)))
	w.approval = requested.Ask.ID
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/comments",
		map[string]any{"body": "Say which cut the reads answer.", "ask_id": w.approval}, "alice")
	apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/approval-requests", maps.Clone(summary))

	handbook := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects/"+apitest.AsOfProject+"/artifacts", map[string]string{
		"name": "handbook.md", "content": "# Handbook\n\nThe " + apitest.AsOfSearchWord + " handbook.\n",
	}, "alice")).Artifact
	w.handbook, w.handbookSlug = handbook.ID, handbook.Slug
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.handbook+"/comments",
		map[string]any{"body": "The handbook's first remark."}, "alice")
	w.handbookAsk = apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.handbook+"/asks",
		map[string]any{"question": "Does the handbook name the cut?"})).ID
	w.withdrawn = apitest.AsOfUpload(t, handler, "/api/v1/projects/"+apitest.AsOfProject, "withdrawn.md", "# Withdrawn\n\nA document withdrawn before the cut.\n").ID
	apitest.MarkDeleted(t, database, w.withdrawn, 1)
	upload := apitest.MultipartRequest(t, handler, "/api/v1/agents/"+apitest.AsOfAgentSession+"/artifacts", map[string]string{"name": "brief.txt"},
		"brief.txt", "text/plain", []byte("The brief as first sent."), "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload the agent's brief: status=%d body=%s", upload.Code, upload.Body.String())
	}
	w.uploadSlug = apitest.DecodeBody[apitest.UploadedArtifact](t, upload).Artifact.Slug
	return w
}

func (w *AsOfWorld) SeedHiddenComment(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	w.Hidden = apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/comments",
		map[string]any{"body": "The " + apitest.AsOfSearchWord + " notes its author keeps to herself."}, apitest.BrokerTestPerson)).ID
	apitest.ReserveForItsAuthor(t, database, graphstore.KindComment, w.Hidden)
}

func (w *AsOfWorld) SeedAnsweredThenResolved(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	w.resolved = apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/asks", map[string]any{
		"question": "Does the " + apitest.AsOfResolvedQuestionWord + " survey go first?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})).ID
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.resolved+"/answer",
		map[string]any{"selected": []string{"Yes"}, "text": "Yes, with the " + apitest.AsOfResolvedAnswerWord + " count beside it."}, "alice")

	var answered []byte
	if err := database.Pool.QueryRow(t.Context(), `
		select payload from events where type = 'ask.answered' and payload->>'id' = $1 order by id desc limit 1
	`, w.resolved).Scan(&answered); err != nil {
		t.Fatalf("read the answer's payload of the ask %s: %v", w.resolved, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(answered))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil {
		t.Fatalf("decode the answer's payload of the ask %s: %v", w.resolved, err)
	}
	resolution := model.AskResolution{Kind: "resolved", Reason: "Settled by the release before.",
		Actor: model.Actor{Kind: "user", ID: "alice"}, At: apitest.DatabaseClock(t, database)}
	payload["state"], payload["answer"], payload["resolution"] = asks.StateResolved, nil, resolution
	apitest.AppendAskEventAsAnEarlierRelease(t, database, w.Parent, "ask.resolved", payload)
	change := asks.Recorded(asks.StateResolved, nil, &resolution)
	change.Who, change.At, change.Event = resolution.Actor, resolution.At, graphstore.NoEvent
	apitest.SettleAskAsTheCatchUp(t, database, w.resolved, change)
}

func (w *AsOfWorld) WriteAfterTheCut(t *testing.T, database *store.Store, handler http.Handler) {
	t.Helper()
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+w.threadRoot,
		map[string]any{"body": "The " + apitest.AsOfSearchWord + " keeps its log, corrected after the cut."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+w.longComment, map[string]any{"body": "The long comment, cut short after the cut."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/comments",
		map[string]any{"body": "A " + apitest.AsOfTwoWordQuery + " note written after the cut."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/comments",
		map[string]any{"body": "Bob adds to the thread after the cut.", "reply_to": w.threadRoot}, "bob")
	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+w.deletedComment, nil, "alice")

	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/messages",
		map[string]any{"body": "A message written after the cut."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/messages", map[string]any{
		"body": "Please check the reads again after the cut.", "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw",
	}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/messages",
		map[string]any{"body": "Bob follows the checked reads up after the cut.", "in_reply_to": w.delivered}, "bob")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+w.editedMessage, map[string]any{"body": "The draft as edited after the cut: a ptarmigan."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/messages/"+w.deletedMessage, nil, "alice")

	later := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+w.Parent+"/asks", map[string]any{
		"question": "Is an ask made after the cut seen at it?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})).ID
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+later+"/answer", map[string]any{"selected": []string{"No"}}, "alice")
	apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.openQuestion+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Settled after the cut."})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.approval+"/answer", map[string]any{"selected": []string{"Approve"}}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+w.handbookAsk+"/answer", map[string]any{"text": "It does now."}, "alice")

	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.child, map[string]any{"status": "in_progress"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.child, map[string]any{"priority": 2}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.Parent, map[string]any{"title": "Read the past as it was, retitled after the cut"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.Parent, map[string]any{"advances": []string{apitest.AsOfKeptPriority, apitest.AsOfAddedPriority}}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.Parent, map[string]any{"advances": []string{apitest.AsOfAddedPriority}}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.Parent, map[string]any{"external_links": []map[string]string{}}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+w.child,
		map[string]any{"external_links": []map[string]string{{"url": apitest.AsOfExternalURL}}}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPut, "/api/v1/projects/"+apitest.AsOfProject+"/default-assignee", map[string]any{"assignee": "bob"}, "alice")
	apitest.PublishGatedSteps(t, handler, apitest.AsOfProject, []string{model.GatedStepSpec})

	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.spec+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A paragraph the spec gained after the cut.\n"}},
		"summary": "The spec after the cut",
	}, "alice")
	apitest.AsOfUpload(t, handler, "/api/v1/issues/"+w.Parent, "notes.md", "# Notes\n\nThe notes as written after the cut.\n")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.handbook+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "The handbook after the cut.\n"}},
		"summary": "The handbook after the cut",
	}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.handbook+"/comments", map[string]any{"body": "A remark after the cut."}, "alice")
	if again := apitest.MultipartRequest(t, handler, "/api/v1/agents/"+apitest.AsOfAgentSession+"/artifacts", map[string]string{"name": "brief.txt"},
		"brief.txt", "text/plain", []byte("The brief as sent again after the cut."), "alice"); again.Code != http.StatusCreated {
		t.Fatalf("upload the agent's brief again: status=%d body=%s", again.Code, again.Body.String())
	}
	if recorded := RecordResult(t, handler, w.Parent, apitest.ResultBody("k1", "fail", apitest.NewHeadCommit, map[string]any{"failed": 1})); recorded.Code != http.StatusCreated {
		t.Fatalf("record a result after the cut: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	apitest.UnmarkDeleted(t, database, w.withdrawn)
	apitest.UnmarkDeleted(t, database, w.withdrawnDraft)
	if removed := apitest.RemoveDocument(t, handler, w.Removed); removed.Code != http.StatusNoContent {
		t.Fatalf("remove the empty document: status=%d body=%s", removed.Code, removed.Body.String())
	}
}

func (w *AsOfWorld) hitOfTheParent(kind, id, snippet string) apitest.AsOfFixedSearchHit {
	return apitest.AsOfFixedSearchHit{
		Kind: kind, ID: id, Rank: 0.0014903130101375892, Snippet: snippet,
		Owner: w.parentOwner, Href: "/issues/" + w.Parent + "/" + kind + "s/" + id,
	}
}

type AsOfRow struct {
	Route  string
	Reads  func(w *AsOfWorld) []apitest.AsOfRead
	Window func(cut asof.Cut, then, asOf any) []string
}

func asOfOne(target func(w *AsOfWorld) string) func(w *AsOfWorld) []apitest.AsOfRead {
	return func(w *AsOfWorld) []apitest.AsOfRead { return []apitest.AsOfRead{{Target: target(w)}} }
}

func asOfSearchReads(path string) func(w *AsOfWorld) []apitest.AsOfRead {
	return func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{
				Target: path + "?" + url.Values{"q": {apitest.AsOfSearchWord}, "keywords_only": {"true"}}.Encode(),
				Hidden: true,
				FixedSearch: func(caller apitest.AsOfReader) []apitest.AsOfFixedSearchHit {
					comments := []apitest.AsOfFixedSearchHit{w.hitOfTheParent("comment", w.threadRoot,
						"The <mark>lighthouse</mark> keeps its first log, corrected before the cut.")}
					if caller.Login == apitest.BrokerTestPerson {
						comments = append(comments, w.hitOfTheParent("comment", w.Hidden,
							"The <mark>lighthouse</mark> notes its author keeps to herself."))
					}
					slices.SortFunc(comments, func(a, b apitest.AsOfFixedSearchHit) int { return strings.Compare(a.ID, b.ID) })
					return append(comments, apitest.AsOfFixedSearchHit{
						Kind: "document", ID: w.handbook, Rank: 0.0014903130101375892,
						Snippet: "# Handbook\n\nThe <mark>lighthouse</mark> handbook.\n",
						Owner: model.SearchOwner{
							Kind: "document", Project: apitest.AsOfProject, Slug: w.handbookSlug, ArtifactID: w.handbook, Name: "handbook.md",
						},
						Href: "/projects/" + apitest.AsOfProject + "/documents/" + w.handbookSlug + "?q=" + apitest.AsOfSearchWord,
					})
				},
				KnownMatches: func(caller apitest.AsOfReader) []apitest.AsOfKnownMatch {
					matches := []apitest.AsOfKnownMatch{
						{Field: "world.threadRoot", Kind: "comment", ID: w.threadRoot},
						{Field: "world.handbook", Kind: "document", ID: w.handbook},
					}
					if caller.Login == apitest.BrokerTestPerson {
						matches = append(matches, apitest.AsOfKnownMatch{Field: "world.hidden", Kind: "comment", ID: w.Hidden})
					}
					return matches
				},
			},
			{
				Target:      path + "?" + url.Values{"q": {apitest.AsOfTwoWordQuery}, "keywords_only": {"true"}}.Encode(),
				EmptySearch: true,
				FixedSearch: func(apitest.AsOfReader) []apitest.AsOfFixedSearchHit { return nil },
			},
			{
				Target: path + "?" + url.Values{"q": {apitest.AsOfEditedMessageWord}, "keywords_only": {"true"}}.Encode(),
				FixedSearch: func(apitest.AsOfReader) []apitest.AsOfFixedSearchHit {
					return []apitest.AsOfFixedSearchHit{w.hitOfTheParent("message", w.editedMessage,
						"The draft as edited before the cut: a <mark>plover</mark>.")}
				},
				KnownMatches: func(apitest.AsOfReader) []apitest.AsOfKnownMatch {
					return []apitest.AsOfKnownMatch{{Field: "world.editedMessage", Kind: "message", ID: w.editedMessage}}
				},
			},
			{
				Target:   path + "?" + url.Values{"q": {apitest.AsOfResolvedQuestionWord}, "keywords_only": {"true"}}.Encode(),
				Resolved: true,
				FixedSearch: func(apitest.AsOfReader) []apitest.AsOfFixedSearchHit {
					return []apitest.AsOfFixedSearchHit{w.hitOfTheParent("ask", w.resolved,
						"Does the <mark>osprey</mark> survey go first? Yes No  ")}
				},
				KnownMatches: func(apitest.AsOfReader) []apitest.AsOfKnownMatch {
					return []apitest.AsOfKnownMatch{{Field: "world.resolved", Kind: "ask", ID: w.resolved}}
				},
			},
		}
	}
}

var AsOfEqualityRows = []AsOfRow{
	{Route: "GET /api/v1/issues/{key}", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/issues/" + w.Parent })},
	{Route: "GET /api/v1/issues", Reads: func(*AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v1/issues?project=" + apitest.AsOfProject},
			{Target: "/api/v1/issues?advances=" + apitest.AsOfKeptPriority},
		}
	}},
	{Route: "GET /api/v1/issues/resolve", Reads: asOfOne(func(*AsOfWorld) string {
		return "/api/v1/issues/resolve?" + url.Values{"ref": {apitest.AsOfExternalRef}}.Encode()
	})},
	{Route: "GET /api/v1/issues/{key}/events", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/issues/" + w.Parent + "/events" })},
	{Route: "GET /api/v1/artifacts/{id}/events", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/artifacts/" + w.handbook + "/events" })},
	{Route: "GET /api/v1/events/log", Reads: asOfOne(func(*AsOfWorld) string { return "/api/v1/events/log?after=0" })},
	{Route: "GET /api/v1/issues/{key}/comments", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/issues/" + w.Parent + "/comments" })},
	{Route: "GET /api/v1/artifacts/{id}/comments", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/artifacts/" + w.handbook + "/comments" })},
	{Route: "GET /api/v1/comments/{id}", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/comments/" + w.threadRoot })},
	{Route: "GET /api/v1/issues/{key}/messages", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/issues/" + w.Parent + "/messages" })},
	{Route: "GET /api/v1/comments/{id}/history", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/comments/" + w.threadRoot + "/history" })},
	{Route: "GET /api/v1/messages/{id}/history", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/messages/" + w.editedMessage + "/history" })},
	{Route: "GET /api/v1/issues/{key}/messages/{id}", Reads: asOfOne(func(w *AsOfWorld) string {
		return "/api/v1/issues/" + w.Parent + "/messages/" + w.editedMessage
	})},
	{Route: "GET /api/v1/messages/{id}", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/messages/" + w.delivered })},
	{Route: "GET /api/v1/issues/{key}/asks", Reads: asOfOne(func(w *AsOfWorld) string {
		return "/api/v1/issues/" + w.Parent + "/asks?state=all&thread=1"
	})},
	{Route: "GET /api/v1/artifacts/{id}/asks", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/artifacts/" + w.handbook + "/asks?state=all" })},
	{Route: "GET /api/v1/asks/{id}", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/asks/" + w.approval })},
	{Route: "GET /api/v1/issues/{key}/artifacts", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/issues/" + w.Parent + "/artifacts" })},
	{Route: "GET /api/v1/issues/{key}/artifacts/{slug}", Reads: asOfOne(func(w *AsOfWorld) string {
		return "/api/v1/issues/" + w.Parent + "/artifacts/" + w.notesSlug
	})},
	{Route: "GET /api/v1/projects/{key}/artifacts", Reads: asOfOne(func(*AsOfWorld) string { return "/api/v1/projects/" + apitest.AsOfProject + "/artifacts" })},
	{Route: "GET /api/v1/projects/{key}/artifacts/{slug}", Reads: asOfOne(func(w *AsOfWorld) string {
		return "/api/v1/projects/" + apitest.AsOfProject + "/artifacts/" + w.handbookSlug
	})},
	{Route: "GET /api/v1/agents/{session_id}/artifacts/{slug}", Reads: asOfOne(func(w *AsOfWorld) string {
		return "/api/v1/agents/" + apitest.AsOfAgentSession + "/artifacts/" + w.uploadSlug
	})},
	{Route: "GET /api/v1/artifacts/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{{Target: "/api/v1/artifacts/" + w.notes}, {Target: "/api/v1/artifacts/" + w.Removed, Removed: true}}
	}},
	{Route: "GET /api/v1/artifacts/{id}/text", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/artifacts/" + w.spec + "/text?blocks=true" })},
	{Route: "GET /api/v1/artifacts/{id}/versions/{number}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{{Target: "/api/v1/artifacts/" + w.notes + "/versions/2"}, {Target: "/api/v1/artifacts/" + w.notes + "/versions/3", Missing: true}}
	}},
	{Route: "GET /api/v1/issues/{key}/artifacts/{slug}/blocks", Reads: asOfOne(func(w *AsOfWorld) string {
		return "/api/v1/issues/" + w.Parent + "/artifacts/" + w.notesSlug + "/blocks"
	})},
	{Route: "GET /api/v1/projects/{key}/artifacts/{slug}/blocks", Reads: asOfOne(func(w *AsOfWorld) string {
		return "/api/v1/projects/" + apitest.AsOfProject + "/artifacts/" + w.handbookSlug + "/blocks"
	})},
	{Route: "GET /api/v1/issues/{key}/results", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v1/issues/" + w.Parent + "/results" })},
	{Route: "GET /api/v1/search", Reads: asOfSearchReads("/api/v1/search")},
	{Route: "GET /api/v1/search/results", Reads: asOfSearchReads("/api/v1/search/results")},
	{Route: "GET /api/v1/agents/{session_id}/answers", Reads: asOfOne(func(w *AsOfWorld) string {
		return "/api/v1/agents/" + apitest.AsOfListenerSession + "/answers?" + url.Values{"since": {w.since}}.Encode()
	}), Window: apitest.AnswersCursorWindow},
	{Route: "GET /api/v1/asks/open", Reads: asOfOne(func(*AsOfWorld) string { return "/api/v1/asks/open?project=" + apitest.AsOfProject }), Window: openAsksWindow},
	{Route: "GET /api/v1/inbox", Reads: asOfOne(func(*AsOfWorld) string { return "/api/v1/inbox?assignee=me" })},
	{Route: "GET /api/v2/artifacts/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/artifacts/" + w.notes},
			{Target: "/api/v2/artifacts/" + w.spec + "?include=text,blocks"},
			{Target: "/api/v2/artifacts/" + w.handbook + "?include=blocks"},
			{Target: "/api/v2/artifacts/" + w.Removed, Removed: true},
		}
	}},
	{Route: "GET /api/v2/comments/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{{Target: "/api/v2/comments/" + w.threadRoot}, {Target: "/api/v2/comments/" + w.longComment}, {Target: "/api/v2/comments/" + w.deletedComment}}
	}},
	{Route: "GET /api/v2/comments/{id}/corrections", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		log := "/api/v2/comments/" + w.threadRoot + "/corrections"
		return []apitest.AsOfRead{{Target: log}, {Target: log + "?limit=1&offset=1"}}
	}},
	{Route: "GET /api/v2/issues/{key}/artifacts", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/issues/" + w.Parent + "/artifacts"
		return []apitest.AsOfRead{
			{Target: list}, {Target: list + "?include=blocks"}, {Target: list + "?include_deleted=true&slug=" + w.notesSlug}, {Target: list + "?limit=2&offset=1"},
			{Target: "/api/v2/issues/" + w.child + "/artifacts"}, {Target: "/api/v2/issues/" + w.child + "/artifacts?include_deleted=true"},
		}
	}, Window: apitest.PageWindow},
	{Route: "GET /api/v2/issues/{key}/comments", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/issues/" + w.Parent + "/comments"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?limit=2&offset=1"}}
	}},
	{Route: "GET /api/v2/issues/{key}/messages", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/issues/" + w.Parent + "/messages"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?limit=2&offset=1"}}
	}},
	{Route: "GET /api/v2/messages/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{{Target: "/api/v2/messages/" + w.delivered}, {Target: "/api/v2/messages/" + w.editedMessage}, {Target: "/api/v2/messages/" + w.deletedMessage}}
	}},
	{Route: "GET /api/v2/messages/{id}/corrections", Reads: asOfOne(func(w *AsOfWorld) string { return "/api/v2/messages/" + w.editedMessage + "/corrections" })},
	{Route: "GET /api/v2/projects/{key}/artifacts", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/projects/" + apitest.AsOfProject + "/artifacts"
		return []apitest.AsOfRead{
			{Target: list}, {Target: list + "?issue=none&include=blocks&slug=" + w.handbookSlug},
			{Target: list + "?include_deleted=true"}, {Target: list + "?limit=1&offset=1"},
		}
	}, Window: apitest.PageWindow},
	{Route: "GET /api/v2/issues/{key}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		include := "include=blocks,comment_count,open_asks,children,progress,approval_gate"
		return []apitest.AsOfRead{
			{Target: "/api/v2/issues/" + w.Parent},
			{Target: "/api/v2/issues/" + w.Parent + "?" + include},
			{Target: "/api/v2/issues/" + w.child + "?exclude=artifacts"},
			{Target: "/api/v2/issues/" + w.other + "?exclude=artifacts&" + include},
		}
	}},
	{Route: "GET /api/v2/issues", Reads: func(*AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/issues?project=" + apitest.AsOfProject},
			{Target: "/api/v2/issues?advances=" + apitest.AsOfKeptPriority},
			{Target: "/api/v2/issues?" + url.Values{"ref": {apitest.AsOfExternalRef}}.Encode()},
			{Target: "/api/v2/issues?sort=rank&open=true&limit=1&offset=1"},
		}
	}},
	{Route: "GET /api/v2/projects/{key}/issues", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/projects/" + apitest.AsOfProject + "/issues"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?status=triage&priority=none"}, {Target: list + "?parent=" + w.Parent}}
	}},
	{Route: "GET /api/v2/issues/{key}/events", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		log := "/api/v2/issues/" + w.Parent + "/events"
		return []apitest.AsOfRead{{Target: log}, {Target: log + "?sort=-seq&limit=3&offset=2"}}
	}},
	{Route: "GET /api/v2/agents/{session_id}/answers", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/agents/" + apitest.AsOfListenerSession + "/answers?" + url.Values{"from": {w.since}}.Encode()
		return []apitest.AsOfRead{{Target: list}, {Target: list + "&limit=1&offset=1"}}
	}},
	{Route: "GET /api/v2/issues/{key}/checks", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/issues/" + w.Parent + "/checks"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?limit=1&offset=1"}}
	}},
	{Route: "GET /api/v2/search-results", Reads: asOfSearchReads("/api/v2/search-results")},
	{Route: "GET /api/v2/events", Reads: func(*AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/events"}, {Target: "/api/v2/events?after=3&limit=5&offset=2"}, {Target: "/api/v2/events?sort=-id&limit=5"},
		}
	}},
	{Route: "GET /api/v2/artifacts/{id}/asks", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/artifacts/" + w.handbook + "/asks"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?state=open&include=thread"}, {Target: list + "?limit=1"}}
	}},
	{Route: "GET /api/v2/artifacts/{id}/comments", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/artifacts/" + w.handbook + "/comments"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?limit=1"}, {Target: list + "?limit=1&offset=1"}}
	}},
	{Route: "GET /api/v2/artifacts/{id}/events", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/artifacts/" + w.handbook + "/events"
		return []apitest.AsOfRead{{Target: list}, {Target: list + "?limit=1&offset=1"}, {Target: list + "?sort=-seq&limit=2"}}
	}},
	{Route: "GET /api/v2/artifacts/{id}/versions", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{
			{Target: "/api/v2/artifacts/" + w.notes + "/versions"},
			{Target: "/api/v2/artifacts/" + w.notes + "/versions?limit=1&offset=1"},
			{Target: "/api/v2/artifacts/" + w.spec + "/versions?sort=-number&limit=1"},
			{Target: "/api/v2/artifacts/" + w.Removed + "/versions", Removed: true},
		}
	}},
	{Route: "GET /api/v2/artifacts/{id}/versions/{number}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		versions := "/api/v2/artifacts/" + w.notes + "/versions/"
		return []apitest.AsOfRead{
			{Target: versions + "2"}, {Target: versions + "2?include=blocks&task-identities=true"}, {Target: versions + "3", Missing: true},
		}
	}},
	{Route: "GET /api/v2/agents/{session_id}/artifacts", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		file := "/api/v2/agents/" + apitest.AsOfAgentSession + "/artifacts?slug=" + w.uploadSlug
		return []apitest.AsOfRead{{Target: file}, {Target: file + "&sort=-created_at&limit=1"}, {Target: file + "&limit=1&offset=1"}}
	}},
	{Route: "GET /api/v2/asks", Reads: func(*AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/asks?sort=created_at&project=" + apitest.AsOfProject
		return []apitest.AsOfRead{{Target: list + "&include=thread"}, {Target: list + "&limit=1&offset=1"}}
	}, Window: asOfIsTheCut},
	{Route: "GET /api/v2/asks/{id}", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		return []apitest.AsOfRead{{Target: "/api/v2/asks/" + w.approval}, {Target: "/api/v2/asks/" + w.approval + "?include=thread"}}
	}},
	{Route: "GET /api/v2/issues/{key}/asks", Reads: func(w *AsOfWorld) []apitest.AsOfRead {
		list := "/api/v2/issues/" + w.Parent + "/asks"
		return []apitest.AsOfRead{{Target: list + "?include=thread"}, {Target: list + "?state=open&limit=1&offset=1"}}
	}},
	{Route: "GET /api/v2/me/inbox", Reads: asOfOne(func(*AsOfWorld) string { return "/api/v2/me/inbox" }), Window: apitest.MeInboxWindow},
}

type AsOfRig struct {
	*BrokerTokenRig
	key        *BrokerCaller
	Statements *MarkedStatements
}

func NewAsOfRig(t *testing.T) *AsOfRig {
	t.Helper()
	return NewTracedAsOfRig(t, TestServerOptions{})
}

func NewTracedAsOfRig(t *testing.T, serving TestServerOptions) *AsOfRig {
	t.Helper()
	statements := &MarkedStatements{}
	database := serving.Store
	if database == nil {
		database = storetest.Open(t)
	}
	rig := NewAsOfRigOn(t, storetest.TracedStore(t, database, statements), serving)
	rig.Statements = statements
	return rig
}

func NewAsOfRigOn(t *testing.T, database *store.Store, serving TestServerOptions) *AsOfRig {
	t.Helper()
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	serving.Store = database
	serving.EnvoyURL = apitest.NewAsOfListener(t)
	serving.TestHooks = true
	rig := NewBrokerTokenRigOn(t, serving)
	return &AsOfRig{BrokerTokenRig: rig, key: NewBrokerCaller(t)}
}

func (r *AsOfRig) Callers(t *testing.T) []apitest.AsOfReader {
	t.Helper()
	expires := time.Now().Add(time.Hour).Unix()
	person := ciphertokentest.NarrowedAnswers(t, r.key.Jkt, apitest.BrokerTestSession, expires)["machine-login"]
	person.Person = apitest.BrokerTestPerson
	other := ciphertokentest.NarrowedAnswers(t, r.key.Jkt, apitest.AsOfOtherSession, expires)["machine-login"]
	other.Person = apitest.AsOfOtherPerson
	answers := []struct {
		caller   apitest.AsOfReader
		answer   ciphertoken.Introspection
		readOnly bool
	}{
		{apitest.AsOfReader{Name: "a read-only token", Token: "asof-read-only"}, apitest.ReadOnlyToken(r.key.Jkt), true},
		{apitest.AsOfReader{Name: "a read-only token that holds person", Token: "asof-read-only-person", Person: true, Login: apitest.BrokerTestPerson}, person, true},
		{apitest.AsOfReader{Name: "a token without person", Token: "asof-no-person"}, apitest.ServiceOnlyToken(r.key.Jkt), false},
		{apitest.AsOfReader{Name: "a read-only token that holds person and names " + apitest.AsOfOtherPerson, Token: "asof-read-only-other-person",
			Person: true, Login: apitest.AsOfOtherPerson}, other, true},
	}
	callers := make([]apitest.AsOfReader, 0, len(answers))
	for _, said := range answers {
		r.Broker.Says(said.caller.Token, said.answer)
		actor, _, err := api.ServerBrokerTokenActorForTest(r.Served, r.key.Presenting(t, http.MethodGet, "/api/v1/whoami", said.caller.Token, nil))
		if err != nil || actor.Credential == nil || actor.Credential.ReadOnly != said.readOnly ||
			actor.Credential.Holds(model.ScopePerson) != said.caller.Person || core.DerefForTest(actor.Owner) != said.caller.Login || !actor.Credential.Cut.IsZero() {
			t.Fatalf("%s: Dispatch's actor is %+v (%v), want a credential read-only %t, holding person %t, naming the person %q, with no cut",
				said.caller.Name, actor, err, said.readOnly, said.caller.Person, said.caller.Login)
		}
		callers = append(callers, said.caller)
	}
	return callers
}

func (r *AsOfRig) CutCaller(t *testing.T, cut asof.Cut) apitest.AsOfReader {
	t.Helper()
	caller := apitest.AsOfReader{Name: "a read-only token that holds person, cut at the cut", Token: "asof-cut", Person: true, Login: apitest.BrokerTestPerson}
	SayCutToken(t, r.BrokerTokenRig, r.key, caller.Token, cut)
	return caller
}

func (r *AsOfRig) UntiedCaller(t *testing.T) apitest.AsOfReader {
	t.Helper()
	answer := ciphertokentest.NarrowedAnswers(t, r.key.Jkt, apitest.AsOfUntiedSession, time.Now().Add(time.Hour).Unix())["machine-login"]
	answer.Person = apitest.BrokerTestPerson
	caller := apitest.AsOfReader{Name: "a read-only token of a session no request has tied", Token: "asof-untied", Person: true, Login: apitest.BrokerTestPerson}
	r.Broker.Says(caller.Token, answer)
	return caller
}

func (r *AsOfRig) CallerNaming(t *testing.T, person, session string, projects ...string) apitest.AsOfReader {
	t.Helper()
	answer := ciphertokentest.NarrowedAnswers(t, r.key.Jkt, session, time.Now().Add(time.Hour).Unix())["machine-login"]
	answer.Person, answer.Projects = person, projects
	caller := apitest.AsOfReader{Name: "a read-only token of " + person + " that names " + strings.Join(projects, " and "), Token: "asof-naming-" + person, Person: true, Login: person}
	r.Broker.Says(caller.Token, answer)
	return caller
}

func (r *AsOfRig) Read(t *testing.T, caller apitest.AsOfReader, target string, counted bool) apitest.AsOfAnswer {
	t.Helper()
	request := r.key.Presenting(t, http.MethodGet, target, caller.Token, nil)
	if counted {
		request = request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))
	}
	response := r.Serve(request)
	if counted {
		AwaitBackgroundWrites(t, r.Served)
	}
	return apitest.AsOfAnswer{Status: response.Code, Header: response.Header().Clone(), Body: bytes.Clone(response.Body.Bytes())}
}

func (r *AsOfRig) Settle(t *testing.T) {
	t.Helper()
	apitest.AsOfWrite(t, r.Handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
	AwaitBackgroundWrites(t, r.Served)
	SafeHorizon(t, r.Served)
}

func (r *AsOfRig) Cut(t *testing.T) asof.Cut {
	t.Helper()
	return apitest.DatabaseCut(t, r.Database)
}

func WithAsOf(t *testing.T, target string, cut asof.Cut) string {
	t.Helper()
	return WithAsOfValue(t, target, cut.String())
}

func WithAsOfValue(t *testing.T, target, value string) string {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse %s: %v", target, err)
	}
	query := parsed.Query()
	query.Set(core.AsOfParameterForTest, value)
	parsed.RawQuery = query.Encode()
	return parsed.RequestURI()
}

// SearchPageOf is the page of a search answer of either API version, whose hits /api/v1 names
// results and /api/v2 items.
func SearchPageOf(answer apitest.AsOfAnswer) (displaymodel.SearchResponse, error) {
	var page struct {
		displaymodel.SearchResponse
		Items   []displaymodel.SearchResult `json:"items"`
		Filters json.RawMessage             `json:"filters"`
	}
	err := json.Unmarshal(answer.Body, &page)
	if page.Items != nil {
		page.Results = page.Items
	}
	return page.SearchResponse, err
}

func (w *AsOfWorld) HiddenShown(read apitest.AsOfRead, caller apitest.AsOfReader, answer apitest.AsOfAnswer) string {
	if !read.Hidden || (caller.Login != apitest.BrokerTestPerson && caller.Login != apitest.AsOfOtherPerson) {
		return ""
	}
	page, err := SearchPageOf(answer)
	if answer.Status != http.StatusOK || err != nil {
		return fmt.Sprintf("the search answered %d %s (%v), want 200 with a page of hits", answer.Status, apitest.AbbreviateAnswer(answer.Body), err)
	}
	shown := slices.ContainsFunc(page.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "comment" && hit.ID == w.Hidden })
	switch author := caller.Login == apitest.BrokerTestPerson; {
	case author && !shown:
		return fmt.Sprintf("the answer lacks the comment %s, which %s keeps to herself and this caller, %s, may see: %s",
			w.Hidden, apitest.BrokerTestPerson, caller.Login, apitest.AbbreviateAnswer(answer.Body))
	case !author && shown:
		return fmt.Sprintf("the answer holds the comment %s, which %s keeps to herself and this caller, %s, may not see",
			w.Hidden, apitest.BrokerTestPerson, caller.Login)
	}
	return ""
}

func (w *AsOfWorld) ResolvedAnswerShown(read apitest.AsOfRead, answer apitest.AsOfAnswer) string {
	if !read.Resolved || answer.Status != http.StatusOK {
		return ""
	}
	page, err := SearchPageOf(answer)
	if err != nil {
		return fmt.Sprintf("the search answered %s (%v), want a page of hits", apitest.AbbreviateAnswer(answer.Body), err)
	}
	index := slices.IndexFunc(page.Results, func(hit displaymodel.SearchResult) bool { return hit.Kind == "ask" && hit.ID == w.resolved })
	if index < 0 {
		return fmt.Sprintf("the answer lacks the ask %s, whose question holds %q: %s", w.resolved, apitest.AsOfResolvedQuestionWord, apitest.AbbreviateAnswer(answer.Body))
	}
	if snippet := page.Results[index].Snippet; strings.Contains(strings.ToLower(snippet), apitest.AsOfResolvedAnswerWord) {
		return fmt.Sprintf("the snippet of the ask %s, which was resolved after it was answered, shows %q, a word of its answer: %q",
			w.resolved, apitest.AsOfResolvedAnswerWord, snippet)
	}
	return ""
}

type AsOfComparison struct {
	Route   string
	Cut     asof.Cut
	World   *AsOfWorld
	Window  func(cut asof.Cut, then, asOf any) []string
	Removed bool
}

func (c AsOfComparison) Problems(then, asOf apitest.AsOfAnswer) []string {
	if c.Removed {
		var refusal apitest.RefusalAnswer
		_ = json.Unmarshal(asOf.Body, &refusal)
		if asOf.Status != http.StatusNotFound || refusal.Code != "ARTIFACT_NOT_FOUND" {
			return []string{fmt.Sprintf("the document removed after the cut answers %d %s as of the cut, want 404 ARTIFACT_NOT_FOUND: its removal deleted its versions",
				asOf.Status, apitest.AbbreviateAnswer(asOf.Body))}
		}
		return nil
	}
	if asOf.Status != then.Status {
		return []string{fmt.Sprintf("answers %d %s as of the cut, and answered %d at the cut", asOf.Status, apitest.AbbreviateAnswer(asOf.Body), then.Status)}
	}
	if then.Status != http.StatusOK {
		var thenRefusal, asOfRefusal apitest.RefusalAnswer
		_ = json.Unmarshal(then.Body, &thenRefusal)
		_ = json.Unmarshal(asOf.Body, &asOfRefusal)
		if asOfRefusal.Code != thenRefusal.Code {
			return []string{fmt.Sprintf("refuses %s as of the cut, and refused %s at the cut", apitest.AbbreviateAnswer(asOf.Body), apitest.AbbreviateAnswer(then.Body))}
		}
		return nil
	}
	var problems []string
	switch named := asOf.Header.Get(contracts.DispatchAsOfHeader); named {
	case c.Cut.String():
	case "":
		problems = append(problems, "route answers the present: its answer carries no "+contracts.DispatchAsOfHeader+" header")
	default:
		problems = append(problems, fmt.Sprintf("its %s header is %q, want the cut %s", contracts.DispatchAsOfHeader, named, c.Cut))
	}
	absent := apitest.AbsentPointers(asOf.Header.Get(contracts.DispatchAsOfAbsentHeader))
	if err := ValidAbsent(c.Route, DeclaredAbsent(c.Route), absent); err != nil {
		problems = append(problems, "it names a field absent that the plan's list does not hold: "+err.Error())
	}
	thenDoc, thenErr := apitest.DecodeAsOfBody(then.Body)
	asOfDoc, asOfErr := apitest.DecodeAsOfBody(asOf.Body)
	if thenErr != nil || asOfErr != nil {
		if !bytes.Equal(then.Body, asOf.Body) {
			problems = append(problems, fmt.Sprintf("its body is %s as of the cut, and was %s at the cut", apitest.AbbreviateAnswer(asOf.Body), apitest.AbbreviateAnswer(then.Body)))
		}
		return problems
	}
	problems = append(problems, c.DeletedBodies(asOfDoc)...)
	problems = append(problems, apitest.AbsentButGiven(asOfDoc, absent)...)

	apitest.DropFreshSearchMembers(thenDoc, asOfDoc)
	if c.World.Removed != "" {
		var held int
		thenDoc, _ = apitest.WithoutElement(thenDoc, c.World.Removed)
		if asOfDoc, held = apitest.WithoutElement(asOfDoc, c.World.Removed); held > 0 {
			problems = append(problems, fmt.Sprintf("it lists the document %s, removed after the cut, %d times: a document removed after the cut is absent", c.World.Removed, held))
		}
	}
	problems = append(problems, c.deletedPosts(thenDoc, asOfDoc, absent)...)
	if c.Window != nil {
		problems = append(problems, c.Window(c.Cut, thenDoc, asOfDoc)...)
	}
	apitest.DropAbsent(thenDoc, asOfDoc, absent)
	if difference, found := apitest.FirstDifference("", thenDoc, asOfDoc); found {
		problems = append(problems, difference)
	}
	return problems
}

func (c AsOfComparison) deletedPosts(then, asOf any, absent []string) []string {
	var problems []string
	named := func(path string) bool {
		return slices.ContainsFunc(absent, func(pointer string) bool { return apitest.PointerMatches(pointer, apitest.PointerJoin(path, "body")) })
	}
	apitest.EachPost(asOf, "", func(path string, object map[string]any) {
		id, _ := object["id"].(string)
		if c.World.Deleted[id] == "" {
			return
		}
		body, holdsBody := object["body"]
		switch {
		case object["deleted_at"] == nil:
			problems = append(problems, fmt.Sprintf("%s is post %s, deleted after the cut, and reads as standing as of the cut (no deleted_at)", apitest.OrRoot(path), id))
		case holdsBody && body != "":
			problems = append(problems, fmt.Sprintf("%s is post %s, deleted after the cut, and gives a body as of the cut", apitest.OrRoot(path), id))
		case !holdsBody && !named(path):
			problems = append(problems, fmt.Sprintf("%s is post %s, deleted after the cut, and leaves out its body without naming %s in %s",
				apitest.OrRoot(path), id, apitest.PointerJoin(path, "body"), contracts.DispatchAsOfAbsentHeader))
		}
	}, func(path string, payload map[string]any, id string) {
		if c.World.Deleted[id] == "" {
			return
		}
		_, holdsBody := payload["body"]
		switch {
		case payload["deleted_at"] == nil || holdsBody:
			problems = append(problems, fmt.Sprintf("%s is an event of post %s, deleted after the cut, and reads as of the cut with its body or without its deleted_at", apitest.OrRoot(path), id))
		case !named(apitest.PointerJoin(path, "payload")):
			problems = append(problems, fmt.Sprintf("%s is an event of post %s, deleted after the cut, and leaves out its body without naming %s in %s",
				apitest.OrRoot(path), id, apitest.PointerJoin(apitest.PointerJoin(path, "payload"), "body"), contracts.DispatchAsOfAbsentHeader))
		}
	})
	for _, doc := range []any{then, asOf} {
		apitest.EachPost(doc, "", func(_ string, object map[string]any) {
			if id, _ := object["id"].(string); c.World.Deleted[id] != "" {
				for _, key := range []string{"body", "deleted_at", "deleted_by"} {
					delete(object, key)
				}
			}
		}, func(_ string, payload map[string]any, id string) {
			if c.World.Deleted[id] != "" {
				for _, key := range []string{"body", "body_truncated", "suggestion", "deleted_at", "deleted_by"} {
					delete(payload, key)
				}
			}
		})
	}
	return problems
}

func (c AsOfComparison) DeletedBodies(doc any) []string {
	var problems []string
	var walk func(value any, path string, event map[string]any, relative []string)
	walk = func(value any, path string, event map[string]any, relative []string) {
		switch node := value.(type) {
		case map[string]any:
			if _, ok := node["payload"].(map[string]any); ok {
				if _, ok := node["type"].(string); ok {
					event, relative = node, nil
				}
			}
			for _, key := range slices.Sorted(maps.Keys(node)) {
				walk(node[key], apitest.PointerJoin(path, key), event, append(slices.Clone(relative), key))
			}
		case []any:
			for index, element := range node {
				walk(element, apitest.PointerJoin(path, strconv.Itoa(index)), event, append(slices.Clone(relative), strconv.Itoa(index)))
			}
		case string:
			for id, word := range c.World.Deleted {
				if !strings.Contains(node, word) {
					continue
				}
				if event != nil && apitest.FrozenPreview(relative) {
					if payload, owner := event["payload"].(map[string]any); owner && payload["id"] != id {
						continue
					}
				}
				problems = append(problems, fmt.Sprintf("%s gives part of the body of post %s, deleted after the cut", apitest.OrRoot(path), id))
			}
		}
	}
	walk(doc, "", nil, nil)
	return problems
}

func asOfIsTheCut(cut asof.Cut, then, asOf any) []string {
	var problems []string
	root, _ := asOf.(map[string]any)
	if named, _ := root[core.AsOfParameterForTest].(string); !apitest.NamesInstant(named, cut.Time()) {
		problems = append(problems, fmt.Sprintf("/as_of is %v as of the cut, want the cut %s: open asks count from the cut", root[core.AsOfParameterForTest], cut))
	}
	for _, doc := range []any{then, asOf} {
		apitest.DropMember(doc, []string{core.AsOfParameterForTest})
	}
	return problems
}

func openAsksWindow(cut asof.Cut, then, asOf any) []string {
	problems := asOfIsTheCut(cut, then, asOf)
	root, _ := asOf.(map[string]any)
	asks, _ := root["asks"].([]any)
	for index, element := range asks {
		ask, _ := element.(map[string]any)
		created, err := time.Parse(time.RFC3339Nano, fmt.Sprint(ask["created_at"]))
		if err != nil {
			problems = append(problems, fmt.Sprintf("/asks/%d/created_at is %v, which is no time", index, ask["created_at"]))
			continue
		}
		want := max(0, (cut.Time().UnixMicro()-created.UnixMicro())/int64(time.Second/time.Microsecond))
		if fmt.Sprint(ask["age_seconds"]) != strconv.FormatInt(want, 10) {
			problems = append(problems, fmt.Sprintf("/asks/%d/age_seconds is %v as of the cut, want %d: an ask's age counts from the cut", index, ask["age_seconds"], want))
		}
	}
	for _, doc := range []any{then, asOf} {
		apitest.EachParent(doc, []string{"asks", "*"}, "", func(_ string, ask map[string]any) { delete(ask, "age_seconds") })
	}
	return problems
}
