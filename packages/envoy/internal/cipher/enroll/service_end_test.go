package enroll

import (
	"context"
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

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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

func accountEnd(at time.Time) serviceends.End {
	return serviceends.End{Kind: serviceends.KindAccount, Record: machineAccountEmail, Reason: "its token leaked", By: "operator@example.com", At: at}
}

func (r endRig) endIn(ctx context.Context, end serviceends.End) (met Inspection, err error) {
	err = pgx.BeginTxFunc(ctx, r.svc.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (err error) {
		met, err = r.svc.EndService(ctx, tx, end)
		return err
	})
	return met, err
}

func (r endRig) end(t *testing.T, end serviceends.End) Inspection {
	t.Helper()
	met, err := r.endIn(t.Context(), end)
	require.NoError(t, err)
	return met
}

func machineLoginOf(key loginKey, issued, expires time.Time) TokenLogin {
	return TokenLogin{
		Subject: google.MachineSubject(google.Identity{Account: machineAccountEmail}, key.thumbprint), Service: machineFleet,
		Host: "example-machine", Issued: issued, TokenExpires: expires, Expires: expires, Thumbprint: key.thumbprint, JWK: key.jwk,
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
	return r.issue(t, machineLoginOf(newLoginKey(t), time.Now().Add(-time.Minute), time.Now().Add(59*time.Minute)))
}

func (r endRig) session(t *testing.T, cred Credential, runtime string) Enrollment {
	t.Helper()
	enrolled, err := r.svc.Create(t.Context(), cred, Enrollment{Kind: "session", RuntimeID: runtime, Thumbprint: "tp-" + runtime})
	require.NoError(t, err)
	return enrolled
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
	return r.count(t, `select count(*) from oauth_access_tokens where signature = $1`, signature) == 1
}

type rightWriter struct {
	name       string
	end        serviceends.End
	table      string
	atConflict bool
	prepare    func(t *testing.T, r endRig) (write func(ctx context.Context, r endRig) error)
	refusal    error
	written    string
	left       int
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
		require.Zero(t, r.count(t, liveRuntimes), "an enrollment of the ended runtime is still live")
	}
	goesOn := func(t *testing.T, r endRig) {
		require.Equal(t, 1, r.count(t, liveRuntimes), "the end of a login ended an enrollment of another runtime")
	}
	return []rightWriter{
		{name: "a pod's login", end: podEnd(endingPod), table: "launcher_credentials", refusal: serviceends.ErrEnded, written: liveLogins, after: noLogin,
			prepare: issue(func(t *testing.T, r endRig) TokenLogin {
				return r.tokenLoginOf(launcherAccount, endingPod, newLoginKey(t))
			})},
		{name: "a machine's login", end: accountEnd(time.Time{}), table: "launcher_credentials", refusal: serviceends.ErrEnded, written: liveLogins, after: noLogin,
			prepare: issue(func(t *testing.T, r endRig) TokenLogin {
				return machineLoginOf(newLoginKey(t), time.Now().Add(-time.Minute), time.Now().Add(59*time.Minute))
			})},
		{name: "an enrollment of the runtime by another pod's launcher", end: podEnd(endingPod), table: "enrollments", refusal: serviceends.ErrEnded, written: liveRuntimes, after: noRuntime,
			prepare: create(func(t *testing.T, r endRig) (Credential, Enrollment) {
				cred := r.login(t, launcherAccount, daemonsPod)
				return cred, r.podEnrollment(t, cred, workerPodAccount, endingPod)
			})},
		{name: "an enrollment of another runtime by the pod's launcher", end: podEnd(endingPod), table: "enrollments", refusal: serviceends.ErrEnded, written: liveRuntimes, after: goesOn,
			prepare: create(func(t *testing.T, r endRig) (Credential, Enrollment) {
				cred := r.login(t, launcherAccount, endingPod)
				return cred, r.podEnrollment(t, cred, workerPodAccount, "other-pod")
			})},
		{name: "a session of a machine's launcher", end: accountEnd(time.Time{}), table: "enrollments", refusal: serviceends.ErrEnded, written: liveRuntimes, after: goesOn,
			prepare: create(func(t *testing.T, r endRig) (Credential, Enrollment) {
				return r.machine(t), Enrollment{Kind: "session", RuntimeID: "box", Thumbprint: "tp-box"}
			})},
		{name: "the answer that an enrollment exists", end: accountEnd(time.Time{}), table: "enrollments", atConflict: true, refusal: serviceends.ErrEnded, written: liveRuntimes, left: 1, after: goesOn,
			prepare: create(func(t *testing.T, r endRig) (Credential, Enrollment) {
				cred := r.machine(t)
				r.session(t, cred, "box")
				return cred, Enrollment{Kind: "session", RuntimeID: "box", Thumbprint: "tp-box"}
			})},
		{name: "a renewal with the pod's token", end: podEnd(endingPod), table: "enrollments", refusal: ErrNotLive, written: renewedLeases, after: noRuntime,
			prepare: renew(func(t *testing.T, r endRig) (Enrollment, string) {
				return r.worker(t, r.login(t, launcherAccount, daemonsPod), endingPod, "", ""), r.token(t, workerPodAccount, endingPod)
			})},
		{name: "a renewal with the runtime's key alone", end: podEnd(endingPod), table: "enrollments", refusal: ErrNotLive, written: renewedLeases, after: noRuntime,
			prepare: renew(func(t *testing.T, r endRig) (Enrollment, string) {
				return r.worker(t, r.login(t, launcherAccount, daemonsPod), endingPod, "", ""), ""
			})},
		{name: "a renewal of a machine's own session", end: accountEnd(time.Time{}), table: "enrollments", refusal: ErrMachineLoginEnded, written: renewedLeases, after: goesOn,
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
			ending := beginOn(t, pool)
			stored, ended := make(chan error, 1), make(chan error, 1)
			ctx := testwait.Context(t)
			go func() {
				_, err := serviceends.StoreEnd(ctx, ending, w.end)
				stored <- err
				if err == nil {
					if _, err = r.svc.EndService(ctx, ending, w.end); err == nil {
						err = ending.Commit(ctx)
					}
				}
				ended <- err
			}()
			awaitBehind(t, pool, holder, 2, "the end", stored)
			require.NoError(t, holder.Rollback(t.Context()))
			require.NoError(t, testwait.Receive(t, "the write that came before the end", wrote))
			require.NoError(t, testwait.Receive(t, "the end that came after the write", ended))
			w.after(t, r)
		})
	})
	t.Run("the end refuses at each level that the database gives a transaction", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, r endRig, w rightWriter, write func(ctx context.Context, r endRig) error) {
			pool, ending := r.svc.Store.Pool, beginOn(t, r.svc.Store.Pool)
			wrote := start(t, r.on(t, storetest.RepeatableReadByDefault(t, r.svc.Store)), w, write, func() {
				if _, err := r.svc.EndService(context.Background(), ending, w.end); err != nil {
					t.Errorf("end the pod or the account: %v", err)
				}
			})
			awaitBehind(t, pool, ending, 1, "the write", wrote)
			require.NoError(t, ending.Commit(t.Context()))
			require.ErrorIs(t, testwait.Receive(t, "the write that waited for the end", wrote), w.refusal)
			left := w.left
			if w.written == liveRuntimes && w.end.Kind == serviceends.KindPod {
				left = 0
			}
			require.Equal(t, left, r.count(t, w.written), "the refused write left something")
		})
	})
}

