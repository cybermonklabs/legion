package record

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// KeyRow is the durable projection compared with content-addressed authority.
// Automatic rows leave every approval-only member zero or nil.
type KeyRow struct {
	Name            string
	Decision        string
	Approver        string
	LifetimeSeconds *int
	Result          string
	Actor           string
	RecordID        string
	Authority       FrozenAuthority
	Revoked         bool
}

type KeyState struct {
	Mode              string
	AggregateRecordID string
	Rows              []KeyRow
}

type VerifiedKey struct {
	RecordID string
	Scoped   ScopedKey
	Event    TerminalEvent
}

// VerifiedAggregate supplies each key's own actor and authority to release and
// reuse checks. The aggregate's placeholder is never an approver for a key.
type VerifiedAggregate struct {
	Record Aggregate
	Parent KeyRequest
	Object RequestObject
	Keys   []VerifiedKey
}

func broken(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrChainBroken, fmt.Sprintf(format, args...))
}

func (c *ChainVerifier) keyedRecord(ctx context.Context, id, mode string) (KeyedBody, time.Time, error) {
	canonical, at, found, err := c.FetchRecord(ctx, id)
	if err != nil {
		return KeyedBody{}, time.Time{}, err
	}
	if !found {
		return KeyedBody{}, time.Time{}, broken("no such %s record", mode)
	}
	body, err := VerifyKeyedBodyReproducesID(canonical, id)
	if err != nil {
		return KeyedBody{}, time.Time{}, broken("%s record: %v", mode, err)
	}
	if body.Mode != mode {
		return KeyedBody{}, time.Time{}, broken("expected %s record, found %s", mode, body.Mode)
	}
	return body, at, nil
}

func (c *ChainVerifier) keyedApproval(ctx context.Context, id string) (TerminalEvent, error) {
	events, err := c.FetchDecisions(ctx, id)
	if err != nil {
		return TerminalEvent{}, err
	}
	if len(events) != 1 || events[0].Event != "approved" {
		return TerminalEvent{}, broken("record needs exactly one approved terminal event")
	}
	revoked, err := c.Revoked(ctx, id)
	if err != nil {
		return TerminalEvent{}, err
	}
	if revoked {
		return TerminalEvent{}, broken("record is revoked")
	}
	return events[0], nil
}

