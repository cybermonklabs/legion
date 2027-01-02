package bus

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// OriginTooLargeError is the size refusal of a copy that fits the server's max payload only without
// its Envoy-Origin-Subject header, where a reader could withhold the copy for that header alone
// (OriginNamesMore). Such a copy is never stored without the header.
type OriginTooLargeError struct {
	MessageTooLargeError
	Origin string
}

func (e *OriginTooLargeError) Error() string {
	return fmt.Sprintf("%s; it fits without its %s header, which names %s", e.MessageTooLargeError.Error(), native.HeaderOriginSubject, e.Origin)
}

func (e *OriginTooLargeError) Unwrap() error { return &e.MessageTooLargeError }

// KeptMetadataTooLargeError refuses a copy that cannot retain its required logical identity.
type KeptMetadataTooLargeError struct {
	MessageTooLargeError
}

func (e *KeptMetadataTooLargeError) Error() string {
	return e.MessageTooLargeError.Error() + "; the kept copy's identity metadata is required"
}

func (e *KeptMetadataTooLargeError) Unwrap() error { return &e.MessageTooLargeError }

func copyPayloadTooLarge(data int64, header nats.Header, maxPayload int64) error {
	return copyTooLargeLeaving(0, data, header, maxPayload)
}

func copyTooLargeLeaving(room, data int64, header nats.Header, maxPayload int64) error {
	headerBytes := int64(MessageBytes(&nats.Msg{Header: header}))
	size := data + headerBytes
	err := tooLargeLeaving(room, size, maxPayload)
	if err == nil && headerBytes > maxHeaderBytes {
		err = &MessageTooLargeError{Size: size, MaxPayload: maxPayload, HeaderBytes: headerBytes}
	}
	if err == nil || header.Get(keptIdentityHeader) == "" {
		return err
	}
	without := maps.Clone(header)
	without.Del(keptIdentityHeader)
	withoutBytes := int64(MessageBytes(&nats.Msg{Header: without}))
	if tooLargeLeaving(room, data+withoutBytes, maxPayload) == nil && withoutBytes <= maxHeaderBytes {
		return &KeptMetadataTooLargeError{MessageTooLargeError{Size: size, MaxPayload: maxPayload, Room: room, HeaderBytes: headerBytes}}
	}
	return err
}

func fitHeader(data int64, header nats.Header, item contracts.Envelope, maxPayload int64, sourceCheck bool) (fitted nats.Header, originDropped bool, err error) {
	size := func(header nats.Header) int64 { return data + int64(MessageBytes(&nats.Msg{Header: header})) }
	tooLarge := copyPayloadTooLarge(data, header, maxPayload)
	if tooLarge != nil && header.Get(KeptKeyedHeader) != "" {
		header = maps.Clone(header)
		header.Del(KeptKeyedHeader)
		tooLarge = copyPayloadTooLarge(data, header, maxPayload)
	}
	// A copy that fits only without its pointer to a takeover's copy goes without it: its reader then links it to
	// the takeover's copy alone, not to the key that the message first went out under.
	if tooLarge != nil && header.Get(KeptFromHeader) != "" {
		header = maps.Clone(header)
		header.Del(KeptFromHeader)
		tooLarge = copyPayloadTooLarge(data, header, maxPayload)
	}
	origin := header.Get(native.HeaderOriginSubject)
	if tooLarge == nil || origin == "" {
		return header, false, tooLarge
	}
	without := maps.Clone(header)
	without.Del(native.HeaderOriginSubject)
	if tooLarge := copyPayloadTooLarge(data, without, maxPayload); tooLarge != nil {
		return header, false, tooLarge
	}
	if OriginNamesMore(origin, item) || sourceCheck && item.Source != "" && item.Source != "agent" {
		return header, false, &OriginTooLargeError{MessageTooLargeError: MessageTooLargeError{Size: size(header), MaxPayload: maxPayload}, Origin: origin}
	}
	return without, true, nil
}

func (c *Client) fitForward(msg *nats.Msg, item contracts.Envelope, originDropped func(contracts.Envelope)) error {
	header, dropped, err := fitHeader(int64(len(msg.Data)), msg.Header, item, c.payloadLimit(), c.SourceCheckEnabled())
	if err != nil {
		return err
	}
	msg.Header = header
	if dropped && originDropped != nil {
		originDropped(item)
	}
	return nil
}

// OriginNamesMore reports whether a reader could withhold a copy or a relay frame of item for origin and
// show it without. That is so where origin
//   - is private, which holds the copy to the rule of a private record whatever item names,
//   - names a project or a repository that item's own topic and role do not,
//   - is of GitHub's events, of a Slack channel's, or of a team's or a meeting's, and item's topic is not of the same,
//   - is the daemon's input to one session, which no topic shows, since any sender can write one, or
//   - is on the merge-state form, whose repository the edge rule reads from the payload.
//
// The readers are the rule of internal/visible and the edge rule of cmd/listener. An item's role counts only
// by its claim, and its agent topic not at all, since the first of them reads no more than that in a copy on
// an agent subject.
func OriginNamesMore(origin string, item contracts.Envelope) bool {
	if strings.HasPrefix(origin, contracts.PrivatePrefix) {
		return true
	}
	if form, ok := contracts.PerSessionFormOf(origin); ok && form.Kind == contracts.PerSessionFormMergeState {
		return true
	}
	if native.ParseAgentInputSubject(origin).Class == native.AgentInputInFamily {
		return true
	}
	if events := contracts.VisibilityEventFamily(origin); events != contracts.OtherEvents && events != contracts.VisibilityEventFamily(item.Topic) {
		return true
	}
	_, repository, _ := contracts.SubjectProject(origin)
	if _, named, _ := contracts.SubjectProject(item.Topic); repository != "" && repository != named {
		return true
	}
	named := projectsReadIn(item)
	return slices.ContainsFunc(contracts.SubjectProjects(origin), func(project string) bool { return !slices.Contains(named, project) })
}

func projectsReadIn(item contracts.Envelope) []string {
	var named []string
	roles := []string{item.Role}
	if lane, isRole := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); isRole {
		roles = append(roles, lane)
	} else if !strings.HasPrefix(item.Topic, contracts.AgentTopicPrefix) {
		named = contracts.SubjectProjects(item.Topic)
	}
	for _, role := range roles {
		if claim, _ := contracts.RoleClaimOf(role); claim.Project != contracts.NoProject {
			named = append(named, claim.Project)
		}
	}
	return named
}
