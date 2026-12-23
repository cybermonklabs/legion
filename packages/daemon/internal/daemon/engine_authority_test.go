package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestA2ArchitectStartsOnlyWithItsCommittedAuthorityEpoch(t *testing.T) {
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	const issue = "TEST-215"
	const path = "/api/v2/issues/" + issue
	claimed := make(chan engineevent.EngineArchitectAuthorityRequest, 3)
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		switch req.Method + " " + req.URL.Path {
		case "GET " + path:
			fmt.Fprintf(rw, `{"key":%q,"project":"TEST","status":"in_progress","last_seq":24}`, issue)
		case "POST " + path + "/session-facts":
			var fact engineevent.EngineSessionFactRequest
			if err := json.NewDecoder(req.Body).Decode(&fact); err != nil {
				t.Error(err)
				rw.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"session_fact","answer":"committed","current_revision":24,"result":null}`, fact.RequestID)
		case "POST " + path + "/architect-authority":
			var authority engineevent.EngineArchitectAuthorityRequest
			if err := json.NewDecoder(req.Body).Decode(&authority); err != nil || authority.ExpectedRevision != 24 {
				t.Errorf("authority write missed the current revision: %+v, error %v", authority, err)
				rw.WriteHeader(http.StatusBadRequest)
				return
			}
			claimed <- authority
			fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"architect_authority","answer":"committed","current_revision":25,"result":{"authority_epoch":%d}}`, authority.RequestID, authority.AuthorityEpoch)
		default:
			http.NotFound(rw, req)
		}
	}))
	defer server.Close()
	w.dispatch = dispatch.New(server.URL, 1, nil)
	w.outbox.pool, w.outbox.records, w.outbox.dispatch = w.pool, w.records, w.dispatch
	w.outbox.dispatchProject, w.outbox.log, w.outbox.now = "TEST", w.log, time.Now
	c := supervise.Claim{Token: "legion-test-test-215-architect", Role: claim.RoleArchitect, Issue: issue, Tree: issue, Generation: 7}
	first, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || first.AuthorityEpoch != 1 || len(claimed) != 1 {
		t.Fatalf("first launch %+v, %d authority writes, error %v", first, len(claimed), err)
	}
	if grant := <-claimed; grant.SessionAttempt != first.AttemptID || grant.AuthorityEpoch != 1 {
		t.Fatalf("first grant names %+v, want attempt %s at epoch 1", grant, first.AttemptID)
	}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.FinishSessionAttempt(ctx, tx, first.AttemptID, c.Generation, record.SessionEnded, "replacement", time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c.Generation++
	second, err := w.prepareEngineLaunch(ctx, c)
	if err != nil || second.AuthorityEpoch != 2 || second.AttemptID == first.AttemptID || len(claimed) != 1 {
		t.Fatalf("replacement launch %+v, %d authority writes, error %v; first %+v", second, len(claimed), err, first)
	}
	if grant := <-claimed; grant.SessionAttempt != second.AttemptID || grant.AuthorityEpoch != 2 {
		t.Fatalf("replacement grant names %+v, want attempt %s at epoch 2", grant, second.AttemptID)
	}
	for i, start := range []runtime.SessionStart{first, second} {
		var epoch string
		runtime.SessionVariables(start, func(name, value string) {
			if name == "LEGION_AUTHORITY_EPOCH" {
				epoch = value
			}
		})
		if want := fmt.Sprint(i + 1); epoch != want {
			t.Errorf("attempt %s has authority %q, want %q", start.AttemptID, epoch, want)
		}
	}
	if _, err := w.prepareEngineLaunch(ctx, c); err != nil || len(claimed) != 0 {
		t.Fatalf("recovery wrote another authority grant: error %v, posts %d", err, len(claimed))
	}
}
