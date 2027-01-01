package enroll

import (
	"context"
	"errors"
	"fmt"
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
	// Enrollments is how many enrollments of the pod this call ended.
	Enrollments int
	// PanesThatGoOn are the sessions of the live pane registrations that the ended account wrote.
	PanesThatGoOn []string
}

const endedReason = "the operator ended its pod"

// EndService stores end in tx and ends what it takes: the machine logins with their own tokens and, for a pod,
// the enrollments of its runtime with their grants and requests. It leaves the commit to its caller, and tx,
// which is READ COMMITTED by name, begins with it.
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
	if end.Kind == serviceends.KindAccount {
		done.PanesThatGoOn, err = s.livePanes(ctx, tx, end.Record)
		if err != nil {
			return Ended{}, fmt.Errorf("enroll: read the panes of an ended account: %w", err)
		}
		return done, nil
	}
	rows, err := tx.Query(ctx, `select id from enrollments where kind = 'pod' and runtime_id = $1
		and (revoked_at is null or dormant_since is not null) order by id for update`, end.Record)
	if err != nil {
		return Ended{}, fmt.Errorf("enroll: find the enrollments of an ended pod: %w", err)
	}
	enrollments, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return Ended{}, fmt.Errorf("enroll: find the enrollments of an ended pod: %w", err)
	}
	for _, id := range enrollments {
		if _, err := s.endEnrollment(ctx, tx, id, end.By, "enrollment.revoked", endedReason, endTerminal); err != nil {
			return Ended{}, fmt.Errorf("enroll: end an enrollment of an ended pod: %w", err)
		}
	}
	done.Enrollments = len(enrollments)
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
	rows, err := tx.Query(ctx, `select id, subject, expires_at from launcher_credentials
		where subject is not null and pod_uid is null and revoked_at is null`)
	if err != nil {
		return nil, err
	}
	type login struct {
		ID      uuid.UUID
		Subject *string
		Expires time.Time
	}
	candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[login])
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for _, candidate := range candidates {
		if from := s.loginOrigin(candidate.Subject, "", candidate.Expires); from.Account == end.Record && !from.Issued.After(at) {
			ids = append(ids, candidate.ID)
		}
	}
	rows, err = tx.Query(ctx, `select id from launcher_credentials
		where id = any($1) and revoked_at is null order by id for no key update`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

func (s *Service) livePanes(ctx context.Context, tx pgx.Tx, account string) ([]string, error) {
	rows, err := tx.Query(ctx, `select session from oauth_pane_sessions
		where machine = $1 and machine <> '' and expires_at > now() and released_at is null order by session`, s.Subjects.MachinePrincipal(account))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
