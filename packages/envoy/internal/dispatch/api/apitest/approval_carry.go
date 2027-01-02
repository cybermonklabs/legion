//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type CarriedAsk struct {
	ID       string `json:"id"`
	Approval struct {
		Version          int                        `json:"version"`
		RequestedVersion int                        `json:"requested_version"`
		Approved         *model.AskApprovalApproved `json:"approved"`
	} `json:"approval"`
}

func ReviewDocument(t *testing.T, handler http.Handler, artifactID, login, state, reason string) model.ArtifactReview {
	t.Helper()
	body := map[string]any{"state": state}
	if reason != "" {
		body["reason"] = reason
	}
	reviewed := DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews", body, login)
	if reviewed.Code != http.StatusCreated {
		t.Fatalf("%s reviews %s: status=%d body=%s", login, state, reviewed.Code, reviewed.Body.String())
	}
	return DecodeBody[model.ArtifactReview](t, reviewed)
}

func ReviseDocument(t *testing.T, handler http.Handler, artifactID, find, with string, number int) {
	t.Helper()
	edited := SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": find, "with": with}},
		"actor": SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("revise the document to version %d: status=%d body=%s", number, edited.Code, edited.Body.String())
	}
	WaitForArtifactVersion(t, handler, artifactID, number)
}

func RequestApproval(t *testing.T, handler http.Handler, artifactID string) CarriedAsk {
	t.Helper()
	requested := SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests", map[string]any{"actor": SessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
	}
	return DecodeBody[struct {
		Ask CarriedAsk `json:"ask"`
	}](t, requested).Ask
}

func ReadCarriedAsk(t *testing.T, handler http.Handler, askID string) CarriedAsk {
	t.Helper()
	read := DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read approval ask: status=%d body=%s", read.Code, read.Body.String())
	}
	return DecodeBody[struct {
		Ask CarriedAsk `json:"ask"`
	}](t, read).Ask
}

const (
	WaveAsk = ":::ask{#wave urgency=\"med\" multiple=\"false\"}\nHow many regions take the first wave?\n\n- Two: The two with the fewest tenants.\n- Five: Half of them.\n:::\n"
)

func InsertDecisionBlocks(t *testing.T, handler http.Handler, issueKey, artifactID, markdown string, number int, blocks map[string]string) map[string]string {
	t.Helper()
	InsertDecisionMarkdown(t, handler, artifactID, markdown, number)
	return IndexedDecisionBlocks(t, handler, issueKey, artifactID, blocks)
}

func InsertDecisionMarkdown(t *testing.T, handler http.Handler, artifactID, markdown string, number int) {
	t.Helper()
	inserted := SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": SessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	})
	if inserted.Code != http.StatusOK {
		t.Fatalf("insert the ask blocks: status=%d body=%s", inserted.Code, inserted.Body.String())
	}
	WaitForArtifactVersion(t, handler, artifactID, number)
}

func IndexedDecisionBlocks(t *testing.T, handler http.Handler, issueKey, artifactID string, blocks map[string]string) map[string]string {
	t.Helper()
	asks := make(map[string]string, len(blocks))
	for blockID, question := range blocks {
		AwaitIndexedAskBlock(t, handler, artifactID, blockID, question)
		asks[blockID] = BlockAskID(t, handler, issueKey, blockID)
	}
	return asks
}

func AnswerDecisionBlock(t *testing.T, handler http.Handler, askID, login string, selected []string, text string, replaces *time.Time) {
	t.Helper()
	body := map[string]any{"selected": selected, "expected_edited_at": nil}
	if text != "" {
		body["text"] = text
	}
	if replaces != nil {
		body["expected_answer_at"] = replaces.UTC().Format(time.RFC3339Nano)
	}
	answered := DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", body, login)
	if answered.Code != http.StatusOK {
		t.Fatalf("%s answers the ask block: status=%d body=%s", login, answered.Code, answered.Body.String())
	}
}

type ServedReview struct {
	ID             string          `json:"id"`
	Version        int             `json:"version"`
	State          string          `json:"state"`
	Actor          json.RawMessage `json:"actor"`
	Reason         *string         `json:"reason"`
	AskID          *string         `json:"ask_id"`
	CarriesVersion *int            `json:"carries_version"`
}

func DocumentReviews(t *testing.T, handler http.Handler, artifactID string) []ServedReview {
	t.Helper()
	listed := DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/reviews", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list reviews: status=%d body=%s", listed.Code, listed.Body.String())
	}
	return DecodeBody[[]ServedReview](t, listed)
}

