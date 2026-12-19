package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestR1AbandonedRegistration(t *testing.T) {
	for _, form := range []string{"worker", "launched_controller", "operator_controller"} {
		for _, order := range []string{"older_in_write", "newer_answers_first", "older_settles_first"} {
			t.Run(form+"/"+order, func(t *testing.T) {
				h := newControllerHarness(t, form == "launched_controller")
				var token claim.Token
				var boot string
				switch form {
				case "worker":
					token, boot = h.launch("LEGION-208", claim.RoleImplementer)
				case "launched_controller":
					token, boot = h.launchController()
				case "operator_controller":
					token, boot = claim.ControllerToken(testProject), h.mintedSecret()
				}
				var olderGate, newerGate *r1RegisterBarrier
				releaseWrite := func() {}
				var awaitWrite func()
				if order == "older_in_write" {
					releaseWrite, awaitWrite = r1HoldRegistrationWrite(t, h, form == "operator_controller")
				} else {
					olderGate = r1NewRegisterBarrier()
					if order == "older_settles_first" {
						newerGate = r1NewRegisterBarrier()
					}
				}
				h.tokens = NewBootTokens(r1DelayedBootLookup{BootTokenStore: h.store, older: olderGate, newer: newerGate})
				h.serve(form == "launched_controller")
				olderContext := make(chan context.Context, 1)
				olderSettled, newerSettled, newerArrived := make(chan struct{}), make(chan struct{}), make(chan struct{})
				handler := h.handler
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					attempt := r.Header.Get("X-R1-Attempt")
					switch attempt {
					case "older":
						olderContext <- r.Context()
						defer close(olderSettled)
					case "newer":
						close(newerArrived)
						defer close(newerSettled)
					}
					handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), r1RegisterAttempt{}, attempt)))
				}))
				runContext, stopClients := context.WithCancel(h.ctx)
				abandoned, giveUp := context.WithCancel(runContext)
				var clients sync.WaitGroup
				t.Cleanup(func() {
					giveUp()
					stopClients()
					olderGate.open()
					newerGate.open()
					releaseWrite()
					server.Close()
					clients.Wait()
				})
				body := claim.RegisterRequest{
					BootToken: boot, SessionID: "ses_registration_retry", OmpSessionFile: "/sessions/registration-retry.jsonl",
					AgentID: "registration-retry", PluginContract: DaemonAPIVersion(),
				}
				start := func(ctx context.Context, attempt string) <-chan r1HTTPAnswer {
					answer := make(chan r1HTTPAnswer, 1)
					clients.Add(1)
					go func() {
						defer clients.Done()
						answer <- r1Post(server.Client(), ctx, server.URL+"/legion/v1/claims/register", body, attempt)
					}()
					return answer
				}
				first := start(abandoned, "older")
				requestContext := testwait.Receive(t, "the older registration reaches the HTTP server", olderContext)
				if awaitWrite != nil {
					awaitWrite()
				} else {
					testwait.Receive(t, "the older registration finishes its boot-token lookup", olderGate.entered)
				}

				giveUp()

				if got := testwait.Receive(t, "the abandoned HTTP client returns", first); !errors.Is(got.err, context.Canceled) {
					t.Fatalf("abandoned registration = %d, %v; want client cancellation", got.status, got.err)
				}
				testwait.Receive(t, "the cancellation reaches the server request", requestContext.Done())
				second := start(runContext, "newer")
				testwait.Receive(t, "the retry reaches the HTTP server", newerArrived)
				var accepted r1HTTPAnswer
				switch order {
				case "older_in_write":
					releaseWrite()
					accepted = testwait.Receive(t, "the retry answers after the older write", second)
				case "newer_answers_first":
					accepted = testwait.Receive(t, "the retry answers before the older lookup returns", second)
					olderGate.open()
				case "older_settles_first":
					testwait.Receive(t, "the retry finishes its boot-token lookup", newerGate.entered)
					olderGate.open()
					testwait.Receive(t, "the older registration settles before the retry", olderSettled)
					newerGate.open()
					accepted = testwait.Receive(t, "the retry answers after the older request settles", second)
				}
				testwait.Receive(t, "the older registration handler finishes", olderSettled)
				testwait.Receive(t, "the retry registration handler finishes", newerSettled)
				if accepted.err != nil || accepted.status != http.StatusOK {
					t.Fatalf("retry registration = %d, %v; body %s", accepted.status, accepted.err, accepted.body)
				}
				registration := r1Decode[claim.RegisterResponse](t, accepted)
				if registration.Secret == "" || registration.ClaimToken != token || registration.Generation == 0 {
					t.Fatal("the accepted retry returned no usable claim registration")
				}

				if form != "operator_controller" {
					ready := r1Post(server.Client(), runContext, server.URL+"/legion/v1/claims/ready", claim.ReadyRequest{
						ClaimToken: token, SessionID: body.SessionID, Secret: registration.Secret, Generation: registration.Generation,
					}, "")
					if ready.err != nil || ready.status != http.StatusNoContent {
						t.Errorf("ready with the accepted retry's secret after all older decisions settled = %d, %v; want 204; body %s",
							ready.status, ready.err, ready.body)
					} else if got := h.stored(token).State; got != supervise.StateReady {
						t.Errorf("ready left the durable claim %s, want ready", got)
					}
				}
				if form != "worker" {
					granted := r1Post(server.Client(), runContext, server.URL+"/legion/v1/grants", GrantRequest{
						SessionID: body.SessionID, Secret: registration.Secret,
					}, "")
					if granted.err != nil || granted.status != http.StatusOK {
						t.Errorf("controller grant with the accepted retry's secret after all older decisions settled = %d, %v; want 200; body %s",
							granted.status, granted.err, granted.body)
					} else if grant := r1Decode[GrantResponse](t, granted); grant.GrantID == "" {
						t.Error("the controller grant route returned no grant")
					}
				}
			})
		}
	}
}

