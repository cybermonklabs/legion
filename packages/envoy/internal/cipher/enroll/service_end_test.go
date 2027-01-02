package enroll

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	endingPod        = "ending-pod"
	daemonsPod       = "daemons-pod"
	endSkew          = time.Minute
	neighbourAccount = "example-fleet@example-project.iam.gserviceaccount.com.example.com"
)

type endRig struct {
	podRig
	tokens *oauthstore.Store
}

func newEndRig(t *testing.T) endRig {
	t.Helper()
	r := newPodRig(t)
	r.svc.Skew = endSkew
	r.svc.Policy = fleets(map[string]string{machineAccountEmail: machineFleet, neighbourAccount: machineFleet})
	r.svc.ServiceEnrollers = map[string][]string{machineFleet: {podLoginService}}
	return endRig{podRig: r, tokens: oauthstore.New(r.svc.Store.Pool)}
}

func (r endRig) on(t *testing.T, pool *pgxpool.Pool) endRig {
	t.Helper()
	other := serviceOn(t, &store.Store{Pool: pool})
	other.Skew, other.Policy, other.Pod, other.Issuers = r.svc.Skew, r.svc.Policy, r.svc.Pod, r.svc.Issuers
	other.ServiceLogins, other.ServicesByAccount = r.svc.ServiceLogins, r.svc.ServicesByAccount
	return endRig{podRig: podRig{svc: other, issuer: r.issuer, key: r.key}, tokens: oauthstore.New(pool)}
}

func podEnd(uid string) serviceends.End {
	return serviceends.End{Kind: serviceends.KindPod, Record: uid, Reason: "its token leaked", By: "operator@example.com"}
}

func accountEnd() serviceends.End {
	return serviceends.End{Kind: serviceends.KindAccount, Record: machineAccountEmail, Reason: "its token leaked", By: "operator@example.com"}
}

func (r endRig) end(t *testing.T, end serviceends.End) Ended {
	t.Helper()
	done, err := r.svc.EndService(t.Context(), end)
	require.NoError(t, err)
	return done
}

func (r endRig) requireEnded(t *testing.T, end serviceends.End, want Ended, why ...any) {
	t.Helper()
	done := r.end(t, end)
	require.NoError(t, r.svc.Store.Pool.QueryRow(t.Context(), `select ended_at from service_ends where kind = $1 and record = $2`, end.Kind, end.Record).Scan(&want.At))
	require.Equal(t, want, done, why...)
}

func machineLoginOf(key loginKey, expires time.Time) TokenLogin {
	return TokenLogin{
		Subject: google.MachineSubject(google.Identity{Account: machineAccountEmail}, key.thumbprint), Service: machineFleet,
		Host: "example-machine", TokenExpires: expires, Expires: expires, Thumbprint: key.thumbprint, JWK: key.jwk,
	}
}

func (r endRig) issue(t *testing.T, login TokenLogin) Credential {
	t.Helper()
	id, err := r.svc.IssueTokenLogin(t.Context(), login)
	require.NoError(t, err)
	cred, err := r.svc.CredentialForKey(t.Context(), id.String(), login.Thumbprint)
	require.NoError(t, err)
	return cred
}

func (r endRig) machine(t *testing.T) Credential {
	t.Helper()
	return r.issue(t, machineLoginOf(newLoginKey(t), time.Now().Add(59*time.Minute)))
}

func (r endRig) session(t *testing.T, cred Credential, runtime string) Enrollment {
	t.Helper()
	name := "session-" + runtime
	enrolled, err := r.svc.Create(t.Context(), cred, Enrollment{Kind: "session", RuntimeID: runtime, Thumbprint: "tp-" + runtime, SessionID: &name})
	require.NoError(t, err)
	return enrolled
}

func (r endRig) grantWithAPassword(t *testing.T, of Enrollment) uuid.UUID {
	t.Helper()
	grant := insertLiveGrant(t, r.svc, of.ID)
	r.givePassword(t, grant)
	return grant
}

func (r endRig) givePassword(t *testing.T, grant uuid.UUID) {
	t.Helper()
	_, err := r.svc.Store.Pool.Exec(t.Context(), `insert into airlock_placeholders (placeholder_sha256, placeholder, grant_id, name, slot)
		values ($1, $1, $2, 'EXAMPLE_TOKEN', 'value')`, "password-of-"+grant.String(), grant)
	require.NoError(t, err)
}

func (r endRig) worker(t *testing.T, cred Credential, runtime, slot, session string) Enrollment {
	t.Helper()
	in := r.podEnrollment(t, cred, workerPodAccount, runtime)
	in.Slot, in.Thumbprint = slot, "tp-"+runtime+slot
	if session != "" {
		in.SessionID = &session
	}
	enrolled, err := r.svc.Create(t.Context(), cred, in)
	require.NoError(t, err)
	return enrolled
}

func (r endRig) serves(t *testing.T, cred Credential) bool {
	t.Helper()
	_, live, err := r.svc.AuthenticateLauncher(t.Context(), cred.ID.String())
	require.NoError(t, err)
	return live
}

func (r endRig) isLive(t *testing.T, enrolled Enrollment) bool {
	t.Helper()
	_, live, err := r.svc.Lookup(t.Context(), enrolled.ID.String())
	require.NoError(t, err)
	return live
}

func (r endRig) count(t *testing.T, sql string, args ...any) (rows int) {
	t.Helper()
	require.NoError(t, r.svc.Store.Pool.QueryRow(t.Context(), sql, args...).Scan(&rows))
	return rows
}

func (r endRig) tokenRequest(t *testing.T, signature string, origin oauthstore.Origin, credential string) *oauth2.Request {
	t.Helper()
	client, err := r.tokens.GetClient(t.Context(), oauthwire.ExchangeClientID)
	require.NoError(t, err)
	session := oauthstore.NewExchangeSession()
	session.Origin = origin
	if credential != "" {
		session.Extra[oauthwire.ExtraCredentialID] = credential
	}
	session.SetExpiresAt(oauth2.AccessToken, time.Now().Add(time.Hour))
	request := oauth2.NewRequest()
	request.SetID(signature)
	request.Client = client
	request.SetSession(session)
	return request
}

