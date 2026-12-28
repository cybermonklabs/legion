package enroll

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	MaxCarriedSessionIDs     = 4096
	MaxCarriedSessionIDBytes = 255
)

var ErrServiceLoginRequired = errors.New("only a launcher credential whose login names an account may ask which of its enrollments carry something for a session")

func CheckCarriedCaller(cred Credential) error {
	if cred.Subject == nil || *cred.Subject == "" {
		return ErrServiceLoginRequired
	}
	return nil
}

var ErrInvalidSessionIDs = errors.New("session_ids must name 1 to 4096 session ids, each 1 to 255 bytes of text")

type CarriedEnrollment struct {
	SessionID    string
	EnrollmentID uuid.UUID
	State        string
	EndsAt       time.Time
}

func (s *Service) Carried(ctx context.Context, cred Credential, sessionIDs []string) ([]CarriedEnrollment, error) {
	if err := CheckCarriedCaller(cred); err != nil {
		return nil, err
	}
	if len(sessionIDs) == 0 || len(sessionIDs) > MaxCarriedSessionIDs {
		return nil, fmt.Errorf("%w: it names %d", ErrInvalidSessionIDs, len(sessionIDs))
	}
	for i, id := range sessionIDs {
		switch {
		case id == "" || len(id) > MaxCarriedSessionIDBytes:
			return nil, fmt.Errorf("%w: entry %d is %d bytes", ErrInvalidSessionIDs, i, len(id))
		case !utf8.ValidString(id) || strings.ContainsRune(id, 0):
			return nil, fmt.Errorf("%w: entry %d is not text a session id can be", ErrInvalidSessionIDs, i)
		}
	}
	rows, err := s.Store.Pool.Query(ctx, `select e.session_id, e.id,
			case when e.revoked_at is null then 'live' else 'dormant' end,
			case when e.revoked_at is null then e.lease_expires_at
				else e.dormant_since + make_interval(secs => $3) end
		from enrollments e
		where e.kind = 'pod' and e.session_id = any($1::text[])
			and (e.carry_principal = 'account:' || e.subject || ' launched-by ' || 'account:' || $2::text
				or (e.carry_principal = 'account:' || e.subject
					and exists (select 1 from launcher_credentials c
						where c.id = e.launcher_credential_id and c.subject = $2::text)))
			and (e.revoked_at is null
				or (e.dormant_since is not null and (`+holdsForItsSession+`)))
		order by e.session_id collate "C", e.id`, sessionIDs, *cred.Subject, s.Carry.Seconds())
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[CarriedEnrollment])
}
