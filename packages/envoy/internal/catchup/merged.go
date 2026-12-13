package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// mergedView is what a merged read of a context N admits from the other mailboxes of N's session,
// by the merged-view rule of the parent design ("Context admission and eligibility"): a copy of
// another mailbox X is in the view only when its mailbox sequence is above X's floor, N's scope
// permits it (native.ScopePermits, given its origin project's visibility), and it is direct mail of
// N's session, or its source is before the cut of N's registration in force with its topic in that
// registration's accepted set, or its Envoy-Session-Contexts stamp names N. The cut is the
// registration's sequence under the ENVOY_NOTIFICATIONS identity its registration_stream names, so
// a source compares with it only under that identity or along a recorded restore that kept the
// source (beforeCut). N's own items are always in the view. No eligibility interval and no follow
// history enters it, so a follow or an unfollow after the registration moves no copy into or out
// of it.
type mergedView struct {
	// sid is N's session, ctx N and mailbox N's own mailbox subject.
	sid, ctx, mailbox string
	// identity is the mailbox stream identity the read captured, which a floor is held to.
	identity string
	// scope is N's scope, each context record of N naming the same, since N's id hashes it.
	scope contextScope
	// cut is the sequence of N's registration in force, registrationStream the registration's
	// registration_stream, the digest of the ENVOY_NOTIFICATIONS identity the cut counts in, and
	// accepted the topics it accepted.
	cut                uint64
	registrationStream string
	accepted           []string
	// cutChain is ENVOY_NOTIFICATIONS' chain of recorded restores whose Identity is the identity
	// registrationStream names, read once for the read when a copy first needs it (readCutChain);
	// cutChainRead says it was read, and cutKnown that a recorded identity has that digest.
	cutChain     listenerwire.RecoveryChain
	cutChainRead bool
	cutKnown     bool
	// floors is each other mailbox's floor, by its context, read once for the read.
	floors map[string]uint64
	// visibilities is what the read reads of its copies' origin projects' visibility, each project
	// once for the read.
	visibilities visibilities
}

// mergedView reads the view of context cid of session sid under the captured identity: its
// registration in force (registrationInForce), whose scope, cut and accepted topics the view
// holds (viewOf).
func (s *Service) mergedView(ctx context.Context, sid, cid, identity string) (*mergedView, error) {
	registration, cut, err := s.registrationInForce(ctx, sid, cid)
	if err != nil {
		return nil, err
	}
	return viewOf(sid, cid, identity, registration, cut)
}

// viewOf is the view of context cid of session sid under identity whose registration in force is
// registration, stored at cut.
func viewOf(sid, cid, identity string, registration listenerwire.CatchupContextRecord, cut uint64) (*mergedView, error) {
	mailbox, err := native.SessionMailboxSubject(sid, cid)
	if err != nil {
		return nil, err
	}
	return &mergedView{
		sid:                sid,
		ctx:                cid,
		mailbox:            mailbox,
		identity:           identity,
		scope:              scopeOfRecord(registration),
		cut:                cut,
		registrationStream: registration.RegistrationStream,
		accepted:           registration.Topics,
		floors:             map[string]uint64{},
	}, nil
}