func (r endRig) storeToken(t *testing.T, signature string, origin oauthstore.Origin, credential string) {
	t.Helper()
	require.NoError(t, r.tokens.CreateAccessTokenSession(r.pinned(t, t.Context()), signature, r.tokenRequest(t, signature, origin, credential)))
}

func (r endRig) pinned(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	_, err := r.tokens.Secret(ctx)
	require.NoError(t, err)
	pinned, err := r.tokens.PinIssuer(ctx)
	require.NoError(t, err)
	return pinned
}

func (r endRig) tokenStored(t *testing.T, signature string) bool {
	t.Helper()
	return r.count(t, `select count(*) from oauth_access_tokens where active and signature = $1`, signature) == 1
}

type rightWriter struct {
	name       string
	end        serviceends.End
	table      string
	atConflict bool
	prepare    func(t *testing.T, r endRig) (write func(ctx context.Context, r endRig) error)
	refusal    error
	written    string
	after      func(t *testing.T, r endRig)
}

const (
	renewedLeases = `select count(*) from enrollments where lease_expires_at > now() + interval '50 minutes'`
	liveLogins    = `select count(*) from launcher_credentials where revoked_at is null and expires_at > now()`
	liveRuntimes  = `select count(*) from enrollments where revoked_at is null`
)

func shortenLeases(t *testing.T, r endRig) {
	t.Helper()
	_, err := r.svc.Store.Pool.Exec(t.Context(), `update enrollments set lease_expires_at = now() + interval '10 minutes'`)
	require.NoError(t, err)
}

func rightWriters() []rightWriter {
	issue := func(login func(t *testing.T, r endRig) TokenLogin) func(t *testing.T, r endRig) func(ctx context.Context, r endRig) error {
		return func(t *testing.T, r endRig) func(ctx context.Context, r endRig) error {
			made := login(t, r)
			return func(ctx context.Context, r endRig) error {
				_, err := r.svc.IssueTokenLogin(ctx, made)
				return err
			}
		}
	}
	create := func(make func(t *testing.T, r endRig) (Credential, Enrollment)) func(t *testing.T, r endRig) func(ctx context.Context, r endRig) error {
		return func(t *testing.T, r endRig) func(ctx context.Context, r endRig) error {
			cred, in := make(t, r)
			return func(ctx context.Context, r endRig) error {
				_, err := r.svc.Create(ctx, cred, in)
				return err
			}
		}
	}
	renew := func(make func(t *testing.T, r endRig) (Enrollment, string)) func(t *testing.T, r endRig) func(ctx context.Context, r endRig) error {
		return func(t *testing.T, r endRig) func(ctx context.Context, r endRig) error {
			enrolled, token := make(t, r)
			shortenLeases(t, r)
			return func(ctx context.Context, r endRig) error {
				_, err := r.svc.Renew(ctx, enrolled.ID.String(), token)
				return err
			}
		}
	}
	noLogin := func(t *testing.T, r endRig) {
		require.Zero(t, r.count(t, liveLogins), "a login that came before the end is still live")
	}
	noRuntime := func(t *testing.T, r endRig) {
		require.Zero(t, r.count(t, liveRuntimes), "an enrollment that the end takes is still live")
	}
	return []rightWriter{
		{name: "a machine's login", end: accountEnd(), table: "launcher_credentials", refusal: serviceends.ErrEnded, written: liveLogins, after: noLogin,
			prepare: issue(func(t *testing.T, r endRig) TokenLogin {
				return machineLoginOf(newLoginKey(t), time.Now().Add(59*time.Minute))
			})},
		{name: "an enrollment of the runtime by another pod's launcher", end: podEnd(endingPod), table: "enrollments", refusal: serviceends.ErrEnded, written: liveRuntimes, after: noRuntime,
			prepare: create(func(t *testing.T, r endRig) (Credential, Enrollment) {
				cred := r.login(t, launcherAccount, daemonsPod)
				return cred, r.podEnrollment(t, cred, workerPodAccount, endingPod)
			})},
		{name: "an enrollment of another pod by the launcher of an ended one", end: podEnd(daemonsPod), table: "enrollments", refusal: serviceends.ErrEnded, written: liveRuntimes, after: noRuntime,
			prepare: create(func(t *testing.T, r endRig) (Credential, Enrollment) {
				cred := r.login(t, launcherAccount, daemonsPod)
				return cred, r.podEnrollment(t, cred, workerPodAccount, "started-pod")
			})},
		{name: "the answer that an enrollment exists", end: accountEnd(), table: "enrollments", atConflict: true, refusal: serviceends.ErrEnded, written: liveRuntimes, after: noRuntime,
			prepare: create(func(t *testing.T, r endRig) (Credential, Enrollment) {
				cred := r.machine(t)
				r.session(t, cred, "box")
				return cred, Enrollment{Kind: "session", RuntimeID: "box", Thumbprint: "tp-box"}
			})},
		{name: "a renewal with the runtime's key alone", end: podEnd(endingPod), table: "enrollments", refusal: ErrNotLive, written: renewedLeases, after: noRuntime,
			prepare: renew(func(t *testing.T, r endRig) (Enrollment, string) {
				return r.worker(t, r.login(t, launcherAccount, daemonsPod), endingPod, "", ""), ""
			})},
		{name: "a renewal of a machine's own session", end: accountEnd(), table: "enrollments", refusal: ErrMachineLoginEnded, written: renewedLeases, after: noRuntime,
			prepare: renew(func(t *testing.T, r endRig) (Enrollment, string) { return r.session(t, r.machine(t), "box"), "" })},
	}
}

