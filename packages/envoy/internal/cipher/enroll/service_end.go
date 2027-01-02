package enroll

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

var errLoginMoved = errors.New("enroll: a machine login changed while its end's lock was waited for")

const maxAttempts = 3

func (s *Service) loginOrigin(subject *string, podUID string, expires time.Time) serviceends.Origin {
	return serviceends.LoginOrigin(loginAccount(s.Subjects, subject), podUID, expires, s.Skew)
}

// loginAccount is the Google account whose machine made a login of subject, and empty for any other login.
func loginAccount(subjects identity.Subjects, subject *string) string {
	if subject != nil {
		if read := subjects.ReadSubject(*subject); read.Kind == identity.SubjectMachine {
			return read.Account.Address
		}
	}
	return ""
}

// ofEndedPod is the SQL condition that the enrollment e runs in a pod that the operator has ended. Such a one hands
// on no grant and no request, and gets none, also before the end has come to it: the next pod of its session or
// claim would go on with secrets and airlock passwords that were in the ended pod, and the end would no longer find
// them. The next pod only learns what a person withheld from the session (copyWithheld).
var ofEndedPod = `(e.kind = 'pod' and ` + serviceends.EndedSQL("e.runtime_id", "null", "null::timestamptz") + `)`

// ofEndedSession is the SQL condition that the enrollment e is a session or a tmux launch that the end of its login's
// account takes. A Legion daemon's machine login enrolls a tmux launch as a machine enrolls its session, so the end
// takes both alike. account is the SQL expression of that account. It goes by when the enrollment was made and not by
// its login, whose time a later login of the same machine moves on and a retirement cuts short. A pod under such a
// login goes on.
func ofEndedSession(account string) string {
	return `(e.kind in ('session', 'tmux') and ` + serviceends.EndedSQL("null", account, "e.created_at") + `)`
}

// EndColumns are what EndTakes reads of the enrollment e and its login c: whether its pod has ended, and the subject
// of the login of a session or a tmux launch, whose account only identity.Subjects can read from it. A query that
// joins both anyway takes them with it, and asks SessionEnded about that subject.
var EndColumns = ofEndedPod + `, case when e.kind in ('session', 'tmux') then c.subject end`

// EndTakes says whether a stored end takes the enrollment id, whose lease can still run: the end of its pod or, for a
// session or a tmux launch, that of its login's Google account. One that holds the enrollment or its grant asks in a statement after
// that lock, and so sees each end that was stored while it waited.
func EndTakes(ctx context.Context, db oauthstore.Querier, subjects identity.Subjects, id string) (bool, error) {
	var ended bool
	var login *string
	if err := db.QueryRow(ctx, `select `+EndColumns+`
		from enrollments e left join launcher_credentials c on c.id = e.launcher_credential_id where e.id=$1`, id).Scan(&ended, &login); err != nil || ended {
		return ended, err
	}
	return SessionEnded(ctx, db, subjects, id, login)
}

// SessionEnded says whether a stored end of its login's Google account takes the enrollment id. login is the subject
// that EndColumns answered for it, nil where no account can end it, which costs no read.
func SessionEnded(ctx context.Context, db oauthstore.Querier, subjects identity.Subjects, id string, login *string) (ended bool, err error) {
	if login == nil {
		return false, nil
	}
	if subjects == nil {
		return false, errors.New("enroll: nothing here reads the account of a session's login, so its end cannot be asked for")
	}
	account := loginAccount(subjects, login)
	if account == "" {
		return false, nil
	}
	err = db.QueryRow(ctx, `select `+ofEndedSession("$2")+` from enrollments e where e.id=$1`, id, account).Scan(&ended)
	return ended, err
}

func (s *Service) loginEnded(ctx context.Context, origin serviceends.Origin) (bool, error) {
	if origin.Pod == "" && origin.Account == "" {
		return false, nil
	}
	ended, err := serviceends.Store{Pool: s.Store.Pool}.Ended(ctx, origin)
	return err == nil && ended[0], err
}

func (s *Service) admitLogin(ctx context.Context, tx pgx.Tx, id uuid.UUID, origins func(login serviceends.Origin) []serviceends.Origin) (live bool, err error) {
	read := func(lock string) (origin serviceends.Origin, live bool, err error) {
		var subject *string
		var podUID string
		var expires time.Time
		err = tx.QueryRow(ctx, `select subject, coalesce(pod_uid, ''), expires_at, revoked_at is null and expires_at > clock_timestamp()
			from launcher_credentials where id = $1`+lock, id).Scan(&subject, &podUID, &expires, &live)
		if errors.Is(err, pgx.ErrNoRows) {
			return serviceends.Origin{}, false, ErrUnauthenticated
		}
		return s.loginOrigin(subject, podUID, expires), live, err
	}
	before, _, err := read("")
	if err != nil {
		return false, err
	}
	if err := serviceends.Admit(ctx, tx, origins(before)...); err != nil {
		return false, err
	}
	locked, live, err := read(" for share")
	if err != nil {
		return false, err
	}
	if locked.Pod != before.Pod || locked.Account != before.Account || !locked.Issued.Equal(before.Issued) {
		return false, errLoginMoved
	}
	return live, nil
}