func TestAnOlderReleasesRowOfAnEndedPodGivesNothing(t *testing.T) {
	t.Parallel()
	r := newEndRig(t)
	daemon := r.login(t, launcherAccount, daemonsPod)
	late := r.worker(t, daemon, "late-pod", "", "")
	own := r.login(t, launcherAccount, "late-daemon")
	session := r.session(t, r.machine(t), "box")
	for _, uid := range []string{"late-pod", "late-daemon"} {
		end := podEnd(uid)
		require.NoError(t, pgx.BeginFunc(t.Context(), r.svc.Store.Pool, func(tx pgx.Tx) error {
			_, err := serviceends.StoreEnd(t.Context(), tx, end)
			return err
		}))
	}
	require.NoError(t, pgx.BeginFunc(t.Context(), r.svc.Store.Pool, func(tx pgx.Tx) error {
		_, err := serviceends.StoreEnd(t.Context(), tx, accountEnd(time.Time{}))
		return err
	}))

	_, err := r.svc.Renew(t.Context(), late.ID.String(), "")
	require.ErrorIs(t, err, ErrNotLive, "an enrollment that an older release wrote after its pod's end renews")
	_, err = r.svc.Renew(t.Context(), session.ID.String(), "")
	require.ErrorIs(t, err, ErrMachineLoginEnded, "a machine's session renews under a login that an older release wrote")
	require.False(t, r.serves(t, own), "a login that an older release wrote after its pod's end is served")
	_, err = r.enroll(t, own, workerPodAccount, "new-pod")
	require.ErrorIs(t, err, serviceends.ErrEnded, "a login that an older release wrote after its pod's end enrolls")
	require.True(t, r.serves(t, daemon), "another pod's login is refused")
}

