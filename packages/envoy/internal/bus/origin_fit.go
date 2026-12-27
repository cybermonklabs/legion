package bus

import (
	"fmt"
	"maps"
	"slices"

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

func fitHeader(data int64, header nats.Header, item contracts.Envelope, maxPayload int64) (nats.Header, error) {
	size := func(header nats.Header) int64 { return data + int64(MessageBytes(&nats.Msg{Header: header})) }
	tooLarge := payloadTooLarge(size(header), maxPayload)
	origin := header.Get(native.HeaderOriginSubject)
	if tooLarge == nil || origin == "" {
		return header, tooLarge
	}
	without := maps.Clone(header)
	without.Del(native.HeaderOriginSubject)
	if tooLarge := payloadTooLarge(size(without), maxPayload); tooLarge != nil {
		return header, tooLarge
	}
	if OriginNamesMore(origin, item) {
		return header, &OriginTooLargeError{MessageTooLargeError: MessageTooLargeError{Size: size(header), MaxPayload: maxPayload}, Origin: origin}
	}
	return without, nil
}

func (c *Client) fitForward(msg *nats.Msg, item contracts.Envelope) (originDropped bool, err error) {
	header, err := fitHeader(int64(len(msg.Data)), msg.Header, item, c.payloadLimit())
	if err != nil {
		return false, err
	}
	originDropped = len(header) != len(msg.Header)
	msg.Header = header
	return originDropped, nil
}

// OriginNamesMore reports whether origin names a project or a repository that item's own topic and role do
// not. A copy or a relay frame of item without that origin would be judged as a message of no project.
func OriginNamesMore(origin string, item contracts.Envelope) bool {
	_, repository, _ := contracts.SubjectProject(origin)
	if _, named, _ := contracts.SubjectProject(item.Topic); repository != "" && repository != named {
		return true
	}
	named := append(contracts.SubjectProjects(item.Topic), contracts.SubjectProjects(contracts.RoleTopicPrefix+item.Role)...)
	return slices.ContainsFunc(contracts.SubjectProjects(origin), func(project string) bool { return !slices.Contains(named, project) })
}
