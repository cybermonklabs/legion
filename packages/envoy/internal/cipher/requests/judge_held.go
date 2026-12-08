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
// are read at the answer, Dispatch's among them, so the page bounds what one answer asks of
// Dispatch; it is the judge's own queue (judge's queueLength). A poll reads the whole set the judge
// holds page by page, each page naming the record id the next starts after.
const JudgeHeldPage = 16

// ErrNoJudgeScope is GET /v1/judge/scopes's refusal of a name that is no key of tier judge and no
// candidate: one a person decides, an administrator's, and a name the policy does not serve.
var ErrNoJudgeScope = errors.New("the model judge decides no key of that name: it is not of tier judge")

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

// heldRow is one request the judge holds, as JudgeHeld reads it and heldRecord reads its facts.
type heldRow struct {
	recordID, requestID, enrollmentID, sessionID, reason, approver string
	lifetime                                                       *int
	holdEnds                                                       time.Time
}

// heldColumns reads each request the judge holds now: pending, before its deadline, with its
// judge_until ahead, with the enrollment it hangs off now. Record ids are compared and ordered
// byte by byte (collate "C"), the order Go's strings compare in.
const heldColumns = `select r.record_id, r.id, r.enrollment_id, coalesce(e.session_id, ''), r.reason, cr.approver,
		r.lifetime_seconds, r.judge_until
	from requests r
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
		return h, row.Scan(&h.recordID, &h.requestID, &h.enrollmentID, &h.sessionID, &h.reason, &h.approver, &h.lifetime, &h.holdEnds)
	})
}

// JudgeHeld answers GET /v1/judge/held: one page of the requests the model judge holds now, those
// whose record id is past after ("" for the first page), in record id order and at most
// JudgeHeldPage of them, with the record id the next page starts after, "" once this page is the
// set's last; or, for recordID, that one record, and ErrJudgeHoldEnded where the judge does not
// hold it. A poll that reads every page reads the whole set, so a request whose Create commits
// after the poll read the page it falls in is in the next poll, and no lock orders a poll after the
// Creates in flight. Each record's facts are read now, by the code the judge's own run reads them
// with today: its scope digest and the policy set it was computed on through RecordScope, whose
// revision is the committed head that set was published at; each name's policy facts through
// JudgePolicy and its project through JudgeProject, both under one bound on Dispatch for the
// record (JudgeDispatchOn), so a Dispatch that does not answer costs each record one
// JudgeDispatchBound; and the requester's projects through credentialProjects. A read of Dispatch
// that failed is a fact of its own (policy_error, project_error), as the judge's checks record it;
// any other read that failed fails the answer, whose poll the judge makes again. The records are
// read side by side. No secret value is in it.
func (m *Machine) JudgeHeld(ctx context.Context, after, recordID string) (wire.JudgeHeldResponse, error) {
	answer := wire.JudgeHeldResponse{Records: []wire.JudgeHeldRecord{}, TestStore: m.DevelopmentStore}
	var rows []heldRow
	var err error
	if recordID != "" {
		rows, err = queryHeld(ctx, m.Store.Pool, heldColumns+` and r.record_id = $1`, recordID)
		if err == nil && len(rows) == 0 {
			err = fmt.Errorf("record %s: %w", recordID, ErrJudgeHoldEnded)
		}
	} else {
		rows, err = queryHeld(ctx, m.Store.Pool, heldColumns+` and r.record_id collate "C" > $1 order by r.record_id collate "C" limit $2`, after, JudgeHeldPage)
		if err == nil && len(rows) == JudgeHeldPage {
			answer.NextAfter = rows[len(rows)-1].recordID
		}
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

// heldRecord is one held request with its facts, read now (JudgeHeld).
func (m *Machine) heldRecord(ctx context.Context, row heldRow) (wire.JudgeHeldRecord, error) {
	set, digest, target, err := m.recordScope(ctx, row.recordID)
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
	if kind := target.Kind(); kind != "" {
		record.Target = &wire.JudgeTarget{Kind: kind, Locations: target.Locations()}
	}
	// One bound on Dispatch for the record's reads, as the judge's run has one for its checks.
	phase, cancel := JudgeDispatchOn(ctx, m.clock(), time.Time{})
	defer cancel()
	for _, n := range names {
		record.Names = append(record.Names, n.name)
		record.Keys = append(record.Keys, m.judgeKeyOf(set, n.name))
		seconds, _ := set.JudgeSeconds(n.name)
		facts := wire.JudgeKeyChecks{Name: n.name, Decided: n.decided, JudgeSeconds: int64(seconds)}
		if now, withheld, admin, err := m.judgePolicyUnder(phase, set, row.enrollmentID, n.name); err != nil {
			facts.PolicyError = err.Error()
		} else {
			facts.Outcome, facts.Withheld, facts.Admin = now.Outcome, withheld, admin
		}
		if private, err := m.judgeProjectUnder(phase, set, row.enrollmentID, n.name, row.reason); err != nil {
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
// guidance's digest, the longest grant the judge may make of it, the kind of target it declares
// (policy.Secret.TargetKind), and, for a profile, the stored secret it is made from.
func (m *Machine) judgeKeyOf(set *policy.Set, name string) wire.JudgeKey {
	secret, served := set.Secrets[name]
	key := wire.JudgeKey{Name: name, Guidance: secret.Guidance, GuidanceDigest: GuidanceDigest(secret.Guidance), TargetKind: secret.TargetKind}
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
