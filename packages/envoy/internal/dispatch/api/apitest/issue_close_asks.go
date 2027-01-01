//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const CloseDecision = "Context\n\n:::ask{#close-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

type CloseAsksFixture struct {
	Handler                                    http.Handler
	Database                                   *store.Store
	Documents                                  *docs.Service
	Issue                                      string
	Spec                                       string
	Copy                                       string
	PersonAsk, AgentAsk, BlockAsk, ApprovalAsk string
	AnsweredAsk, RetractedAsk                  string
}

func (f CloseAsksFixture) Open() []string {
	return []string{f.PersonAsk, f.AgentAsk, f.BlockAsk, f.ApprovalAsk}
}

func CreateSessionAsk(t *testing.T, handler http.Handler, issue, question string) string {
	t.Helper()
	created := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": question, "actor": SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask %q: status=%d body=%s", question, created.Code, created.Body.String())
	}
	return DecodeBody[model.Ask](t, created).ID
}

func FindBlockAsk(t *testing.T, handler http.Handler, issue, document, blockID string) string {
	t.Helper()
	listed := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/asks?state=all", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list asks: status=%d body=%s", listed.Code, listed.Body.String())
	}
	for _, ask := range DecodeBody[[]model.Ask](t, listed) {
		if ask.BlockID != nil && *ask.BlockID == blockID && ask.BlockArtifact != nil && ask.BlockArtifact.ID == document {
			return ask.ID
		}
	}
	return ""
}

func RequireBlockAsk(t *testing.T, handler http.Handler, issue, document, blockID string) string {
	t.Helper()
	id := FindBlockAsk(t, handler, issue, document, blockID)
	if id == "" {
		t.Fatalf("no ask for block %s on %s", blockID, document)
	}
	return id
}

type issueDetailRead struct {
	LastSeq  int `json:"last_seq"`
	OpenAsks []struct {
		ID string `json:"id"`
	} `json:"open_asks"`
}

func ReadIssueDetail(t *testing.T, handler http.Handler, issue string) issueDetailRead {
	t.Helper()
	read := DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"?include=open_asks", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read issue: status=%d body=%s", read.Code, read.Body.String())
	}
	return DecodeBody[issueDetailRead](t, read)
}

func OpenAskIDs(detail issueDetailRead) []string {
	ids := make([]string, 0, len(detail.OpenAsks))
	for _, ask := range detail.OpenAsks {
		ids = append(ids, ask.ID)
	}
	return Sorted(ids)
}

func Sorted(values []string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return values
}

func InboxAskIDs(t *testing.T, handler http.Handler) []string {
	t.Helper()
	inbox := DispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
	if inbox.Code != http.StatusOK {
		t.Fatalf("read inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
	}
	var ids []string
	for _, ask := range DecodeBody[[]model.Ask](t, inbox) {
		ids = append(ids, ask.ID)
	}
	return ids
}

func RequireLiveText(t *testing.T, handler http.Handler, document string, parts ...string) {
	t.Helper()
	if live := AgentText(t, handler, document); !Contains(parts...)(live) {
		t.Fatalf("document %s live text:\n%s\nwant it to hold %q", document, live, parts)
	}
}

func LiveTree(t *testing.T, documents *docs.Service, document string) string {
	t.Helper()
	markdown, err := documents.Text(context.Background(), document)
	if err != nil {
		t.Fatalf("read the live tree of %s: %v", document, err)
	}
	return markdown
}

func AskRowTexts(t *testing.T, database *store.Store, asks ...string) []string {
	t.Helper()
	rows := make([]string, 0, len(asks))
	for _, ask := range asks {
		var row string
		if err := database.Pool.QueryRow(context.Background(), `select to_jsonb(a)::text from asks a where id = $1`, ask).Scan(&row); err != nil {
			t.Fatalf("read ask row %s: %v", ask, err)
		}
		rows = append(rows, row)
	}
	return rows
}

func AskEventCount(t *testing.T, database *store.Store, ask, eventType string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where type = $2 and payload->>'id' = $1
	`, ask, eventType).Scan(&count); err != nil {
		t.Fatalf("count %s events of %s: %v", eventType, ask, err)
	}
	return count
}

func LatestEventActor(t *testing.T, database *store.Store, issue, eventType string) model.Actor {
	t.Helper()
	return ScanEventActor(t, database, `
		select actor from events where issue_key = $1 and type = $2 order by seq desc limit 1
	`, issue, eventType)
}

func LatestAskEventActor(t *testing.T, database *store.Store, ask, eventType string) model.Actor {
	t.Helper()
	return ScanEventActor(t, database, `
		select actor from events where payload->>'id' = $1 and type = $2 order by id desc limit 1
	`, ask, eventType)
}

func ScanEventActor(t *testing.T, database *store.Store, query string, args ...any) model.Actor {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), query, args...).Scan(&raw); err != nil {
		t.Fatalf("read event actor: %v", err)
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		t.Fatalf("decode event actor: %v", err)
	}
	return actor
}

func ContainsAll(have, want []string) bool {
	for _, value := range want {
		if !slices.Contains(have, value) {
			return false
		}
	}
	return true
}
