package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/alonetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
)

func TestTheRoleReadRefusesWhatJSONParseRefusesAtTheTopLevel(t *testing.T) {
	t.Parallel()
	const role = `"topic":"notifications.role.reader"`
	refused := []struct{ name, data string }{
		{"not an object", `["notifications.role.reader"]`},
		{"empty", ``},
		{"only whitespace", " \t\r\n"},
		{"a vertical tab before the object", "\v{" + role + "}"},
		{"a form feed before the object", "\f{" + role + "}"},
		{"null", `null`},
		{"a string with no end", `{"topic":"notifications.role.reader`},
		{"a key with no end", `{"top`},
		{"a key that is no string", `{topic:"notifications.role.reader"}`},
		{"a bad escape in a key", `{"top\qic":"notifications.role.reader"}`},
		{"a missing colon", `{"topic" "notifications.role.reader"}`},
		{"a missing comma", `{` + role + ` "role":"reader"}`},
		{"a missing value", `{"x":,` + role + `}`},
		{"a trailing comma", `{` + role + `,}`},
		{"an object with no end", `{` + role},
		{"an object cut after its brace", `{`},
		{"an object cut after a key", `{"topic"`},
		{"an object cut after a colon", `{"topic":`},
		{"an array with no end", `{` + role + `,"nested":[[1]}`},
		{"text after the object", `{` + role + `}x`},
		{"text after an empty object", `{}x`},
		{"a second object", `{` + role + `}{` + role + `}`},
	}
	for _, c := range refused {
		t.Run("refused: "+c.name, func(t *testing.T) {
			var parsed map[string]json.RawMessage
			if json.Unmarshal([]byte(c.data), &parsed) == nil && parsed != nil {
				t.Fatalf("encoding/json reads %q as an object; each case must be no JSON object, or an object JSON.parse refuses too", c.data)
			}
			if _, err := readRoleFrame([]byte(c.data)); !errors.Is(err, errRoleFrameUnreadable) {
				t.Errorf("readRoleFrame(%q) answers %v; want errRoleFrameUnreadable", c.data, err)
			}
		})
	}

	read := []struct{ name, data string }{
		{"whitespace around the object", " \t\r\n{" + role + "} \n"},
		{"one byte order mark", "\xef\xbb\xbf{" + role + "}"},
		{"brackets, commas and an escaped quote in a string before the topic", `{"payload":"]},{\"[","topic":"notifications.role.reader"}`},
		{"an escaped backslash ending a string before the topic", `{"payload":"a\\",` + role + `}`},
		{"a nested object that holds another topic", `{"meta":{"topic":"notifications.agent.ses_x"},` + role + `}`},
		{"a value nested 100,000 deep", `{"nested":` + strings.Repeat("[", 100_000) + strings.Repeat("]", 100_000) + `,` + role + `}`},
		{"the last of a repeated key", `{"topic":"notifications.agent.ses_x",` + role + `}`},
		{"an escaped key", `{"top\u0069c":"notifications.role.reader"}`},
	}
	for _, c := range read {
		t.Run("read: "+c.name, func(t *testing.T) {
			frame, err := readRoleFrame([]byte(c.data))
			if err != nil || frame.role != "reader" {
				t.Errorf("readRoleFrame answers role %q and %v; want role reader", frame.role, err)
			}
		})
	}
}

func TestARoleFrameNeverDropsMalformedOriginalCopy(t *testing.T) {
	t.Parallel()
	for _, coordinate := range []string{
		`null`,
		`{}`,
		`{"stream_id":"original"}`,
		`{"sequence":17}`,
		`{"stream_id":"original","sequence":0}`,
		`{"stream_id":"original","sequence":9007199254740992}`,
		`{"stream_id":"original/stream","sequence":17}`,
	} {
		data := []byte(`{"topic":"notifications.role.reader","event_id":"event","original_copy":` + coordinate + `}`)
		if _, err := readRoleFrame(data); !errors.Is(err, errRoleFrameUnreadable) {
			t.Errorf("readRoleFrame accepted original_copy %s: %v", coordinate, err)
		}
		if _, kind := takenFrame(data, "reader", "ses_previous", false); kind != takenNone {
			t.Errorf("takeover accepted original_copy %s: %v", coordinate, kind)
		}
	}
	for _, fields := range []string{
		`"original_copy":null,"original_copy":{"stream_id":"original","sequence":17}`,
		`"Original_Copy":null,"original_copy":{"stream_id":"original","sequence":17}`,
		`"original\u005fcopy":{"stream_id":"original","sequence":17.0}`,
	} {
		data := []byte(`{"topic":"notifications.role.reader","event_id":"event",` + fields + `}`)
		frame, err := readRoleFrame(data)
		if err != nil {
			t.Fatal(err)
		}
		if got := frame.envelope().OriginalCopy; got.StreamID != "original" || got.Sequence != 17 {
			t.Errorf("takeover lost original coordinates: %+v", got)
		}
	}
}