func (s *Service) admitCreate(ctx context.Context, tx pgx.Tx, cred Credential, in Enrollment) (origins []serviceends.Origin, err error) {
	live, err := s.admitLogin(ctx, tx, cred.ID, func(login serviceends.Origin) []serviceends.Origin {
		origins = []serviceends.Origin{login, runtimeOrigin(in.Kind, in.RuntimeID)}
		return origins
	})
	if err == nil && !live {
		err = ErrUnauthenticated
	}
	return origins, err
}

func runtimeOrigin(kind, runtimeID string) serviceends.Origin {
	if kind != "pod" {
		return serviceends.Origin{}
	}
	return serviceends.Origin{Pod: runtimeID}
}

// Ended is what one call of EndService ended, and what goes on.
type Ended struct {
	// Logins is how many live machine logins this call ended.
	Logins int
	// Enrollments is how many enrollments this call ended: those that run in the pod, or the sessions and the tmux
	// launches that the account's machine logins enrolled.
	Enrollments int
	// PanesThatGoOn are the sessions of the live pane registrations that the ended account wrote.
	PanesThatGoOn []string
}

// endedBatch is how many enrollments of an end finish in one transaction. A transaction that endingLimit cuts off
// ends none of its own, so the whole of it has to fit in there on a slow database too, or no call would get further.
const endedBatch = 25

// endedAtATime is how many transactions of an end run side by side, since each enrollment takes several trips to
// the database. Half the pool stays free, so that an end keeps no other call from a connection.
const endedAtATime = 4

// endingLimit is how long one call goes on ending what came from an ended pod or account, from the commit of the
// end on, so that its caller soon hears what is left. Nothing ended goes on for that time: each route, and the
// airlock for an open call too, asks for the stored end itself.
const endingLimit = 2 * time.Second

