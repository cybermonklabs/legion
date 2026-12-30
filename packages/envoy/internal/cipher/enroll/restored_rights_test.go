package enroll

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r endRig) endRestored(ctx context.Context) (ended RestoredRights, err error) {
	err = pgx.BeginTxFunc(ctx, r.svc.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (err error) {
		ended, err = r.svc.EndRestoredRights(ctx, tx, nil, nil)
		return err
	})
	return ended, err
}

func TestTheEndOfARestoredBackupTakesALoginThatItWaitedFor(t *testing.T) {
	t.Parallel()
	r := newEndRig(t)
	writer := beginOn(t, r.svc.Store.Pool)
	_, err := r.svc.IssueTokenLoginTx(t.Context(), writer, machineLoginOf(newLoginKey(t), time.Now().Add(-time.Minute), time.Now().Add(59*time.Minute)))
	require.NoError(t, err)
	answer := make(chan error, 1)
	ended := make(chan RestoredRights, 1)
	ctx := testwait.Context(t)
	go func() {
		rights, err := r.endRestored(ctx)
		ended <- rights
		answer <- err
	}()
	awaitBehind(t, r.svc.Store.Pool, writer, 1, "the command", answer)
	require.NoError(t, writer.Commit(t.Context()))
	require.NoError(t, testwait.Receive(t, "the command", answer))
	require.Equal(t, 1, (<-ended).MachineLogins)
	require.Zero(t, r.count(t, liveLogins), "a login that was written before the end is still live")
}

type meetingEnd struct {
	name    string
	tables  []string
	prepare func(t *testing.T, r endRig) (end func(ctx context.Context) error)
}

func meetingEnds() []meetingEnd {
	const (
		holder          = "ada@example.com"
		browserSessions = "browser_sessions"
		personSignIns   = "person_signins"
		machineLogins   = "launcher_credentials"
		actorBindings   = "oauth_actor_bindings"
		refreshTokens   = "oauth_refresh_tokens"
		accessTokens    = "oauth_access_tokens"
		enrollments     = "enrollments"
		grants          = "grants"
		requests        = "requests"
	)
	signedIn := func(t *testing.T, r endRig) string {
		cred := mintCredential(t, r.svc, str(holder), nil, "signin-box")
		r.session(t, cred, "box")
		return insertSignIn(t, r.svc, cred, holder)
	}
	return []meetingEnd{
		{"the end of a pod", []string{machineLogins, refreshTokens, accessTokens, enrollments, grants, requests}, func(t *testing.T, r endRig) func(ctx context.Context) error {
			r.worker(t, r.login(t, launcherAccount, endingPod), endingPod, "", "")
			return func(ctx context.Context) error {
				_, err := r.endIn(ctx, podEnd(endingPod))
				return err
			}
		}},
		{"the end of an account", []string{machineLogins, refreshTokens, accessTokens}, func(t *testing.T, r endRig) func(ctx context.Context) error {
			r.session(t, r.machine(t), "box")
			return func(ctx context.Context) error {
				_, err := r.endIn(ctx, accountEnd(time.Time{}))
				return err
			}
		}},
		{"the revoke of a login", []string{machineLogins, refreshTokens, accessTokens, enrollments, grants, requests}, func(t *testing.T, r endRig) func(ctx context.Context) error {
			cred := r.machine(t)
			r.session(t, cred, "box")
			return func(ctx context.Context) error {
				return pgx.BeginTxFunc(ctx, r.svc.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
					return r.svc.RevokeReusedCredential(ctx, tx, cred.ID.String())
				})
			}
		}},
		{"the revoke of a sign-in", []string{personSignIns, accessTokens, machineLogins, refreshTokens, enrollments, grants, requests}, func(t *testing.T, r endRig) func(ctx context.Context) error {
			signIn := signedIn(t, r)
			return func(ctx context.Context) error {
				_, err := r.svc.RevokePersonSignIn(ctx, signIn, holder, holder)
				return err
			}
		}},
		{"the revoke of a replaced account", []string{browserSessions, personSignIns, accessTokens, machineLogins, refreshTokens, enrollments, grants, requests}, func(t *testing.T, r endRig) func(ctx context.Context) error {
			signedIn(t, r)
			return func(ctx context.Context) error {
				_, err := r.svc.RevokePersonSubject(ctx, holder, "https://accounts.example", "replaced", "holder", 1)
				return err
			}
		}},
		{"the end of an actor", []string{actorBindings, accessTokens}, func(t *testing.T, r endRig) func(ctx context.Context) error {
			binding, _, err := r.tokens.RegisterActorBinding(t.Context(), serviceends.Origin{}, oauthstore.ActorBinding{
				Session: "actor-session", ActorUID: "actor-uid", Generation: 7, Registrar: launcherAccount, Owner: "owner",
				Thumbprint: "key-thumbprint", Person: holder, ProjectScope: "named", Projects: []string{"ACME"},
			}, "actor")
			require.NoError(t, err)
			return func(ctx context.Context) error { return r.tokens.EndActorBinding(ctx, binding) }
		}},
	}
}

func TestTheEndOfARestoredBackupMeetsNoOtherEndHeadOn(t *testing.T) {
	t.Parallel()
	const command = "the command"
	for _, met := range meetingEnds() {
		for _, table := range met.tables {
			for _, order := range [][]string{{command, met.name}, {met.name, command}} {
				t.Run(order[0]+" first and both wait at "+table+" with "+order[1], func(t *testing.T) {
					t.Parallel()
					r := newEndRig(t)
					calls := map[string]func(ctx context.Context) error{
						met.name: met.prepare(t, r),
						command: func(ctx context.Context) error {
							_, err := r.endRestored(ctx)
							return err
						},
					}
					ahead := beginOn(t, r.svc.Store.Pool)
					_, err := ahead.Exec(t.Context(), `lock table `+table+` in exclusive mode`)
					require.NoError(t, err)
					answers := make(chan error, len(order))
					ctx := testwait.Context(t)
					for i, call := range order {
						go func() { answers <- calls[call](ctx) }()
						awaitBehind(t, r.svc.Store.Pool, ahead, i+1, call, answers)
					}
					require.NoError(t, ahead.Commit(t.Context()))
					for range order {
						require.NoError(t, testwait.Receive(t, "the command or the end", answers))
					}
					require.Zero(t, r.count(t, `select count(*) from launcher_credentials where revoked_at is null`))
					require.Zero(t, r.count(t, liveRuntimes))
				})
			}
		}
	}
}