func TestTheEnvelopeReadTakesAWholeNumberAndNoStringHoldingOne(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, data string) (int64, string) {
		t.Helper()
		frame, err := readRoleFrame([]byte(data))
		if err != nil {
			t.Fatalf("readRoleFrame(%q): %v", data, err)
		}
		item := frame.envelope()
		expires := "none"
		if item.ExpiresAt != nil {
			expires = strconv.FormatInt(*item.ExpiresAt, 10)
		}
		return item.IssuedAt, expires
	}
	t.Run("a whole number, and one written with a zero fraction, is read", func(t *testing.T) {
		issued, expires := read(t, `{"topic":"notifications.role.reader","issued_at":1795191371979.0,"expires_at":7}`)
		if issued != 1795191371979 || expires != "7" {
			t.Errorf("envelope reads issued_at %d and expires_at %s; want 1795191371979 and 7", issued, expires)
		}
	})
	t.Run("a string that holds a number is left out", func(t *testing.T) {
		issued, expires := read(t, `{"topic":"notifications.role.reader","issued_at":"1795191371979","expires_at":"7"}`)
		if issued != 0 || expires != "none" {
			t.Errorf("envelope reads issued_at %d and expires_at %s; want 0 and none, as encoding/json reads neither", issued, expires)
		}
	})
}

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
			lane, ok := roleOfLaneTopic("notifications.role." + c.mark)
			if !ok || lane != c.key {
				t.Fatalf("roleOfLaneTopic of the role's topic answers %q, %t; want %q", lane, ok, c.key)
			}
			data := []byte(`{"event_id":"evt-mark","topic":"notifications.agent.ses_marked","role":"` + c.mark + `","message":"for the role"}`)
			frame, err := readRoleFrame(data)
			if err != nil || frame.role != c.key {
				t.Errorf("readRoleFrame of a message marked %q answers role %q and %v; want %q, the key roleOfLaneTopic gives its topic", c.mark, frame.role, err, c.key)
			}
			if frame, kind := takenFrame(data, c.key, "ses_marked", false); kind != takenRoleCopy || frame.envelope().EventID != "evt-mark" {
				t.Errorf("a takeover pass of role %s takes the message marked %q: %v (event %q); want it taken to the role's lane", c.key, c.mark, kind, frame.envelope().EventID)
			}
		})
	}
}

const roleFrameErrorBound = 256

