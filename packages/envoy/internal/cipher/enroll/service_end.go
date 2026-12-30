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

// Inspection is what an end of a pod or of an account meets, for the operator to read.
type Inspection struct {
	// Logins are the machine logins that the end takes, also the ones that an earlier call took.
	Logins []EndedLogin
	// Panes are the live pane registrations of the account, which go on.
	Panes []LivePane
	// Binding is the live binding of the actor whose account ended, which goes on.
	Binding *LiveBinding
	// Enrollments is how many enrollments of the pod all calls for it have ended.
	Enrollments int64
	// NewLogins and NewEnrollments are how many live machine logins and how many enrollments this call ended.
	NewLogins, NewEnrollments int
}

// EndedLogin is a machine login of an Inspection. The sessions that run under it go on.
type EndedLogin struct {
	ID       uuid.UUID
	Subject  string
	Host     string
	Sessions int64
}

// LivePane is a pane registration of an Inspection.
type LivePane struct {
	Session    string
	Generation int64
}

// LiveBinding is the actor binding of an Inspection.
type LiveBinding struct {
	ID         uuid.UUID
	Session    string
	Generation int64
}

const endedReason = "the operator ended its pod"

// EndService stores end in tx and ends what it takes: the machine logins with their own tokens and, for a pod,
// the enrollments of its runtime with their grants and requests. It leaves the commit to its caller, and tx
// begins with it. A repeated call answers the same logins.
func (s *Service) EndService(ctx context.Context, tx pgx.Tx, end serviceends.End) (Inspection, error) {
	at, err := serviceends.StoreEnd(ctx, tx, end)
	if err != nil {
		return Inspection{}, err
	}
	logins, account, err := s.lockEndedLogins(ctx, tx, end, at)
	if err != nil {
		return Inspection{}, fmt.Errorf("enroll: find the logins of an ended %s: %w", end.Kind, err)
	}
	met := Inspection{Logins: logins}
	for _, login := range logins {
		wasLive, err := retireTx(ctx, tx, login.ID.String(), end.By)
		if err != nil {
			return Inspection{}, fmt.Errorf("enroll: retire a login of an ended %s: %w", end.Kind, err)
		}
		if wasLive {
			met.NewLogins++
		}
	}
	var enrollments []string
	if end.Kind == serviceends.KindPod {
		rows, err := tx.Query(ctx, `select id from enrollments where kind = 'pod' and runtime_id = $1
			and (revoked_at is null or dormant_since is not null) order by id for update`, end.Record)
		if err == nil {
			enrollments, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			return Inspection{}, fmt.Errorf("enroll: find the enrollments of an ended pod: %w", err)
		}
	}
	for _, id := range enrollments {
		if _, err := s.endEnrollment(ctx, tx, id, end.By, "enrollment.revoked", endedReason, endTerminal); err != nil {
			return Inspection{}, fmt.Errorf("enroll: end an enrollment of an ended pod: %w", err)
		}
	}
	met.NewEnrollments = len(enrollments)
	if met.Enrollments, err = serviceends.AddEnrollments(ctx, tx, end, len(enrollments)); err != nil {
		return Inspection{}, err
	}
	if err := s.inspectEnd(ctx, tx, end, account, &met); err != nil {
		return Inspection{}, fmt.Errorf("enroll: read what an ended %s meets: %w", end.Kind, err)
	}
	return met, nil
}

func (s *Service) lockEndedLogins(ctx context.Context, tx pgx.Tx, end serviceends.End, at time.Time) (logins []EndedLogin, account string, err error) {
	where, args := `pod_uid = $1`, []any{end.Record}
	if end.Kind == serviceends.KindAccount {
		where, args = `pod_uid is null and subject is not null`, nil
	}
	rows, err := tx.Query(ctx, `select id, subject, expires_at from launcher_credentials where `+where+` and revoked_at is null order by id`, args...)
	if err != nil {
		return nil, "", err
	}
	type candidate struct {
		ID      uuid.UUID
		Subject *string
		Expires time.Time
	}
	candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[candidate])
	if err != nil {
		return nil, "", err
	}
	var ids []uuid.UUID
	for _, login := range candidates {
		if end.Kind == serviceends.KindAccount {
			if from := s.loginOrigin(login.Subject, "", login.Expires); from.Account != end.Record || from.Issued.After(at) {
				continue
			}
		} else if login.Subject != nil {
			account = *login.Subject
		}
		ids = append(ids, login.ID)
	}
	rows, err = tx.Query(ctx, `select id, coalesce(subject, ''), host, 0::bigint from launcher_credentials
		where id = any($1) and revoked_at is null order by id for no key update`, ids)
	if err != nil {
		return nil, "", err
	}
	logins, err = pgx.CollectRows(rows, pgx.RowToStructByPos[EndedLogin])
	return logins, account, err
}

func (s *Service) inspectEnd(ctx context.Context, tx pgx.Tx, end serviceends.End, account string, met *Inspection) error {
	for i := range met.Logins {
		if err := tx.QueryRow(ctx, `select count(*) from enrollments where launcher_credential_id = $1 and revoked_at is null
			and enrollment_lease_live(lease_expires_at)`, met.Logins[i].ID).Scan(&met.Logins[i].Sessions); err != nil {
			return err
		}
	}
	var principal string
	switch {
	case end.Kind == serviceends.KindAccount:
		principal = s.Subjects.MachinePrincipal(end.Record)
	default:
		if account == "" {
			err := tx.QueryRow(ctx, `select subject from launcher_credentials where pod_uid = $1 and subject is not null
				union all
				select subject from enrollments where kind = 'pod' and runtime_id = $1 and subject is not null limit 1`, end.Record).Scan(&account)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if account != "" {
			principal = s.Subjects.PodPrincipal(account)
		}
	}
	rows, err := tx.Query(ctx, `select session, generation from oauth_pane_sessions
		where machine = $1 and machine <> '' and expires_at > now() and released_at is null order by session`, principal)
	if err != nil {
		return err
	}
	if met.Panes, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LivePane]); err != nil {
		return err
	}
	if end.Kind != serviceends.KindAccount || s.ActorPilot == nil || s.ActorPilot.Account != end.Record {
		return nil
	}
	rows, err = tx.Query(ctx, `select id, session, generation from oauth_actor_bindings where session = $1 and ended_at is null`, s.ActorPilot.Session)
	if err != nil {
		return err
	}
	binding, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[LiveBinding])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	met.Binding = binding
	return err
}