func awaitBehind[A any](t *testing.T, pool *pgxpool.Pool, holder pgx.Tx, waiters int, call string, answered <-chan A) {
	t.Helper()
	pid := holder.Conn().PgConn().PID()
	testwait.UntilBeforeAnswer(t, "it waits for the lock of the transaction before it", call, answered, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, pool, pid)
		return waiting, len(waiting) >= waiters
	})
}

func beginOn(t *testing.T, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.BeginTx(testwait.Context(t), pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func TestNoRightEscapesAnEnd(t *testing.T) {
	t.Parallel()
	each := func(t *testing.T, run func(t *testing.T, r endRig, w rightWriter, write func(ctx context.Context, r endRig) error)) {
		for _, w := range rightWriters() {
			t.Run(strings.ReplaceAll(w.name, "'", ""), func(t *testing.T) {
				t.Parallel()
				r := newEndRig(t)
				run(t, r, w, w.prepare(t, r))
			})
		}
	}
	start := func(t *testing.T, r endRig, w rightWriter, write func(ctx context.Context, r endRig) error, block func()) <-chan error {
		t.Helper()
		if w.atConflict {
			r.svc.testConflictHook = block
		} else {
			block()
		}
		wrote := make(chan error, 1)
		ctx := testwait.Context(t)
		go func() { wrote <- write(ctx, r) }()
		return wrote
	}
	t.Run("the end waits for", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, r endRig, w rightWriter, write func(ctx context.Context, r endRig) error) {
			pool, holder := r.svc.Store.Pool, beginOn(t, r.svc.Store.Pool)
			wrote := start(t, r, w, write, func() {
				if _, err := holder.Exec(context.Background(), `lock table `+w.table+` in exclusive mode`); err != nil {
					t.Errorf("hold %s: %v", w.table, err)
				}
			})
			awaitBehind(t, pool, holder, 1, "the write", wrote)
			ended := make(chan error, 1)
			ctx := testwait.Context(t)
			go func() {
				err := context.DeadlineExceeded
				for errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
					_, err = r.svc.EndService(ctx, w.end)
				}
				ended <- err
			}()
			awaitBehind(t, pool, holder, 2, "the end", ended)
			require.Equal(t, 1, r.count(t, `select count(*) from service_ends`), "a write that is under way keeps the end from being stored")
			require.NoError(t, holder.Rollback(t.Context()))
			if err := testwait.Receive(t, "the write that came before the end", wrote); !errors.Is(err, w.refusal) && !errors.Is(err, ErrNotLive) {
				require.NoError(t, err, "a write that the end overtook is refused for no other reason")
			}
			require.NoError(t, testwait.Receive(t, "the end that came after the write", ended))
			w.after(t, r)
		})
	})
	t.Run("the end refuses", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, r endRig, w rightWriter, write func(ctx context.Context, r endRig) error) {
			pool, ending := r.svc.Store.Pool, beginOn(t, r.svc.Store.Pool)
			wrote := start(t, r.on(t, storetest.RepeatableReadByDefault(t, r.svc.Store)), w, write, func() {
				if err := serviceends.LockEnd(context.Background(), ending, w.end.Kind, w.end.Record); err != nil {
					t.Errorf("take the lock of the end: %v", err)
				}
				if _, err := serviceends.StoreEnd(context.Background(), ending, w.end); err != nil {
					t.Errorf("end the pod or the account: %v", err)
				}
			})
			awaitBehind(t, pool, ending, 1, "the write", wrote)
			require.NoError(t, ending.Commit(t.Context()))
			require.ErrorIs(t, testwait.Receive(t, "the write that waited for the end", wrote), w.refusal)
			r.end(t, w.end)
			require.Zero(t, r.count(t, w.written), "the refused write left something")
		})
	})
	t.Run("two ends at once", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		first, second := r.login(t, launcherAccount, endingPod), r.login(t, launcherAccount, "second-pod")
		r.worker(t, second, endingPod, "", "")
		r.worker(t, first, "second-pod", "", "")
		answers := make(chan error, 3)
		ctx := testwait.Context(t)
		for _, uid := range []string{endingPod, "second-pod", endingPod} {
			go func() {
				_, err := r.svc.EndService(ctx, podEnd(uid))
				answers <- err
			}()
		}
		for range 3 {
			require.NoError(t, testwait.Receive(t, "one of the ends", answers))
		}
		require.Zero(t, r.count(t, liveRuntimes))
		require.Zero(t, r.count(t, liveLogins))
	})
	t.Run("an end beside a loss that names its tokens", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		pool, ctx := r.svc.Store.Pool, testwait.Context(t)
		logins := []Credential{r.machine(t), r.machine(t)}
		slices.SortFunc(logins, func(a, b Credential) int { return bytes.Compare(a.ID[:], b.ID[:]) })
		for signature, login := range map[string]Credential{"token-2": logins[0], "token-1": logins[1]} {
			r.storeToken(t, signature, oauthstore.Origin{Own: oauthstore.OwnPane}, login.ID.String())
		}
		_, err := pool.Exec(ctx, `update oauth_access_tokens set request = jsonb_set(request, '{session,extra,person}', '"ada@example.com"')`)
		require.NoError(t, err)
		holder := beginOn(t, pool)
		_, err = holder.Exec(ctx, `select from oauth_access_tokens where signature = 'token-1' for update`)
		require.NoError(t, err)
		lost, ended := make(chan error, 1), make(chan error, 1)
		go func() {
			lost <- r.tokens.EndLost(ctx, []wire.AccessLoss{{ID: uuid.NewString(), Person: "ada@example.com", Limited: true, RecordedAt: time.Now()}})
		}()
		awaitBehind(t, pool, holder, 1, "the loss", lost)
		go func() {
			_, err := r.svc.EndService(ctx, accountEnd())
			ended <- err
		}()
		awaitBehind(t, pool, holder, 2, "the end", ended)
		require.NoError(t, holder.Rollback(ctx))
		require.NoError(t, testwait.Receive(t, "the loss", lost))
		require.NoError(t, testwait.Receive(t, "the end beside the loss", ended))
		require.Zero(t, r.count(t, `select count(*) from oauth_access_tokens where active`))
	})
}

