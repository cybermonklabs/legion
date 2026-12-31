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

func fitHeader(data int64, header nats.Header, item contracts.Envelope, maxPayload int64, sourceCheck bool) (fitted nats.Header, originDropped bool, err error) {
	size := func(header nats.Header) int64 { return data + int64(MessageBytes(&nats.Msg{Header: header})) }
	tooLarge := payloadTooLarge(size(header), maxPayload)
	if tooLarge != nil && header.Get(KeptKeyedHeader) != "" {
		header = maps.Clone(header)
		header.Del(KeptKeyedHeader)
		tooLarge = payloadTooLarge(size(header), maxPayload)
	}
	origin := header.Get(native.HeaderOriginSubject)
	if tooLarge == nil || origin == "" {
		return header, false, tooLarge
	}
	without := maps.Clone(header)
	without.Del(native.HeaderOriginSubject)
	if tooLarge := payloadTooLarge(size(without), maxPayload); tooLarge != nil {
		return header, false, tooLarge
	}
	if OriginNamesMore(origin, item) || sourceCheck && item.Source != "" && item.Source != "agent" {
		return header, false, &OriginTooLargeError{MessageTooLargeError: MessageTooLargeError{Size: size(header), MaxPayload: maxPayload}, Origin: origin}
	}
	return without, true, nil
}

func (c *Client) fitForward(msg *nats.Msg, item contracts.Envelope, originDropped func(contracts.Envelope)) error {
	maxPayload := c.payloadLimit()
	header, _ := headerWithin(msg, item.DedupeKey, true, maxPayload)
	header, dropped, err := fitHeader(int64(len(msg.Data)), header, item, maxPayload, c.SourceCheckEnabled())
	if err != nil {
		return err
	}
	msg.Header = header
	if dropped && originDropped != nil {
		originDropped(item)
	}
	return nil
}

func headerWithin(msg *nats.Msg, dedupeKey string, laterCopy bool, limit int64) (nats.Header, error) {
	refused := windowSendTooLarge(msg, laterCopy, limit)
	if refused == nil {
		return msg.Header, nil
	}
	role, _, kept := ParseKeptRoleSubject(msg.Subject)
	attempt := laterAttempt(msg.Header.Get(KeptAttemptHeader))
	if !kept || attempt == 0 || attemptInKeptMsgID(msg.Header.Get(nats.MsgIdHdr), dedupeKey, role) != attempt {
		return msg.Header, refused
	}
	header := maps.Clone(msg.Header)
	header.Del(KeptAttemptHeader)
	return header, windowSendTooLarge(&nats.Msg{Subject: msg.Subject, Header: header, Data: msg.Data}, laterCopy, limit)
}

// OriginNamesMore reports whether a reader could withhold a copy or a relay frame of item for origin and
// show it without: origin names a project or a repository that item's own topic and role do not, it is on
// the merge-state form, whose repository the edge rule reads from the payload, or it is private, which
// holds the copy to the rule of a private record whatever item names. The readers are the
// private-project rule and the edge rule of cmd/listener, and an item's role counts only by its claim, and its
// agent topic not at all, since the private-project rule reads no more than that in a copy on an agent subject.
func OriginNamesMore(origin string, item contracts.Envelope) bool {
	if strings.HasPrefix(origin, contracts.PrivatePrefix) {
		return true
	}
	if form, ok := contracts.PerSessionFormOf(origin); ok && form.Kind == contracts.PerSessionFormMergeState {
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