func TestARetiredOrLapsedLoginEnrollsNothing(t *testing.T) {
	t.Parallel()
	r := newEndRig(t)
	retired, lapsed, live := r.login(t, launcherAccount, "retired-daemon"), r.login(t, launcherAccount, "lapsed-daemon"), r.login(t, launcherAccount, daemonsPod)
	require.NoError(t, r.svc.RetireCredential(t.Context(), retired.ID.String(), "a test"))
	_, err := r.svc.Store.Pool.Exec(t.Context(), `update launcher_credentials set expires_at = now() - interval '1 second' where id = $1`, lapsed.ID)
	require.NoError(t, err)
	for what, cred := range map[string]Credential{"retired": retired, "lapsed": lapsed} {
		_, err := r.enroll(t, cred, workerPodAccount, "pod-of-"+what)
		require.ErrorIs(t, err, ErrUnauthenticated, "a %s login enrolls a pod", what)
	}
	_, err = r.enroll(t, live, workerPodAccount, "pod-of-a-live-login")
	require.NoError(t, err)
}

func TestAMachineLoginIsServedByWhenItRunsOut(t *testing.T) {
	t.Parallel()
	r := newEndRig(t)
	cutoff := time.Now().Add(-10 * time.Minute)
	logins := map[string]struct {
		issued, expires time.Time
		served          bool
	}{
		"made before the end":                                  {cutoff.Add(-time.Second), cutoff.Add(time.Hour - time.Second), false},
		"made one second after the end":                        {cutoff.Add(time.Second), cutoff.Add(time.Hour + time.Second), false},
		"made after the end and the skew":                      {cutoff.Add(61 * time.Second), cutoff.Add(time.Hour + 61*time.Second), true},
		"made long after the end with a token of a short life": {cutoff.Add(5 * time.Minute), cutoff.Add(30 * time.Minute), false},
	}
	made := map[string]Credential{}
	for name, login := range logins {
		made[name] = r.issue(t, machineLoginOf(newLoginKey(t), login.issued, login.expires))
	}
	require.NoError(t, pgx.BeginFunc(t.Context(), r.svc.Store.Pool, func(tx pgx.Tx) error {
		_, err := serviceends.StoreEnd(t.Context(), tx, accountEnd(cutoff))
		return err
	}))
	for name, login := range logins {
		require.Equal(t, login.served, r.serves(t, made[name]), "a login %s is served as a launcher", name)
	}
	_, err := r.svc.IssueTokenLogin(t.Context(), machineLoginOf(newLoginKey(t), cutoff.Add(-time.Second), time.Now().Add(time.Hour)))
	require.ErrorIs(t, err, serviceends.ErrEnded, "a token of before the end logs a machine in")
	_, err = r.svc.IssueTokenLogin(t.Context(), machineLoginOf(newLoginKey(t), time.Time{}, time.Now().Add(time.Hour)))
	require.ErrorIs(t, err, serviceends.ErrEnded, "a token without an issue time logs a machine in")
	r.issue(t, machineLoginOf(newLoginKey(t), cutoff.Add(time.Second), time.Now().Add(time.Hour)))
}

func loginIDs(met Inspection) (ids []uuid.UUID) {
	for _, login := range met.Logins {
		ids = append(ids, login.ID)
	}
	return ids
}

func inOrder(ids ...uuid.UUID) []uuid.UUID {
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	return ids
}