func TestAnEndedPodHandsNothingOn(t *testing.T) {
	t.Parallel()
	const first, second = "planner-session-1", "planner-session-2"
	nothing, ended := carryState{}, carryState{Ended: true}
	rig := func(t *testing.T) (r endRig, pod func(claim, session, uid string) Enrollment) {
		t.Helper()
		r = newEndRig(t)
		launcher := r.login(t, launcherAccount, daemonsPod)
		return r, func(claim, session, uid string) Enrollment {
			return claimPod(t, r.podRig, launcher, claim, session, uid)
		}
	}
	holds := func(t *testing.T, r endRig, pod Enrollment) Enrollment {
		t.Helper()
		r.grantWithAPassword(t, pod)
		insertPendingRequest(t, r.svc, pod.ID)
		return pod
	}
	lapse := func(t *testing.T, r endRig, pod Enrollment) {
		t.Helper()
		lapseLease(t, r.svc, pod.ID)
		_, err := r.svc.EndLapsed(t.Context())
		require.NoError(t, err)
	}
	storeEnd := func(t *testing.T, r endRig, pod string) {
		t.Helper()
		ending := beginOn(t, r.svc.Store.Pool)
		_, err := serviceends.StoreEnd(t.Context(), ending, podEnd(pod))
		require.NoError(t, err)
		require.NoError(t, ending.Commit(t.Context()))
	}
	requireState := func(t *testing.T, r endRig, want carryState, pod Enrollment, what string) {
		t.Helper()
		state := readCarryState(t, r.svc, pod.ID)
		state.EndedAt = time.Time{}
		require.Equal(t, want, state, what)
	}
	t.Run("to a new pod of its claim and session", func(t *testing.T) {
		t.Parallel()
		r, pod := rig(t)
		dormant := holds(t, r, pod(plannerClaim, first, endingPod))
		lapse(t, r, dormant)
		live := holds(t, r, pod(implementerClaim, second, endingPod))
		_, err := r.svc.Store.Pool.Exec(t.Context(), `insert into withheld_secrets (enrollment_id, name) values ($1, 'EXAMPLE_TOKEN')`, live.ID)
		require.NoError(t, err)
		storeEnd(t, r, endingPod)
		next := pod(plannerClaim, second, "new-pod")
		requireState(t, r, nothing, next, "the new pod goes on with what the ended one held")
		require.Equal(t, 1, r.count(t, `select count(*) from withheld_secrets where enrollment_id = $1 and name = 'EXAMPLE_TOKEN'`, next.ID),
			"the new pod does not know what a person withheld from its session")
		require.Equal(t, 1, r.count(t, `select count(*) from audit where kind = 'enrollment.adopted' and enrollment_id = $1
			and detail ->> 'grants' = '0' and detail ->> 'requests' = '0' and detail ->> 'withheld_secrets' = '1'`, next.ID))
		require.Equal(t, 2, r.end(t, podEnd(endingPod)).Enrollments)
		requireState(t, r, ended, dormant, "the ended pod's dormant enrollment")
		requireState(t, r, ended, live, "the ended pod's live enrollment")
	})
	for _, held := range []struct {
		what, table string
		place       int
	}{
		{"the requests of another old one", "requests", 0},
		{"its grant", "grants", 1},
	} {
		t.Run("to a new pod of its claim that waits for "+held.what+" as it ends", func(t *testing.T) {
			t.Parallel()
			r := newEndRig(t)
			launcher := r.login(t, launcherAccount, daemonsPod)
			pool, ctx := r.svc.Store.Pool, testwait.Context(t)
			uids := map[uuid.UUID]string{}
			var old []Enrollment
			for session, uid := range map[string]string{first: "one-pod", second: "another-pod"} {
				pod := holds(t, r, claimPod(t, r.podRig, launcher, plannerClaim, session, uid))
				uids[pod.ID], old = uid, append(old, pod)
			}
			for _, pod := range old {
				lapseLease(t, r.svc, pod.ID)
			}
			_, err := r.svc.EndLapsed(ctx)
			require.NoError(t, err)
			slices.SortFunc(old, func(a, b Enrollment) int { return bytes.Compare(a.ID[:], b.ID[:]) })
			overtaken := old[1]
			holder := beginOn(t, pool)
			_, err = holder.Exec(ctx, `select from `+held.table+` where enrollment_id = $1 for update`, old[held.place].ID)
			require.NoError(t, err)
			in := r.podEnrollment(t, launcher, workerPodAccount, "new-pod")
			in.SessionID, in.Claim = str("planner-session-3"), plannerClaim
			type answer struct {
				pod Enrollment
				err error
			}
			enrolled := make(chan answer, 1)
			go func() {
				pod, err := r.svc.Create(ctx, launcher, in)
				enrolled <- answer{pod, err}
			}()
			awaitBehind(t, pool, holder, 1, "the enrollment", enrolled)
			storeEnd(t, r, uids[overtaken.ID])
			require.NoError(t, holder.Rollback(ctx))
			next := testwait.Receive(t, "the new pod to be enrolled", enrolled)
			require.NoError(t, next.err)
			requireState(t, r, carryState{LiveGrants: 1, Pending: 1}, next.pod, "the new pod goes on with more than the pod that nobody ended held")
			r.end(t, podEnd(uids[overtaken.ID]))
			requireState(t, r, ended, overtaken, "the ended pod's enrollment")
		})
	}
	t.Run("to a pod of its claim that lives as its lease runs out", func(t *testing.T) {
		t.Parallel()
		r, pod := rig(t)
		old, next := holds(t, r, pod(plannerClaim, first, endingPod)), pod(plannerClaim, second, "new-pod")
		storeEnd(t, r, endingPod)
		lapse(t, r, old)
		requireState(t, r, nothing, next, "the living pod goes on with what the ended one held")
		r.end(t, podEnd(endingPod))
		requireState(t, r, ended, old, "the ended pod's enrollment")
	})
	for _, held := range []string{"live", "revoked"} {
		t.Run("to a pod of its claim where it ends while somebody holds its "+held+" grant", func(t *testing.T) {
			t.Parallel()
			r, pod := rig(t)
			pool, ctx := r.svc.Store.Pool, testwait.Context(t)
			old, next := holds(t, r, pod(plannerClaim, first, endingPod)), pod(plannerClaim, second, "new-pod")
			grant := r.grantWithAPassword(t, old)
			if held == "revoked" {
				_, err := pool.Exec(ctx, `update grants set revoked_at = now() where id = $1`, grant)
				require.NoError(t, err)
			}
			holder := beginOn(t, pool)
			_, err := holder.Exec(ctx, `select from grants where id = $1 for update`, grant)
			require.NoError(t, err)
			lapseLease(t, r.svc, old.ID)
			lapsed := make(chan error, 1)
			go func() {
				_, err := r.svc.EndLapsed(ctx)
				lapsed <- err
			}()
			awaitBehind(t, pool, holder, 1, "the hand-over", lapsed)
			storeEnd(t, r, endingPod)
			require.NoError(t, holder.Rollback(ctx))
			require.NoError(t, testwait.Receive(t, "the hand-over that the end overtook", lapsed))
			requireState(t, r, nothing, next, "the living pod goes on with what the ended one held")
			r.end(t, podEnd(endingPod))
			requireState(t, r, ended, old, "the ended pod's enrollment")
		})
	}
	t.Run("nor takes what an older pod of its claim leaves", func(t *testing.T) {
		t.Parallel()
		r, pod := rig(t)
		older, old := holds(t, r, pod(plannerClaim, first, "older-pod")), pod(plannerClaim, second, endingPod)
		storeEnd(t, r, endingPod)
		lapse(t, r, older)
		requireState(t, r, nothing, old, "the ended pod was given what the older one held")
		r.end(t, podEnd(endingPod))
		requireState(t, r, carryState{Ended: true, Dormant: true, LiveGrants: 1, Pending: 1}, older, "the older pod, which nobody has ended")
	})
}

