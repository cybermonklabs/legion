package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestArchitectAuthorityRetriesAMovedRevisionWithoutChangingTheReservation(t *testing.T) {
	t.Parallel()
	w, _, _ := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	now := time.Now().UTC()
	w.now = func() time.Time { return now }
	w.outbox.project = "test"
	attempt := record.SessionAttempt{ID: "00000000-0000-4000-8000-000000000061", Issue: engineRequestTestIssue,
		Role: "architect", Claim: "legion-test-test-215-architect", RunEpoch: 2, ModeEpoch: 1, Revision: 10, IntentAt: now}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := record.WantSessionAttempt(ctx, tx, attempt); err != nil {
			return err
		}
		started, found, err := record.StartSessionAttempt(ctx, tx, attempt.ID, 4, "00000000-0000-4000-8000-000000000062")
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("attempt %s did not start", attempt.ID)
		}
		attempt = started
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	type post struct {
		request engineevent.EngineArchitectAuthorityRequest
		body    string
	}
	var mu sync.Mutex
	var posts []post
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/" + engineRequestTestIssue:
			revision := 10
			if len(posts) == 1 {
				revision = 12
			} else if len(posts) >= 2 {
				revision = 14
			}
			fmt.Fprintf(rw, `{"key":%q,"project":"TEST","status":"in_progress","last_seq":%d}`, engineRequestTestIssue, revision)
		case "POST /api/v2/issues/" + engineRequestTestIssue + "/architect-authority":
			wire, err := io.ReadAll(r.Body)
			var grant engineevent.EngineArchitectAuthorityRequest
			if err != nil || json.Unmarshal(wire, &grant) != nil {
				http.Error(rw, "invalid authority request", http.StatusBadRequest)
				return
			}
			posts = append(posts, post{request: grant, body: string(wire)})
			switch len(posts) {
			case 1:
				rw.WriteHeader(http.StatusConflict)
				fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"architect_authority","answer":"refused","reason":"revision_moved","current_revision":12,"result":null}`, grant.RequestID)
			case 2:
				rw.WriteHeader(http.StatusServiceUnavailable)
			default:
				if string(wire) != posts[1].body {
					http.Error(rw, "the request changed after losing its reply", http.StatusBadRequest)
					return
				}
				fmt.Fprintf(rw, `{"request_id":%q,"request_kind":"architect_authority","answer":"committed","current_revision":13,"result":{"authority_epoch":%d}}`, grant.RequestID, grant.AuthorityEpoch)
			}
		default:
			http.NotFound(rw, r)
		}
	}))
	defer server.Close()
	w.dispatch = dispatch.New(server.URL, 1, server.Client().Transport)
	w.outbox.dispatch = w.dispatch
	pinErr := w.pinArchitectAuthority(ctx, &attempt)
	mu.Lock()
	got := append([]post(nil), posts...)
	mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("Dispatch saw %d authority requests, want the refused request and its replacement", len(got))
	}
	if !errors.Is(pinErr, supervise.ErrLaunchWaits) {
		t.Fatalf("authority after losing the reply = %v, want the launch to wait for the committed answer", pinErr)
	}
	first, replacement := got[0].request, got[1].request
	if first.ExpectedRevision != 10 || replacement.ExpectedRevision != 12 ||
		first.RequestID == "" || replacement.RequestID == "" || first.RequestID == replacement.RequestID {
		t.Fatalf("revision_moved must replace the request ID and revision: first %+v, replacement %+v", first, replacement)
	}
	for _, req := range []engineevent.EngineArchitectAuthorityRequest{first, replacement} {
		if req.AuthorityEpoch != 1 || req.SessionAttempt != attempt.ID || req.RunEpoch != 2 || req.ModeEpoch != 1 {
			t.Fatalf("authority request did not use the same reserved attempt and epoch: %+v", req)
		}
	}
	for i, want := range []string{"refused", "owed"} {
		id := got[i].request.RequestID
		request, found, err := record.ReadEngineRequest(ctx, w.pool, id)
		if err != nil || !found || request.State != want || string(request.Body) != got[i].body {
			t.Fatalf("saved request %s = %+v, found %t, err %v; want %s with the exact posted body", id, request, found, err, want)
		}
	}

	var resumed record.SessionAttempt
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		saved, found, err := record.ReadSessionAttempt(ctx, tx, attempt.ID)
		if err != nil {
			return err
		}
		if !found || saved.AuthorityEpoch != 1 || saved.State != record.SessionStarting {
			return fmt.Errorf("saved architect attempt = %+v, found %t; want starting with one reserved epoch", saved, found)
		}
		resumed = saved
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	restarted := &workflowRuntime{pool: w.pool, records: record.NewStore(), dispatch: w.dispatch, dispatchProject: "TEST", now: w.now, log: quietLogger()}
	restarted.outbox = &outbox{pool: restarted.pool, records: restarted.records, dispatch: restarted.dispatch,
		project: "test", dispatchProject: "TEST", now: restarted.clockNow, log: restarted.log}
	if err := restarted.pinArchitectAuthority(ctx, &resumed); err != nil {
		t.Fatalf("an exact retry of the lost reply did not recover the architect's grant: %v", err)
	}
	if err := restarted.pinArchitectAuthority(ctx, &resumed); err != nil {
		t.Fatalf("the committed grant was not reusable: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 3 || posts[2] != got[1] || resumed.AuthorityEpoch != 1 {
		t.Fatalf("restart sent %+v and reserved epoch %d; want exactly one repeat of %+v at epoch 1", posts, resumed.AuthorityEpoch, got[1])
	}
}