func RequireReviewCarriedWith(t *testing.T, handler http.Handler, artifactID string, version, from int, reason string, askID *string) ServedReview {
	t.Helper()
	reviews := DocumentReviews(t, handler, artifactID)
	var approval *ServedReview
	for index := range reviews {
		if reviews[index].Version == from && reviews[index].State == "approved" {
			approval = &reviews[index]
			break
		}
	}
	if approval == nil {
		t.Fatalf("reviews = %+v, want an approval of version %d among them", reviews, from)
	}
	carried := reviews[0]
	if carried.Version != version || carried.State != "approved" {
		t.Fatalf("newest review = %+v, want an approval of version %d", carried, version)
	}
	var actor, approver model.Actor
	for decoded, raw := range map[*model.Actor]json.RawMessage{&actor: carried.Actor, &approver: approval.Actor} {
		if err := json.Unmarshal(raw, decoded); err != nil {
			t.Fatalf("decode the review actor %s: %v", raw, err)
		}
	}
	approver.Act = &model.ActorAct{Agent: model.ActAgentDispatch}
	if !reflect.DeepEqual(actor, approver) {
		t.Fatalf("carried review actor = %s, want the approval's %s with Dispatch as the one that acted", carried.Actor, approval.Actor)
	}
	if carried.Reason == nil || *carried.Reason != reason {
		t.Fatalf("carried review reason = %v, want %q", carried.Reason, reason)
	}
	carries := from
	if approval.CarriesVersion != nil {
		carries = *approval.CarriesVersion
	}
	if carried.CarriesVersion == nil || *carried.CarriesVersion != carries {
		t.Fatalf("carried review carries_version = %s, want %d, the version of the approval the person gave", ShowLegionValue(carried.CarriesVersion), carries)
	}
	if !reflect.DeepEqual(carried.AskID, askID) {
		t.Fatalf("carried review ask_id = %v, want %v", carried.AskID, askID)
	}
	got := ReadApproval(t, handler, artifactID)
	if got.Approval == nil || got.Approval.State != "approved" || got.Approval.LatestVersion != version || got.Approval.Version == nil || *got.Approval.Version != version {
		t.Fatalf("approval after the carry = %#v, want approved at version %d, the latest", got.Approval, version)
	}
	return carried
}

func RequireNoCarry(t *testing.T, handler http.Handler, artifactID string, reviews int, state string) {
	t.Helper()
	if listed := DocumentReviews(t, handler, artifactID); len(listed) != reviews {
		t.Fatalf("reviews = %+v, want the %d written before the answer and no carried one", listed, reviews)
	}
	if got := ReadApproval(t, handler, artifactID); got.Approval == nil || got.Approval.State != state {
		t.Fatalf("approval = %#v, want %s", got.Approval, state)
	}
}

type carryEvent struct {
	Seq     int             `json:"seq"`
	Type    string          `json:"type"`
	Actor   model.Actor     `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

func CarryEvents(t *testing.T, handler http.Handler, issueKey string) []carryEvent {
	t.Helper()
	listed := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events?limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", listed.Code, listed.Body.String())
	}
	return DecodeBody[[]carryEvent](t, listed)
}

func EventWriters(t *testing.T, handler http.Handler, issueKey, eventType string) []string {
	t.Helper()
	var writers []string
	for _, event := range CarryEvents(t, handler, issueKey) {
		if event.Type == eventType {
			writers = append(writers, event.Actor.Kind+"/"+event.Actor.ID)
		}
	}
	return writers
}

func DecodePayload[T any](t *testing.T, event carryEvent) T {
	t.Helper()
	var payload T
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		t.Fatalf("decode %s payload %s: %v", event.Type, event.Payload, err)
	}
	return payload
}

var storedAnswerAttributes = []string{` selected="`, ` answer="`}

func RequireNoAnswerAttributes(t *testing.T, what, markdown string) {
	t.Helper()
	for _, attribute := range storedAnswerAttributes {
		if strings.Contains(markdown, attribute) {
			t.Fatalf("%s = %s, want no%s attribute: an answer's words are held on the ask's node alone", what, markdown, strings.TrimSuffix(attribute, `="`))
		}
	}
}

var AskServerAttribute = regexp.MustCompile(` (state|answered_by|answered_at|selected|answer|copied_from|copied_from_document)="[^"]*"`)

func SetLiveBlockAttributes(t *testing.T, documents *docs.Service, artifactID, blockID string, attributes map[string]any) {
	t.Helper()
	peer := ConnectBrowserPeer(t, documents, artifactID)
	testcleanup.Add(t, peer.Close)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		var block *pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.ID() == blockID {
				block = node
			}
			return block == nil
		})
		if block == nil {
			return fmt.Errorf("the live document holds no block %q", blockID)
		}
		for name, value := range attributes {
			block.Attrs.Block[name] = value
		}
		return nil
	})
	peer.Barrier(t)
}

func StoreAsTheLatestVersion(t *testing.T, database *store.Store, artifactID, markdown string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2
		where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID, markdown); err != nil {
		t.Fatalf("store the text as the latest version: %v", err)
	}
}

func SettledVersion(t *testing.T, handler http.Handler, documents *docs.Service, artifactID string, number int) {
	t.Helper()
	documents.SettleNow(artifactID)
	WaitForArtifactVersion(t, handler, artifactID, number)
}

func SettledDecisionBlocks(t *testing.T, handler http.Handler, documents *docs.Service, issueKey, artifactID string, blocks map[string]string) map[string]string {
	t.Helper()
	documents.SettleNow(artifactID)
	return IndexedDecisionBlocks(t, handler, issueKey, artifactID, blocks)
}

func RequestApprovalWithVerification(t *testing.T, handler http.Handler, artifactID string) CarriedAsk {
	t.Helper()
	requested := SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests",
		map[string]any{"actor": SessionActor(), "include_verification": true})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval of both documents: status=%d body=%s", requested.Code, requested.Body.String())
	}
	return DecodeBody[struct {
		Ask CarriedAsk `json:"ask"`
	}](t, requested).Ask
}

func RequireCarriedTo(t *testing.T, handler http.Handler, artifactID string, from, number int, what string) {
	t.Helper()
	read := ReadApproval(t, handler, artifactID)
	if read.Approval == nil || read.Approval.State != "approved" || read.Approval.LatestVersion != number ||
		read.Approval.Version == nil || *read.Approval.Version != number || read.Approval.By == nil || read.Approval.By.ID != "alice" ||
		read.Approval.CarriesVersion == nil || *read.Approval.CarriesVersion != from {
		t.Fatalf("%s: the spec's approval = %s, want approved by alice at version %d, carrying version %d",
			what, DescribeApproval(read), number, from)
	}
}