// VerifyAggregate admits only a complete v2 aggregate, never a scoped approval
// or a request record alone. The graph has fixed depth: aggregate -> request and
// aggregate -> scoped-key -> that same request. Mode and parent checks refuse
// cycles without recursive calls. Original JWS times are checked at the parent's
// creation, not at a child's later creation after a person's handover.
//
// Every key is checked before a lapse is answered: a key whose group cannot vouch
// for its decider now (ErrApproverNotAdmittedNow) pauses the grant only when no
// other key's chain is broken, so a permanent failure is never hidden behind it.
//
// A prefix move rewrites only legacy source rows, never v2 bindings. Regardless
// of any SQL row projection, the content-addressed source (Scoped.Authority.Source,
// Aggregate.Automatic) is authority. Release holds it to current policy through
// sourceRule.counts while the configured second prefix admits the old binding.
func (c *ChainVerifier) VerifyAggregate(ctx context.Context, recordID string) (VerifiedAggregate, error) {
	var zero VerifiedAggregate
	if c.Kind != KindAgentSecret || c.FetchRecord == nil || c.FetchDecisions == nil || c.FetchKeyState == nil || c.Revoked == nil {
		return zero, broken("aggregate verifier is missing its required readers")
	}
	body, aggregateAt, err := c.keyedRecord(ctx, recordID, "aggregate")
	if err != nil {
		return zero, err
	}
	a := *body.Aggregate
	if a.Parent == recordID {
		return zero, broken("aggregate is its own parent")
	}
	event, err := c.keyedApproval(ctx, recordID)
	if err != nil {
		return zero, err
	}
	if event.Actor != AggregateActor || event.Login != "" {
		return zero, broken("aggregate approval is not the broker's assembly event")
	}
	parentBody, parentAt, err := c.keyedRecord(ctx, a.Parent, "request")
	if err != nil {
		return zero, err
	}
	p := *parentBody.Request
	if a.Request != p.Request || a.LifetimeSeconds != p.LifetimeSeconds {
		return zero, broken("aggregate request or accepted lifetime differs from parent")
	}
	if aggregateAt.Before(parentAt) || !aggregateAt.Before(p.ExpiresAt) {
		return zero, broken("aggregate was created outside its parent's decision window")
	}
	obj, err := VerifyStoredRequestObject(p.Request, c.Audience, c.EdgeAudience, c.Skew, parentAt)
	if err != nil {
		return zero, broken("parent request object: %v", err)
	}
	if err := p.ValidateObject(obj); err != nil {
		return zero, err
	}
	// A parent may be pending while its aggregate is assembled, or carry the
	// broker's own terminal assembly event. A prior refusal never backs a grant.
	parentEvents, err := c.FetchDecisions(ctx, a.Parent)
	if err != nil {
		return zero, err
	}
	if len(parentEvents) > 1 || len(parentEvents) == 1 && (parentEvents[0].Event != "approved" || parentEvents[0].Actor != AggregateActor || parentEvents[0].Login != "") {
		return zero, broken("parent carries a conflicting terminal decision")
	}
	revoked, err := c.Revoked(ctx, a.Parent)
	if err != nil {
		return zero, err
	}
	if revoked {
		return zero, broken("parent is revoked")
	}
	state, err := c.FetchKeyState(ctx, a.Parent)
	if err != nil {
		return zero, err
	}
	if state.Mode != "per-key" || state.AggregateRecordID != recordID || len(state.Rows) != len(p.Keys) {
		return zero, broken("no exact per-key aggregate state")
	}
	rows := make(map[string]KeyRow, len(state.Rows))
	for _, row := range state.Rows {
		if _, duplicate := rows[row.Name]; duplicate {
			return zero, broken("duplicate stored key")
		}
		rows[row.Name] = row
	}
	if len(a.Keys)+len(a.Automatic) != len(p.Keys) {
		return zero, broken("aggregate coverage differs from signed request")
	}
	out := VerifiedAggregate{Record: a, Parent: p, Object: obj, Keys: make([]VerifiedKey, 0, len(a.Keys))}
	approved, automatic := 0, 0
	var lapsed error
	for _, binding := range p.Keys {
		row, found := rows[binding.Name]
		if !found || row.Decision != binding.Decision || row.Revoked {
			return zero, broken("missing, mismatched or revoked stored key %q", binding.Name)
		}
		if binding.Decision == "automatic" {
			if automatic >= len(a.Automatic) || a.Automatic[automatic].Name != binding.Name {
				return zero, broken("automatic coverage differs from parent")
			}
			companion := a.Automatic[automatic]
			automatic++
			if !companion.Authority.Equal(binding.Authority) || !sameStoredReach(row.Authority, companion.Authority) || row.Approver != "" || row.LifetimeSeconds != nil || row.Result != "" || row.Actor != "" || row.RecordID != "" {
				return zero, broken("automatic companion %q differs from frozen authority", binding.Name)
			}
			continue
		}
		if approved >= len(a.Keys) || a.Keys[approved].Name != binding.Name {
			return zero, broken("scoped coverage differs from parent")
		}
		ref := a.Keys[approved]
		approved++
		if ref.RecordID == recordID || ref.RecordID == a.Parent {
			return zero, broken("cyclic scoped reference")
		}
		child, childAt, err := c.keyedRecord(ctx, ref.RecordID, "scoped-key")
		if err != nil {
			return zero, err
		}
		k := *child.Scoped
		if k.Parent != a.Parent || k.Name != ref.Name || k.Request != p.Request || k.Approver != binding.Approver || k.LifetimeSeconds != p.LifetimeSeconds {
			return zero, broken("scoped parent, name, request, approver or lifetime mismatch")
		}
		if childAt.Before(parentAt) || !childAt.Before(p.ExpiresAt) || childAt.After(aggregateAt) {
			return zero, broken("scoped decision was created outside its parent's decision window")
		}
		if k.Authority.Source != binding.Authority.Source || !k.Authority.Target.Equal(binding.Authority.Target) || k.Authority.GitHubAppField != binding.Authority.GitHubAppField || !sameBool(k.Authority.GitHubAppReadOnly, binding.Authority.GitHubAppReadOnly) {
			return zero, broken("scoped source, type or signed target differs from parent")
		}
		if row.Approver != k.Approver || row.LifetimeSeconds == nil || *row.LifetimeSeconds != k.LifetimeSeconds || row.Result != "granted" || row.RecordID != ref.RecordID || !sameStoredReach(row.Authority, k.Authority) {
			return zero, broken("scoped decision differs from frozen key row")
		}
		decision, err := c.keyedApproval(ctx, ref.RecordID)
		if err != nil {
			return zero, err
		}
		if row.Actor != decision.Actor {
			return zero, broken("scoped actor differs from key row")
		}
		if model, judged := JudgeLogin(decision.Actor); judged {
			if decision.Login != "" {
				return zero, broken("scoped judge event carries a person login")
			}
			bound, admits := uint32(0), false
			if c.JudgeSeconds != nil {
				bound, admits = c.JudgeSeconds(k.Name)
			}
			if !admits || !JudgeAllowsLifetime(bound, k.LifetimeSeconds) {
				return zero, fmt.Errorf("%w: scoped judge %q: %w", ErrChainBroken, model, JudgeTagRefusal{Name: k.Name, Tagged: admits, Bound: bound, Lifetime: k.LifetimeSeconds})
			}
		} else {
			if decision.Actor != HumanActor(decision.Login) {
				return zero, broken("scoped human actor does not match its login")
			}
			if err := CheckDecider(KindAgentSecret, k.Approver, "", decision.Login, c.Groups); err != nil {
				var lapse ApproverNotAdmittedError
				if !errors.As(err, &lapse) || lapse.Fresh {
					return zero, fmt.Errorf("%w: scoped actor: %w", ErrChainBroken, err)
				}
				if lapsed == nil {
					lapsed = lapse
				}
			}
		}
		out.Keys = append(out.Keys, VerifiedKey{RecordID: ref.RecordID, Scoped: k, Event: decision})
	}
	if approved != len(a.Keys) || automatic != len(a.Automatic) {
		return zero, broken("foreign aggregate constituent")
	}
	if lapsed != nil {
		return out, lapsed
	}
	return out, nil
}

