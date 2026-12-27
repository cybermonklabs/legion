package catchup

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type mergedView struct {
	// sid is N's session, ctx N and mailbox N's own mailbox subject.
	sid, ctx, mailbox string
	// identity is the mailbox stream identity the read captured, which a floor is held to.
	identity string
	// conn is the connection the view reads the stores on: floors, the chain of restores and the
	// visibility of origin projects.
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
	floors       map[string]uint64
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

func (s *Service) admits(ctx context.Context, v *mergedView, frame native.Frame, data []byte) (bool, error) {
	admitted, _, err := s.judgeMergedCopy(ctx, v, frame, data, nil)
	return admitted, err
}

func (s *Service) admitsAt(ctx context.Context, v *mergedView, frame native.Frame, data []byte, applied *passView) (bool, error) {
	admitted, reason, err := s.judgeMergedCopy(ctx, v, frame, data, applied)
	s.countGitHubWithhold(reason)
	return admitted, err
}

func (s *Service) judgeMergedCopy(ctx context.Context, v *mergedView, frame native.Frame, data []byte, applied *passView) (bool, string, error) {
	owner, ok := strings.CutPrefix(frame.Subject, native.SessionMailboxPrefix+v.sid+".")
	if !ok {
		return false, "", fmt.Errorf("a merged read of session %s read %s, which is no mailbox of the session", v.sid, frame.Subject)
	}
	if owner == v.ctx {
		if frame.Item.Type != native.ItemTypeCopy {
			return true, "", nil
		}
		view, err := s.decisionView(ctx, v.conn, applied)
		if err != nil {
			return false, "", err
		}
		verdict, reason, err := s.judgeOwnCopy(ctx, v.conn, view, v.scope, frame, data)
		return verdict == copySend, reason, err
	}
	item, gap := frame.Item.Copy, frame.Item.Gap
	if item == nil && gap == nil {
		return false, "", nil
	}
	floor, err := s.floor(ctx, v, owner)
	if err != nil {
		return false, "", err
	}
	if frame.Sequence <= floor {
		return false, "", nil
	}
	if gap != nil {
		return true, "", nil
	}
	eligible, err := s.eligible(ctx, v, item)
	if err != nil || !eligible {
		return false, "", err
	}
	if strings.HasPrefix(item.OriginSubject, contracts.GithubTopicPrefix) {
		view, err := s.decisionView(ctx, v.conn, applied)
		if err != nil {
			return false, "", err
		}
		verdict, reason, err := s.judgeGitHubCopy(ctx, v.conn, view, v.scope, frame, data)
		return verdict == copySend, reason, err
	}
	admitted, err := s.permitted(ctx, v.conn, &visibilities{view: applied}, v.scope, item.OriginProject, item.OriginSubject)
	return admitted, "", err
}

func (s *Service) eligible(ctx context.Context, v *mergedView, item *native.FrameCopy) (bool, error) {
	if session, lane := laneSession(item.OriginSubject); lane && session != v.sid {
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
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.Match(form, item.OriginSubject) }) {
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

// floor is 0 when the owner's position names another identity than v's or the read finds none, since
// a sequence under another identity says nothing of this stream, and a floor of 0 costs only
// duplicates.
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

func directTo(subject, sid string) bool {
	if session, lane := laneSession(subject); lane {
		return session == sid
	}
	return slices.Contains(contracts.TopicForms(subject), contracts.LegacyAgentSubject(sid))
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
	authority, err := listenerwire.DecodeCatchupAuthorityParts(h.sid, h.cid, parts)
	if err != nil {
		return contextScope{}, err
	}
	return contextScope{scope: authority.Scope(), readOnly: authority.ReadOnly(), projects: authority.Projects()}, nil
}