// EndService stores end and ends what it takes: the machine logins with their own tokens, and enrollments.
// Those that run in a pod end for ever, with their grants and requests. Those of the sessions that an account's
// logins enrolled end as if their leases had run out, so that the same session, enrolled under a newer login,
// gets back what it held. Both lose the airlock passwords of their live grants.
//
// The end itself is stored first, and waits for nothing that the ended one can hold. From then on each new request
// of it is refused, so what follows, in several transactions and within endingLimit, waits only for requests that
// were let in before, and for whoever else holds one of the rows: a pod that an ended account started can keep the
// row of its login busy, and gains nothing by it. The enrollments that stand there already end first, and wait for no lock of the end, so that
// one such request keeps none of the others alive. Then LockEnd waits for all of these requests, and what they have
// written ends the same way: a new enrollment can have taken over grants with their airlock passwords. The logins
// come last. Each route refuses them and their tokens from the first commit on, and the airlock each call of their
// enrollments. An error leaves done what was done, and the same end again goes on from there.
func (s *Service) EndService(ctx context.Context, end serviceends.End) (Ended, error) {
	at, err := s.storeEnd(ctx, end)
	if err != nil {
		return Ended{}, fmt.Errorf("enroll: store the end of a %s: %w", end.Kind, err)
	}
	ctx, cancel := context.WithTimeout(ctx, endingLimit)
	defer cancel()
	var done Ended
	ids, err := s.endedEnrollments(ctx, end, at)
	if err != nil {
		return Ended{}, fmt.Errorf("enroll: find the enrollments of an ended %s: %w", end.Kind, err)
	}
	if done.Enrollments, err = s.cutOffAndEnd(ctx, end, ids); err != nil {
		return Ended{}, err
	}
	if err := s.inTx(ctx, func(tx pgx.Tx) error { return serviceends.LockEnd(ctx, tx, end.Kind, end.Record) }); err != nil {
		return Ended{}, fmt.Errorf("enroll: wait for what an ended %s was writing: %w", end.Kind, err)
	}
	late, err := s.endedEnrollments(ctx, end, at)
	if err != nil {
		return Ended{}, fmt.Errorf("enroll: find the last enrollments of an ended %s: %w", end.Kind, err)
	}
	ended, err := s.cutOffAndEnd(ctx, end, slices.DeleteFunc(late, func(id uuid.UUID) bool {
		_, had := slices.BinarySearchFunc(ids, id, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
		return had
	}))
	if err != nil {
		return Ended{}, err
	}
	done.Enrollments += ended
	if err := s.inTx(ctx, func(tx pgx.Tx) (err error) {
		done.Logins, err = s.endLogins(ctx, tx, end, at)
		return err
	}); err != nil {
		return Ended{}, fmt.Errorf("enroll: retire the logins of an ended %s: %w", end.Kind, err)
	}
	if end.Kind == serviceends.KindAccount {
		if done.PanesThatGoOn, err = oauthstore.LivePanes(ctx, s.Store.Pool, s.Subjects.MachinePrincipal(end.Record)); err != nil {
			return Ended{}, fmt.Errorf("enroll: read the panes of an ended account: %w", err)
		}
	}
	return done, nil
}

// storeEnd stores end over the connection beside the pool, since requests of the ended one can hold all of the
// pool's. It stores an account's end a second time at once: a session's time is the start of its transaction, which
// can lie between the clock's reading for an end and that end's commit, and lies before the second one's.
func (s *Service) storeEnd(ctx context.Context, end serviceends.End) (time.Time, error) {
	aside, err := s.Store.Aside()
	if err != nil {
		return time.Time{}, err
	}
	at, err := serviceends.StoreEnd(ctx, aside, end)
	if err != nil || end.Kind != serviceends.KindAccount {
		return at, err
	}
	return serviceends.StoreEnd(ctx, aside, end)
}

// cutOffAndEnd ends the enrollments of ids, and answers how many that were. cutOff comes first for all of them: what
// follows it can wait for whoever holds a grant, and nobody may ever send the same end again. Each batch begins with
// cutOff once more, and waits for the enrollments that the first one passed over.
func (s *Service) cutOffAndEnd(ctx context.Context, end serviceends.End, ids []uuid.UUID) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	if err := s.cutOff(ctx, ids, skipLocked); err != nil {
		return 0, fmt.Errorf("enroll: cut off the enrollments of an ended %s: %w", end.Kind, err)
	}
	var batches errgroup.Group
	batches.SetLimit(int(max(1, min(endedAtATime, s.Store.Pool.Config().MaxConns/2))))
	var enrollments atomic.Int64
	for batch := range slices.Chunk(ids, endedBatch) {
		batches.Go(func() error {
			if err := s.cutOff(ctx, batch, waitForLocked); err != nil {
				return err
			}
			return s.inTx(ctx, func(tx pgx.Tx) error {
				ended, err := s.endEnrollments(ctx, tx, end, batch)
				enrollments.Add(int64(ended))
				return err
			})
		})
	}
	if err := batches.Wait(); err != nil {
		return 0, fmt.Errorf("enroll: end the enrollments of an ended %s: %w", end.Kind, err)
	}
	return int(enrollments.Load()), nil
}

func (s *Service) inTx(ctx context.Context, act func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.Store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, act)
}

// LeaseCut is when a lease has run out that an end cut short. It lies far back, since an outage of the broker gives
// time back to a lease that ran out shortly before it, and is finite, since the lease is read into a time.Time.
var LeaseCut = time.Unix(0, 0)

// These say what cutOff does with an enrollment that somebody holds. The lock is no stronger than the update needs,
// since each new request and grant holds its enrollment by a foreign key, and a busy one would be passed over for
// that alone.
const (
	waitForLocked = "for no key update"
	skipLocked    = waitForLocked + " skip locked"
)

// cutOff lets the leases of the live enrollments among ids run out, and each place that serves an enrollment asks
// whether its lease still runs. Then it deletes their airlock passwords, in a transaction of its own, so that a
// deletion that fails brings no lease back. A session that enrolls again takes its grants over, and no password from
// before the end comes back with them. The deletion waits for nobody who holds an enrollment or a grant.
func (s *Service) cutOff(ctx context.Context, ids []uuid.UUID, lock string) error {
	if err := s.inTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update enrollments set lease_expires_at = $2 where id in (
			select id from enrollments where id = any($1) and revoked_at is null and lease_expires_at > $2 order by id `+lock+`)`, ids, LeaseCut)
		return err
	}); err != nil {
		return err
	}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from airlock_placeholders p using grants g
			where g.id = p.grant_id and g.enrollment_id = any($1) and g.revoked_at is null`, ids)
		return err
	})
}

// endLogins retires the logins that end takes. It holds the lock of the end, so that no newer token renews one
// of them after it was read and before it is locked.
func (s *Service) endLogins(ctx context.Context, tx pgx.Tx, end serviceends.End, at time.Time) (int, error) {
	if err := serviceends.LockEnd(ctx, tx, end.Kind, end.Record); err != nil {
		return 0, err
	}
	ids, err := s.endedLogins(ctx, tx, end, at)
	if err != nil {
		return 0, err
	}
	return retireTx(ctx, tx, ids, end.By)
}

