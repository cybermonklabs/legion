package catchup

import (
	"context"
	"fmt"
	"math"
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
// another mailbox X is in the view only when its mailbox sequence is above X's floor, which X has
// only when the session's context enumeration holds X (siblingFloor), N's scope permits it
// (native.ScopePermits, given its origin project's visibility), and it is direct mail of N's
// session, or its source is before the cut of N's registration in force with its topic in that
// registration's accepted set, or its Envoy-Session-Contexts stamp names N. The cut is the
// registration's resolved pair, its sequence under the ENVOY_NOTIFICATIONS identity its stream
// names, so a source compares with it only under that identity or along a recorded restore that
// kept the source (beforeCut). N's own items are always in the view. No eligibility interval and no
// follow history enters it, so a follow or an unfollow after the registration moves no copy into or
// out of it.
type mergedView struct {
	// sid is N's session, ctx N and mailbox N's own mailbox subject.
	sid, ctx, mailbox string
	// identity is the mailbox stream identity the read captured, which a floor is held to.
	identity string
	// conn is the connection the view reads the stores on: the session's context enumeration,
	// floors, the chain of restores and the visibility of origin projects.
	conn *bus.Client
	// scope is N's scope, which N's authority parts hold, since N's id hashes it.
	scope contextScope
	// cut is the sequence of the resolved pair of N's registration in force, registrationStream the
	// pair's stream, the digest of the ENVOY_NOTIFICATIONS identity the cut counts in, and accepted
	// the topics of its accepted set, read from their texts.
	cut                uint64
	registrationStream string
	accepted           []string
	// cutChain is ENVOY_NOTIFICATIONS' chain of recorded restores whose Identity is the identity
	// registrationStream names, read once for the read when a copy first needs it (readCutChain);
	// cutChainRead says it was read, and cutKnown that a recorded identity has that digest.
	cutChain     listenerwire.RecoveryChain
	cutChainRead bool
	cutKnown     bool
	// contexts is each context the enumeration of N's session holds, read once for the read when
	// a copy of another mailbox first needs a floor, and nil until then; floors is the floor of each
	// of them that a copy needed, read once for the read.
	contexts map[string]bool
	floors   map[string]uint64
	// visibilities is what the read reads of its copies' origin projects' visibility, each project
	// once for the read.
	visibilities visibilities
}

// mergedView reads the view of context cid of session sid under the captured identity: its
// registration in force (inForce) on the replica's pinned connection, whose scope, resolved pair
// and accepted topics the view holds (viewOf).
func (s *Service) mergedView(ctx context.Context, sid, cid, identity string) (*mergedView, error) {
	conn, err := s.pinned()
	if err != nil {
		return nil, err
	}
	c, err := s.inForce(ctx, conn, sid, cid)
	if err != nil {
		return nil, err
	}
	reg, err := s.registrationOf(ctx, conn, c.head, c.class.Pair)
	if err != nil {
		return nil, err
	}
	return viewOf(sid, cid, identity, reg, s.store)
}

// viewOf is the view of context cid of session sid under identity whose registration in force is
// reg, read on conn.
func viewOf(sid, cid, identity string, reg registration, conn *bus.Client) (*mergedView, error) {
	mailbox, err := native.SessionMailboxSubject(sid, cid)
	if err != nil {
		return nil, err
	}
	return &mergedView{
		sid:                sid,
		ctx:                cid,
		mailbox:            mailbox,
		identity:           identity,
		conn:               conn,
		scope:              reg.scope,
		cut:                reg.pair.Seq,
		registrationStream: reg.pair.Stream,
		accepted:           reg.topics,
		floors:             map[string]uint64{},
	}, nil
}

// admits reports whether frame, the frame built of an item of a session mailbox of v's session, is
// in v's view. An item of N's own mailbox is. An item of another mailbox X is only when it is a
// data copy above X's floor (siblingFloor) that N's scope permits by its origin project, that
// project's visibility (originVisibility) and its subject (contextScope.permits), and one of three
// holds: it is direct mail of N's session (directTo), a copy of the daemon's agent-input family
// addressed to N's session among them; its origin subject matches a topic N's registration in force
// accepted and its source is before N's cut (beforeCut), for which only such a copy whose source
// sequence is below the cut by number reads ENVOY_NOTIFICATIONS' chain of restores; or its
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
	floor, err := s.siblingFloor(ctx, v, owner)
	if err != nil {
		return false, err
	}
	if frame.Sequence <= floor {
		return false, nil
	}
	visibility, err := s.originVisibility(ctx, v.conn, &v.visibilities, item.OriginProject)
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
	status, err := v.conn.StreamStatus(ctx, bus.Stream, "")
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

// siblingFloor is the floor of the mailbox of context owner of v's session (floor) when the
// session's context enumeration (sessionHeads), read once for the read, holds owner, and 0 when it
// does not: a context with no head key in the session is none of its contexts, and a position key
// it left behind says nothing the view takes.
func (s *Service) siblingFloor(ctx context.Context, v *mergedView, owner string) (uint64, error) {
	if v.contexts == nil {
		heads, err := s.sessionHeads(ctx, v.conn, v.sid, math.MaxUint64)
		if err != nil {
			return 0, err
		}
		v.contexts = make(map[string]bool, len(heads))
		for _, h := range heads {
			v.contexts[h.cid] = true
		}
	}
	if !v.contexts[owner] {
		return 0, nil
	}
	return s.floor(ctx, v, owner)
}

// floor is the floor of the mailbox of context owner of v's session: the owner's mailbox_seq when
// its position names v's identity, and 0 when its position names another identity or there is
// none, since a sequence under another identity says nothing of this stream. It is read from the
// owner's position key once for the read.
func (s *Service) floor(ctx context.Context, v *mergedView, owner string) (uint64, error) {
	if floor, ok := v.floors[owner]; ok {
		return floor, nil
	}
	position, held, err := s.position(ctx, v.conn, v.sid, owner)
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

// registration is a context's registration in force as its head names it, with its resolved pair
// and what a reader takes from the keys beside the head: the topic of each digest of its accepted
// set, from that topic's text, and the scope its authority parts hold.
type registration struct {
	descriptor listenerwire.CatchupHeadRegistration
	pair       native.ContextRetirementPair
	topics     []string
	scope      contextScope
}

// registrationOf is the registration h holds in force under its resolved pair, its texts and
// authority parts read on conn. A text or a part the registration names that the bucket does not
// hold fails the read, since no collection deletes one while its registration is in force.
func (s *Service) registrationOf(ctx context.Context, conn *bus.Client, h head, pair native.ContextRetirementPair) (registration, error) {
	reg := registration{descriptor: h.value.Registration, pair: pair}
	for _, digest := range reg.descriptor.Accepted {
		key, err := native.ContextTopicKeySubject(h.sid, h.cid, digest)
		if err != nil {
			return registration{}, err
		}
		msg, held, err := s.keyValue(ctx, conn, contextRecordsStream, key)
		if err != nil {
			return registration{}, fmt.Errorf("read the topic text %s: %w", key, err)
		}
		if !held {
			return registration{}, fmt.Errorf("the registration %s names the topic %s, whose text %s the bucket does not hold", reg.descriptor.ID, digest, key)
		}
		topic, err := listenerwire.DecodeCatchupTopicText(msg.Data)
		if err != nil {
			return registration{}, fmt.Errorf("the topic text %s: %w", key, err)
		}
		if proved, err := native.TopicDigest(topic); err != nil || proved != digest {
			return registration{}, fmt.Errorf("the topic text %s does not hash to its key's digest", key)
		}
		reg.topics = append(reg.topics, topic)
	}
	scope, err := s.authorityScope(ctx, conn, h)
	if err != nil {
		return registration{}, err
	}
	reg.scope = scope
	return reg, nil
}

// authorityScope is the scope h's context's authority parts hold, its h.value.Parts parts read at
// the leader of the bucket's stream on conn, which together hash to the context id.
func (s *Service) authorityScope(ctx context.Context, conn *bus.Client, h head) (contextScope, error) {
	parts := make([][]byte, 0, h.value.Parts)
	for n := range h.value.Parts {
		key, err := native.ContextAuthorityKeySubject(h.sid, h.cid, n)
		if err != nil {
			return contextScope{}, err
		}
		msg, held, err := s.keyValue(ctx, conn, contextRecordsStream, key)
		if err != nil {
			return contextScope{}, fmt.Errorf("read the authority part %s: %w", key, err)
		}
		if !held {
			return contextScope{}, fmt.Errorf("the head of %s.%s names %d authority parts, and the bucket does not hold %s", h.sid, h.cid, h.value.Parts, key)
		}
		parts = append(parts, msg.Data)
	}
	scope, readOnly, projects, err := listenerwire.DecodeCatchupAuthorityParts(h.sid, h.cid, parts)
	if err != nil {
		return contextScope{}, err
	}
	return contextScope{scope: scope, readOnly: readOnly, projects: projects}, nil
}
