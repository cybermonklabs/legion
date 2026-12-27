package bus

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestACopyLosesItsOriginOnlyWhereThatHeaderAloneIsTooLarge(t *testing.T) {
	t.Parallel()
	const maxPayload = 4096
	short, long := "ACME.fit", "ACME."+strings.Repeat("r", 400)
	roleSubject := func(role string) string { return contracts.RoleTopicPrefix + role }
	named := func(role string) contracts.Envelope {
		return contracts.Envelope{Topic: roleSubject(role), Role: role}
	}
	msgID := "fit-" + strings.Repeat("i", 40)
	without := int64(MessageBytes(&nats.Msg{Header: nats.Header{nats.MsgIdHdr: {msgID}}}))
	stored := func(origin string) int64 {
		return maxPayload - without - int64(len(native.HeaderOriginSubject+": "+origin+"\r\n"))
	}
	const claimed = "_.legion-acme-acme-5-tester"
	marked := func(topic, mark string) contracts.Envelope { return contracts.Envelope{Topic: topic, Role: mark} }
	agentSubject := contracts.AgentSubject("ACME", "ses_"+strings.Repeat("s", 400))
	const keeps, loses, refuses, fails = "keeps its origin", "loses its origin", "is refused for its origin", "is too large either way"
	for _, row := range []struct {
		name, origin string
		item         contracts.Envelope
		data         int64
		want         string
	}{
		{"a copy at its limit", roleSubject(long), named(long), stored(roleSubject(long)), keeps},
		{"a copy one byte past it", roleSubject(long), named(long), stored(roleSubject(long)) + 1, loses},
		{"a copy at the limit with no origin", roleSubject(long), named(long), maxPayload - without, loses},
		{"a copy one byte past every limit", roleSubject(long), named(long), maxPayload - without + 1, fails},
		{"a copy with a short origin, whose relay frame alone is too large", roleSubject(short), named(short), stored(roleSubject(short)), keeps},
		{"a copy whose origin alone names its project, at its limit", roleSubject(long), named("fit"), stored(roleSubject(long)), keeps},
		{"a copy whose origin alone names its project", roleSubject(long), named("fit"), stored(roleSubject(long)) + 1, refuses},
		{"a copy whose origin's role claim alone names its project", roleSubject(claimed), named("fit"), stored(roleSubject(claimed)) + 1, refuses},
		{"a copy whose role mark names its project", roleSubject(long), marked(roleSubject("fit"), short), stored(roleSubject(long)) + 1, loses},
		{"a copy whose role mark has a dot too many, so no reader finds its project there", roleSubject(long), marked(roleSubject("fit"), "ACME.fit.x"), stored(roleSubject(long)) + 1, refuses},
		{"a copy whose role topic has a dot too many", roleSubject(long), marked(roleSubject("ACME.fit.x"), ""), stored(roleSubject(long)) + 1, refuses},
		{"a copy whose agent topic names its project, which the private-project rule does not read", agentSubject, marked(agentSubject, "fit"), stored(agentSubject) + 1, refuses},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			header := nats.Header{nats.MsgIdHdr: {msgID}, native.HeaderOriginSubject: {row.origin}}
			fitted, dropped, err := fitHeader(row.data, header, row.item, maxPayload)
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
				t.Errorf("a copy of %d bytes with origin %s %s (%v), want one that %s", row.data, row.origin, got, err, row.want)
			}
			if dropped != (got == loses) {
				t.Errorf("a copy that %s is reported as sent without its origin: %t", got, dropped)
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

func TestACopyThatWasNeverSentDropsNoOrigin(t *testing.T) {
	t.Parallel()
	const maxPayload = 4096
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithReplicas(1), WithMaxPayloadCap(maxPayload))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	role := "ACME." + strings.Repeat("r", 180)
	item := contracts.Envelope{EventID: "never-sent", Source: "agent", Topic: contracts.RoleTopicPrefix + role, Role: role, DedupeKey: "never-sent", PayloadSummary: "a role message"}
	keep := ForwardKeep(item.Topic, Keep{})
	size, _, _ := client.measured(item)
	item.Payload = strings.Repeat("m", int(maxPayload-size)-MessageBytes(&nats.Msg{Header: forwardHeader("never-sent", Keep{})})-64)
	ended, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	if ack, err := client.PublishStoredAckKeptFor(ended, KeptRoleSubject(role), item, "never-sent", keep); err == nil || ack.OriginDropped {
		t.Errorf("a store under an ended context answers %+v, %v; want an error and no dropped origin", ack, err)
	}
	if ack, err := client.PublishStoredAckKeptFor(testwait.Context(t), KeptRoleSubject(role), item, "never-sent", keep); err != nil || !ack.OriginDropped || ack.Sequence == 0 {
		t.Errorf("control: the same store under a live context answers %+v, %v; want it stored without its origin", ack, err)
	}
}