func TestAnOldPasswordDoesNotComeBackWithTheGrants(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		before, meanwhile bool
		passwords         int
	}{
		"after an end":                           {before: true},
		"after an end that comes while it waits": {meanwhile: true},
		"without an end":                         {passwords: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, ctx := newEndRig(t), testwait.Context(t)
			old := r.session(t, r.machine(t), "box")
			grant := r.grantWithAPassword(t, old)
			storeEnd := func() {
				ending := beginOn(t, r.svc.Store.Pool)
				_, err := serviceends.StoreEnd(ctx, ending, accountEnd())
				require.NoError(t, err)
				require.NoError(t, ending.Commit(ctx))
			}
			if row.before {
				storeEnd()
			}
			login := r.issue(t, machineLoginOf(newLoginKey(t), time.Now().Add(time.Hour+5*time.Minute)))
			holder := beginOn(t, r.svc.Store.Pool)
			if row.meanwhile {
				_, err := holder.Exec(ctx, `select 1 from enrollments where id = $1 for update`, old.ID)
				require.NoError(t, err)
			}
			created := make(chan error, 1)
			go func() {
				_, err := r.svc.Create(ctx, login, Enrollment{Kind: "session", RuntimeID: "box-again", Thumbprint: "tp-again", SessionID: old.SessionID})
				created <- err
			}()
			if row.meanwhile {
				awaitBehind(t, r.svc.Store.Pool, holder, 1, "the enrollment", created)
				storeEnd()
			}
			require.NoError(t, holder.Commit(ctx))
			require.NoError(t, testwait.Receive(t, "the session to be enrolled", created))
			require.Equal(t, 1, r.count(t, `select count(*) from grants where id = $1 and revoked_at is null and enrollment_id <> $2`, grant, old.ID),
				"the session did not get its grant back")
			require.Equal(t, row.passwords, r.count(t, `select count(*) from airlock_placeholders where grant_id = $1`, grant), "the passwords of the grant")
		})
	}
}