func TestWhatAnEndEnds(t *testing.T) {
	t.Parallel()
	t.Run("the enrollments of a pod in each slot and state", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		daemon := r.login(t, launcherAccount, daemonsPod)
		dormant := r.worker(t, daemon, endingPod, "tester-g1", "session-dormant")
		dormantGrant, dormantRequest := insertLiveGrant(t, r.svc, dormant.ID), insertPendingRequest(t, r.svc, dormant.ID)
		endLeavingDormant(t, r.svc, daemon, dormant)
		plain := r.worker(t, daemon, endingPod, "", "session-plain")
		insertLiveGrant(t, r.svc, plain.ID)
		request := insertPendingRequest(t, r.svc, plain.ID)
		slot := r.worker(t, daemon, endingPod, "reviewer-g1", "session-slot")
		lapsed := r.worker(t, daemon, endingPod, "planner-g1", "session-lapsed")
		insertLiveGrant(t, r.svc, lapsed.ID)
		lapseLease(t, r.svc, lapsed.ID)
		other := r.worker(t, daemon, "other-pod", "", "session-other")
		insertLiveGrant(t, r.svc, other.ID)

		for call := range 2 {
			met := r.end(t, podEnd(endingPod))
			require.EqualValues(t, 4, met.Enrollments, "call %d counts the enrollments that the pod's end has ended", call+1)
			require.Empty(t, met.Logins, "call %d names a login of another pod", call+1)
			require.Equal(t, [][2]int{{0, 4}, {0, 0}}[call], [2]int{met.NewLogins, met.NewEnrollments}, "call %d counts the logins and the enrollments that it ended itself", call+1)
		}
		for name, enrolled := range map[string]Enrollment{"dormant": dormant, "plain": plain, "slot": slot, "lapsed": lapsed} {
			require.Equal(t, carryState{Ended: true}, func() carryState {
				state := readCarryState(t, r.svc, enrolled.ID)
				state.EndedAt = time.Time{}
				return state
			}(), "the %s enrollment of the ended pod", name)
		}
		for _, id := range []string{request, dormantRequest} {
			state, _, _, _ := requestState(t, r.svc, id)
			require.Equal(t, "cancelled", state)
		}
		replacement := r.worker(t, daemon, "replacement-pod", "tester-g1", "session-dormant")
		require.Zero(t, readCarryState(t, r.svc, replacement.ID).LiveGrants, "the replacement took over the grant %s of the ended pod", dormantGrant)
		require.Equal(t, 1, readCarryState(t, r.svc, other.ID).LiveGrants)
		_, err := r.svc.Renew(t.Context(), other.ID.String(), r.token(t, workerPodAccount, "other-pod"))
		require.NoError(t, err, "another pod of the same launcher does not renew")
		require.True(t, r.serves(t, daemon))
	})
	t.Run("the login of a pod and not what it started", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		daemon, beside := r.login(t, launcherAccount, endingPod), r.login(t, launcherAccount, "other-daemon")
		approved := mintCredential(t, r.svc, str("ada@example.com"), nil, "devbox")
		started := r.worker(t, daemon, "started-pod", "", "")
		box, err := r.svc.Create(t.Context(), approved, Enrollment{Kind: "session", RuntimeID: "box", Operator: str("ada@example.com"), Thumbprint: "tp-box"})
		require.NoError(t, err)
		r.storeToken(t, "of-the-login", oauthstore.Origin{Own: oauthstore.OwnPane}, daemon.ID.String())
		r.storeToken(t, "of-another-login", oauthstore.Origin{Own: oauthstore.OwnPane}, beside.ID.String())

		for call := range 2 {
			met := r.end(t, podEnd(endingPod))
			require.Equal(t, []EndedLogin{{ID: daemon.ID, Subject: launcherAccount, Host: daemon.Host, Sessions: 1}}, met.Logins, "call %d", call+1)
			require.Equal(t, [][2]int{{1, 0}, {0, 0}}[call], [2]int{met.NewLogins, met.NewEnrollments}, "call %d counts the logins and the enrollments that it ended itself", call+1)
			require.Zero(t, met.Enrollments)
		}
		require.False(t, r.serves(t, daemon))
		require.False(t, r.tokenStored(t, "of-the-login"))
		require.True(t, r.tokenStored(t, "of-another-login"))
		require.True(t, r.serves(t, beside))
		_, err = r.svc.Renew(t.Context(), started.ID.String(), r.token(t, workerPodAccount, "started-pod"))
		require.NoError(t, err, "a pod that the retired login started does not renew")
		_, err = r.svc.Renew(t.Context(), box.ID.String(), "")
		require.NoError(t, err, "a session under a login that a person approved does not renew")
	})
	t.Run("each login of an account", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		cutoff := time.Now().Add(-time.Minute)
		issued, expires := cutoff.Add(-time.Minute), cutoff.Add(59*time.Minute)
		onInstance := machineLoginOf(newLoginKey(t), issued, expires)
		onInstance.Subject = google.MachineSubject(google.Identity{Account: machineAccountEmail, Compute: google.ComputeEngine{
			Project: "example-project", Zone: "example-zone-a", Instance: "example-machine-1", InstanceID: "1",
		}}, onInstance.Thumbprint)
		ending := []Credential{r.issue(t, machineLoginOf(newLoginKey(t), issued, expires)), r.issue(t, onInstance)}
		lapsed := r.issue(t, machineLoginOf(newLoginKey(t), issued, expires))
		_, err := r.svc.Store.Pool.Exec(t.Context(), `update launcher_credentials set expires_at = now() - interval '1 second' where id = $1`, lapsed.ID)
		require.NoError(t, err)
		ending = append(ending, lapsed)

		neighbour := machineLoginOf(newLoginKey(t), issued, expires)
		neighbour.Subject = google.MachineSubject(google.Identity{Account: neighbourAccount}, neighbour.Thumbprint)
		signIn := machineLoginOf(newLoginKey(t), issued, expires)
		signIn.Subject, signIn.Operator = google.PersonSubject("ada@example.com", machineAccountEmail, signIn.Thumbprint), "ada@example.com"
		staying := map[string]Credential{
			"an account whose address begins with the ended one's": r.issue(t, neighbour),
			"a person who signed in on the machine":                r.issue(t, signIn),
			"the account with a newer token":                       r.issue(t, machineLoginOf(newLoginKey(t), time.Now(), cutoff.Add(time.Hour+2*time.Minute))),
		}
		for i, cred := range ending {
			r.storeToken(t, fmt.Sprintf("ending-%d", i), oauthstore.Origin{Own: oauthstore.OwnPane}, cred.ID.String())
		}
		for name, cred := range staying {
			r.storeToken(t, name, oauthstore.Origin{Own: oauthstore.OwnPane}, cred.ID.String())
		}
		own := r.session(t, ending[0], "box")
		insertLiveGrant(t, r.svc, own.ID)

		for call := range 2 {
			met := r.end(t, accountEnd(cutoff))
			require.Equal(t, inOrder(ending[0].ID, ending[1].ID, ending[2].ID), loginIDs(met), "call %d", call+1)
			require.Equal(t, [][2]int{{2, 0}, {0, 0}}[call], [2]int{met.NewLogins, met.NewEnrollments}, "call %d counts the live logins that it ended itself, and not the one that had run out", call+1)
			for _, login := range met.Logins {
				want := int64(0)
				if login.ID == ending[0].ID {
					want = 1
				}
				require.Equal(t, want, login.Sessions, "call %d counts the sessions of the login %s", call+1, login.ID)
			}
			require.Zero(t, met.Enrollments)
		}
		for i := range ending {
			require.False(t, r.tokenStored(t, fmt.Sprintf("ending-%d", i)), "the ended login %d keeps its token", i)
		}
		require.Equal(t, len(staying), r.count(t, liveLogins))
		for name := range staying {
			require.True(t, r.tokenStored(t, name), "%s lost a token", name)
		}
		require.Equal(t, 1, readCarryState(t, r.svc, own.ID).LiveGrants, "the end of its login took a session's grant")
		_, err = r.svc.Renew(t.Context(), own.ID.String(), "")
		require.ErrorIs(t, err, ErrMachineLoginEnded)
		again := machineLoginOf(loginKey{thumbprint: strings.SplitAfter(*ending[0].Subject, "#")[1], jwk: newLoginKey(t).jwk}, time.Now(), cutoff.Add(time.Hour+2*time.Minute))
		require.Equal(t, ending[0].ID, r.issue(t, again).ID)
		_, err = r.svc.Renew(t.Context(), own.ID.String(), "")
		require.NoError(t, err, "a machine's session does not renew after the machine logged in again with a newer token")
	})
	t.Run("two ends at once", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		first, second := r.login(t, launcherAccount, endingPod), r.login(t, launcherAccount, "second-pod")
		r.worker(t, second, endingPod, "", "")
		r.worker(t, first, "second-pod", "", "")
		type answer struct {
			met Inspection
			err error
		}
		answers := make(chan answer, 3)
		ctx := testwait.Context(t)
		for _, uid := range []string{endingPod, "second-pod", endingPod} {
			go func() {
				met, err := r.endIn(ctx, podEnd(uid))
				answers <- answer{met, err}
			}()
		}
		for range 3 {
			got := testwait.Receive(t, "one of the ends", answers)
			require.NoError(t, got.err)
			require.EqualValues(t, 1, got.met.Enrollments)
			require.Len(t, got.met.Logins, 1)
		}
		require.Zero(t, r.count(t, liveRuntimes))
		require.Zero(t, r.count(t, liveLogins))
	})
}