// sameStoredReach compares a key's stored row with the authority its record
// binds, every part but the source (VerifyAggregate says why the source is left).
func sameStoredReach(stored, bound FrozenAuthority) bool {
	stored.Source = bound.Source
	return stored.Equal(bound)
}

func sameBool(a, b *bool) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

// ValidateObject checks a verified original request against its frozen keyed
// representation. The caller verifies the signature and audience first.
func (p KeyRequest) ValidateObject(obj RequestObject) error {
	if err := (KeyedBody{Mode: "request", Request: &p}).Validate(); err != nil {
		return err
	}
	if obj.Compact != p.Request {
		return broken("keyed request differs from verified original object")
	}
	if obj.LifetimeSeconds != nil && *obj.LifetimeSeconds != p.LifetimeSeconds {
		return broken("accepted lifetime differs from signed lifetime")
	}
	return signedCoverage(p, obj)
}

func signedCoverage(p KeyRequest, obj RequestObject) error {
	if len(obj.Details) != len(p.Keys) {
		return broken("request keys do not exactly cover signed details")
	}
	names := make(map[string]AuthorizationDetail, len(obj.Details))
	for _, detail := range obj.Details {
		if detail.Type != KindAgentSecret {
			return broken("keyed record is not for agent secrets")
		}
		if _, exists := names[detail.Identifier]; exists {
			return broken("duplicate signed requested name")
		}
		names[detail.Identifier] = detail
	}
	for _, key := range p.Keys {
		detail, found := names[key.Name]
		if !found || !key.Authority.Target.Equal(detail.Target()) {
			return broken("key name or frozen target differs from signed details")
		}
	}
	return nil
}