// endedLogins answers the logins that end takes. Of an account it leaves out each that has run out and has no
// token stored: nothing deletes such a login, and each new machine or key leaves one.
func (s *Service) endedLogins(ctx context.Context, tx pgx.Tx, end serviceends.End, at time.Time) ([]uuid.UUID, error) {
	if end.Kind == serviceends.KindPod {
		rows, err := tx.Query(ctx, `select id from launcher_credentials where pod_uid = $1 and revoked_at is null`, end.Record)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	}
	return s.ofEndedAccount(ctx, tx, end, at, `select id, subject, expires_at from launcher_credentials
		where subject is not null and pod_uid is null and revoked_at is null and id in (
			select id from launcher_credentials where expires_at > now()
			union all select credential_id from oauth_refresh_tokens
			union all select credential_id from oauth_access_tokens where active)`)
}

// endedEnrollments answers the enrollments that end takes, in the order of their ids. Only a reading after LockEnd
// finds the last of them, and it doesn't take the place of an earlier one: a machine that logs in again gets its old
// login's row, with a time after the end, and its sessions from before would be left out. The dormant sessions of an
// account are among them, for their airlock passwords.
func (s *Service) endedEnrollments(ctx context.Context, end serviceends.End, at time.Time) ([]uuid.UUID, error) {
	if end.Kind == serviceends.KindPod {
		rows, err := s.Store.Pool.Query(ctx, `select id from enrollments where kind = 'pod' and runtime_id = $1
			and (revoked_at is null or dormant_since is not null) order by id`, end.Record)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	}
	return s.ofEndedAccount(ctx, s.Store.Pool, end, at, `select e.id, c.subject, c.expires_at from enrollments e
		join launcher_credentials c on c.id = e.launcher_credential_id
		where e.kind in ('session', 'tmux') and (e.revoked_at is null or e.dormant_since is not null) and c.subject is not null and c.pod_uid is null
		order by e.id`)
}

// endEnrollments ends the enrollments of ids, and answers how many that were. It leaves a dormant session of an
// account dormant as it is: it has ended before, and a second end would let it carry what it holds for longer.
func (s *Service) endEnrollments(ctx context.Context, tx pgx.Tx, end serviceends.End, ids []uuid.UUID) (int, error) {
	rows, err := tx.Query(ctx, `select id, revoked_at is null from enrollments
		where id = any($1) and (revoked_at is null or dormant_since is not null) order by id for update`, ids)
	if err != nil {
		return 0, err
	}
	var id uuid.UUID
	var live bool
	var locked, ending []uuid.UUID
	if _, err := pgx.ForEachRow(rows, []any{&id, &live}, func() error {
		locked = append(locked, id)
		if live || end.Kind == serviceends.KindPod {
			ending = append(ending, id)
		}
		return nil
	}); err != nil {
		return 0, err
	}
	reason, mode := "the operator ended its pod", endTerminal
	if end.Kind == serviceends.KindAccount {
		reason, mode = "the operator ended the account of its machine login", endMayCarry
		if err := deleteAirlockPasswords(ctx, tx, locked); err != nil {
			return 0, err
		}
	}
	for _, id := range ending {
		if _, err := s.endEnrollment(ctx, tx, id.String(), end.By, "enrollment.revoked", reason, mode); err != nil {
			return 0, err
		}
	}
	return len(ending), nil
}

// deleteAirlockPasswords takes the airlock's passwords from each grant that one of the sessions holds. A grant
// moves to the same session once that enrolls again, and a password that somebody else has read would open it
// again. Whoever gives out a password holds its grant for share until then (requests' lockHeldGrant), so once
// these locks are taken the deletion, whose snapshot is its own, finds each one that was given out.
func deleteAirlockPasswords(ctx context.Context, tx pgx.Tx, sessions []uuid.UUID) error {
	rows, err := tx.Query(ctx, `select id from grants where enrollment_id = any($1) and revoked_at is null order by id for no key update`, sessions)
	if err != nil {
		return err
	}
	grants, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `delete from airlock_placeholders where grant_id = any($1)`, grants)
	return err
}

func (s *Service) ofEndedAccount(ctx context.Context, db oauthstore.Querier, end serviceends.End, at time.Time, candidates string) ([]uuid.UUID, error) {
	rows, err := db.Query(ctx, candidates)
	if err != nil {
		return nil, err
	}
	var id uuid.UUID
	var subject *string
	var expires time.Time
	var ids []uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&id, &subject, &expires}, func() error {
		if end.Takes(at, s.loginOrigin(subject, "", expires)) {
			ids = append(ids, id)
		}
		return nil
	})
	return ids, err
}