func TestAnEndNamesWhatGoesOnBesideIt(t *testing.T) {
	t.Parallel()
	r := newEndRig(t)
	pilot := exchange.ActorPilot{Account: machineAccountEmail, Session: "pilot-session"}
	r.svc.ActorPilot = &pilot
	pane := func(machine, session string, generation int64) {
		_, err := r.tokens.RegisterPaneSession(t.Context(), oauthstore.PaneRegistrant{Machine: machine, Person: "ada@example.com"}, session, "key-of-"+session, generation)
		require.NoError(t, err)
	}
	pods, machine := r.svc.Subjects.PodPrincipal(launcherAccount), r.svc.Subjects.MachinePrincipal(machineAccountEmail)
	require.NotEmpty(t, pods)
	require.Equal(t, pilot.Principal(), machine)
	pane(pods, "pod-pane", 3)
	pane(machine, "first-pane", 1)
	pane(machine, "second-pane", 2)
	pane(machine, "released-pane", 1)
	_, err := r.tokens.ReleasePaneSession(t.Context(), machine, "released-pane", 1)
	require.NoError(t, err)
	pane(r.svc.Subjects.MachinePrincipal(neighbourAccount), "neighbours-pane", 1)
	binding, _, err := r.tokens.RegisterActorBinding(t.Context(), serviceends.Origin{}, oauthstore.ActorBinding{
		Session: pilot.Session, ActorUID: "actor-uid", Generation: 7, Registrar: launcherAccount, Owner: "owner",
		Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
	}, machine)
	require.NoError(t, err)
	r.login(t, launcherAccount, endingPod)
	daemon := r.login(t, launcherAccount, daemonsPod)
	require.NoError(t, func() error { _, err := r.enroll(t, daemon, workerPodAccount, "enrolled-pod"); return err }())
	pane(r.svc.Subjects.PodPrincipal(workerPodAccount), "workers-pane", 4)

	for call := range 2 {
		met := r.end(t, accountEnd(time.Time{}))
		require.Equal(t, []LivePane{{"first-pane", 1}, {"second-pane", 2}}, met.Panes, "call %d", call+1)
		require.Equal(t, &LiveBinding{ID: uuid.MustParse(binding.ID), Session: pilot.Session, Generation: 7}, met.Binding, "call %d", call+1)
		met = r.end(t, podEnd(endingPod))
		require.Equal(t, []LivePane{{"pod-pane", 3}}, met.Panes, "call %d", call+1)
		require.Nil(t, met.Binding)
		met = r.end(t, podEnd("enrolled-pod"))
		require.Equal(t, []LivePane{{"workers-pane", 4}}, met.Panes, "call %d finds the account of a pod that never logged in", call+1)
		require.Nil(t, met.Binding)
		met = r.end(t, podEnd("unrecorded-pod"))
		require.Empty(t, met.Panes)
		require.Empty(t, met.Logins)
		require.Nil(t, met.Binding)
	}
	require.Equal(t, 5, r.count(t, `select count(*) from oauth_pane_sessions where released_at is null`), "an end released a pane")
	require.Equal(t, 1, r.count(t, `select count(*) from oauth_actor_bindings where ended_at is null`), "an end ended an actor's binding")
}

