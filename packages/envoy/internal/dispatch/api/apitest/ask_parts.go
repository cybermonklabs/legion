//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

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
		select revision, exists (select from refs_forms_owed where kind = 'ask' and id = ask_id), body_sha256
		from ask_block_state where ask_id = $1::uuid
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

func AskPartRef(issueKey, askID, blockID string) string {
	return "dispatch://" + issueKey + "/ask/" + askID + "#b-" + blockID
}
