package requests

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// JudgeHeldPage is the most held requests one answer of GET /v1/judge/held holds. Each one's facts
// are read at the answer, Dispatch's among them, so the page bounds what one poll asks of Dispatch;
// it is the judge's own queue (judge's queueLength), past which the judge hands a request to its
// person, so a page holds as many as the judge can take at once. A poll that finds more answers the
// oldest and names the cursor of the last it answered, and the next poll answers the rest.
const JudgeHeldPage = 16

// ErrNoJudgeScope is GET /v1/judge/scopes's refusal of a name that is no key of tier judge and no
// candidate: one a person decides, an administrator's, and a name the policy does not serve.
var ErrNoJudgeScope = errors.New("the model judge decides no key of that name: it is not of tier judge")

// judgeHeldLock is the advisory lock (hashtextextended) that orders the held answer's cursor after
// every request the judge holds (lockJudgeHeld).
const judgeHeldLock = "requests.judge_held"

// lockJudgeHeld takes the held answer's lock in tx until tx ends: shared for a Create writing a
// request the judge holds (insertRequest), exclusive for a poll reading the cursor (heldRows). A
// poll so waits for every such Create in flight to commit or roll back before it reads the
// highest audit id, and a Create that begins writing after the poll took the lock writes its
// request.created row with a higher id once the poll is done. No held request is ever behind a
// cursor an answer named and missing from every answer.
func lockJudgeHeld(ctx context.Context, tx pgx.Tx, exclusive bool) error {
	statement := `select pg_advisory_xact_lock_shared(hashtextextended($1, 0))`
	if exclusive {
		statement = `select pg_advisory_xact_lock(hashtextextended($1, 0))`
	}
	if _, err := tx.Exec(ctx, statement, judgeHeldLock); err != nil {
		return fmt.Errorf("lock the judge's held requests: %w", err)
	}
	return nil
}

// GuidanceDigest is a key's guidance digest as the held answer and the scopes route carry it:
// "sha256:" and the lowercase hex of the SHA-256 of the guidance's exact UTF-8 bytes, nothing
// trimmed or normalised. It is the rule of package judge's Digest (R8), written here because this
// package imports nothing of the judge's, and the literal vectors of c-replay-gate hold the two to
// one answer (TestTheGuidanceDigestIsTheJudgesDigest, and judge's
// TestTheGuidanceDigestIsOfTheExactBytes).
func GuidanceDigest(guidance string) string {
	sum := sha256.Sum256([]byte(guidance))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// heldRow is one request the judge holds, as heldRows and heldRecord read it.
type heldRow struct {
	recordID, requestID, enrollmentID, sessionID, reason, approver string
	lifetime                                                       *int
	holdEnds                                                       time.Time
	// cursor is the id of the request's request.created audit row, which orders the held answer.
	cursor int64
}

// heldColumns reads each request the judge holds now: pending, before its deadline, with its
// judge_until ahead, with the enrollment it hangs off now and its request.created row.
const heldColumns = `select r.record_id, r.id, r.enrollment_id, coalesce(e.session_id, ''), r.reason, cr.approver,
		r.lifetime_seconds, r.judge_until, a.id
	from requests r
	join audit a on a.request_id = r.id and a.kind = 'request.created'
	join enrollments e on e.id = r.enrollment_id
	join credential_requests cr on cr.id = r.record_id
	where r.state = 'pending' and r.pending_expires_at > now() and r.judge_until > now()`

// queryHeld reads the held requests statement, heldColumns and its own conditions, answers on q.
func queryHeld(ctx context.Context, q querier, statement string, args ...any) ([]heldRow, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (heldRow, error) {
		var h heldRow
		return h, row.Scan(&h.recordID, &h.requestID, &h.enrollmentID, &h.sessionID, &h.reason, &h.approver, &h.lifetime, &h.holdEnds, &h.cursor)
	})
}

