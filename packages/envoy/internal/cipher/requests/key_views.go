package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

// personKeyFacts narrows the projected facts before verifying or disclosing a
// record. The subsequent native read verifies these approvers against the
// immutable parent. A projection is a privacy filter, never grant authority.
func (m *Machine) personKeyFacts(ctx context.Context, login string, facts rowFacts, revoke, namedExemption, hideIfNoKey bool) (rowFacts, []SecretProject, error) {
	rows, err := m.Store.Pool.Query(ctx, `select name,coalesce(key_approver,''),coalesce(key_result,''),coalesce(key_controller,''),coalesce(key_notify,'') from request_secrets where request_id=$1 order by name collate "C"`, facts.requestID)
	if err != nil {
		return facts, nil, err
	}
	var keys []KeyDecisionState
	for rows.Next() {
		var k KeyDecisionState
		if err := rows.Scan(&k.Name, &k.Approver, &k.Result, &k.Controller, &k.Notify); err != nil {
			rows.Close()
			return facts, nil, err
		}
		if revoke && k.Result != "granted" {
			continue
		}
		if revoke {
			if admitted, _ := mayRevoke(login, &k.Approver, nil, m.Groups, true); !admitted {
				continue
			}
		} else if !record.MayDecide(record.KindAgentSecret, k.Approver, "", login, m.Groups) {
			continue
		}
		keys = append(keys, k)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return facts, nil, err
	}
	if len(keys) == 0 {
		if hideIfNoKey {
			return facts, nil, pgx.ErrNoRows
		}
		// Preserve existence hiding even for a person no scoped arm admits.
		_, err = m.hideUnseenRow(ctx, login, facts)
		facts.names, facts.keys = nil, nil
		return facts, nil, err
	}
	facts.names, facts.keys = nil, nil
	var projects []SecretProject
	var unanswered error
	for _, k := range keys {
		one := facts
		one.names = []string{k.Name}
		var seen []SecretProject
		if !namedExemption || record.CanonicalLogin(k.Approver) != record.CanonicalLogin(login) {
			seen, err = m.hideUnseenRow(ctx, login, one)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				unanswered = err
				continue
			}
		}
		facts.names = append(facts.names, k.Name)
		facts.keys = append(facts.keys, k)
		projects = append(projects, seen...)
	}
	if len(facts.names) == 0 {
		if unanswered != nil {
			return facts, nil, unanswered
		}
		return facts, nil, pgx.ErrNoRows
	}
	return facts, projects, nil
}

func keyView(s KeyRequestState, k KeyDecisionState, set *policy.Set) wire.KeyDecisionResp {
	v := wire.KeyDecisionResp{Name: k.Name, Approver: k.Approver, Controller: k.Controller, Result: k.Result, Actor: k.Actor, RecordID: k.RecordID,
		LifetimeSeconds: k.LifetimeSeconds, Purpose: k.Purpose, Model: k.Model, Verdict: k.Verdict, Reason: k.Reason, Error: k.Error,
		DecidedAt: k.DecidedAt, HandedOverAt: k.HandedOverAt, HandoverReason: k.HandoverReason, RevokedAt: k.RevokedAt, RevokedBy: k.RevokedBy}
	if s.PersonControls(k.Name) {
		v.Controller, v.Actionable = "person", true
		v.ScopeDigest = keyScopeDigest(set, s, k.Name)
	}
	return v
}

