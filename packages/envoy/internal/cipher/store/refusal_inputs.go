package store

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// DecisionReader is the request pool or the deciding transaction. All reads of
// mutable SQL inputs use that same reader, never another connection behind a tx.
type DecisionReader interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// EnrollmentDecision is the enrollment and withheld-name input to a credential
// decision. Live is read at the decision point, not treated as an immutable fact.
// Issuer is enrollments.issuer, the URL of the issuer whose token proved a pod's
// subject, which a pod's project mapping reads.
type EnrollmentDecision struct {
	ID, Kind, Thumbprint, RuntimeID, Slot, SessionID, Claim string
	Operator, Service, Subject, Issuer, Host                *string
	Projects, Withheld                                      []string
	Live                                                    bool
}

// ReadEnrollmentDecision reads the same identity fields as the live-enrollment
// path, together with its withheld names. It does not take an enrollment lock:
// Create already takes that lock in its name-before-enrollment order, whereas a
// final release must leave a claim's pod available for hand-over.
func ReadEnrollmentDecision(ctx context.Context, q DecisionReader, id string) (EnrollmentDecision, error) {
	var e EnrollmentDecision
	err := q.QueryRow(ctx, `select e.id, e.kind, e.operator, c.service, c.host, e.subject, e.issuer, e.thumbprint,
		e.runtime_id, e.slot, coalesce(e.session_id, ''), coalesce(e.projects, '{}'), coalesce(e.claim, ''),
		e.revoked_at is null and enrollment_lease_live(e.lease_expires_at),
		coalesce((select array_agg(w.name order by w.name) from withheld_secrets w where w.enrollment_id=e.id), '{}')
		from enrollments e left join launcher_credentials c on c.id=e.launcher_credential_id where e.id=$1`, id).
		Scan(&e.ID, &e.Kind, &e.Operator, &e.Service, &e.Host, &e.Subject, &e.Issuer, &e.Thumbprint,
			&e.RuntimeID, &e.Slot, &e.SessionID, &e.Projects, &e.Claim, &e.Live, &e.Withheld)
	return e, err
}

// SameInputs compares identity and policy inputs, not the time-sensitive Live
// predicate, which each final decision checks again from its fresh read.
func (e EnrollmentDecision) SameInputs(other EnrollmentDecision) bool {
	return e.ID == other.ID && e.Kind == other.Kind && e.Thumbprint == other.Thumbprint &&
		e.RuntimeID == other.RuntimeID && e.Slot == other.Slot && e.SessionID == other.SessionID && e.Claim == other.Claim &&
		sameDecisionPointer(e.Operator, other.Operator) && sameDecisionPointer(e.Service, other.Service) &&
		sameDecisionPointer(e.Subject, other.Subject) && sameDecisionPointer(e.Issuer, other.Issuer) &&
		sameDecisionPointer(e.Host, other.Host) &&
		slices.Equal(e.Projects, other.Projects) && slices.Equal(e.Withheld, other.Withheld)
}