// JudgeHeld answers GET /v1/judge/held: each request the model judge holds whose request.created
// row's id is past after, oldest first and at most JudgeHeldPage of them, with the cursor the next
// poll names; or, for recordID, that one record, and ErrJudgeHoldEnded where the judge does not
// hold it. Each record's facts are read now, by the code the judge's own run reads them with
// today: its scope digest and the policy set it was computed on through RecordScope, whose
// revision is the committed head that set was published at; each name's policy facts through
// JudgePolicy and its project through JudgeProject, both under one bound on Dispatch for the
// record (JudgeDispatchOn), so a Dispatch that does not answer costs each record one
// JudgeDispatchBound; and the requester's projects through credentialProjects. A read of Dispatch
// that failed is a fact of its own (policy_error, project_error), as the judge's checks record it;
// any other read that failed fails the answer, whose poll the judge makes again with the same
// cursor. The records are read side by side. No secret value is in it.
func (m *Machine) JudgeHeld(ctx context.Context, after int64, recordID string) (wire.JudgeHeldResponse, error) {
	answer := wire.JudgeHeldResponse{Records: []wire.JudgeHeldRecord{}, TestStore: m.DevelopmentStore, NextAfter: after}
	var rows []heldRow
	var err error
	if recordID != "" {
		rows, err = queryHeld(ctx, m.Store.Pool, heldColumns+` and r.record_id = $1`, recordID)
		if err == nil && len(rows) == 0 {
			err = fmt.Errorf("record %s: %w", recordID, ErrJudgeHoldEnded)
		}
	} else {
		rows, answer.NextAfter, err = m.heldRows(ctx, after)
	}
	if err != nil {
		return wire.JudgeHeldResponse{}, err
	}
	records := make([]wire.JudgeHeldRecord, len(rows))
	failed := make([]error, len(rows))
	var wg sync.WaitGroup
	for i, row := range rows {
		wg.Go(func() { records[i], failed[i] = m.heldRecord(ctx, row) })
	}
	wg.Wait()
	if err := errors.Join(failed...); err != nil {
		return wire.JudgeHeldResponse{}, err
	}
	if err := ctx.Err(); err != nil {
		return wire.JudgeHeldResponse{}, err
	}
	answer.Records = records
	return answer, nil
}