type endedWrite struct {
	name    string
	write   func(ctx context.Context) error
	refusal error
}

func (r endRig) inOneTransaction(ctx context.Context, write func(ctx context.Context) error) error {
	ctx, err := r.tokens.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer r.tokens.Rollback(ctx)
	if err := write(ctx); err != nil {
		return err
	}
	return r.tokens.Commit(ctx)
}

func (r endRig) writesOf(t *testing.T, origin oauthstore.Origin, renewed Enrollment, login TokenLogin, renewal error) []endedWrite {
	t.Helper()
	r.storeToken(t, "daemon-token", origin, "")
	shortenLeases(t, r)
	minted, traded := r.tokenRequest(t, "minted", origin, ""), r.tokenRequest(t, "traded", origin, "")
	return []endedWrite{
		{"a renewal", func(ctx context.Context) error {
			_, err := r.svc.Renew(ctx, renewed.ID.String(), "")
			return err
		}, renewal},
		{"a mint by its daemon", func(ctx context.Context) error {
			return r.inOneTransaction(ctx, func(ctx context.Context) error {
				if err := r.tokens.LockDelegationActor(ctx, "daemon-token"); err != nil {
					return err
				}
				return r.tokens.CreateAccessTokenSession(ctx, "minted", minted)
			})
		}, oauth2.ErrNotFound},
		{"an exchange of its token, with a login", func(ctx context.Context) error {
			return r.inOneTransaction(ctx, func(ctx context.Context) error {
				if err := r.tokens.Admit(ctx, origin.Platform()); err != nil {
					return err
				}
				tx, _ := oauthstore.TxFrom(ctx)
				if _, err := r.svc.IssueTokenLoginTx(ctx, tx, login); err != nil {
					return err
				}
				return r.tokens.CreateAccessTokenSession(ctx, "traded", traded)
			})
		}, serviceends.ErrEnded},
	}
}

