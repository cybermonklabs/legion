package enroll

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

var errLoginMoved = errors.New("enroll: a machine login changed while its end's lock was waited for")

const maxAttempts = 3

func (s *Service) loginOrigin(subject *string, podUID string, expires time.Time) serviceends.Origin {
	var account string
	if subject != nil && podUID == "" {
		if read := s.Subjects.ReadSubject(*subject); read.Kind == identity.SubjectMachine {
			account = read.Account.Address
		}
	}
	return serviceends.LoginOrigin(account, podUID, expires, s.Skew)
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

func (s *Service) admitCreate(ctx context.Context, tx pgx.Tx, cred Credential, in Enrollment) error {
	live, err := s.admitLogin(ctx, tx, cred.ID, func(login serviceends.Origin) []serviceends.Origin {
		return []serviceends.Origin{login, runtimeOrigin(in.Kind, in.RuntimeID)}
	})
	if err == nil && !live {
		return ErrUnauthenticated
	}
	return err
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
	// Enrollments is how many enrollments this call ended: those that run in the pod, or the sessions that the
	// account's machine logins enrolled.
	Enrollments int
	// PanesThatGoOn are the sessions of the live pane registrations that the ended account wrote.
	PanesThatGoOn []string
}

// EndService stores end in tx and ends what it takes: the machine logins with their own tokens, and enrollments.
// Those that run in a pod end for ever, with their grants and requests. Those of the sessions that an account's
// logins enrolled end as if their leases had run out, so that the same session, enrolled under a newer login,
// gets back what it held. The end of an account also deletes the airlock passwords of its sessions' grants. It
// leaves the commit to its caller, and tx, which is READ COMMITTED by name, begins with it.
func (s *Service) EndService(ctx context.Context, tx pgx.Tx, end serviceends.End) (Ended, error) {
	at, err := serviceends.StoreEnd(ctx, tx, end)
	if err != nil {
		return Ended{}, err
	}
	logins, err := s.lockEndedLogins(ctx, tx, end, at)
	if err != nil {
		return Ended{}, fmt.Errorf("enroll: find the logins of an ended %s: %w", end.Kind, err)
	}
	var done Ended
	for _, login := range logins {
		ended, err := retireTx(ctx, tx, login.String(), end.By)
		if err != nil {
			return Ended{}, fmt.Errorf("enroll: retire a login of an ended %s: %w", end.Kind, err)
		}
		if ended {
			done.Logins++
		}
	}
	enrollments, dormant, err := s.lockEndedEnrollments(ctx, tx, end, at)
	if err != nil {
		return Ended{}, fmt.Errorf("enroll: find the enrollments of an ended %s: %w", end.Kind, err)
	}
	reason, mode := "the operator ended its pod", endTerminal
	if end.Kind == serviceends.KindAccount {
		reason, mode = "the operator ended the account of its machine login", endMayCarry
		if err := deleteAirlockPasswords(ctx, tx, slices.Concat(enrollments, dormant)); err != nil {
			return Ended{}, fmt.Errorf("enroll: delete the airlock passwords of an ended account: %w", err)
		}
	}
	for _, id := range enrollments {
		if _, err := s.endEnrollment(ctx, tx, id.String(), end.By, "enrollment.revoked", reason, mode); err != nil {
			return Ended{}, fmt.Errorf("enroll: end an enrollment of an ended %s: %w", end.Kind, err)
		}
	}
	done.Enrollments = len(enrollments)
	if end.Kind == serviceends.KindAccount {
		done.PanesThatGoOn, err = s.livePanes(ctx, tx, end.Record)
		if err != nil {
			return Ended{}, fmt.Errorf("enroll: read the panes of an ended account: %w", err)
		}
	}
	return done, nil
}

func (s *Service) lockEndedLogins(ctx context.Context, tx pgx.Tx, end serviceends.End, at time.Time) ([]uuid.UUID, error) {
	if end.Kind == serviceends.KindPod {
		rows, err := tx.Query(ctx, `select id from launcher_credentials
			where pod_uid = $1 and revoked_at is null order by id for no key update`, end.Record)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	}
	ids, err := s.ofEndedAccount(ctx, tx, end, at, `select id, subject, expires_at from launcher_credentials
		where subject is not null and pod_uid is null and revoked_at is null`)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select id from launcher_credentials
		where id = any($1) and revoked_at is null order by id for no key update`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

// lockEndedEnrollments answers the enrollments that the end ends. Of an account it answers the dormant sessions
// apart: they have ended before, and a second end would let them carry what they hold for longer.
func (s *Service) lockEndedEnrollments(ctx context.Context, tx pgx.Tx, end serviceends.End, at time.Time) (enrollments, dormant []uuid.UUID, err error) {
	if end.Kind == serviceends.KindPod {
		rows, err := tx.Query(ctx, `select id from enrollments where kind = 'pod' and runtime_id = $1
			and (revoked_at is null or dormant_since is not null) order by id for update`, end.Record)
		if err != nil {
			return nil, nil, err
		}
		enrollments, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return enrollments, nil, err
	}
	ids, err := s.ofEndedAccount(ctx, tx, end, at, `select e.id, c.subject, c.expires_at from enrollments e
		join launcher_credentials c on c.id = e.launcher_credential_id
		where e.kind = 'session' and (e.revoked_at is null or e.dormant_since is not null) and c.subject is not null and c.pod_uid is null`)
	if err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(ctx, `select id, revoked_at is null from enrollments
		where id = any($1) and (revoked_at is null or dormant_since is not null) order by id for update`, ids)
	if err != nil {
		return nil, nil, err
	}
	var id uuid.UUID
	var live bool
	_, err = pgx.ForEachRow(rows, []any{&id, &live}, func() error {
		if live {
			enrollments = append(enrollments, id)
		} else {
			dormant = append(dormant, id)
		}
		return nil
	})
	return enrollments, dormant, err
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

func (s *Service) ofEndedAccount(ctx context.Context, tx pgx.Tx, end serviceends.End, at time.Time, candidates string) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, candidates)
	if err != nil {
		return nil, err
	}
	var id uuid.UUID
	var subject *string
	var expires time.Time
	var ids []uuid.UUID
	_, err = pgx.ForEachRow(rows, []any{&id, &subject, &expires}, func() error {
		if from := s.loginOrigin(subject, "", expires); from.Account == end.Record && !from.Issued.After(at) {
			ids = append(ids, id)
		}
		return nil
	})
	return ids, err
}

func (s *Service) livePanes(ctx context.Context, tx pgx.Tx, account string) ([]string, error) {
	rows, err := tx.Query(ctx, `select session from oauth_pane_sessions
		where machine = $1 and machine <> '' and expires_at > now() and released_at is null order by session`, s.Subjects.MachinePrincipal(account))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