func TestAnUnreadableRoleFrameIsNamedInAFewDozenBytes(t *testing.T) {
	t.Parallel()
	nested := strings.Repeat("[", 4<<20) + strings.Repeat("]", 4<<20)
	key := strings.Repeat("k", 1<<20)
	invalid32, invalid1M := strings.Repeat("\xff", 32), strings.Repeat("\xff", 1<<20)
	control32 := strings.Repeat("\x01\x1f", 16)
	for _, c := range []struct{ name, data, names string }{
		{"an 8 MiB nested topic", `{"topic":` + nested + `}`, "its topic is a JSON array, not a string"},
		{"an 8 MiB nested role mark under a topic that names no role", `{"topic":"notifications.agent.ses_x","role":` + nested + `}`, "its role is a JSON array, not a string"},
		{"a topic that is a 1 MiB number", `{"topic":` + strings.Repeat("7", 1<<20) + `}`, "its topic is a JSON number, not a string"},
		{"a topic that is a 1 MiB string with a bad escape", `{"topic":"` + key + `\q"}`, "its topic is a JSON string that does not decode"},
		{"a 1 MiB key with no colon", `{"` + key + `" 1}`, "has no colon after it"},
		{"a 1 MiB key with a bad escape", `{"` + key + `\q":1}`, "holds a bad escape"},
		{"a 1 MiB key with no value", `{"` + key + `":}`, "it is missing"},
		{"a key of 32 0xff bytes with no colon", `{"` + invalid32 + `" 1}`, "has no colon after it"},
		{"a key of 32 0xff bytes with a bad escape", `{"` + invalid32 + `\q":1}`, "holds a bad escape"},
		{"a key of 32 0xff bytes whose value has no end", `{"` + invalid32 + `":[`, "an object or array has no end"},
		{"a key of 1 MiB 0xff bytes with no colon", `{"` + invalid1M + `" 1}`, "has no colon after it"},
		{"a key of 1 MiB 0xff bytes whose value has no end", `{"` + invalid1M + `":[`, "an object or array has no end"},
		{"a key of 32 control bytes with no colon", `{"` + control32 + `" 1}`, "has no colon after it"},
		{"a key of 32 control bytes whose value has no end", `{"` + control32 + `":[`, "an object or array has no end"},
		{"a key of 32 0xff bytes whose value is a string with no end", `{"` + invalid32 + `":"abc`, "has no end"},
		{"a key of 1 MiB 0xff bytes whose value is a string with no end", `{"` + invalid1M + `":"abc`, "has no end"},
		{"a key of 1 MiB control bytes whose value is a string with no end", `{"` + strings.Repeat("\x01", 1<<20) + `":"abc`, "has no end"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := readRoleFrame([]byte(c.data))
			if !errors.Is(err, errRoleFrameUnreadable) {
				t.Fatalf("readRoleFrame answers %.200v; want errRoleFrameUnreadable", err)
			}
			if text := err.Error(); len(text) > roleFrameErrorBound || !strings.Contains(text, c.names) {
				t.Errorf("readRoleFrame's error is %d bytes, starting %.200q; want at most %d bytes, naming %q", len(text), text, roleFrameErrorBound, c.names)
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
			if taken := relays.takeOverFrame(ctx, "ses_many_keys", bus.SessionMessage{Data: data}, nil); taken.handled {
				t.Fatal("the relay took a frame that is no role message")
			}
		}},
		{"a role message, whose claim the relay reads next", contracts.RoleTopicPrefix + "reader", func(t *testing.T, data []byte) {
			if frame, err := readRoleFrame(data); err != nil || frame.role != "reader" {
				t.Fatalf("readRoleFrame answers role %q and %v; want role reader", frame.role, err)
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
	expires, kept, holderEpoch, holderGeneration := int64(1795191372979), int64(1795191371999), int64(1795191371979000), int64(3)
	want := contracts.Envelope{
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
		OriginalCopy:      contracts.EnvelopeOriginalCopy{StreamID: "0123456789abcdef0123456789abcdef", Sequence: 17},
		HolderEpoch:       &holderEpoch,
		HolderGeneration:  &holderGeneration,
		ReadState:         new("unknown"),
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

	frame, err := readRoleFrame(data)
	if err != nil || frame.role != "reader" {
		t.Fatalf("readRoleFrame answers role %q and %v; want role reader", frame.role, err)
	}
	if got := frame.envelope(); !reflect.DeepEqual(got, want) {
		t.Errorf("the relay's copy reads\n%+v\nwant every field its sender wrote\n%+v", got, want)
	}
	if taken, kind := takenFrame(data, "reader", "ses_after", false); kind != takenRoleCopy || !reflect.DeepEqual(taken.envelope(), want) {
		t.Errorf("a takeover pass takes it as %v and copies\n%+v\nwant every field its sender wrote\n%+v", kind, taken.envelope(), want)
	}
}

func TestAKeyWithEscapesNamesAFieldAsEncodingJSONReadsIt(t *testing.T) {
	t.Parallel()
	tokens := []string{
		`"topic"`, `"top\u0069c"`, `"\u0074\u006f\u0070\u0069\u0063"`, `"\u0074OPIC"`, `"top\u0049c"`, `"topi\u0063 "`,
		`"topic\u0000"`, `"top\u0130c"`, `"\u0174opic"`, `"\ud835\udcc9opic"`, `"t\/opic"`, `"ro\u006ce"`, `"r\u006Fle"`,
		`"role\n"`, `"event\u005fid"`, `"event_\u0069d"`, `"event\\_id"`, `"\"role\""`, `"top\u0069c\u0069"`, `""`,
	}
	refused := []string{`"top\qic"`, `"top\u00g9c"`, `"top\u006"`, `"top\U0069c"`, "\"top\\u0069c\x01\"", "\"\x1f\\n\""}
	for _, token := range append(slices.Clone(tokens), refused...) {
		if got, want := jsonStringTextValid([]byte(token[1:len(token)-1])), json.Valid([]byte(token)); got != want {
			t.Errorf("jsonStringTextValid takes the key %q: %t; encoding/json takes it: %t", token, got, want)
		}
	}
	for _, token := range tokens {
		var decoded string
		if err := json.Unmarshal([]byte(token), &decoded); err != nil {
			t.Fatalf("encoding/json refuses the key %s: %v", token, err)
		}
		for _, name := range []string{"topic", "role", "event_id"} {
			if got := keyNames([]byte(token), name); got != (decoded == name) {
				t.Errorf("keyNames(%s, %q) = %t; encoding/json reads the key as %q", token, name, got, decoded)
			}
		}
	}
}

func BenchmarkTheRelaysFirstReadOfAFrame(b *testing.B) {
	for _, keys := range []int{8, 1_000, 100_000} {
		data := manyKeysFrame(contracts.AgentTopicPrefix+"ses_bench", keys)
		b.Run(fmt.Sprintf("%d keys, %d bytes", keys, len(data)), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				if _, err := readRoleFrame(data); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
