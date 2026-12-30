package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/alonetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/store"
)

func TestARoleMarkIsReadAsTheClaimKeyOfTheRoleItNames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ mark, key string }{
		{"PRIV.lead-reviewer", "PRIV.lead-reviewer"},
		{"INFRA.reviewer", "INFRA.reviewer"},
		{"_.lead-reviewer", "lead-reviewer"},
		{"lead-reviewer", "lead-reviewer"},
		{"ZZ.legion-zz-controller", "legion-zz-controller"},
		{"legion-zz-controller", "legion-zz-controller"},
	} {
		t.Run(c.mark, func(t *testing.T) {
			if got := store.RoleClaimKeyOf(c.mark); got != c.key {
				t.Fatalf("store.RoleClaimKeyOf(%q) = %q; want %q", c.mark, got, c.key)
			}
			lane, ok := roleframe.RoleOfTopic("notifications.role." + c.mark)
			if !ok || lane != c.key {
				t.Fatalf("roleframe.RoleOfTopic of the role's topic answers %q, %t; want %q", lane, ok, c.key)
			}
			data := []byte(`{"event_id":"evt-mark","topic":"notifications.agent.ses_marked","role":"` + c.mark + `","message":"for the role"}`)
			frame, err := roleframe.Read(data)
			if err != nil || frame.Role != c.key {
				t.Errorf("roleframe.Read of a message marked %q answers role %q and %v; want %q, the key roleframe.RoleOfTopic gives its topic", c.mark, frame.Role, err, c.key)
			}
			if frame, kind := takenFrame(contracts.LegacyAgentSubject("ses_marked"), data, c.key, "ses_marked", false); kind != takenRoleCopy || frame.Envelope().EventID != "evt-mark" {
				t.Errorf("a takeover pass of role %s takes the message marked %q: %v (event %q); want it taken to the role's lane", c.key, c.mark, kind, frame.Envelope().EventID)
			}
		})
	}
}

func manyKeysFrame(topic string, keys int) []byte {
	var data bytes.Buffer
	data.WriteString(`{"event_id":"evt-many-keys","topic":"` + topic + `"`)
	for i := range keys {
		if i%2 == 0 {
			fmt.Fprintf(&data, `,"k%d":0`, i)
		} else {
			fmt.Fprintf(&data, `,"k\u0030%d":0`, i)
		}
	}
	data.WriteString("}")
	return data.Bytes()
}

const relaysFirstReadAllocsChildEnv = "ENVOY_TEST_RELAYS_FIRST_READ_ALLOCS_CHILD"

const relaysFirstReadAllocsSlack = 100