func TestWhatAnEndEnds(t *testing.T) {
	t.Parallel()
	t.Run("a pod", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		own, daemon := r.login(t, launcherAccount, endingPod), r.login(t, launcherAccount, daemonsPod)
		r.storeToken(t, "of-its-login", oauthstore.Origin{Own: oauthstore.OwnPane}, own.ID.String())
		r.storeToken(t, "of-another-login", oauthstore.Origin{Own: oauthstore.OwnPane}, daemon.ID.String())
		started := r.worker(t, own, "started-pod", "", "")
		dormant := r.worker(t, daemon, endingPod, "tester-g1", "session-dormant")
		dormantRequest := insertPendingRequest(t, r.svc, dormant.ID)
		insertLiveGrant(t, r.svc, dormant.ID)
		endLeavingDormant(t, r.svc, daemon, dormant)
		plain := r.worker(t, daemon, endingPod, "", "session-plain")
		insertLiveGrant(t, r.svc, plain.ID)
		request := insertPendingRequest(t, r.svc, plain.ID)
		lapsed := r.worker(t, daemon, endingPod, "planner-g1", "session-lapsed")
		insertLiveGrant(t, r.svc, lapsed.ID)
		lapseLease(t, r.svc, lapsed.ID)
		other := r.worker(t, daemon, "other-pod", "", "session-other")
		insertLiveGrant(t, r.svc, other.ID)

		r.requireEnded(t, podEnd(endingPod), Ended{Logins: 1, Enrollments: 3})
		r.requireEnded(t, podEnd(endingPod), Ended{}, "a second call ended something again")
		require.False(t, r.serves(t, own))
		require.False(t, r.tokenStored(t, "of-its-login"))
		for name, enrolled := range map[string]Enrollment{"dormant": dormant, "plain": plain, "lapsed": lapsed} {
			state := readCarryState(t, r.svc, enrolled.ID)
			state.EndedAt = time.Time{}
			require.Equal(t, carryState{Ended: true}, state, "the %s enrollment of the ended pod", name)
		}
		for _, id := range []string{request, dormantRequest} {
			state, _, _, _ := requestState(t, r.svc, id)
			require.Equal(t, "cancelled", state)
		}
		replacement := r.worker(t, daemon, "replacement-pod", "tester-g1", "session-dormant")
		require.Zero(t, readCarryState(t, r.svc, replacement.ID).LiveGrants, "the replacement took over a grant of the ended pod")

		require.True(t, r.serves(t, daemon))
		require.True(t, r.tokenStored(t, "of-another-login"))
		require.Equal(t, 1, readCarryState(t, r.svc, other.ID).LiveGrants)
		for uid, enrolled := range map[string]Enrollment{"other-pod": other, "started-pod": started} {
			_, err := r.svc.Renew(t.Context(), enrolled.ID.String(), r.token(t, workerPodAccount, uid))
			require.NoError(t, err, "%s does not renew after the end of another pod", uid)
		}
	})
	t.Run("an airlock password that is given out meanwhile", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		ctx := testwait.Context(t)
		grant := insertLiveGrant(t, r.svc, r.session(t, r.machine(t), "box").ID)
		release, err := r.svc.Store.Pool.Begin(ctx)
		require.NoError(t, err)
		defer func() { _ = release.Rollback(context.WithoutCancel(ctx)) }()
		_, err = release.Exec(ctx, `select 1 from grants where id = $1 for share`, grant)
		require.NoError(t, err)
		ended := make(chan error, 1)
		go func() {
			_, err := r.svc.EndService(ctx, accountEnd())
			ended <- err
		}()
		pid := release.Conn().PgConn().PID()
		testwait.UntilBeforeAnswer(t, "it waits for the release", "the end", ended, func() ([]int32, bool) {
			waiting := storetest.LockWaitersBehind(t, r.svc.Store.Pool, pid)
			return waiting, len(waiting) == 1
		})
		r.givePassword(t, grant)
		require.NoError(t, release.Commit(ctx))
		require.NoError(t, testwait.Receive(t, "the end to be stored", ended))
		require.Zero(t, r.count(t, `select count(*) from airlock_placeholders`), "a password that was given out just before the end is still stored")
	})
	t.Run("an account", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		now := time.Now()
		expires := now.Add(59 * time.Minute)
		box := newLoginKey(t)
		lapsed := r.issue(t, machineLoginOf(newLoginKey(t), expires))
		_, err := r.svc.Store.Pool.Exec(t.Context(), `update launcher_credentials set expires_at = now() - interval '1 second' where id = $1`, lapsed.ID)
		require.NoError(t, err)
		ending := map[string]Credential{
			"a login":                  r.issue(t, machineLoginOf(box, expires)),
			"another machine's login":  r.issue(t, machineLoginOf(newLoginKey(t), expires)),
			"a login that has run out": lapsed,
		}
		neighbour := machineLoginOf(newLoginKey(t), expires)
		neighbour.Subject = google.MachineSubject(google.Identity{Account: neighbourAccount}, neighbour.Thumbprint)
		signIn := machineLoginOf(newLoginKey(t), expires)
		signIn.Subject, signIn.Operator = google.PersonSubject("ada@example.com", machineAccountEmail, signIn.Thumbprint), "ada@example.com"
		staying := map[string]Credential{
			"an account whose address begins with the ended one's": r.issue(t, neighbour),
			"a person who signed in on the machine":                r.issue(t, signIn),
			"the account with a newer token":                       r.issue(t, machineLoginOf(newLoginKey(t), now.Add(time.Hour+5*time.Minute))),
		}
		for _, logins := range []map[string]Credential{ending, staying} {
			for name, cred := range logins {
				r.storeToken(t, name, oauthstore.Origin{Own: oauthstore.OwnPane}, cred.ID.String())
			}
		}
		own, started := r.session(t, ending["a login"], "box"), r.worker(t, ending["a login"], "started-pod", "", "")
		approved := r.grantWithAPassword(t, own)
		dormant := r.session(t, ending["a login"], "dormant-box")
		kept := r.grantWithAPassword(t, dormant)
		lapseLease(t, r.svc, dormant.ID)
		slept, err := r.svc.EndLapsed(t.Context())
		require.NoError(t, err)
		require.Len(t, slept, 1)
		require.True(t, slept[0].Dormant, "the session whose lease ran out is not dormant")
		dormantSince := func() (since time.Time) {
			require.NoError(t, r.svc.Store.Pool.QueryRow(t.Context(), `select dormant_since from enrollments where id = $1`, dormant.ID).Scan(&since))
			return since
		}
		since := dormantSince()
		passwords := func(grants ...uuid.UUID) int {
			return r.count(t, `select count(*) from airlock_placeholders where grant_id = any($1)`, grants)
		}
		loggedOut := r.machine(t)
		left := r.session(t, loggedOut, "logged-out-box")
		require.NoError(t, r.svc.RetireCredential(t.Context(), loggedOut.ID.String(), "broker"))
		goOn := map[string]Enrollment{"a pod that the ended account started": started}
		for name, cred := range staying {
			goOn["a session of "+name] = r.session(t, cred, "box-"+cred.ID.String())
		}
		enrolledLater := goOn["a session of the account with a newer token"]
		_, err = r.svc.Store.Pool.Exec(t.Context(), `update enrollments set created_at = now() + interval '1 minute' where id = $1`, enrolledLater.ID)
		require.NoError(t, err)
		goingOn := r.grantWithAPassword(t, enrolledLater)
		machine := r.svc.Subjects.MachinePrincipal(machineAccountEmail)
		for session, registrar := range map[string]string{
			"second-pane": machine, "first-pane": machine, "released-pane": machine, "neighbours-pane": r.svc.Subjects.MachinePrincipal(neighbourAccount),
		} {
			_, err := r.tokens.RegisterPaneSession(t.Context(), oauthstore.PaneRegistrant{Machine: registrar, Person: "ada@example.com"}, session, "key-of-"+session, 1)
			require.NoError(t, err)
		}
		_, err = r.tokens.ReleasePaneSession(t.Context(), machine, "released-pane", 1)
		require.NoError(t, err)

		panes := []string{"first-pane", "second-pane"}
		r.requireEnded(t, accountEnd(), Ended{Logins: 2, Enrollments: 2, PanesThatGoOn: panes})
		r.requireEnded(t, accountEnd(), Ended{PanesThatGoOn: panes}, "a second call ended something again")
		for name := range ending {
			require.False(t, r.tokenStored(t, name), "%s keeps its token", name)
		}
		for name, cred := range staying {
			require.True(t, r.serves(t, cred), "%s is refused", name)
			require.True(t, r.tokenStored(t, name), "%s lost a token", name)
		}
		require.Equal(t, 2, r.count(t, `select count(*) from oauth_pane_sessions where released_at is null and machine = $1`, machine), "the end released a pane")
		require.False(t, r.isLive(t, own), "a session of the ended account goes on until its lease ends")
		require.False(t, r.isLive(t, left), "a session goes on whose login was retired before the end of its account")
		for name, enrolled := range goOn {
			require.True(t, r.isLive(t, enrolled), "%s was ended", name)
		}
		require.Equal(t, since, dormantSince(), "a session that was dormant before the end was ended once more")
		require.Zero(t, passwords(approved), "an airlock password of an ended session is still stored")
		require.Zero(t, passwords(kept), "an airlock password of a session that was dormant before the end is still stored")
		require.Equal(t, 1, passwords(goingOn), "a session that goes on lost its airlock password")
		_, err = r.svc.Renew(t.Context(), started.ID.String(), r.token(t, workerPodAccount, "started-pod"))
		require.NoError(t, err, "a pod that the ended account started does not renew")
		_, err = r.svc.IssueTokenLogin(t.Context(), machineLoginOf(newLoginKey(t), now.Add(time.Hour)))
		require.ErrorIs(t, err, serviceends.ErrEnded, "a token from before the end logs a machine in")
		var endedAt time.Time
		require.NoError(t, r.svc.Store.Pool.QueryRow(t.Context(), `select ended_at from service_ends`).Scan(&endedAt))
		_, err = r.svc.IssueTokenLogin(t.Context(), machineLoginOf(newLoginKey(t), endedAt.Add(endSkew/2+time.Hour)))
		require.ErrorIs(t, err, serviceends.ErrEnded, "a token from within the skew after the end makes a login that nothing takes")
		require.True(t, r.serves(t, r.issue(t, machineLoginOf(newLoginKey(t), endedAt.Add(endSkew+time.Second+time.Hour)))), "a token from after the skew logs no machine in")

		newer := r.issue(t, machineLoginOf(box, time.Now().Add(time.Hour+5*time.Minute)))
		again := r.session(t, newer, "box")
		require.NotEqual(t, own.ID, again.ID, "the ended enrollment is live again")
		require.Equal(t, again.ID, grantHolder(t, r.svc, approved), "the session has lost its approved secret")
		require.Equal(t, 1, readCarryState(t, r.svc, again.ID).LiveGrants, "the session's approved secret was revoked")
		require.Equal(t, r.session(t, newer, "dormant-box").ID, grantHolder(t, r.svc, kept), "the dormant session has lost its approved secret")
		require.Zero(t, passwords(approved, kept), "an airlock password came back with the session")
		require.NoError(t, r.svc.RetireCredential(t.Context(), newer.ID.String(), "broker"))
		require.True(t, r.isLive(t, again), "a session from after the end was ended once its login was retired")
	})
	t.Run("an account whose session enrolls again before its row was reached", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		box := newLoginKey(t)
		own := r.session(t, r.issue(t, machineLoginOf(box, time.Now().Add(59*time.Minute))), "box")
		approved := insertLiveGrant(t, r.svc, own.ID)
		require.NoError(t, pgx.BeginFunc(t.Context(), r.svc.Store.Pool, func(tx pgx.Tx) error {
			_, err := serviceends.StoreEnd(t.Context(), tx, accountEnd())
			return err
		}))
		require.False(t, r.isLive(t, own), "the session is served while the end waits for its row")
		again := r.session(t, r.issue(t, machineLoginOf(box, time.Now().Add(time.Hour+5*time.Minute))), "box")
		require.NotEqual(t, own.ID, again.ID, "the session got its ended enrollment back")
		require.True(t, r.isLive(t, again), "the session that enrolled again is refused")
		require.Equal(t, again.ID, grantHolder(t, r.svc, approved), "the session has lost its approved secret")
	})
	t.Run("an account with a login that somebody holds", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		login := r.machine(t)
		r.session(t, login, "box")
		holder := beginOn(t, r.svc.Store.Pool)
		_, err := holder.Exec(t.Context(), `select from launcher_credentials where id = $1 for update`, login.ID)
		require.NoError(t, err)
		_, err = r.svc.EndService(t.Context(), accountEnd())
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Zero(t, r.count(t, liveRuntimes), "a session goes on while somebody holds the login that it came from")
		require.NoError(t, holder.Rollback(t.Context()))
		require.Equal(t, 1, r.end(t, accountEnd()).Logins)
	})
	t.Run("an account's session that begins while the end is being stored", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		pool, ctx := r.svc.Store.Pool, testwait.Context(t)
		login := r.machine(t)
		_, err := pool.Exec(ctx, `insert into service_ends (kind, record, ended_at, reason, ended_by) values ('service', $1, now() - interval '2 hours', 'an older end', 'operator@example.com')`, machineAccountEmail)
		require.NoError(t, err)
		storing := beginOn(t, pool)
		_, err = storing.Exec(ctx, `select from service_ends for update`)
		require.NoError(t, err)
		ended := make(chan error, 1)
		go func() {
			_, err := r.svc.EndService(ctx, accountEnd())
			ended <- err
		}()
		awaitBehind(t, pool, storing, 1, "the end", ended)
		session := r.session(t, login, "box")
		busy := beginOn(t, pool)
		_, err = busy.Exec(ctx, `select from enrollments where id = $1 for share`, session.ID)
		require.NoError(t, err)
		require.NoError(t, storing.Rollback(ctx))
		require.ErrorIs(t, testwait.Receive(t, "the end", ended), context.DeadlineExceeded)
		require.False(t, r.isLive(t, session), "a session that was let in goes on after the end")
	})
	t.Run("an enrollment that was let in and takes over a password", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		pool, ctx := r.svc.Store.Pool, testwait.Context(t)
		login := r.machine(t)
		first, next := r.session(t, login, "box"), uuid.New()
		grant := r.grantWithAPassword(t, first)
		letIn := beginOn(t, pool)
		require.NoError(t, serviceends.Admit(ctx, letIn, serviceends.Origin{Account: machineAccountEmail, Issued: time.Now().Add(-time.Minute)}))
		_, err := letIn.Exec(ctx, `insert into enrollments select (jsonb_populate_record(e, jsonb_build_object('id', $2::uuid, 'runtime_id', 'next-box', 'thumbprint', 'tp-next-box'))).*
			from enrollments e where e.id = $1`, first.ID, next)
		require.NoError(t, err)
		_, _, err = moveHeld(ctx, letIn, first.ID, next, "the next enrollment of the session", false, first.SessionID)
		require.NoError(t, err)
		_, err = letIn.Exec(ctx, `lock table enrollments in share row exclusive mode`)
		require.NoError(t, err)
		busy := beginOn(t, pool)
		_, err = busy.Exec(ctx, `select from launcher_credentials where id = $1 for share`, login.ID)
		require.NoError(t, err)
		ended := make(chan error, 1)
		go func() {
			_, err := r.svc.EndService(ctx, accountEnd())
			ended <- err
		}()
		awaitBehind(t, pool, letIn, 1, "the end, which has read the enrollments", ended)
		require.NoError(t, letIn.Commit(ctx))
		require.ErrorIs(t, testwait.Receive(t, "the end", ended), context.DeadlineExceeded)
		require.Equal(t, next, grantHolder(t, r.svc, grant))
		require.Zero(t, r.count(t, `select count(*) from airlock_placeholders`), "the password that it took over still opens the grant")
		require.Zero(t, r.count(t, liveRuntimes), "an enrollment goes on while somebody holds the login that it came from")
	})
	t.Run("an account with more sessions than one transaction ends", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		login := r.machine(t)
		for i := range endedBatch + 1 {
			r.session(t, login, fmt.Sprintf("box-%d", i))
		}
		holder := beginOn(t, r.svc.Store.Pool)
		_, err := holder.Exec(t.Context(), `select from enrollments where id = (select id from enrollments order by id limit 1) for update`)
		require.NoError(t, err)
		type answer struct {
			done Ended
			err  error
		}
		answers := make(chan answer, 1)
		go func() {
			done, err := r.svc.EndService(t.Context(), accountEnd())
			answers <- answer{done, err}
		}()
		testwait.Eventually(t, "the last session to end while somebody holds the first", func() bool { return r.count(t, liveRuntimes) == endedBatch })
		require.NoError(t, holder.Rollback(t.Context()))
		end := testwait.Receive(t, "the end", answers)
		require.NoError(t, end.err)
		require.Equal(t, endedBatch+1, end.done.Enrollments)
	})
	t.Run("an account with many logins", func(t *testing.T) {
		t.Parallel()
		const ranOut, running, tokens = 2000, 250, 10_000
		r := newEndRig(t)
		pool, expires := r.svc.Store.Pool, time.Now().Add(59*time.Minute)
		var first Credential
		for i := range running {
			first = r.issue(t, machineLoginOf(newLoginKey(t), expires))
			r.session(t, first, fmt.Sprintf("box-%d", i))
		}
		var subjects, thumbprints []string
		for range ranOut {
			old := machineLoginOf(newLoginKey(t), expires)
			subjects, thumbprints = append(subjects, old.Subject), append(thumbprints, old.Thumbprint)
		}
		_, err := pool.Exec(t.Context(), `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, subject, expires_at)
			select gen_random_uuid(), l.service, l.host, old.thumbprint, l.public_jwk, old.subject, now() - interval '1 day'
				from launcher_credentials l cross join unnest($2::text[], $3::text[]) as old (subject, thumbprint) where l.id = $1`, first.ID, subjects, thumbprints)
		require.NoError(t, err)
		neighbour := machineLoginOf(newLoginKey(t), expires)
		neighbour.Subject = google.MachineSubject(google.Identity{Account: neighbourAccount}, neighbour.Thumbprint)
		r.storeToken(t, "another's token", oauthstore.Origin{Own: oauthstore.OwnPane}, r.issue(t, neighbour).ID.String())
		_, err = pool.Exec(t.Context(), `insert into oauth_access_tokens (signature, request_id, credential_id, request, expires_at, signer_key_id)
			select signature || ' ' || n, request_id || ' ' || n, credential_id, request, expires_at, signer_key_id from oauth_access_tokens cross join generate_series(2, $1::int) n`, tokens)
		require.NoError(t, err)

		done := r.end(t, accountEnd())
		require.Equal(t, []int{running, running}, []int{done.Logins, done.Enrollments})
		require.Equal(t, tokens, r.count(t, `select count(*) from oauth_access_tokens where active`), "the end took a token of another account")
	})
}
