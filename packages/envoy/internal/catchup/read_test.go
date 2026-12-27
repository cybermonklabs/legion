package catchup

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestAPageFiltersSinceBeforeEligibilityAndDropsExcludedPayloads(t *testing.T) {
	at := time.Unix(1_700_000_000, 0).UTC()
	messages := []bus.SubjectMessage{
		{Subject: "notifications.test.read", Sequence: 1, Time: at.Add(-time.Second), Data: make([]byte, 8192)},
		{Subject: "notifications.test.read", Sequence: 2, Time: at, Data: []byte(`{"excluded":true}`)},
		{Subject: "notifications.test.read", Sequence: 3, Time: at, Data: []byte(`{"kept":3}`)},
		{Subject: "notifications.test.read", Sequence: 4, Time: at.Add(time.Second), Data: []byte(`{"kept":4}`)},
	}
	conn := &bus.Client{}
	t.Cleanup(conn.AnswerStreamReadsForTest(func(read bus.StreamRead, _ func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream != bus.Stream || read.Subject != "notifications.test.read" || read.Seq < 1 || read.Seq > uint64(len(messages)) {
			t.Fatalf("unexpected page read %+v", read)
		}
		return messages[read.Seq-1], nil
	}))
	s := &Service{store: conn}
	var decided []uint64
	r := pageRead{stream: bus.Stream, subject: "notifications.test.read", start: readStart{since: at}, max: 2, keep: func(msg bus.SubjectMessage) bool {
		decided = append(decided, msg.Sequence)
		return msg.Sequence != 2
	}}
	items, passed, _, err := s.readPass(context.Background(), r, true, 0, 4, 4096, nil, nil)
	if err != nil || passed != 4 {
		t.Fatalf("page pass passed through %d (%v), want through sequence 4", passed, err)
	}
	if !slices.Equal(decided, []uint64{2, 3, 4}) || len(items) != 3 {
		t.Fatalf("page decided %v and retained %d candidates, want only rows at or after since", decided, len(items))
	}
	if items[0].kept || items[0].item.Envelope != nil {
		t.Fatalf("excluded row retained its payload: %+v", items[0])
	}
	page, heldBack, err := takePage(r, items, 0, passed, 4096)
	var got []uint64
	for _, msg := range page.Messages {
		got = append(got, msg.Seq)
	}
	if err != nil || heldBack != 1 || !slices.Equal(got, []uint64{3, 4}) || page.NextSeq != 4 {
		t.Fatalf("page returned %v, held back %d, cursor %d (%v), want [3 4], one withheld row and cursor 4", got, heldBack, page.NextSeq, err)
	}
}