func (r endRig) meets(t *testing.T, end serviceends.End, writes []endedWrite) {
	t.Helper()
	ending := beginOn(t, r.svc.Store.Pool)
	_, err := serviceends.StoreEnd(t.Context(), ending, end)
	require.NoError(t, err)
	answers := make([]chan error, len(writes))
	ctx := r.pinned(t, testwait.Context(t))
	for i, w := range writes {
		answers[i] = make(chan error, 1)
		go func() { answers[i] <- w.write(ctx) }()
		awaitBehind(t, r.svc.Store.Pool, ending, i+1, w.name, answers[i])
	}
	for _, table := range []string{"launcher_credentials", "oauth_access_tokens", "enrollments"} {
		_, err = ending.Exec(t.Context(), `select from `+table+` for update`)
		require.NoError(t, err, "a writer that waits for the end's lock holds a row of %s", table)
	}
	_, err = r.svc.EndService(t.Context(), ending, end)
	require.NoError(t, err, "the end met one of the writers head on")
	require.NoError(t, ending.Commit(t.Context()))
	for i, w := range writes {
		require.ErrorIs(t, testwait.Receive(t, w.name, answers[i]), w.refusal, w.name)
	}
	require.Zero(t, r.count(t, renewedLeases))
	require.Zero(t, r.count(t, `select count(*) from oauth_access_tokens where signature <> 'daemon-token'`), "a token outlived the end")
	_, err = r.tokens.GetAccessTokenSession(t.Context(), "daemon-token", oauthstore.NewExchangeSession())
	require.ErrorIs(t, err, oauth2.ErrInactiveToken)
}

func TestAnEndMeetsNoWriterHeadOn(t *testing.T) {
	t.Parallel()
	t.Run("an account", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		login := machineLoginOf(newLoginKey(t), time.Now().Add(-time.Minute), time.Now().Add(59*time.Minute))
		cred := r.issue(t, login)
		r.storeToken(t, "of-the-login", oauthstore.Origin{Own: oauthstore.OwnPane}, cred.ID.String())
		origin := oauthstore.Origin{Account: machineAccountEmail, Issued: login.Issued.Unix()}
		r.meets(t, accountEnd(time.Time{}), r.writesOf(t, origin, r.session(t, cred, "box"), login, ErrMachineLoginEnded))
		require.Zero(t, r.count(t, liveLogins))
	})
	t.Run("a pod", func(t *testing.T) {
		t.Parallel()
		r := newEndRig(t)
		login := r.tokenLoginOf(launcherAccount, endingPod, newLoginKey(t))
		cred, daemon := r.issue(t, login), r.login(t, launcherAccount, daemonsPod)
		r.storeToken(t, "of-the-login", oauthstore.Origin{Own: oauthstore.OwnPane}, cred.ID.String())
		enrolled := r.worker(t, daemon, endingPod, "", "")
		second := r.podEnrollment(t, daemon, workerPodAccount, endingPod)
		second.Slot, second.Thumbprint = "reviewer-g1", "tp-second"
		writes := append(r.writesOf(t, oauthstore.Origin{Pod: endingPod}, enrolled, login, ErrNotLive), endedWrite{"an enrollment in another slot", func(ctx context.Context) error {
			_, err := r.svc.Create(ctx, daemon, second)
			return err
		}, serviceends.ErrEnded})
		r.meets(t, podEnd(endingPod), writes)
		require.Zero(t, r.count(t, liveRuntimes))
		require.Equal(t, 1, r.count(t, liveLogins), "the end took the login of another pod, or left its own")
	})
}