// admits reports whether frame, the frame built of an item of a session mailbox of v's session, is
// in v's view. An item of N's own mailbox is. An item of another mailbox X is only when it is a
// data copy above X's floor (floor) that N's scope permits by its origin project, that project's
// visibility (originVisibility) and its subject (contextScope.permits), and one of three holds: it
// is direct mail of N's session (directTo), a copy of the daemon's agent-input family addressed to
// N's session among them; its origin subject matches a topic N's registration in force accepted
// and its source is before N's cut (beforeCut), for which only such a copy whose source sequence
// is below the cut by number reads ENVOY_NOTIFICATIONS' chain of restores; or its
// Envoy-Session-Contexts stamp names N. A family copy addressed to another session is in no view,
// and a family copy never matches a topic. Every other item of X, a marker or gap of X's among
// them, is excluded.
func (s *Service) admits(ctx context.Context, v *mergedView, frame native.Frame) (bool, error) {
	owner, ok := strings.CutPrefix(frame.Subject, native.SessionMailboxPrefix+v.sid+".")
	if !ok {
		return false, fmt.Errorf("a merged read of session %s read %s, which is no mailbox of the session", v.sid, frame.Subject)
	}
	if owner == v.ctx {
		return true, nil
	}
	item := frame.Item.Copy
	if frame.Item.Type != native.ItemTypeCopy || item == nil {
		return false, nil
	}
	floor, err := s.floor(ctx, v, owner)
	if err != nil {
		return false, err
	}
	if frame.Sequence <= floor {
		return false, nil
	}
	visibility, err := s.originVisibility(ctx, &v.visibilities, item.OriginProject)
	if err != nil {
		return false, fmt.Errorf("read the visibility of project %s: %w", item.OriginProject, err)
	}
	if !v.scope.permits(item.OriginProject, item.OriginSubject, visibility) {
		return false, nil
	}
	switch input := native.ParseAgentInputSubject(item.OriginSubject); input.Class {
	case native.AgentInputInFamily:
		return input.Input.Session == v.sid, nil
	case native.AgentInputMalformed:
		return false, nil
	}
	if directTo(item.OriginSubject, v.sid) || slices.Contains(item.SessionContexts, v.ctx) {
		return true, nil
	}
	if item.SourceSeq == nil || *item.SourceSeq >= v.cut {
		return false, nil
	}
	for _, topic := range v.accepted {
		if routing.Match(topic, item.OriginSubject) {
			return s.beforeCut(ctx, v, item)
		}
	}
	return false, nil
}

// beforeCut reports whether the source of item, a copy of a topic N's registration accepted, is
// before v's cut. The cut counts in R, the ENVOY_NOTIFICATIONS identity the registration's
// registration_stream names (readCutChain), so a source sequence compares with it by number only
// under R, or under an earlier identity whose recorded restores lead to R with the source at or
// below each restore's restored_through: RecoveryChain.Map passes such a source unchanged, and a
// mapped sequence below the source's own means a restore on the way did not keep it. A copy under
// any other identity, or of a registration whose identity no recorded restore leads to, is never
// before the cut.
func (s *Service) beforeCut(ctx context.Context, v *mergedView, item *native.FrameCopy) (bool, error) {
	if err := s.readCutChain(ctx, v); err != nil {
		return false, err
	}
	if !v.cutKnown {
		return false, nil
	}
	seq := *item.SourceSeq
	mapped, connected := v.cutChain.Map(item.SourceStreamID, seq)
	return connected && mapped == seq && seq < v.cut, nil
}

// readCutChain finds R for v once for the read, from one read of ENVOY_NOTIFICATIONS' status at its
// leader: it decodes the chain of restores the stream's recovery records hold
// (listenerwire.DecodeRecoveryChain), walks it back from the identity now through each restore's
// previous identity to the one whose native.RegistrationStream digest is the registration's
// registration_stream, and keeps that chain with R as its Identity. A failed read, a stream with no
// identity or a chain the decoder refuses is an error of the read, never an admission; a walk that
// ends with no identity of that digest leaves cutKnown false.
func (s *Service) readCutChain(ctx context.Context, v *mergedView) error {
	if v.cutChainRead {
		return nil
	}
	status, err := s.store.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return fmt.Errorf("read the stream information of %s: %w", bus.Stream, err)
	}
	if status.ID == "" {
		return fmt.Errorf("%s names no stream identity under its metadata key %s", bus.Stream, bus.StreamIDMetadataKey)
	}
	chain, err := listenerwire.DecodeRecoveryChain(bus.Stream, status.ID, status.Metadata)
	if err != nil {
		return fmt.Errorf("read the recovery records of %s: %w", bus.Stream, err)
	}
	// Each recorded restore is one metadata entry, so a walk of more steps than entries repeats a
	// restore: the bound ends a walk round a cycle of records. A restore from a snapshot that held
	// no identity names no previous identity, and the walk ends there too.
	for identity, step := chain.Identity, 0; step <= len(status.Metadata); step++ {
		if digest, err := native.RegistrationStream(identity); err == nil && digest == v.registrationStream {
			chain.Identity = identity
			v.cutChain, v.cutKnown = chain, true
			break
		}
		link, ok := chain.LinkTo(identity)
		if !ok {
			break
		}
		identity = link.From
	}
	v.cutChainRead = true
	return nil
}