//nolint:paralleltest // its run alone counts allocations with testing.AllocsPerRun, which panics during a parallel test.
func TestTheRelaysFirstReadOfAFrameMakesNoAllocationForEachKey(t *testing.T) {
	if !alonetest.Child(relaysFirstReadAllocsChildEnv) {
		alonetest.Run(t, relaysFirstReadAllocsChildEnv, 2)
		return
	}
	relays := &sessionRelays{}
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		topic string
		judge func(t *testing.T, data []byte)
	}{
		{"a frame that is no role message, which the relay sends", contracts.AgentTopicPrefix + "ses_many_keys", func(t *testing.T, data []byte) {
			frame, _ := roleframe.Read(data)
			if taken := relays.takeOverFrame(ctx, "ses_many_keys", "stream-1", bus.SessionMessage{Data: data}, frame, nil); taken.handled {
				t.Fatal("the relay took a frame that is no role message")
			}
		}},
		{"a role message, whose claim the relay reads next", contracts.RoleTopicPrefix + "reader", func(t *testing.T, data []byte) {
			if frame, err := roleframe.Read(data); err != nil || frame.Role != "reader" {
				t.Fatalf("roleframe.Read answers role %q and %v; want role reader", frame.Role, err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			few, many := manyKeysFrame(c.topic, 8), manyKeysFrame(c.topic, 100_000)
			fewAllocs := testing.AllocsPerRun(5, func() { c.judge(t, few) })
			manyAllocs := testing.AllocsPerRun(5, func() { c.judge(t, many) })
			alonetest.Measured(t, "%v allocations for 8 keys (%d bytes), %v for 100,000 keys (%d bytes)", fewAllocs, len(few), manyAllocs, len(many))
			if manyAllocs > fewAllocs+relaysFirstReadAllocsSlack {
				t.Errorf("the read makes %v allocations for a frame of 100,000 keys and %v for one of 8; want at most %d more for more keys", manyAllocs, fewAllocs, relaysFirstReadAllocsSlack)
			}
		})
	}
}

func TestACopiedRoleMessageCarriesEveryFieldAmongManyKeys(t *testing.T) {
	t.Parallel()
	expires, kept, holderEpoch := int64(1795191372979), int64(1795191371999), int64(1795191371979000)
	every := contracts.Envelope{
		Format:            2,
		EventID:           "evt-every-field",
		Source:            "agent",
		SourceEventID:     "src-every-field",
		SourceSession:     "ses_every_field_sender",
		SourceDedupeKey:   "legion-outbox:every-field",
		Topic:             contracts.RoleTopicPrefix + "reader",
		DedupeKey:         "dedupe-every-field",
		IssuedAt:          1795191371979,
		ExpiresAt:         &expires,
		KeptAt:            &kept,
		HolderEpoch:       &holderEpoch,
		MentionDedupeKeys: map[string]string{"ses_mentioned": "mention-key"},
		Role:              "reader",
		PayloadSummary:    "every field",
		PayloadRef:        "ref-every-field",
		Payload:           "the payload",
		TraceID:           "trace-every-field",
		Sender:            &contracts.EnvelopeSender{SessionID: "ses_every_field_sender", Machine: "machine", Cwd: "/cwd", Title: "title", Roles: []string{"writer"}},
		InReplyTo:         "evt-asked",
		Supersedes:        "evt-superseded",
		Urgency:           "high",
		ExpectsReply:      contracts.ExpectsReplyRequired,
		GithubEvent:       "issue_comment",
		GithubBody:        `{"action":"created","comment":{"body":"every field"}}`,
		GithubBodyOmitted: &contracts.EnvelopeGithubBodyOmitted{
			BodyOmitted: "every field", BodyBytes: 2 << 20, Event: "issue_comment", Action: "created", Delivery: "d-every-field",
			Repository: "acme/widgets", ObjectID: "1", ObjectName: "refs/heads/main", Number: "7", HeadSha: "ec26c3e57ca3a959ca5aad62de7213c562f8c821",
			Before: "6113728f27ae82c7b1a177c8d03f9e96e0adf246", Pusher: "octocat", Sender: "octocat", HeadSubject: "every field",
		},
	}
	// An envelope names its controller delivery class in one of two fields, never both: a class, or the
	// broker's mark for deliberate mail. Each form sets every field but the other form's.
	routine := every
	routine.ControllerDelivery = contracts.ControllerDeliveryRoutine
	deliberate := every
	deliberate.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	deliberate = deliberate.ForBroker()
	for _, form := range []struct {
		name  string
		want  contracts.Envelope
		unset string
	}{
		{"a routine class", routine, "DispatchDeliberate"},
		{"the broker's deliberate mark", deliberate, "ControllerDelivery"},
	} {
		t.Run(form.name, func(t *testing.T) {
			want := form.want
			fields := reflect.ValueOf(want)
			for i := range fields.NumField() {
				name := fields.Type().Field(i).Name
				if name != form.unset && fields.Field(i).IsZero() && fields.Field(i).Type().Size() != 0 {
					t.Fatalf("the envelope's field %s is not set; set it, so the copy is held to carry it", name)
				}
			}
			encoded, err := json.Marshal(want)
			if err != nil {
				t.Fatal(err)
			}
			before := bytes.TrimSuffix(manyKeysFrame(contracts.AgentTopicPrefix+"ses_before", 5_000), []byte("}"))
			after := bytes.TrimPrefix(manyKeysFrame(contracts.AgentTopicPrefix+"ses_after", 5_000), []byte("{"))
			after = bytes.Replace(after, []byte(`"event_id"`), []byte(`"after_event_id"`), 1)
			after = bytes.Replace(after, []byte(`"topic"`), []byte(`"after_topic"`), 1)
			inner := bytes.TrimSuffix(bytes.TrimPrefix(encoded, []byte("{")), []byte("}"))
			data := bytes.Join([][]byte{before, inner, after}, []byte(","))

			frame, err := roleframe.Read(data)
			if err != nil || frame.Role != "reader" {
				t.Fatalf("roleframe.Read answers role %q and %v; want role reader", frame.Role, err)
			}
			if got := frame.Envelope(); !reflect.DeepEqual(got, want) {
				t.Errorf("the relay's copy reads\n%+v\nwant every field its sender wrote\n%+v", got, want)
			}
			if taken, kind := takenFrame(contracts.LegacyAgentSubject("ses_after"), data, "reader", "ses_after", false); kind != takenRoleCopy || !reflect.DeepEqual(taken.Envelope(), want) {
				t.Errorf("a takeover pass takes it as %v and copies\n%+v\nwant every field its sender wrote\n%+v", kind, taken.Envelope(), want)
			}
		})
	}
}

func BenchmarkTheRelaysFirstReadOfAFrame(b *testing.B) {
	for _, keys := range []int{8, 1_000, 100_000} {
		data := manyKeysFrame(contracts.AgentTopicPrefix+"ses_bench", keys)
		b.Run(fmt.Sprintf("%d keys, %d bytes", keys, len(data)), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				if _, err := roleframe.Read(data); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
