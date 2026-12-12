package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	keyedAskPattern  = "/api/v2/issues/{key}/asks"
	keyedAskLogin    = "alice"
	keyedAskKey      = "open-an-ask"
	keyedAskQuestion = "Which version should we ship?"
	keyedAskBody     = `{"question":"` + keyedAskQuestion + `"}`
)

type keyedAskRig struct {
	handler  http.Handler
	database *store.Store
	issueKey string
}

func newKeyedAskRig(t *testing.T) keyedAskRig {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	return keyedAskRig{handler: handler, database: database, issueKey: issue.Key}
}

func (rig keyedAskRig) path() string {
	return "/api/v2/issues/" + rig.issueKey + "/asks"
}

func (rig keyedAskRig) send(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return keyedRequest(t, rig.handler, http.MethodPost, rig.path(), json.RawMessage(keyedAskBody), keyedAskLogin, keyedAskKey)
}

func (rig keyedAskRig) count(t *testing.T) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from asks where issue_key = $1 and question = $2`,
		rig.issueKey, keyedAskQuestion).Scan(&count); err != nil {
		t.Fatalf("count the issue's asks with question %q: %v", keyedAskQuestion, err)
	}
	return count
}

// The ask route stores no recovery point and would insert a new ask on a second run. The
// request-key mark must keep a repeat from running the route again after it loses its answer.
func TestAKeyedAskWhoseAnswerIsLostAfterItsCommitIsStoredOnce(t *testing.T) {
	t.Parallel()
	rig := newKeyedAskRig(t)
	if first := rig.send(t); first.Code != http.StatusCreated {
		t.Fatalf("first create: status=%d body=%s, want 201", first.Code, first.Body.String())
	}
	loseAnswer(t, rig.database, keyedAskKey)

	repeat := rig.send(t)
	if count := rig.count(t); count != 1 {
		t.Errorf("repeat after the lost answer left %d ask rows with question %q, want 1", count, keyedAskQuestion)
	}
	if code, _ := refusalOf(t, repeat); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
		t.Errorf("repeat after the lost answer: status=%d body=%s, want 409 %s", repeat.Code, repeat.Body.String(), contracts.IdempotencyKeyCommitted)
	}
}

func TestAKeyedAskWhoseHolderDiedBeforeItsCommitIsStoredOnceByItsRepeat(t *testing.T) {
	t.Parallel()
	rig := newKeyedAskRig(t)
	request := httptest.NewRequest(http.MethodPost, rig.path(), nil)
	request.SetPathValue("key", rig.issueKey)
	request.Header.Set("Content-Type", "application/json")
	digest := sha256.New()
	writeRequestFields(digest, request, request.Method, keyedAskPattern, patternWildcards(keyedAskPattern))
	io.WriteString(digest, keyedAskBody)
	// A dead holder leaves the admitted request's fingerprint and lease, but no answer or mark.
	seedExec(t, rig.database, "the dead ask holder's key", `
		insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at)
		values ($1, $2, $3, $4, $5, now() - interval '2 minutes')
	`, keyedAskLogin, keyedAskKey, hex.EncodeToString(digest.Sum(nil)), request.Method, request.URL.Path)

	repeat := rig.send(t)
	if count := rig.count(t); count != 1 {
		t.Errorf("repeat after the holder died left %d ask rows with question %q, want 1", count, keyedAskQuestion)
	}
	if repeat.Code != http.StatusCreated || replayed(repeat) {
		t.Errorf("repeat after the holder died: status=%d replayed=%v body=%s, want a new 201", repeat.Code, replayed(repeat), repeat.Body.String())
	}
	var attempt int
	if err := rig.database.Pool.QueryRow(t.Context(), `select attempt from request_keys where login = $1 and idempotency_key = $2`,
		keyedAskLogin, keyedAskKey).Scan(&attempt); err != nil {
		t.Fatalf("read the repeat's attempt: %v", err)
	}
	if attempt != 2 {
		t.Errorf("repeat holds attempt %d, want attempt 2 on the admitted key", attempt)
	}
}
