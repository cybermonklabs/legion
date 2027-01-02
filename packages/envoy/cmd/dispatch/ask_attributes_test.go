//go:build basebuild

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var askOpener = regexp.MustCompile(`(?m)^[> \t-]*:{3,}ask\{[^\n]*$`)

var askServerAttribute = regexp.MustCompile(` (state|answered_by|answered_at|selected|answer|invalid|copied_from|copied_from_document)="[^"]*"`)

func uploadDocument(t *testing.T, p *dispatchProcess, issue, name, content string) httpAnswer {
	t.Helper()
	artifacts := "/api/v1/issues/" + issue + "/artifacts"
	body := map[string]any{"name": name, "content": content}
	if base := p.uploadBase(t, artifacts, name); base != nil {
		body["precondition"] = base
	}
	answer := p.send(t, http.MethodPost, artifacts, encodeJSON(t, body), asUser(dispatchTestLogin))
	if answer.status != http.StatusCreated && answer.status != http.StatusOK {
		t.Fatalf("upload %s to %s: %s", name, issue, answer)
	}
	return answer
}

func uploadedID(t *testing.T, answer httpAnswer) string {
	t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer.body, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		t.Fatalf("read the upload back: %v: %s", err, answer)
	}
	return uploaded.Artifact.ID
}

type newestReview struct {
	Version int     `json:"version"`
	State   string  `json:"state"`
	Reason  *string `json:"reason"`
}

func newestReviewOf(t *testing.T, p *dispatchProcess, artifactID string) newestReview {
	t.Helper()
	var reviews []newestReview
	readJSON(t, p, "/api/v1/artifacts/"+artifactID+"/reviews", &reviews)
	if len(reviews) == 0 {
		t.Fatalf("document %s has no review", artifactID)
	}
	return reviews[0]
}

type approvedDocument struct {
	name, issue, id string
	version         int
	markdown        string
	review          string
}

func approveAndCapture(t *testing.T, ctx context.Context, p *dispatchProcess, database *pgx.Conn, issue, artifactID, label string) approvedDocument {
	t.Helper()
	settledDocument(t, ctx, p, database, artifactID)
	review := p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews", `{"state":"approved"}`, http.StatusCreated)
	number, markdown := latestMarkdown(t, p, artifactID)
	return approvedDocument{name: label, issue: issue, id: artifactID, version: number, markdown: markdown, review: string(review)}
}

type reviewHash struct {
	review, hash string
}

func reviewHashOf(t *testing.T, ctx context.Context, database *pgx.Conn, document approvedDocument) reviewHash {
	t.Helper()
	var answered struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(document.review), &answered); err != nil || answered.ID == "" {
		t.Fatalf("read the review of %s back: %v: %s", document.name, err, document.review)
	}
	held := reviewHash{review: answered.ID}
	if err := database.QueryRow(ctx, `select coalesce(content_sha256, '') from artifact_reviews where id = $1::uuid`, held.review).Scan(&held.hash); err != nil {
		t.Fatalf("read the hash of the review %s of %s: %v", held.review, document.name, err)
	}
	return held
}

func textHash(markdown string) string {
	sum := sha256.Sum256([]byte(markdown))
	return hex.EncodeToString(sum[:])
}

func versionHashOf(t *testing.T, ctx context.Context, database *pgx.Conn, document string, number int) (stored, reviewed string) {
	t.Helper()
	if err := database.QueryRow(ctx, `
		select coalesce(artifact_version_text_sha256($1::uuid, $2), ''),
		       coalesce((select content_sha256 from artifact_reviews where artifact_id = $1::uuid and version = $2
		                 order by `+docs.ReviewOrder+` limit 1), '')
	`, document, number).Scan(&stored, &reviewed); err != nil {
		t.Fatalf("read the hashes of version %d of %s: %v", number, document, err)
	}
	return stored, reviewed
}

type keptBlock struct {
	block, ask, copied string
	mayLackNode        bool
}

var serverOwnedAskAttributes = []string{"state", "answered_by", "answered_at", "selected", "answer", "invalid", "copied_from", "copied_from_document"}

