//go:build natslive

package bus

import (
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAReaderIncludesAdditionalSubjectsWithoutOverlappingFilters(t *testing.T) {
	t.Parallel()
	const stream = "READER_SUBJECTS"
	_, uri := testnats.Start(t)
	client, js := streamOn(t, uri, jetstream.StreamConfig{Name: stream, Subjects: []string{"mailbox.>"}, Storage: jetstream.MemoryStorage})
	first := storeMessage(t, js, "mailbox.ses_a.ctx_1", nil, "own")
	storeMessage(t, js, "mailbox.ses_b.ctx_2", nil, "excluded")
	witness := storeMessage(t, js, "mailbox.ses_b.ctx_1", nil, "witness")
	for _, filter := range []string{"mailbox.ses_a.*", "mailbox.ses_a.ctx_1"} {
		reader, err := client.OpenReader(testwait.Context(t), stream, filter, first,
			WithReaderSubjects("mailbox.ses_a.ctx_1", "mailbox.ses_b.ctx_1", "mailbox.ses_b.ctx_1"))
		if err != nil {
			t.Fatalf("open the union of %s and literal subjects: %v", filter, err)
		}
		var got []uint64
		for len(got) < 2 {
			batch, _, err := reader.Next(testwait.Context(t), 1)
			if err != nil {
				t.Fatalf("read the union: %v", err)
			}
			got = append(got, sequencesOf(batch)...)
		}
		if !slices.Equal(got, []uint64{first, witness}) {
			t.Errorf("read %v; want the own copy %d and the witness %d once each", got, first, witness)
		}
		if err := reader.Close(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []string{"", "mailbox.*.ctx_1", "mailbox.>"} {
		if _, err := client.OpenReader(testwait.Context(t), stream, "mailbox.ses_a.*", 0, WithReaderSubjects(invalid)); !errors.Is(err, ErrInvalidSubject) {
			t.Errorf("an additional nonliteral subject %q: %v; want ErrInvalidSubject", invalid, err)
		}
	}
}
