//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func askPartLayout(t *testing.T, database *store.Store, askID string) (string, int) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, position is not null, changed_revision from ask_blocks
		where ask_id = $1::uuid order by position nulls last, length(block_id), block_id
	`, askID)
	if err != nil {
		t.Fatalf("read the parts of ask %s: %v", askID, err)
	}
	defer rows.Close()
	parts := []string{}
	for rows.Next() {
		var id string
		var live bool
		var changed int
		if err := rows.Scan(&id, &live, &changed); err != nil {
			t.Fatalf("scan a part of ask %s: %v", askID, err)
		}
		if !live {
			id = "-" + id
		}
		parts = append(parts, fmt.Sprintf("%s@%d", id, changed))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the parts of ask %s: %v", askID, err)
	}
	var revision int
	var owed bool
	var sum *string
	if err := database.Pool.QueryRow(context.Background(), `
		select revision, owed_at is not null, body_sha256 from ask_block_state where ask_id = $1::uuid
	`, askID).Scan(&revision, &owed, &sum); err != nil {
		t.Fatalf("read the block state of ask %s: %v", askID, err)
	}
	if owed || sum == nil {
		t.Fatalf("ask %s is owed a part index after its write (owed=%v, body_sha256=%v)", askID, owed, sum)
	}
	return strings.Join(parts, " "), revision
}

func RequireAskParts(t *testing.T, database *store.Store, askID, step, layout string, revision int) {
	t.Helper()
	gotLayout, gotRevision := askPartLayout(t, database, askID)
	if gotLayout != layout || gotRevision != revision {
		t.Fatalf("%s: parts = %q at revision %d, want %q at revision %d", step, gotLayout, gotRevision, layout, revision)
	}
}

func AskPartText(t *testing.T, database *store.Store, askID, blockID string, revision int) *string {
	t.Helper()
	var text *string
	if err := database.Pool.QueryRow(context.Background(), `
		select text from ask_block_texts where ask_id = $1::uuid and block_id = $2 and revision <= $3
		order by revision desc limit 1
	`, askID, blockID, revision).Scan(&text); err != nil {
		t.Fatalf("read the text of %s of ask %s at revision %d: %v", blockID, askID, revision, err)
	}
	return text
}

func CreatePartAsk(t *testing.T, handler http.Handler, issueKey, question string, options ...map[string]string) model.Ask {
	t.Helper()
	body := map[string]any{"actor": SessionActor(), "question": question}
	if len(options) > 0 {
		body["options"] = options
	}
	response := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", body)
	if response.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Ask](t, response)
}

func EditPartAskOptions(t *testing.T, handler http.Handler, askID, step string, options ...map[string]string) model.Ask {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
		"actor": SessionActor(), "options": options,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", step, response.Code, response.Body.String())
	}
	return DecodeBody[model.Ask](t, response)
}

func AnswerPartAsk(t *testing.T, handler http.Handler, ask model.Ask, login string, selected []string, text string) model.Ask {
	t.Helper()
	body := map[string]any{"selected": selected, "expected_edited_at": ask.EditedAt}
	if text != "" {
		body["text"] = text
	}
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", body, login)
	if response.Code != http.StatusOK {
		t.Fatalf("answer the ask: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Ask](t, response)
}

func AskPartChangedAt(t *testing.T, database *store.Store, askID, blockID string) time.Time {
	t.Helper()
	var changed time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select changed_at from ask_blocks where ask_id = $1::uuid and block_id = $2
	`, askID, blockID).Scan(&changed); err != nil {
		t.Fatalf("read the change time of %s of ask %s: %v", blockID, askID, err)
	}
	return changed.UTC()
}

func RewordAsAnEarlierRelease(t *testing.T, database *store.Store, issueKey string, ask model.Ask, question string, options []model.AskOption) {
	t.Helper()
	ctx := context.Background()
	encoded, err := json.Marshal(options)
	if err != nil {
		t.Fatalf("encode the rewording's options: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update asks set question = $2, options = $3, edited_at = now() where id = $1::uuid
	`, ask.ID, question, encoded); err != nil {
		t.Fatalf("reword the decided ask's row: %v", err)
	}
	payload, err := json.Marshal(map[string]any{
		"id":        ask.ID,
		"previous":  model.NewAskEditPrevious(ask),
		"edited_by": model.Actor{Kind: "session", ID: "session-0123456789abcdef"},
	})
	if err != nil {
		t.Fatalf("encode the rewording's payload: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, coalesce(max(seq), 0) + 1, 'ask.edited', '{"kind":"session","id":"session-0123456789abcdef"}', $2::jsonb, false
		from events where issue_key = $1
	`, issueKey, payload); err != nil {
		t.Fatalf("append the rewording's ask.edited: %v", err)
	}
}

func AskPartRef(issueKey, askID, blockID string) string {
	return "dispatch://" + issueKey + "/ask/" + askID + "#b-" + blockID
}