type r1HTTPAnswer struct {
	status int
	body   []byte
	err    error
}

func r1Post(client *http.Client, ctx context.Context, url string, body any, attempt string) r1HTTPAnswer {
	encoded, err := json.Marshal(body)
	if err != nil {
		return r1HTTPAnswer{err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(encoded))
	if err != nil {
		return r1HTTPAnswer{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	if attempt != "" {
		req.Header.Set("X-R1-Attempt", attempt)
	}
	response, err := client.Do(req)
	if err != nil {
		return r1HTTPAnswer{err: err}
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	return r1HTTPAnswer{status: response.StatusCode, body: read, err: err}
}

func r1Decode[T any](t *testing.T, answer r1HTTPAnswer) T {
	t.Helper()
	var decoded T
	if err := json.Unmarshal(answer.body, &decoded); err != nil {
		t.Fatalf("decode the API answer: %v", err)
	}
	return decoded
}

type r1RegisterAttempt struct{}

type r1RegisterBarrier struct {
	entered chan struct{}
	release chan struct{}
	enter   sync.Once
	opened  sync.Once
}

func r1NewRegisterBarrier() *r1RegisterBarrier {
	return &r1RegisterBarrier{entered: make(chan struct{}), release: make(chan struct{})}
}

func (b *r1RegisterBarrier) wait() {
	b.enter.Do(func() { close(b.entered) })
	<-b.release
}

func (b *r1RegisterBarrier) open() {
	if b != nil {
		b.opened.Do(func() { close(b.release) })
	}
}

type r1DelayedBootLookup struct {
	BootTokenStore
	older *r1RegisterBarrier
	newer *r1RegisterBarrier
}

func (s r1DelayedBootLookup) ClaimByBootTokenHash(ctx context.Context, hash []byte) (supervise.Claim, bool, error) {
	c, known, err := s.BootTokenStore.ClaimByBootTokenHash(ctx, hash)
	if err == nil {
		// A completed lookup keeps cancellation from reducing this to a truncated-body test.
		switch ctx.Value(r1RegisterAttempt{}) {
		case "older":
			if s.older != nil {
				s.older.wait()
			}
		case "newer":
			if s.newer != nil {
				s.newer.wait()
			}
		}
	}
	return c, known, err
}

func r1HoldRegistrationWrite(t *testing.T, h *harness, operator bool) (release, await func()) {
	t.Helper()
	const key = 6978
	holder, err := h.store.Pool().BeginTx(h.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the registration write gate: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if err := holder.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
				t.Errorf("release the registration write gate: %v", err)
			}
		})
	}
	t.Cleanup(release)
	var holderPID int32
	if err := holder.QueryRow(h.ctx, `select pg_backend_pid() from (select pg_advisory_xact_lock($1)) held`, key).Scan(&holderPID); err != nil {
		t.Fatalf("hold the registration write gate: %v", err)
	}
	table, column := "claims", "capability_hash"
	if operator {
		table, column = "controllers", "secret_hash"
	}
	if _, err := h.store.Pool().Exec(h.ctx, fmt.Sprintf(`
		create function r1_hold_registration() returns trigger language plpgsql as
		$$ begin
			perform pg_advisory_xact_lock(%[1]d);
			return new;
		end $$;
		create trigger r1_hold_registration before update on %[2]s for each row
		when (new.%[3]s is not null and new.%[3]s is distinct from old.%[3]s)
		execute function r1_hold_registration();`, key, table, column)); err != nil {
		t.Fatalf("hold registration writes in the database: %v", err)
	}
	await = func() {
		pid := testwait.Until(t, "the older registration's backend reaches its secret write", func() (int32, bool) {
			var pid int32
			if err := h.store.Pool().QueryRow(h.ctx, `select coalesce((select pid from pg_locks
				where locktype = 'advisory' and not granted and objid::bigint = $1
				and database = (select oid from pg_database where datname = current_database())), 0)`, key).Scan(&pid); err != nil {
				t.Fatalf("identify the registration backend waiting on the write gate: %v", err)
			}
			return pid, pid != 0
		})
		var blocked bool
		if err := h.store.Pool().QueryRow(h.ctx, `select $2::integer = any(pg_blocking_pids($1))`, pid, holderPID).Scan(&blocked); err != nil {
			t.Fatalf("read the registration backend's write barrier: %v", err)
		}
		if !blocked {
			t.Fatalf("registration backend %d is not blocked by the held write transaction %d", pid, holderPID)
		}
	}
	return release, await
}