// heldRows reads the held requests past after, under the held answer's lock (lockJudgeHeld), and
// the cursor the answer names: the highest audit id once every held request in flight has
// committed, or the cursor of the last request a full page holds.
func (m *Machine) heldRows(ctx context.Context, after int64) ([]heldRow, int64, error) {
	tx, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockJudgeHeld(ctx, tx, true); err != nil {
		return nil, 0, err
	}
	var horizon int64
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from audit`).Scan(&horizon); err != nil {
		return nil, 0, err
	}
	rows, err := queryHeld(ctx, tx, heldColumns+` and a.id > $1 order by a.id limit $2`, after, JudgeHeldPage)
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, 0, err
	}
	next := max(after, horizon)
	if len(rows) == JudgeHeldPage {
		next = rows[len(rows)-1].cursor
	}
	return rows, next, nil
}

// heldRecord is one held request with its facts, read now (JudgeHeld).
func (m *Machine) heldRecord(ctx context.Context, row heldRow) (wire.JudgeHeldRecord, error) {
	set, digest, err := m.RecordScope(ctx, row.recordID)
	if err != nil {
		return wire.JudgeHeldRecord{}, fmt.Errorf("read the scope of record %s: %w", row.recordID, err)
	}
	type heldName struct {
		name    string
		decided bool
	}
	nameRows, err := m.Store.Pool.Query(ctx, `select name, decision = $2 from request_secrets where request_id = $1 order by name`, row.requestID, policy.Approval)
	if err != nil {
		return wire.JudgeHeldRecord{}, fmt.Errorf("read the names of request %s: %w", row.requestID, err)
	}
	names, err := pgx.CollectRows(nameRows, func(r pgx.CollectableRow) (heldName, error) {
		var n heldName
		return n, r.Scan(&n.name, &n.decided)
	})
	if err != nil {
		return wire.JudgeHeldRecord{}, fmt.Errorf("read the names of request %s: %w", row.requestID, err)
	}
	// An enrollment that is no longer live names no projects here, and its policy facts say why
	// (JudgePolicy answers it as an error), so the judge's policy check hands the request over.
	var projects []string
	switch enr, err := m.enrollment(ctx, row.enrollmentID); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return wire.JudgeHeldRecord{}, fmt.Errorf("read the enrollment of request %s: %w", row.requestID, err)
	default:
		_, projects = m.credentialProjects(enr)
	}
	record := wire.JudgeHeldRecord{
		RecordID: row.recordID, RequestID: row.requestID, Reason: row.reason, Approver: row.approver,
		Requester: wire.JudgeRequester{EnrollmentID: row.enrollmentID, SessionID: row.sessionID},
		Projects:  nonNil(projects), LifetimeSeconds: row.lifetime, HoldEnds: row.holdEnds,
		Names: make([]string, 0, len(names)), Keys: make([]wire.JudgeKey, 0, len(names)), Checks: make([]wire.JudgeKeyChecks, 0, len(names)),
		ScopeDigest: digest, PolicyRevision: set.Head.Revision,
	}
	// One bound on Dispatch for the record's reads, as the judge's run has one for its checks.
	phase, cancel := JudgeDispatchOn(ctx, m.clock(), time.Time{})
	defer cancel()
	for _, n := range names {
		record.Names = append(record.Names, n.name)
		record.Keys = append(record.Keys, m.judgeKeyOf(set, n.name))
		seconds, _ := set.JudgeSeconds(n.name)
		facts := wire.JudgeKeyChecks{Name: n.name, Decided: n.decided, JudgeSeconds: int64(seconds)}
		if now, withheld, admin, err := m.JudgePolicy(phase, row.enrollmentID, n.name); err != nil {
			facts.PolicyError = err.Error()
		} else {
			facts.Outcome, facts.Withheld, facts.Admin = now.Outcome, withheld, admin
		}
		if private, err := m.JudgeProject(phase, row.enrollmentID, n.name, row.reason); err != nil {
			facts.ProjectError = err.Error()
		} else {
			facts.Private = private
		}
		record.Checks = append(record.Checks, facts)
	}
	return record, nil
}

// JudgeScope answers GET /v1/judge/scopes for name: the keys entry the held answer gives it, off
// the live policy, with for a profile the stored secret it is made from, for a name of tier judge
// or a candidate; ErrNoJudgeScope for any other name.
func (m *Machine) JudgeScope(_ context.Context, name string) (wire.JudgeKey, error) {
	set := m.Policy.Get()
	if _, judged := m.judgeKey(set, name); !judged && !judgeCandidate(set, name) {
		return wire.JudgeKey{}, fmt.Errorf("%s: %w", name, ErrNoJudgeScope)
	}
	return m.judgeKeyOf(set, name), nil
}

// judgeCandidate reports whether name is a candidate (R11): a human-tier profile whose own entry
// in the profiles file holds guidance, which a replay decides again before the name moves to tier
// judge. The policy holds no profile's own guidance until its loader reads one (INFRA-7129's t8,
// after INFRA-7994), so no name is a candidate until then, and the scopes route answers each one
// 404 as it answers any other human-tier name.
func judgeCandidate(*policy.Set, string) bool { return false }

// judgeKeyOf is name's entry of a held request's keys, off set: its tier (wire.JudgeTier for a key
// the judge decides, else its policy tier, "" for a name set does not serve), its guidance and that
// guidance's digest, the longest grant the judge may make of it, and, for a profile, the stored
// secret it is made from.
func (m *Machine) judgeKeyOf(set *policy.Set, name string) wire.JudgeKey {
	secret, served := set.Secrets[name]
	key := wire.JudgeKey{Name: name, Guidance: secret.Guidance, GuidanceDigest: GuidanceDigest(secret.Guidance)}
	switch seconds, judged := m.judgeKey(set, name); {
	case judged:
		key.Tier, key.MaxGrantSeconds = wire.JudgeTier, int64(seconds)
	case served:
		key.Tier = secret.Tier
	}
	if secret.Profile != nil && secret.Profile.Source != "" && secret.Profile.Source != name {
		key.Source = secret.Profile.Source
	}
	return key
}