// scopeKeyDiagnostics distinguishes a key's model output from request-wide
// checks, admission failures and combined handover text. The append-only audit
// binds diagnostic provenance to the same durable attempt as the projected key.
// Older evidence without provenance is request-scoped, never implicitly local.
// Complete requester/operator views retain the original text without this read.
func (m *Machine) scopeKeyDiagnostics(ctx context.Context, s KeyRequestState, keys []wire.KeyDecisionResp) error {
	if len(keys) == len(s.Keys) {
		return nil
	}
	hasDiagnostic := false
	for i := range keys {
		keys[i].HandoverReason = ""
		hasDiagnostic = hasDiagnostic || keys[i].Reason != "" || keys[i].Error != ""
	}
	if !hasDiagnostic {
		return nil
	}
	rows, err := m.Store.Pool.Query(ctx, `select coalesce(detail->>'key',''),coalesce(detail->>'attempt_id',''),coalesce(detail->>'reason_scope',''),coalesce(detail->>'error_scope','') from audit where request_id=$1 and kind=$2`, s.RequestID, judgedKind)
	if err != nil {
		return err
	}
	defer rows.Close()
	type provenance struct {
		attemptID, reasonScope, errorScope string
	}
	// Only the admitted keys' provenance is kept: a row of a hidden key is read and dropped.
	admitted := make(map[string]int, len(keys))
	for i := range keys {
		admitted[keys[i].Name] = i
	}
	scopes := make([]provenance, len(keys))
	for rows.Next() {
		var name string
		var scope provenance
		if err := rows.Scan(&name, &scope.attemptID, &scope.reasonScope, &scope.errorScope); err != nil {
			return err
		}
		if i, ok := admitted[name]; ok {
			scopes[i] = scope
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range keys {
		scope := scopes[i]
		key := s.Keys[keyIndex(s, keys[i].Name)]
		matched := scope.attemptID != "" && scope.attemptID == key.AttemptID
		if !matched || scope.reasonScope != "key" {
			keys[i].Reason = ""
		}
		if !matched || scope.errorScope != "key" {
			keys[i].Error = ""
		}
	}
	return nil
}

// CommonKeyActor is the one actor every key of keys that names an actor names, "" when none names
// one, and record.AggregateActor when two name different actors: who decided a per-key request's
// keys, as its grant list and its approval page say it.
func CommonKeyActor(keys []wire.KeyDecisionResp) string {
	actor := ""
	for _, k := range keys {
		if k.Actor == "" {
			continue
		}
		if actor != "" && actor != k.Actor {
			return record.AggregateActor
		}
		actor = k.Actor
	}
	return actor
}

// readKeyRecord keeps the stable page id and the parent's terminal facts, while
// returning only the names the privacy read admitted. Per-key actor facts never
// stand in for the parent's state or authorize a companion.
func (m *Machine) readKeyRecord(ctx context.Context, detail RecordDetail, facts rowFacts, secrets []SecretProject) (RecordDetail, error) {
	s, err := m.ReadKeyRequest(ctx, detail.RecordID)
	if err != nil {
		return RecordDetail{}, err
	}
	set := m.Policy.Get()
	detail.DecisionMode, detail.Identifiers = "per-key", nil
	detail.Enrollment = &s.Parent.Enrollment
	detail.LifetimeSeconds = new(s.Parent.LifetimeSeconds)
	detail.RulesVersion, detail.ExpiresAt = s.Parent.RulesVersion, s.ExpiresAt
	detail.ScopeDigest = ScopeDigest(set, s.RecordID, facts.names, detail.LifetimeSeconds)
	obj, err := record.VerifyStoredRequestObject(s.Parent.Request, m.Audience, m.EdgeAudience, m.Skew, detail.RequestedAt)
	if err != nil {
		return RecordDetail{}, err
	}
	detail.Reason = obj.Reason
	var shown []record.AuthorizationDetail
	for _, k := range s.Keys {
		if !slices.Contains(facts.names, k.Name) {
			continue
		}
		detail.Identifiers = append(detail.Identifiers, k.Name)
		detail.Keys = append(detail.Keys, keyView(s, k, set))
		for _, d := range obj.Details {
			if d.Identifier == k.Name {
				shown = append(shown, d)
			}
		}
	}
	if err := m.scopeKeyDiagnostics(ctx, s, detail.Keys); err != nil {
		return RecordDetail{}, err
	}
	detail.Profiles, detail.SecretProjects = recordProfiles(set, shown), secrets
	// A hold is on unresolved keys, not the aggregate placeholder. A completed
	// key or a key already handed over does not become held again on this page.
	detail.JudgeDeciding = slices.ContainsFunc(detail.Keys, func(k wire.KeyDecisionResp) bool { return k.Result == "pending" && k.Controller == "judge" }) && s.State == "pending" && !s.Expired
	detail, err = m.readRecordDecision(ctx, detail, true)
	redactKeyParent(&detail, len(detail.Keys) != len(s.Keys))
	return detail, err
}

// scopedPendingSummary applies responsibility per shared key. All project reads
// use the caller's admitted key alone; a private companion cannot hide a public
// key or disclose its own name through that key's card. A request whose record
// does not verify for this broker (ErrGrantChainInvalid) is left out and logged
// as PendingForApprover leaves out a whole-request record that does not verify
// (leaveOut); any other failed read of its key rows (ReadKeyRequest) is the
// list's error, never a list without the request. A key whose own read of
// Dispatch fails is left off, failing closed for that key alone: beside a key
// that is listed, the request is listed without it and the key is logged as
// the list logs a row it leaves out (logRowUnanswered), and a request with no
// key listed answers the first such failure, which the list answers as it
// answers a whole-request row's. A shared
// key another person is responsible for whose read the list's clock for such
// rows left unread (listedInStead, listFallbackBound) is left off unlogged, as
// a whole-request row in the same place is, and a request left with no key for
// that reason answers errFallbackCut, which the list counts with those rows
// (logFallbackCut) and goes on. On a list that asks for states, an expired
// request lists only the keys no dismissal took off the lists (Dismiss).
func (m *Machine) scopedPendingSummary(ctx, fallback context.Context, p *PendingSummary, login string, projects []string, byState bool) (bool, error) {
	s, err := m.ReadKeyRequest(ctx, p.RecordID)
	if errors.Is(err, ErrGrantChainInvalid) {
		if !byState || p.State != "expired" {
			m.leaveOut(p.RecordID, p.Kind, p.ExpiresAt, err)
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if s.State != "pending" && !(p.State == "expired" && (s.State == "expired" || s.State == "cancelled")) {
		return false, nil
	}
	p.Identifiers, p.Keys = nil, nil
	set := m.Policy.Get()
	type unread struct {
		name string
		err  error
	}
	var unanswered []unread
	cut := false
	for _, k := range s.Keys {
		if k.Result != "pending" || byState && p.State == "expired" && k.Dismissed || !record.MayDecide(record.KindAgentSecret, k.Approver, "", login, m.Groups) || p.State != "expired" && !s.PersonControls(k.Name) {
			continue
		}
		one := *p
		one.Identifiers = []string{k.Name}
		var listed, instead bool
		if k.Notify != "" && k.Notify != record.CanonicalLogin(login) {
			instead = true
			listed, err = m.listedInStead(fallback, one, login, k.Notify, projects, p.Reason)
		} else {
			listed, err = m.maySeeRecord(ctx, login, one.Identifiers, projects, p.Reason)
		}
		if err != nil {
			if instead && fallback.Err() != nil {
				cut = true
			} else {
				unanswered = append(unanswered, unread{k.Name, err})
			}
			continue
		}
		if listed {
			p.Identifiers = append(p.Identifiers, k.Name)
			p.Keys = append(p.Keys, keyView(s, k, set))
		}
	}
	if err := m.scopeKeyDiagnostics(ctx, s, p.Keys); err != nil {
		return false, err
	}
	if len(p.Keys) == 0 && len(unanswered) > 0 {
		return false, unanswered[0].err
	}
	// A list whose caller went away is read by nobody, so it logs nothing (PendingForApprover).
	if len(p.Keys) > 0 && !errors.Is(ctx.Err(), context.Canceled) {
		for _, key := range unanswered {
			m.logRowUnanswered("pending "+p.RecordID+" "+key.name, key.err, "list", "pending", "record", p.RecordID, "key", key.name)
		}
	}
	if len(p.Keys) == 0 && cut {
		return false, fmt.Errorf("%w: %w", errFallbackCut, fallback.Err())
	}
	return len(p.Keys) > 0, nil
}

// errFallbackCut is scopedPendingSummary's answer for a per-key request whose every key the
// reader may decide is a shared key another person is responsible for that the list's clock for
// such rows left unread: PendingForApprover leaves the request off and counts it with the
// whole-request rows that clock cut (logFallbackCut), and the list goes on.
var errFallbackCut = errors.New("the list's time for the rows another person is responsible for ran out")

func redactKeyParent(detail *RecordDetail, partial bool) {
	if !partial || detail.Decided == nil || detail.DecisionMode != "per-key" {
		return
	}
	d := detail.Decided
	// Parent text describes a request-wide outcome. A name prefix cannot prove
	// that the rest of that text contains only the viewer's admitted facts.
	// Local model reasons remain available on the individual key projections.
	d.Detail = ""
	if d.Actor == record.AggregateActor || d.Actor == PolicyDeniedActor || d.Event == "expired" || d.Event == "cancelled" {
		return
	}
	admitted := slices.ContainsFunc(detail.Keys, func(k wire.KeyDecisionResp) bool {
		return k.Actor == d.Actor && (d.Event != "denied" || k.Result == "denied")
	})
	if !admitted {
		d.Actor, d.Login = "", ""
	}
}

// scopedGrantSummary narrows g, a per-key grant of GrantsForApprover's list, to the keys login
// may see and revoke. Shared keys appear only for the session's current operator; revocation by
// id still admits anyone who may see them. A grant whose request's record does not verify for
// this broker (ErrGrantChainInvalid) is left out and logged (leaveOutGrant), so it does not take
// down the list of every person it is listed to; any other failed read is the list's error.
func (m *Machine) scopedGrantSummary(ctx context.Context, g *ApproverGrant, login string, notOwn bool) (bool, error) {
	g.RevokeWhole = !notOwn
	facts, err := m.readRowFacts(ctx, grantKey, g.GrantID)
	if err != nil {
		return false, err
	}
	if notOwn {
		facts, _, err = m.personKeyFacts(ctx, login, facts, true, true, true)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return false, err
		}
	}
	if g.RecordID == nil || len(facts.names) == 0 {
		return false, nil
	}
	s, err := m.ReadKeyRequest(ctx, *g.RecordID)
	if errors.Is(err, ErrGrantChainInvalid) {
		m.leaveOutGrant(g.GrantID, *g.RecordID, g.ExpiresAt, err)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	g.Names, g.Keys, g.RevokeNames = nil, nil, nil
	set := m.Policy.Get()
	for _, k := range s.Keys {
		if !slices.Contains(facts.names, k.Name) || notOwn && k.Approver == record.AnyoneApprover {
			continue
		}
		g.Names = append(g.Names, k.Name)
		g.Keys = append(g.Keys, keyView(s, k, set))
		if notOwn && k.Result == "granted" && k.RevokedAt == nil {
			if allowed, _ := mayRevoke(login, &k.Approver, nil, m.Groups, true); allowed {
				g.RevokeNames = append(g.RevokeNames, k.Name)
			}
		}
	}
	if err := m.scopeKeyDiagnostics(ctx, s, g.Keys); err != nil {
		return false, err
	}
	g.DecidedBy = CommonKeyActor(g.Keys)
	return len(g.Names) > 0, nil
}

// readKeyedApproversTx verifies the immutable v2 parent's per-key approvers
// against request_secrets without checking m.Audience, so an expired record
// signed for another broker address remains dismissible by its owner.
func (m *Machine) readKeyedApproversTx(ctx context.Context, tx pgx.Tx, recordID string) ([]KeyDecisionState, error) {
	var requestID, canonical, mode string
	if err := tx.QueryRow(ctx, `select r.id, cr.body, r.decision_mode from requests r join credential_requests cr on cr.id=r.record_id where r.record_id=$1`, recordID).
		Scan(&requestID, &canonical, &mode); err != nil {
		return nil, err
	}
	if mode != "per-key" {
		return nil, record.ErrNotApprover
	}
	body, err := record.VerifyKeyedBodyReproducesID(canonical, recordID)
	if err != nil || body.Request == nil {
		return nil, ErrGrantChainInvalid
	}
	rows, err := tx.Query(ctx, `select name, decision, coalesce(key_approver,''), coalesce(key_result,'') from request_secrets where request_id=$1 order by name collate "C"`, requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeyDecisionState
	for rows.Next() {
		var k KeyDecisionState
		if err := rows.Scan(&k.Name, &k.Decision, &k.Approver, &k.Result); err != nil {
			return nil, err
		}
		i := len(out)
		if i >= len(body.Request.Keys) {
			return nil, ErrGrantChainInvalid
		}
		bound := body.Request.Keys[i]
		if k.Name != bound.Name || k.Decision != bound.Decision || k.Approver != bound.Approver {
			return nil, ErrGrantChainInvalid
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != len(body.Request.Keys) {
		return nil, ErrGrantChainInvalid
	}
	return out, nil
}
