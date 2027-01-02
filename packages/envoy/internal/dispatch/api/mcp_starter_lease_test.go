package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type heldMCPProvenance struct {
	reader  harnessProvenanceReader
	entered chan struct{}
	release chan struct{}
}

func (h heldMCPProvenance) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if strings.Contains(query, "tool_started") {
		select {
		case h.entered <- struct{}{}:
		default:
		}
		select {
		case <-h.release:
		case <-ctx.Done():
		}
	}
	return h.reader.QueryRow(ctx, query, args...)
}

func TestMCPAuthorizedRequestAcrossStarterLease(t *testing.T) {
	t.Parallel()
	handler, database, _, s := newRegisteredTestServer(t, testServerOptions{})
	harness, reader := mcpHarnessDatabase(t)
	s.deps.HarnessReader = reader
	issue := createInteractionIssue(t, handler, "MCP", "The issue held through renewal", "The authorized read reached Dispatch.")
	token := mintPersonalToken(t, handler, "alice", "starter lease", []string{model.ScopePerson})
	grant := runGrant{Kind: "token", Login: "alice", TokenID: token.ID, Scope: []string{model.ScopePerson}}
	ref := uuid.NewString()
	mcpSQL(t, database.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
		values ($1,'alice',$2,'MCP','{"authorized read"}','{}',clock_timestamp(),clock_timestamp(),1)`, ref, issue.PrimaryArtifactID)
	run, bearer, session := mcpBoundRunFixture(t, s, harness, "define", ref, grant)
	mcpStartFixture(t, harness, session, 1, "held-lease-read", 3)
	var originalExpiry time.Time
	if err := database.Pool.QueryRow(t.Context(), "select consumer_expires_at from harness_runs where id=$1", run).Scan(&originalExpiry); err != nil {
		t.Fatal(err)
	}
	held := heldMCPProvenance{reader: reader, entered: make(chan struct{}, 1), release: make(chan struct{})}
	s.deps.HarnessReader = held
	host := httptest.NewServer(handler)
	defer host.Close()
	call := mcpCallFixture(t, "dispatch_read", session, session, "held-lease-read", map[string]string{"issue": issue.Key})
	type response struct {
		status int
		body   []byte
		err    error
	}
	answered := make(chan response, 1)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, host.URL+mcpPath, strings.NewReader(call))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	go func() {
		r, err := host.Client().Do(req)
		if err != nil {
			answered <- response{err: err}
			return
		}
		defer r.Body.Close()
		body, err := io.ReadAll(r.Body)
		answered <- response{r.StatusCode, body, err}
	}()
	defer func() {
		if held.release != nil {
			close(held.release)
		}
	}()
	select {
	case <-held.entered:
	case got := <-answered:
		t.Fatalf("the request never reached the provenance barrier: %d %s (%v)", got.status, got.body, got.err)
	case <-time.After(5 * time.Second):
		t.Fatal("the authorized request did not enter the provenance read")
	}
	started := time.Now()
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for time.Since(started) < harnessRunLease {
		select {
		case got := <-answered:
			t.Fatalf("request finished before release: %d %s (%v)", got.status, got.body, got.err)
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-tick.C:
			mcpClaimRun(t, s, run, "test-starter", true)
		}
	}
	var pastOriginal, currentLive bool
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp() >= $2::timestamptz,
		consumer = 'test-starter' and consumer_expires_at > clock_timestamp() from harness_runs where id=$1`, run, originalExpiry).Scan(&pastOriginal, &currentLive); err != nil || !pastOriginal || !currentLive {
		t.Fatalf("the request did not cross the original expiry under the live starter: past=%v live=%v, %v", pastOriginal, currentLive, err)
	}
	mcpClaimRun(t, s, run, "impostor", false)
	if _, err := s.recoverHarnessRunSession(t.Context(), run, "impostor"); !errors.Is(err, errHarnessRunNotOwned) {
		t.Fatalf("a different starter bound the held grant: %v", err)
	}
	if err := s.endHarnessRun(t.Context(), run, "impostor"); !errors.Is(err, errHarnessRunNotOwned) {
		t.Fatalf("a different starter revoked the held grant: %v", err)
	}
	close(held.release)
	held.release = nil
	select {
	case got := <-answered:
		if got.err != nil {
			t.Fatal(got.err)
		}
		result := requireMCPResult(t, got.status, got.body, false)
		if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "The issue held through renewal") {
			t.Fatal("the released request did not return the real issue")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the request was not answered after release")
	}
	mcpSQL(t, database.Pool, `update harness_runs set consumer_expires_at = clock_timestamp()-interval '1 second' where id=$1`, run)
	mcpClaimRun(t, s, run, "replacement", true)
	if _, err := s.recoverHarnessRunSession(t.Context(), run, "test-starter"); !errors.Is(err, errHarnessRunNotOwned) {
		t.Fatalf("the replaced starter rebound the grant: %v", err)
	}
	if err := s.endHarnessRun(t.Context(), run, "test-starter"); !errors.Is(err, errHarnessRunNotOwned) {
		t.Fatalf("the replaced starter revoked the current grant: %v", err)
	}
	if got, err := s.recoverHarnessRunSession(t.Context(), run, "replacement"); err != nil || got != session {
		t.Fatalf("the current starter could not recover the same root: %s, %v", got, err)
	}
	// The gateway never does this. Change only the fixture's lookup result to
	// check that repeat binding tests the winner as well as the session ID.
	mcpSQL(t, harness, `update sessions set creation_attempt=$2 where id=$1`, session, uuid.New())
	if got, err := s.recoverHarnessRunSession(t.Context(), run, "replacement"); got != uuid.Nil || err == nil {
		t.Fatalf("repeat binding accepted a different winner in the same root: %s, %v", got, err)
	}
	if err := s.endHarnessRun(t.Context(), run, "replacement"); err != nil {
		t.Fatal(err)
	}
	if code, raw := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, call); code != http.StatusUnauthorized {
		t.Fatalf("the revoked grant still reached the read: %d %s", code, raw)
	}
}

