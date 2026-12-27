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
// its Envoy-Origin-Subject header, where that header names a project or repository that the copy's own
// role and topic do not name. Such a copy is never stored without the header, since a reader would
// then judge it as a message of no project.
type OriginTooLargeError struct {
	MessageTooLargeError
	Origin string
}

func (e *OriginTooLargeError) Error() string {
	return fmt.Sprintf("%s; it fits without its %s header, which names %s", e.MessageTooLargeError.Error(), native.HeaderOriginSubject, e.Origin)
}

func (e *OriginTooLargeError) Unwrap() error { return &e.MessageTooLargeError }

func fitHeader(subject string, data int64, header nats.Header, item contracts.Envelope, maxPayload int64) (nats.Header, error) {
	size := func(header nats.Header) int64 { return data + int64(MessageBytes(&nats.Msg{Header: header})) }
	tooLarge := payloadTooLarge(size(header), maxPayload)
	origin := header.Get(native.HeaderOriginSubject)
	if origin == "" {
		return header, tooLarge
	}
	without := maps.Clone(header)
	without.Del(native.HeaderOriginSubject)
	tooLargeWithout := payloadTooLarge(size(without), maxPayload)
	switch {
	case tooLarge == nil && (relayFrameFits(data, subject, origin, maxPayload) || !relayFrameFits(data, subject, subject, maxPayload)):
		return header, nil
	case tooLargeWithout != nil:
		return header, tooLargeWithout
	case !originNamesMore(origin, item):
		return without, nil
	case tooLarge == nil:
		return header, nil
	}
	return header, &OriginTooLargeError{MessageTooLargeError: MessageTooLargeError{Size: size(header), MaxPayload: maxPayload}, Origin: origin}
}

func relayFrameFits(data int64, subject, origin string, maxPayload int64) bool {
	if maxPayload <= 0 || !strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return true
	}
	return data+int64(RelayFrameHeaderBytesOf(RelayFrameSubjects(subject, origin))) <= maxPayload
}

func (c *Client) fitForward(msg *nats.Msg, item contracts.Envelope) (originDropped bool, err error) {
	header, err := fitHeader(msg.Subject, int64(len(msg.Data)), msg.Header, item, c.payloadLimit())
	if err != nil {
		return false, err
	}
	originDropped = len(header) != len(msg.Header)
	msg.Header = header
	return originDropped, nil
}

func originNamesMore(origin string, item contracts.Envelope) bool {
	_, repository, _ := contracts.SubjectProject(origin)
	if _, named, _ := contracts.SubjectProject(item.Topic); repository != "" && repository != named {
		return true
	}
	named := append(contracts.SubjectProjects(item.Topic), contracts.SubjectProjects(contracts.RoleTopicPrefix+item.Role)...)
	return slices.ContainsFunc(contracts.SubjectProjects(origin), func(project string) bool { return !slices.Contains(named, project) })
}
