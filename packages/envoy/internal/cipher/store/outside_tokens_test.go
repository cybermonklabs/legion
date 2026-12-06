package store_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestTheOutsideCountChecksExpiryAfterItsLockWait: the count of a project's live outside tokens
// (store.Store.LiveOutsideTokens) begins its transaction before it waits for the project's
// exclusive lock, so it must decide which tokens are live at its count statement, after that wait,
// and not at its transaction's start. For each row an outside token's liveness rests on (an
// ordinary token's own expiry, and a narrowed token's own expiry, its launcher credential's and
// that of the access token it was traded from), the test counts the project's one live token,
// holds the project's lock, starts a count and waits until it is blocked on that lock, expires the
// row at a moment after the count's transaction began, and releases the lock. The count answers no
// live token and no latest expiry.
//
// Control: the count reading liveness at now(), its transaction's start; each row's token is still
// counted, and the test fails naming the row.
func TestTheOutsideCountChecksExpiryAfterItsLockWait(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := testwait.Context(t)
	insertToken := func(t *testing.T, signature, projects string) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, `insert into oauth_access_tokens (signature, request_id, request, active, expires_at)
			values ($1, $1, jsonb_build_object('session', jsonb_build_object('extra',
				jsonb_build_object('project_scope', $2::text, 'projects', $3::text))), true, now() + interval '1 hour')`,
			signature, oauthwire.ProjectScopePerson, projects); err != nil {
			t.Fatalf("insert the access token %s: %v", signature, err)
		}
	}
	insertNarrowed := func(t *testing.T, signature, project string, credential *uuid.UUID, subject *string) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, `insert into oauth_narrowed_access_tokens
			(signature, request_id, request, active, expires_at, jwk_thumbprint, credential_id, subject_signature)
			values ($1, $1, jsonb_build_object('session', jsonb_build_object('extra',
				jsonb_build_object('project_scope', $2::text, 'projects', $3::text))), true, now() + interval '1 hour', 'test-thumbprint', $4, $5)`,
			signature, oauthwire.ProjectScopeReadPerson, project, credential, subject); err != nil {
			t.Fatalf("insert the narrowed token %s: %v", signature, err)
		}
	}

	for _, row := range []struct {
		name, project string
		// setup writes the project's one live outside token and answers the statement, with its
		// arguments, that expires the row the case is about at that statement's own moment.
		setup func(t *testing.T, project string) (expire string, args []any)
	}{
		{name: "an ordinary token's own expiry", project: "ORDINARY", setup: func(t *testing.T, project string) (string, []any) {
			insertToken(t, "ordinary-token", project)
			return `update oauth_access_tokens set expires_at = statement_timestamp() where signature = 'ordinary-token'`, nil
		}},
		{name: "a narrowed token's own expiry", project: "NARROWED", setup: func(t *testing.T, project string) (string, []any) {
			insertNarrowed(t, "narrowed-row", project, nil, nil)
			return `update oauth_narrowed_access_tokens set expires_at = statement_timestamp() where signature = 'narrowed-row'`, nil
		}},
		{name: "a narrowed token's launcher credential's expiry", project: "CREDENTIAL", setup: func(t *testing.T, project string) (string, []any) {
			credential := uuid.New()
			if _, err := st.Pool.Exec(ctx, `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, expires_at)
				values ($1, 'legion-daemon', 'cluster.example', $2, '{}'::jsonb, now() + interval '1 hour')`, credential, uuid.NewString()); err != nil {
				t.Fatalf("insert the launcher credential: %v", err)
			}
			insertNarrowed(t, "narrowed-credential", project, &credential, nil)
			return `update launcher_credentials set expires_at = statement_timestamp() where id = $1`, []any{credential}
		}},
		{name: "the expiry of the access token a narrowed token was traded from", project: "SUBJECT", setup: func(t *testing.T, project string) (string, []any) {
			subject := "subject-token"
			insertToken(t, subject, "ELSEWHERE")
			insertNarrowed(t, "narrowed-subject", project, nil, &subject)
			return `update oauth_access_tokens set expires_at = statement_timestamp() where signature = 'subject-token'`, nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			expire, args := row.setup(t, row.project)
			if live, err := st.LiveOutsideTokens(ctx, row.project); err != nil || live.Live != 1 {
				t.Fatalf("the count of %s before the expiry = %d, %v; want its one live token", row.project, live.Live, err)
			}

			holder, err := st.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the lock holder: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := oauthstore.LockDeveloperBoxCount(ctx, holder, row.project); err != nil {
				t.Fatalf("hold %s's lock: %v", row.project, err)
			}
			var holderPID int32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatalf("read the lock holder's backend: %v", err)
			}

			type countAnswer struct {
				live store.OutsideTokens
				err  error
			}
			counted := make(chan countAnswer, 1)
			go func() {
				live, err := st.LiveOutsideTokens(ctx, row.project)
				counted <- countAnswer{live, err}
			}()
			testwait.Until(t, "the count to wait on "+row.project+"'s lock", func() (bool, bool) {
				select {
				case got := <-counted:
					t.Fatalf("the count of %s returned %+v (error: %v) while its lock was held; want it to wait", row.project, got.live, got.err)
				default:
				}
				var waiting bool
				if err := st.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
					where $1 = any(pg_blocking_pids(pid)) and `+lockwaittest.WaitingOn("advisory")+`)`, holderPID).Scan(&waiting); err != nil {
					t.Fatalf("inspect the count's lock wait: %v", err)
				}
				return waiting, waiting
			})

			// The count's transaction began before it blocked, so this expiry is later than its start.
			if _, err := holder.Exec(ctx, expire, args...); err != nil {
				t.Fatalf("expire %s: %v", row.name, err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release %s's lock: %v", row.project, err)
			}
			got := testwait.Receive(t, "the count of "+row.project+" after its lock is released", counted)
			if got.err != nil || got.live.Live != 0 || got.live.LastExpiresAt != nil {
				t.Fatalf("the count of %s after %s expired during its lock wait = %d live, latest expiry %v, error %v; want no live token and no latest expiry",
					row.project, row.name, got.live.Live, got.live.LastExpiresAt, got.err)
			}
		})
	}
}