func TestAnEndAndTheRevokeOfItsLoginMeetInOneOrder(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]serviceends.End{"an account": accountEnd(time.Time{}), "a pod": podEnd(endingPod)} {
		for _, first := range []string{"the end", "the revoke"} {
			t.Run(name+" with "+first+" first", func(t *testing.T) {
				t.Parallel()
				r := newEndRig(t)
				var cred Credential
				if end.Kind == serviceends.KindPod {
					cred = r.login(t, launcherAccount, endingPod)
					r.worker(t, cred, endingPod, "", "")
					r.worker(t, r.login(t, launcherAccount, daemonsPod), endingPod, "reviewer-g1", "")
				} else {
					cred = r.machine(t)
					r.session(t, cred, "box")
				}
				id, own := cred.ID.String(), oauthstore.Origin{Own: oauthstore.OwnLogin}
				r.storeToken(t, "access", own, id)
				require.NoError(t, r.tokens.CreateRefreshTokenSession(r.pinned(t, t.Context()), "refresh", "access", r.tokenRequest(t, "refresh", own, id)))
				calls := map[string]func(ctx context.Context) error{
					"the end": func(ctx context.Context) error {
						_, err := r.endIn(ctx, end)
						return err
					},
					"the revoke": func(ctx context.Context) error {
						return pgx.BeginTxFunc(ctx, r.svc.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
							return r.svc.RevokeReusedCredential(ctx, tx, id)
						})
					},
				}
				order := []string{"the end", "the revoke"}
				if first == "the revoke" {
					slices.Reverse(order)
				}
				ahead := beginOn(t, r.svc.Store.Pool)
				takes := func(rows string) {
					t.Helper()
					tag, err := ahead.Exec(t.Context(), rows)
					require.NoError(t, err, "one of the two took these rows before the ones that it waits for: %s", rows)
					require.NotZero(t, tag.RowsAffected(), rows)
				}
				takes(`select from oauth_refresh_tokens for update`)
				answers := make(chan error, len(order))
				ctx := testwait.Context(t)
				for i, call := range order {
					go func() { answers <- calls[call](ctx) }()
					awaitBehind(t, r.svc.Store.Pool, ahead, i+1, call, answers)
				}
				takes(`select from oauth_access_tokens for update`)
				takes(`select from enrollments order by id for update`)
				require.NoError(t, ahead.Commit(t.Context()))
				for range order {
					require.NoError(t, testwait.Receive(t, "the end or the revoke", answers))
				}
				require.Zero(t, r.count(t, `select count(*) from launcher_credentials where id = $1 and revoked_at is null`, id))
				require.Zero(t, r.count(t, `select (select count(*) from oauth_access_tokens where active) + (select count(*) from oauth_refresh_tokens where active)`))
				require.Zero(t, r.count(t, liveRuntimes))
			})
		}
	}
}

func TestAnEndTakesTheEnrollmentsOfAPodInOneOrder(t *testing.T) {
	t.Parallel()
	r := newEndRig(t)
	daemon := r.login(t, launcherAccount, daemonsPod)
	for _, slot := range []string{"", "reviewer-g1", "tester-g1"} {
		r.worker(t, daemon, endingPod, slot, "")
	}
	ahead := beginOn(t, r.svc.Store.Pool)
	_, err := ahead.Exec(t.Context(), `select from enrollments order by id limit 1 for update`)
	require.NoError(t, err)
	answer := make(chan error, 1)
	ctx := testwait.Context(t)
	go func() {
		_, err := r.endIn(ctx, podEnd(endingPod))
		answer <- err
	}()
	awaitBehind(t, r.svc.Store.Pool, ahead, 1, "the end", answer)
	_, err = ahead.Exec(t.Context(), `select from enrollments order by id for update`)
	require.NoError(t, err, "the end took a later enrollment before the one that it waits for")
	require.NoError(t, ahead.Commit(t.Context()))
	require.NoError(t, testwait.Receive(t, "the end", answer))
	require.Zero(t, r.count(t, liveRuntimes))
}
