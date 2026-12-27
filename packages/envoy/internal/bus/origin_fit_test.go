package bus

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestACopyLosesItsOriginOnlyWhereThatHeaderAloneIsTooLarge holds the size rule of a forward and a
// keep at each boundary: the largest copy that keeps its origin, the ones past it that lose it, and
// the first that no header helps.
func TestACopyLosesItsOriginOnlyWhereThatHeaderAloneIsTooLarge(t *testing.T) {
	t.Parallel()
	const maxPayload = 4096
	agent := contracts.LegacyAgentSubject("ses_origin_fit")
	short, long := "ACME.fit", "ACME."+strings.Repeat("r", 400)
	roleSubject := func(role string) string { return contracts.RoleTopicPrefix + role }
	named := func(role string) contracts.Envelope {
		return contracts.Envelope{Topic: roleSubject(role), Role: role}
	}
	msgID := "fit-" + strings.Repeat("i", 40)
	without := int64(MessageBytes(&nats.Msg{Header: nats.Header{nats.MsgIdHdr: {msgID}}}))
	line := func(name, value string) int64 { return int64(len(name + ": " + value + "\r\n")) }
	stored := func(origin string) int64 { return maxPayload - without - line(native.HeaderOriginSubject, origin) }
	frame := maxPayload - int64(RelayFrameHeaderBytes(agent))
	scoped := func(origin string) int64 { return frame - line(RelayHeaderScopeSubject, origin) }
	const keeps, loses, refuses, fails = "keeps its origin", "loses its origin", "is refused for its origin", "is too large either way"
	for _, row := range []struct {
		name, subject, origin string
		item                  contracts.Envelope
		data                  int64
		want                  string
	}{
		{"a kept copy at its limit", KeptRoleSubject(long), roleSubject(long), named(long), stored(roleSubject(long)), keeps},
		{"a kept copy one byte past it", KeptRoleSubject(long), roleSubject(long), named(long), stored(roleSubject(long)) + 1, loses},
		{"a kept copy at the limit with no origin", KeptRoleSubject(long), roleSubject(long), named(long), maxPayload - without, loses},
		{"a kept copy one byte past every limit", KeptRoleSubject(long), roleSubject(long), named(long), maxPayload - without + 1, fails},
		{"a kept copy whose origin alone names its project", KeptRoleSubject("fit"), roleSubject(long), named("fit"), stored(roleSubject(long)) + 1, refuses},
		{"a kept copy whose origin's role claim alone names its project", KeptRoleSubject("fit"), roleSubject("_.legion-acme-acme-5-tester"), named("fit"), stored(roleSubject("_.legion-acme-acme-5-tester")) + 1, refuses},
		{"a forward whose frame names its origin at the limit", agent, roleSubject(short), named(short), scoped(roleSubject(short)), keeps},
		{"a forward whose frame passes the limit only by that name", agent, roleSubject(short), named(short), scoped(roleSubject(short)) + 1, loses},
		{"a forward whose frame is at the limit with no origin", agent, roleSubject(short), named(short), frame, loses},
		{"a forward whose frame passes the limit either way", agent, roleSubject(short), named(short), frame + 1, keeps},
		{"a forward whose origin alone names its project, its frame past the limit by that name", agent, roleSubject(short), named("fit"), scoped(roleSubject(short)) + 1, keeps},
		{"a forward whose origin names no project, so its frame does not name it", agent, roleSubject("fit"), named("fit"), frame, keeps},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			header := nats.Header{nats.MsgIdHdr: {msgID}, native.HeaderOriginSubject: {row.origin}}
			fitted, err := fitHeader(row.subject, row.data, header, row.item, maxPayload)
			var refused *OriginTooLargeError
			got := keeps
			switch {
			case errors.As(err, &refused):
				got = refuses
			case err != nil:
				got = fails
			case fitted.Get(native.HeaderOriginSubject) == "":
				got = loses
			}
			if got != row.want {
				t.Errorf("a copy of %d bytes on %s with origin %s %s (%v), want one that %s", row.data, row.subject, row.origin, got, err, row.want)
			}
			if fitted.Get(nats.MsgIdHdr) != msgID || header.Get(native.HeaderOriginSubject) != row.origin {
				t.Errorf("the copy is stored under id %q and its caller's header now names %q, want %q and %q", fitted.Get(nats.MsgIdHdr), header.Get(native.HeaderOriginSubject), msgID, row.origin)
			}
			if (got == refuses || got == fails) && !errors.Is(err, ErrTooLarge) {
				t.Errorf("the refusal %v is no ErrTooLarge", err)
			}
			if tooLarge, _ := errors.AsType[*MessageTooLargeError](err); got == fails && tooLarge.Size != row.data+without {
				t.Errorf("the refusal gives %d bytes, want the %d of the copy with no origin, which is what has to fit", tooLarge.Size, row.data+without)
			}
		})
	}
}
