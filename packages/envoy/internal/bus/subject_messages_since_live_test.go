//go:build natslive

// The leader-answered read by stored time of one subject filter of any stream
// (subject_messages_since.go), against the in-process nats-server v2.15.1 packages/envoy/go.mod
// links. Fan-out's backfill reads the authority records a backfilled repository event needs from
// a stored time with it, and Verification checks of fan-out rely on that read, so the file sits
// behind the natslive tag.

package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

// NextBySubjectSince answers the first message on a wildcard filter that the stream stored at or
// after a time, passing over the messages of other subjects stored between, with one stream
// message get naming start_time and next_by_subj and no direct get, although the stream is
// AllowDirect; past the filter's last stored time it is jetstream.ErrMsgNotFound; and an empty
// filter is refused before anything is sent.
func TestNextBySubjectSinceReadsTheFirstMessageStoredAtOrAfterATimeOnAFilter(t *testing.T) {
	t.Parallel()
	const stream = "SUBJECT_SINCE"
	const filter = "catchup.authority.>"
	js := subjectStream(t, stream, "catchup.>")
	ctx := testwait.Context(t)
	first := storeMessage(t, js, "catchup.authority.acme.a", nil, "a1")
	other := storeMessage(t, js, "catchup.context.ses_a.ctx_1", nil, "another family")
	second := storeMessage(t, js, "catchup.authority.acme.b", nil, "b1")
	third := storeMessage(t, js, "catchup.authority.acme.a", nil, "a2")
	stored := map[uint64]time.Time{}
	for _, seq := range []uint64{first, other, second, third} {
		message, err := NextBySubject(ctx, js, stream, ">", seq)
		if err != nil || message.Sequence != seq {
			t.Fatalf("read the message at %d: %v, %v", seq, message, err)
		}
		stored[seq] = message.Time
	}
	requests := watchAPIRequests(t, js.Conn())

	for _, row := range []struct {
		name    string
		since   time.Time
		want    uint64
		subject string
		data    string
	}{
		{"a time before the first message", stored[first].Add(-time.Hour), first, "catchup.authority.acme.a", "a1"},
		{"the first message's stored time", stored[first], first, "catchup.authority.acme.a", "a1"},
		{"just after the first message: the other family's message passed over", stored[first].Add(time.Nanosecond), second, "catchup.authority.acme.b", "b1"},
		{"the other family's stored time", stored[other], second, "catchup.authority.acme.b", "b1"},
		{"the last message's stored time", stored[third], third, "catchup.authority.acme.a", "a2"},
	} {
		message, err := NextBySubjectSince(ctx, js, stream, filter, row.since)
		if err != nil {
			t.Fatalf("NextBySubjectSince(%s, %s), %s: %v", filter, row.since, row.name, err)
		}
		if message.Sequence != row.want || message.Subject != row.subject || string(message.Data) != row.data || !message.Time.Equal(stored[row.want]) {
			t.Errorf("NextBySubjectSince(%s), %s = %s at %d holding %q stored %s; want %s at %d holding %q stored %s",
				filter, row.name, message.Subject, message.Sequence, message.Data, message.Time, row.subject, row.want, row.data, stored[row.want])
		}
		requests.requireOneMessageGet(t, stream, map[string]any{"start_time": row.since.UTC().Format(time.RFC3339Nano), "next_by_subj": filter})
	}

	after := stored[third].Add(time.Nanosecond)
	if message, err := NextBySubjectSince(ctx, js, stream, filter, after); !errors.Is(err, jetstream.ErrMsgNotFound) {
		t.Fatalf("NextBySubjectSince(%s) past the filter's last stored time = %v, %v; want jetstream.ErrMsgNotFound", filter, message, err)
	}
	requests.requireOneMessageGet(t, stream, map[string]any{"start_time": after.UTC().Format(time.RFC3339Nano), "next_by_subj": filter})

	if message, err := NextBySubjectSince(ctx, js, stream, "", stored[first]); !errors.Is(err, ErrInvalidSubject) {
		t.Fatalf("NextBySubjectSince(\"\") = %v, %v; want ErrInvalidSubject", message, err)
	}
	if directGets, messageGets := requests.sent(t); len(directGets)+len(messageGets) != 0 {
		t.Errorf("NextBySubjectSince with an empty filter sent %d requests, want none", len(directGets)+len(messageGets))
	}
}