func requireKeptForm(t *testing.T, ctx context.Context, database *pgx.Conn, what, markdown string, kept keptBlock) string {
	t.Helper()
	var state, answeredBy, answeredAt string
	var onNode bool
	if err := database.QueryRow(ctx, `
		select a.state, coalesce(v.answer->>'user', ''), coalesce(v.answer->>'at', ''), a.node_kind is not null
		from asks a join ask_answers v on v.ask_id = a.id where a.id = $1::uuid`,
		kept.ask).Scan(&state, &answeredBy, &answeredAt, &onNode); err != nil {
		t.Fatalf("%s: read the ask %s: %v", what, kept.ask, err)
	}
	if !onNode && !kept.mayLackNode {
		t.Errorf("%s: the ask %s of the block %s is on no node, and this build puts each ask that it opens on one", what, kept.ask, kept.block)
	}
	if onNode {
		held, onRow := askNodeHolds(t, ctx, database, kept.ask), state
		state, answeredBy, answeredAt = held[graphstore.TupleAnswerState].ToID, strings.TrimSpace(held[graphstore.TupleAnsweredBy].ToID), held[graphstore.TupleAnsweredAt].ToID
		if state == "" {
			state = asks.StateOpen
		}
		if state != onRow {
			t.Errorf("%s: the node of ask %s reads %s and its row %s, so no form of the block %s can be read from it: %v", what, kept.ask, state, onRow, kept.block, held)
		}
	}
	want := map[string]string{}
	if state != asks.StateOpen {
		want["state"] = state
	}
	if state == asks.StateAnswered {
		want["answered_by"], want["answered_at"] = answeredBy, answeredAt
	}
	if kept.copied != "" {
		want["copied_from"], want["copied_from_document"] = kept.ask, kept.copied
	}
	block := storedAskBlock(t, markdown, kept.block)
	differs := false
	for _, name := range serverOwnedAskAttributes {
		wanted, isWanted := want[name]
		got, isHeld := block.Attrs.Block[name]
		value, _ := got.(string)
		same := isHeld == isWanted && (!isWanted || value == wanted || name == "answered_at" && sameInstant(value, wanted))
		if !same {
			differs = true
			t.Errorf("%s: the block %s holds %s=%s (held %t), want %q (held %t): the form R5 keeps, from ask %s (on a node: %t), which is %q",
				what, kept.block, name, mustJSON(t, got), isHeld, wanted, isWanted, kept.ask, onNode, state)
		}
	}
	if differs {
		t.Errorf("%s: the ask block %s, which differs from the form R5 keeps:\n%s", what, kept.block, askBlockText(markdown, kept.block))
	}
	return state
}

func askBlockText(markdown, blockID string) string {
	lines := strings.Split(markdown, "\n")
	for start, line := range lines {
		if !askOpener.MatchString(line) || !strings.Contains(line, "{#"+blockID+" ") && !strings.Contains(line, "{#"+blockID+"}") {
			continue
		}
		fence := strings.TrimLeft(line, "> \t-")
		fence = fence[:len(fence)-len(strings.TrimLeft(fence, ":"))]
		for end := start + 1; end < len(lines); end++ {
			if strings.TrimRight(strings.TrimLeft(lines[end], "> \t"), " \t") == fence {
				return strings.Join(lines[start:end+1], "\n")
			}
		}
		return strings.Join(lines[start:], "\n")
	}
	return markdown
}

func sameInstant(a, b string) bool {
	at, errA := time.Parse(time.RFC3339Nano, a)
	bt, errB := time.Parse(time.RFC3339Nano, b)
	return errA == nil && errB == nil && at.Equal(bt)
}

func openedRequestID(t *testing.T, answer httpAnswer) string {
	t.Helper()
	var opened struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}
	if err := json.Unmarshal(answer.body, &opened); err != nil || opened.Ask.ID == "" {
		t.Fatalf("read the approval request back: %v: %s", err, answer)
	}
	return opened.Ask.ID
}

type approvalRequest struct {
	State     string `json:"state"`
	WaitingOn string `json:"waiting_on"`
	Approval  struct {
		Version          int `json:"version"`
		RequestedVersion int `json:"requested_version"`
	} `json:"approval"`
}

func (r approvalRequest) String() string {
	return fmt.Sprintf("%s waiting on %q at version %d requested at version %d", r.State, r.WaitingOn, r.Approval.Version, r.Approval.RequestedVersion)
}

func (r approvalRequest) waitsOnThePersonAt(version int) bool {
	return r.State == "open" && r.WaitingOn == "human" && r.Approval.Version == version && r.Approval.RequestedVersion == version
}

func approvalRequestOf(t *testing.T, p *dispatchProcess, askID string) approvalRequest {
	t.Helper()
	var read struct {
		Ask approvalRequest `json:"ask"`
	}
	readJSON(t, p, "/api/v1/asks/"+askID, &read)
	return read.Ask
}

type servedText struct {
	Markdown string          `json:"markdown"`
	Asks     []model.TextAsk `json:"asks"`
}

func servedTextOf(t *testing.T, p *dispatchProcess, path string) servedText {
	t.Helper()
	answer := p.send(t, http.MethodGet, path, "", asReaderOfAsks(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("GET %s: status %d, want %d: %s", path, answer.status, http.StatusOK, answer.body)
	}
	var text servedText
	if err := json.Unmarshal(answer.body, &text); err != nil {
		t.Fatalf("decode GET %s: %v: %s", path, err, answer.body)
	}
	return text
}

func textAskOf(asks []model.TextAsk, blockID string) *model.TextAsk {
	for index := range asks {
		if asks[index].BlockID == blockID {
			return &asks[index]
		}
	}
	return nil
}