// floor is the floor of the mailbox of context owner of v's session: the owner's mailbox_seq when
// its position names v's identity, and 0 when its position names another identity or there is
// none, since a sequence under another identity says nothing of this stream. It is read from the
// owner's position key once for the read.
func (s *Service) floor(ctx context.Context, v *mergedView, owner string) (uint64, error) {
	if floor, ok := v.floors[owner]; ok {
		return floor, nil
	}
	position, held, err := s.position(ctx, v.sid, owner)
	if err != nil {
		return 0, fmt.Errorf("read the position of context %s: %w", owner, err)
	}
	floor := uint64(0)
	if held && position.MailboxStreamID == v.identity {
		floor = position.MailboxSeq
	}
	v.floors[owner] = floor
	return floor, nil
}

// directTo reports whether subject is a direct message of session sid: its agent subject under a
// project or under none (contracts.AgentSubject), or in the old form, which names no project
// (contracts.LegacyAgentSubject). A session id holds no dot, so the token after the project is the
// whole of the session.
func directTo(subject, sid string) bool {
	rest, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if !ok {
		return false
	}
	if rest == sid {
		return true
	}
	_, session, ok := strings.Cut(rest, ".")
	return ok && session == sid
}

// registrationInForce is the registration in force of context cid of session sid and its sequence
// in ENVOY_NOTIFICATIONS, which is its cut, read from the context's state by the rule in force
// (recordInForce, registrationOf).
func (s *Service) registrationInForce(ctx context.Context, sid, cid string) (listenerwire.CatchupContextRecord, uint64, error) {
	subject, err := native.ContextSubject(sid, cid)
	if err != nil {
		return listenerwire.CatchupContextRecord{}, 0, err
	}
	state, err := s.recordInForce(ctx, subject, sid, cid)
	if err != nil {
		return listenerwire.CatchupContextRecord{}, 0, err
	}
	return s.registrationOf(ctx, subject, sid, cid, state)
}

// registrationOf is the registration in force of context cid of session sid, whose record subject
// is subject and whose state is state, and its sequence in ENVOY_NOTIFICATIONS, which is its cut:
// the record in force when that is a registration, and the registration it names, read at the
// stream's leader, when it is a follow or an unfollow. A context whose subject holds no record in
// force is refused unknown, and one whose record in force is a retirement retired, naming that
// record's sequence.
func (s *Service) registrationOf(ctx context.Context, subject, sid, cid string, state contextState) (listenerwire.CatchupContextRecord, uint64, error) {
	if err := state.refusal(); err != nil {
		return listenerwire.CatchupContextRecord{}, 0, err
	}
	if state.record.Kind == listenerwire.CatchupContextRegistration {
		return state.record, state.seq, nil
	}
	named := state.registrationSeq()
	msg, err := s.store.NextBySubject(ctx, bus.Stream, subject, named)
	if err != nil && !errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.CatchupContextRecord{}, 0, fmt.Errorf("read the registration %d of %s: %w", named, subject, err)
	}
	if err != nil || msg.Sequence != named {
		return listenerwire.CatchupContextRecord{}, 0, fmt.Errorf("the record %d of %s names the registration %d, which the subject does not hold", state.seq, subject, named)
	}
	registration, err := contextRecordOf(msg, sid, cid)
	if err != nil {
		return listenerwire.CatchupContextRecord{}, 0, err
	}
	if registration.Kind != listenerwire.CatchupContextRegistration {
		return listenerwire.CatchupContextRecord{}, 0, fmt.Errorf("the record %d of %s names the record %d as its registration, which is a %s", state.seq, subject, named, registration.Kind)
	}
	return registration, named, nil
}