func TestMCPRecoveryRefusesUnknownAndForeignWinners(t *testing.T) {
	t.Parallel()
	handler, database, _, s := newRegisteredTestServer(t, testServerOptions{})
	harness, reader := mcpHarnessDatabase(t)
	s.deps.HarnessReader = reader
	host := httptest.NewServer(handler)
	defer host.Close()
	issue := createInteractionIssue(t, handler, "MCP", "Winner refusal fixture", "A pending grant must not call any tools.")
	token := mintPersonalToken(t, handler, "alice", "winner refusal", []string{model.ScopePerson})
	grant := runGrant{Kind: "token", Login: "alice", TokenID: token.ID, Scope: []string{model.ScopePerson}}
	start := func(t *testing.T) (uuid.UUID, uuid.UUID, string) {
		t.Helper()
		id := uuid.New()
		mcpSQL(t, database.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
			values ($1,'alice',$2,'MCP','{"pending"}','{}',clock_timestamp(),clock_timestamp(),1)`, id, issue.PrimaryArtifactID)
		err := s.createHarnessRun(t.Context(), id, "define", id.String(), grant, time.Now().Add(time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		mcpClaimRun(t, s, id, "starter", true)
		attempt, bearer, err := s.beginHarnessRunAttempt(t.Context(), id, "starter")
		if err != nil {
			t.Fatal(err)
		}
		return id, attempt, bearer
	}
	requireUnauthorized := func(t *testing.T, bearer string) {
		t.Helper()
		const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
		if code, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, list); code != http.StatusUnauthorized {
			t.Fatalf("an unbound grant listed tools: %d %s", code, body)
		}
	}
	for _, scenario := range []string{"null", "unknown", "foreign"} {
		t.Run(scenario, func(t *testing.T) {
			run, attempt, bearer := start(t)
			winner, want := uuid.New(), "does not match a live grant of this run"
			var otherBearer string
			switch scenario {
			case "foreign":
				_, winner, otherBearer = start(t)
			case "null":
				winner, want = attempt, "no committed creation attempt"
			}
			root := mcpCommitRunRoot(t, harness, run, winner, "service:dispatch")
			if scenario == "null" {
				mcpSQL(t, harness, "update sessions set creation_attempt = null where id=$1", root)
			}
			requireUnauthorized(t, bearer)
			bound, err := s.recoverHarnessRunSession(t.Context(), run, "starter")
			if bound != uuid.Nil || err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("starter did not receive the visible %s winner refusal: %s %v", scenario, bound, err)
			}
			var unbound bool
			if err := database.Pool.QueryRow(t.Context(), `select session is null and winning_attempt is null and bearer_sha256 is null
				from harness_runs where id=$1`, run).Scan(&unbound); err != nil || !unbound {
				t.Fatalf("the refusal changed the pending run: unbound=%v, %v", unbound, err)
			}
			requireUnauthorized(t, bearer)
			if otherBearer != "" {
				requireUnauthorized(t, otherBearer)
			}
		})
	}
}
