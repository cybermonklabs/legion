package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// grantLogFactsColumns and grantLogFactsJoins are the grant log's join of one audit row a's
// enrollment and request: every join is a left join of the row's own keys, the row's enrollment
// for the person and the session, that enrollment's launcher credential for the claimed service,
// the row's request for its state and decision, that request's secrets in name order, and that
// request's own request.created audit row for the service the broker verified when it decided.
// A row that names no enrollment and no request reads every column empty. They are the one SQL
// every reader of these facts runs: ReadGrantLog, over the rows of a period, which scans them into
// a GrantLogEvent's fields in their order, and projectFacts, over the rows AppendAudit is about to
// write, which scans them into an audit.Facts (appendGrantLogFactsDest).
const (
	grantLogFactsColumns = `coalesce(e.kind, ''), coalesce(e.session_id, ''), coalesce(e.runtime_id, ''),
		coalesce(e.operator, ''), coalesce(c.service, ''), coalesce(created.detail->>'service', ''),
		coalesce(r.state, ''), coalesce(r.allowed_approver, ''), coalesce(r.decided_by, ''),
		coalesce(r.lifetime_seconds, 0), coalesce(r.reason, ''), coalesce(r.decision_detail, ''),
		s.secrets`
	grantLogFactsJoins = `left join enrollments e on e.id = a.enrollment_id
	left join launcher_credentials c on c.id = e.launcher_credential_id
	left join requests r on r.id = a.request_id
	left join lateral (
		select jsonb_agg(jsonb_build_object('name', rs.name, 'decision', rs.decision) order by rs.name) as secrets
		from request_secrets rs where rs.request_id = a.request_id
	) s on true
	left join lateral (
		select ca.detail from audit ca where ca.request_id = a.request_id and ca.kind = 'request.created' order by ca.id limit 1
	) created on true`
)

// appendGrantLogFactsDest appends to dest where grantLogFactsColumns scan: into f, but for the
// secrets, which the join answers as one JSON array, NULL for none, into secrets.
func appendGrantLogFactsDest(dest []any, f *audit.Facts, secrets *[]byte) []any {
	return append(dest,
		&f.Session.Kind, &f.Session.SessionID, &f.Session.RuntimeID,
		&f.Person, &f.ClaimedService, &f.Service,
		&f.State, &f.Approver, &f.DecidedBy, &f.LifetimeSeconds, &f.Reason, &f.Detail,
		secrets,
	)
}

// factsKey is the enrollment and the request one audit row names, "" for one it does not.
type factsKey struct {
	enrollmentID, requestID string
}

// ErrAuditFactsSourceMissing refuses the facts of an audit row that names an enrollment or a
// request no row of which is there to read: the join would answer that row's facts empty, which
// a reader could not tell from facts that are empty, so projectFacts answers this instead and
// AppendAudit writes no row. A key the row does not name, and a value the named row leaves empty
// (no secrets, no approver, no claimed service, no request.created row yet), are no refusal.
var ErrAuditFactsSourceMissing = errors.New("store: an audit row names an enrollment or a request that has no row")

// projectFactsQuery is the grant log's join for each pair of keys $1 and $2, in their order, and
// for each whether the enrollment and the request it names, where it names one, have a row.
const projectFactsQuery = `select ` + grantLogFactsColumns + `,
		a.enrollment_id is null or e.id is not null, a.request_id is null or r.id is not null
	from (select k.enrollment_id::uuid as enrollment_id, k.request_id::uuid as request_id, k.n
		from unnest($1::text[], $2::text[]) with ordinality as k(enrollment_id, request_id, n)) a
	` + grantLogFactsJoins + `
	order by a.n`

// projectFacts is the store's one projector of an audit row's facts: the grant log's join
// (grantLogFactsColumns) of each of keys, read in one statement of tx, in tx's own snapshot, and
// answered in keys' order, unredacted. AppendAudit freezes a new row's facts from it
// (audit.FreezeFacts), at the moment the row is appended; a reader of older rows that freezes
// their facts reads them through it too, redacted of the credentials of a known shape
// (audit.Redactor.Facts). It reads tx alone: no pool, no connection of its own, and no
// transaction it begins or ends. A key whose enrollment or request has no row is refused with
// ErrAuditFactsSourceMissing, naming the key, rather than answered as empty facts.
func projectFacts(ctx context.Context, tx pgx.Tx, keys []factsKey) ([]audit.Facts, error) {
	enrollments, requests := make([]*string, len(keys)), make([]*string, len(keys))
	for i, key := range keys {
		enrollments[i], requests[i] = column(key.enrollmentID), column(key.requestID)
	}
	rows, err := tx.Query(ctx, projectFactsQuery, enrollments, requests)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	facts := make([]audit.Facts, 0, len(keys))
	for rows.Next() {
		if len(facts) == len(keys) {
			return nil, fmt.Errorf("store: the facts join answered more rows than the %d audit rows it read", len(keys))
		}
		key := keys[len(facts)]
		var f audit.Facts
		var secrets []byte
		var enrollmentHeld, requestHeld bool
		if err := rows.Scan(append(appendGrantLogFactsDest(make([]any, 0, 15), &f, &secrets), &enrollmentHeld, &requestHeld)...); err != nil {
			return nil, err
		}
		switch {
		case !enrollmentHeld:
			return nil, fmt.Errorf("%w: enrollment %s", ErrAuditFactsSourceMissing, key.enrollmentID)
		case !requestHeld:
			return nil, fmt.Errorf("%w: request %s", ErrAuditFactsSourceMissing, key.requestID)
		}
		if len(secrets) > 0 {
			if err := json.Unmarshal(secrets, &f.Secrets); err != nil {
				return nil, err
			}
		}
		facts = append(facts, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(facts) != len(keys) {
		return nil, fmt.Errorf("store: the facts join answered %d rows for %d audit rows", len(facts), len(keys))
	}
	return facts, nil
}