func sameDecisionPointer[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

// RequestedDecision is one non-denied, frozen request-secret row. Kind remains
// its stored JSON for the request package's existing kindReachOf decoder.
type RequestedDecision struct {
	Name, Source, Decision, ProfileDigest string
	Kind                                  []byte
	TargetAccount                         string
	TargetRepositories                    []string
	GitHubAppField                        bool
	GitHubAppReadOnly                     *bool
}

// ReleaseDecision is every mutable SQL input selected for a release, including
// its actual chain bytes and terminal decisions. External policy, group and
// Dispatch observations keep their existing readers and freshness contracts.
type ReleaseDecision struct {
	Enrollment                       EnrollmentDecision
	AskedEnrollment                  EnrollmentDecision
	RecordKind                       string
	RequestID, Reason, PolicyVersion string
	State, DecidedBy                 string
	Expires                          *time.Time
	Lifetime                         *int
	Live                             bool
	Granted                          []RequestedDecision
	RecordID                         *string
	RecordBody                       string
	RecordCreated                    time.Time
	RecordFound                      bool
	Decisions                        []record.TerminalEvent
}

func ReadReleaseDecision(ctx context.Context, q DecisionReader, grantID string) (ReleaseDecision, error) {
	var in ReleaseDecision
	var enrollmentID string
	err := q.QueryRow(ctx, `select g.enrollment_id, g.expires_at,
		g.revoked_at is null and (g.expires_at is null or g.expires_at > clock_timestamp()),
		r.id, r.reason, r.rules_version, r.state, coalesce(r.decided_by, ''), r.lifetime_seconds, r.record_id,
		coalesce(cr.kind, ''), coalesce(asked.kind, ''), asked.operator, asked.subject, asked.issuer, coalesce(asked.projects, '{}'),
		case when cr.kind=$2 then cr.body else '' end,
		coalesce(case when cr.kind=$2 then cr.created_at end, '0001-01-01 00:00:00+00'::timestamptz),
		coalesce(cr.kind=$2, false)
		from grants g join requests r on r.id=g.request_id
		left join credential_requests cr on cr.id=r.record_id
		left join enrollments asked on asked.id=cr.enrollment_id where g.id=$1`, grantID, record.KindAgentSecret).
		Scan(&enrollmentID, &in.Expires, &in.Live, &in.RequestID, &in.Reason, &in.PolicyVersion,
			&in.State, &in.DecidedBy, &in.Lifetime, &in.RecordID, &in.RecordKind,
			&in.AskedEnrollment.Kind, &in.AskedEnrollment.Operator, &in.AskedEnrollment.Subject, &in.AskedEnrollment.Issuer, &in.AskedEnrollment.Projects,
			&in.RecordBody, &in.RecordCreated, &in.RecordFound)
	if err != nil {
		return in, err
	}
	if !in.RecordFound {
		in.RecordCreated = time.Time{}
	}
	if in.Enrollment, err = ReadEnrollmentDecision(ctx, q, enrollmentID); err != nil {
		return in, err
	}
	rows, err := q.Query(ctx, `select name, source, decision, airlock_digest, airlock_kind,
		coalesce(target_account, ''), target_repositories, github_app_field, github_app_read_only
		from request_secrets where request_id=$1 and decision <> 'deny' order by name`, in.RequestID)
	if err != nil {
		return in, err
	}
	in.Granted, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (RequestedDecision, error) {
		var g RequestedDecision
		err := row.Scan(&g.Name, &g.Source, &g.Decision, &g.ProfileDigest, &g.Kind,
			&g.TargetAccount, &g.TargetRepositories, &g.GitHubAppField, &g.GitHubAppReadOnly)
		return g, err
	})
	if err != nil || in.RecordID == nil || !in.RecordFound {
		return in, err
	}
	rows, err = q.Query(ctx, `select event, coalesce(login, '') as login, actor from credential_request_events
		where record_id=$1 and event in ('approved','denied','expired','cancelled') order by id`, *in.RecordID)
	if err != nil {
		return in, err
	}
	in.Decisions, err = pgx.CollectRows(rows, pgx.RowToStructByName[record.TerminalEvent])
	return in, err
}

// LockReleaseDecision takes only the grant lock, in a statement before the fresh
// reads. This preserves the release's grant-share -> fresh liveness/owner-read
// order and does not take an enrollment lock that would obstruct pod hand-over.
// An ending takes UPDATE immediately, rather than upgrading competing SHARE locks.
func LockReleaseDecision(ctx context.Context, tx pgx.Tx, grantID string, ending bool) error {
	statement := `select 1 from grants where id=$1 for share`
	if ending {
		statement = `select 1 from grants where id=$1 for update`
	}
	_, err := tx.Exec(ctx, statement, grantID)
	return err
}

// SameInputs excludes the freshly checked grant/enrollment liveness predicates.
// A changed SQL observation cannot be used to commit the earlier decision.
func (in ReleaseDecision) SameInputs(other ReleaseDecision) bool {
	return in.Enrollment.SameInputs(other.Enrollment) && in.RequestID == other.RequestID && in.Reason == other.Reason &&
		in.PolicyVersion == other.PolicyVersion && in.State == other.State && in.DecidedBy == other.DecidedBy &&
		sameDecisionPointer(in.Expires, other.Expires) && sameDecisionPointer(in.Lifetime, other.Lifetime) &&
		sameDecisionPointer(in.RecordID, other.RecordID) && in.RecordKind == other.RecordKind &&
		in.AskedEnrollment.SameInputs(other.AskedEnrollment) && in.RecordBody == other.RecordBody &&
		in.RecordCreated.Equal(other.RecordCreated) && in.RecordFound == other.RecordFound &&
		slices.Equal(in.Decisions, other.Decisions) && slices.EqualFunc(in.Granted, other.Granted, func(a, b RequestedDecision) bool {
		return a.Name == b.Name && a.Source == b.Source && a.Decision == b.Decision && a.ProfileDigest == b.ProfileDigest &&
			bytes.Equal(a.Kind, b.Kind) && a.TargetAccount == b.TargetAccount && slices.Equal(a.TargetRepositories, b.TargetRepositories) &&
			a.GitHubAppField == b.GitHubAppField && sameDecisionPointer(a.GitHubAppReadOnly, b.GitHubAppReadOnly)
	})
}

// LockPendingRequestDecision revalidates a pending overlap after taking its row
// lock, after the caller's sorted-name and enrollment locks. Rows are visited in
// the existing (created_at, id) order, including the kept request, so a cancellation
// or approval that won the lock is never answered as still pending.
func LockPendingRequestDecision(ctx context.Context, tx pgx.Tx, requestID, enrollmentID string) (bool, error) {
	var pending bool
	err := tx.QueryRow(ctx, `select enrollment_id=$2 and state='pending'
		and (pending_expires_at is null or pending_expires_at > clock_timestamp())
		from requests where id=$1 for update`, requestID, enrollmentID).Scan(&pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return pending, err
}
