package bus_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	unopenableGuardWriter = "unreadable_block_test"
	unopenableSendSession = "ses_direct_unopenable"
)

type unopenableBlock struct {
	path               string
	ended, held, spans string
	message, origin    string
	lane, cursor       string
	cursorAt           uint64
	kept               []bus.KeptPosition
	first, holds       uint64
	url                string
}

func startUnopenableBlock(t *testing.T) unopenableBlock {
	t.Helper()
	bus.SkipAsRoot(t)
	server, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), MaxBytes: 100_000, Storage: natsgo.FileStorage}); err != nil {
		t.Fatalf("create %s: %v", bus.Stream, err)
	}
	blocks := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", bus.Stream, "msgs")
	store := func(subject string, size int) uint64 {
		t.Helper()
		ack, err := js.Publish(subject, make([]byte, size), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("store on %s: %v", subject, err)
		}
		return ack.Sequence
	}
	filler := unreadableSubject()
	rollTo := func(block string) {
		t.Helper()
		for range 8 {
			if _, err := os.Stat(filepath.Join(blocks, block)); err == nil {
				return
			}
			store(filler, 10_000)
		}
		t.Fatalf("%s has not rolled to block %s", bus.Stream, block)
	}
	b := unopenableBlock{path: filepath.Join(blocks, "2.blk"), ended: unreadableSubject(), held: unreadableSubject(), spans: unreadableSubject(), message: uuid.NewString(), lane: bus.KeptRoleSubject(nextKeptRole), cursor: bus.KeptRoleCursorSubject(nextKeptRole), url: url}
	b.origin = bus.DirectSendReceiptPrefix + "origin." + unopenableSendSession + "." + b.message + ".1"
	keep := func() {
		t.Helper()
		stored, err := js.GetMsg(bus.Stream, store(b.lane, 1), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("read back the message kept on %s: %v", b.lane, err)
		}
		b.kept = append(b.kept, bus.KeptPosition{Sequence: stored.Sequence, Stored: stored.Time})
	}
	store(b.ended, 1)
	keep()
	rollTo("2.blk")
	b.first = store(b.spans, 1)
	b.holds = store(b.held, 1)
	store(b.origin, 1)
	keep()
	b.cursorAt = store(b.cursor, 1)
	rollTo("3.blk")
	store(b.spans, 1)
	keep()
	server.Stop(t)
	bus.MakeUnopenable(t, b.path)
	server.Start(t)
	return b
}

func (b unopenableBlock) requireUnreadAnswers(t *testing.T) {
	t.Helper()
	conn := testnats.Connect(t, b.url)
	answered := func(request string) string {
		t.Helper()
		answer, err := conn.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.MSG.GET."+bus.Stream, []byte(request))
		if err != nil {
			t.Fatalf("ask for %s: %v", request, err)
		}
		var got struct {
			Error natsgo.APIError `json:"error"`
		}
		if err := json.Unmarshal(answer.Data, &got); err != nil {
			t.Fatalf("decode %q: %v", answer.Data, err)
		}
		notFound := got.Error.Code == http.StatusNotFound && got.Error.ErrorCode == natsgo.JSErrCodeMessageNotFound
		storeFailed := got.Error.Code == http.StatusInternalServerError && got.Error.ErrorCode == 10051
		if !notFound && !storeFailed {
			t.Fatalf("the server answers %s, for a message in a block it cannot open, with %q, want 404 with err_code 10037 or 500 with err_code 10051", request, answer.Data)
		}
		return fmt.Sprintf("%d/%d", got.Error.Code, got.Error.ErrorCode)
	}
	t.Logf("in a block it cannot open the server answers a read by number with %s, a search with %s, a read of a subject's last message with %s",
		answered(fmt.Sprintf(`{"seq":%d}`, b.first)), answered(fmt.Sprintf(`{"seq":%d,"next_by_subj":%q}`, b.first, b.spans)), answered(fmt.Sprintf(`{"last_by_subj":%q}`, b.held)))
}

func TestAMessageInABlockTheServerCannotOpenIsUnreadableAndCountsOnce(t *testing.T) {
	t.Parallel()
	block := startUnopenableBlock(t)
	block.requireUnreadAnswers(t)
	reads := bustest.StartUnreadableReads(t, block.url)
	registry := metrics.New()
	counter := bus.RegisterUnreadableSubjects(registry)
	client, err := bus.Connect([]string{reads.URL()}, bus.WithUnreadableSubjects(counter, unreadableReadsWriter))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	guard := bus.JetStreamAPI{Requests: testnats.Connect(t, reads.URL()), Unreadable: counter}
	counted := func() int64 {
		return bus.UnreadableCount(t, registry, bus.Stream, unreadableReadsWriter) + bus.UnreadableCount(t, registry, bus.Stream, unopenableGuardWriter)
	}
	since := time.Now().Add(-time.Hour)

	readers := append(slices.Clone(storedReads),
		storedRead{"StoredMessageAt", bustest.SequenceRead, false, func(ctx context.Context, client *bus.Client, subject string, from uint64, _ time.Time) (uint64, error) {
			stored, err := client.StoredMessageAt(ctx, subject, from)
			return stored.Sequence, err
		}},
		storedRead{"StoredCopyAt with the copy's subject named last", bustest.NextRead, false, func(ctx context.Context, client *bus.Client, subject string, from uint64, _ time.Time) (uint64, error) {
			stored, err := client.StoredCopyAt(ctx, from, block.ended, subject)
			return stored.Sequence, err
		}},
		storedRead{"ReadSubject", bustest.LastRead, true, func(ctx context.Context, _ *bus.Client, subject string, _ uint64, _ time.Time) (uint64, error) {
			read, err := bus.ReadSubject(ctx, guard, bus.Stream, subject, unopenableGuardWriter)
			return read.Seq, err
		}},
		storedRead{"LastValue", bustest.LastRead, true, func(ctx context.Context, _ *bus.Client, subject string, _ uint64, _ time.Time) (uint64, error) {
			value, err := bus.LastValue(ctx, guard, bus.Stream, subject, unopenableGuardWriter)
			return value.Seq, err
		}})
	for _, reader := range readers {
		subject := block.held
		if reader.kind != bustest.LastRead {
			subject = block.spans
		}
		named := subject
		if reader.kind == bustest.SequenceRead {
			named = ""
		}
		for _, answers := range []struct {
			name     string
			notFound int
		}{
			{"answered by the server", 0},
			{"with its first read not found", 1},
			{"with its second read not found", 2},
		} {
			t.Run(reader.name+" "+answers.name, func(t *testing.T) {
				t.Cleanup(func() {
					reads.Before(nil)
					reads.Heal()
				})
				sent := 0
				reads.Before(func(read bustest.StoredRead) {
					if read.Kind != reader.kind || read.Subject != named {
						return
					}
					if sent++; sent == answers.notFound-1 {
						reads.Fail(reader.kind, named, 1)
					}
				})
				if answers.notFound == 1 {
					reads.Fail(reader.kind, named, 1)
				}
				before := counted()
				seq, err := reader.read(testwait.Context(t), client, subject, block.first, since)
				if got := counted() - before; got != 1 {
					t.Errorf("%s counted %d unreadable subjects and answered %v; want one counted", reader.name, got, err)
				}
				requireUnreadable(t, reader.name, seq, err, subject)
			})
		}
	}

	for _, reader := range []struct {
		name string
		want error
		read func(ctx context.Context) error
	}{
		{"NextValue", bus.ErrNoMessage, func(ctx context.Context) error {
			_, err := bus.NextValue(ctx, guard, bus.Stream, block.spans, block.first)
			return err
		}},
		{"StoredCopyAt with no subject named", natsgo.ErrMsgNotFound, func(ctx context.Context) error {
			_, err := client.StoredCopyAt(ctx, block.first)
			return err
		}},
		{"StoredMessageExists", nil, func(ctx context.Context) error {
			exists, err := client.StoredMessageExists(ctx, block.first)
			if exists {
				return errors.New("it answers that the message exists")
			}
			return err
		}},
		{"FirstStoredAfter", nil, func(ctx context.Context) error {
			published, found, err := client.FirstStoredAfter(ctx, block.first-1, []string{block.spans})
			if found {
				return fmt.Errorf("it found a message of %s", published)
			}
			return err
		}},
	} {
		t.Run(reader.name+" answers that it got none", func(t *testing.T) {
			before := counted()
			err := reader.read(testwait.Context(t))
			if got := counted() - before; !errors.Is(err, reader.want) || errors.Is(err, bus.ErrUnreadableSubject) || got != 0 {
				t.Errorf("%s of a message in a block the server cannot open = %v with %d counted; want %v, uncounted", reader.name, err, got, reader.want)
			}
		})
	}

	t.Run("a search past the end of its subject", func(t *testing.T) {
		before := counted()
		stored, err := client.NextStoredMessage(testwait.Context(t), block.ended, block.first)
		if got := counted() - before; !errors.Is(err, natsgo.ErrMsgNotFound) || errors.Is(err, bus.ErrUnreadableSubject) || got != 0 {
			t.Errorf("NextStoredMessage past its subject's end, from a block the server cannot open = %+v, %v with %d counted; want nats.ErrMsgNotFound, uncounted", stored, err, got)
		}
	})

	t.Run("a block that opens for the second read", func(t *testing.T) {
		t.Cleanup(func() { reads.Before(nil) })
		sent := 0
		reads.Before(func(read bustest.StoredRead) {
			if read.Kind != bustest.LastRead || read.Subject != block.held {
				return
			}
			if sent++; sent == 2 {
				bus.RestorePermissions(t, block.path)
			}
		})
		before := counted()
		seq, err := client.LastStoredSequence(testwait.Context(t), block.held)
		if got := counted() - before; err != nil || seq != block.holds || got != 0 {
			t.Errorf("LastStoredSequence of a block that opens for its second read = %d, %v with %d counted; want %d, uncounted", seq, err, got, block.holds)
		}
	})
}

func TestAMessageThatLeavesAfterItsBlockCouldNotOpenIsAbsent(t *testing.T) {
	t.Parallel()
	block := startUnopenableBlock(t)
	block.requireUnreadAnswers(t)
	js, err := testnats.Connect(t, block.url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream beside the relay: %v", err)
	}
	var leaves atomic.Bool
	infos := testnats.StartPublishRewriteRelayOn(t, block.url, "$JS.API.STREAM.INFO."+bus.Stream, func(request []byte) ([]byte, error) {
		if leaves.CompareAndSwap(true, false) {
			bus.RestorePermissions(t, block.path)
			if err := js.DeleteMsg(bus.Stream, block.first); err != nil {
				t.Errorf("remove the message at %d before the leader's state is read: %v", block.first, err)
			}
		}
		return request, nil
	})
	registry := metrics.New()
	client, err := bus.Connect([]string{infos.URL()}, bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), unreadableReadsWriter))
	if err != nil {
		t.Fatalf("connect through the state's relay: %v", err)
	}
	t.Cleanup(client.Close)
	leaves.Store(true)
	stored, err := client.StoredMessageAt(testwait.Context(t), block.spans, block.first)
	if got := bus.UnreadableCount(t, registry, bus.Stream, unreadableReadsWriter); !errors.Is(err, natsgo.ErrMsgNotFound) || errors.Is(err, bus.ErrUnreadableSubject) || got != 0 {
		t.Errorf("StoredMessageAt of a message that left after its block could not open = %+v, %v with %d counted; want nats.ErrMsgNotFound, uncounted", stored, err, got)
	}
}

func TestAKeptWalkFindsItsWayPastABlockTheServerCannotOpen(t *testing.T) {
	t.Parallel()
	block := startUnopenableBlock(t)
	client, err := bus.Connect([]string{block.url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	before, inside, behind := block.kept[0].Sequence, block.kept[1].Sequence, block.kept[2].Sequence
	if stored, err := client.NextKeptOfAnyRole(ctx, before+1); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the search from behind the message at %d answered the one at %d (%v), want bus.ErrUnreadableSubject", before, stored.Sequence, err)
	}

	through, err := client.UnreadKeptThrough(ctx, before+1, behind)

	if err != nil || through < inside || through >= behind {
		t.Fatalf("the server answers no search from %d through %d (%v), want an end at or behind the message at %d in the block and before the one at %d", before+1, through, err, inside, behind)
	}
	if stored, err := client.NextKeptOfAnyRole(ctx, through+1); err != nil || stored.Sequence != behind {
		t.Errorf("the search from behind the block, at %d, answered the message at %d (%v), want the one at %d", through+1, stored.Sequence, err, behind)
	}
	count, err := client.CountKept(ctx)
	if err != nil || count.Subjects[block.lane] != 3 {
		t.Errorf("the server counts %d messages on %s (%v), want 3, the one in the block among them", count.Subjects[block.lane], block.lane, err)
	}
	bus.RestorePermissions(t, block.path)
	if answers, err := client.AnswersKeptSearch(ctx, before+1); err != nil || !answers {
		t.Errorf("once the block opens the server answers a search from %d: %t (%v), want an answer", before+1, answers, err)
	}
}

func TestAWriteThatExpectsNoCursorLandsBehindOneInABlockTheServerCannotOpen(t *testing.T) {
	t.Parallel()
	block := startUnopenableBlock(t)
	client, err := bus.Connect([]string{block.url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	if read, err := client.ReadKeptRoleCursorAt(ctx, nextKeptRole, block.cursor); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the cursor at %d, in a block that the server cannot open, read as %+v (%v), want bus.ErrUnreadableSubject", block.cursorAt, read, err)
	}

	stored, err := client.PublishCursorAt(ctx, block.cursor, []byte(`{"kept":1}`), 0)

	if err != nil || stored <= block.kept[2].Sequence {
		t.Fatalf("a write that expects no cursor is stored at %d (%v), want it behind the message at %d: the server answers as for a lane with none", stored, err, block.kept[2].Sequence)
	}
	if read, err := client.ReadKeptRoleCursorAt(ctx, nextKeptRole, block.cursor); err != nil || read.Sequence != stored || read.Cursor.Kept != 1 {
		t.Errorf("the lane's cursor read as %+v (%v), want the one at %d", read, err, stored)
	}
	again, err := client.PublishCursorAt(ctx, block.cursor, []byte(`{"kept":2}`), 0)
	if named := bus.NamedLastSequence(err); !errors.Is(err, bus.ErrCursorMoved) || named != stored {
		t.Errorf("a second write that expects no cursor is stored at %d (%v), and the refusal names %d; want it refused with the cursor at %d", again, err, named, stored)
	}
}

func TestARefusalNamesTheSequenceOfTheNewestMessageOrNone(t *testing.T) {
	t.Parallel()
	subject := bus.KeptRoleCursorSubject(nextKeptRole)
	url, _ := testnats.StartRefusingAtZero(t, subject)
	client := bustest.HeldClient(t, url)
	_, err := client.PublishCursorAt(testwait.Context(t), subject, []byte("{}"), 0)
	if named := bus.NamedLastSequence(err); named != 0 || !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Errorf("a refusal at sequence 0 (%v) names %d, want none and bus.ErrUnreadableSubject", err, named)
	}
	if named := bus.NamedLastSequence(errors.New("wrong last sequence: 7")); named != 0 {
		t.Errorf("an error that is no refusal of the stream names %d, want none", named)
	}
}

func TestAnUnreadableMessageIsReportedOnceByWhoeverAskedToReportIt(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	s := newUnreadableStream(t, bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), unreadableReadsWriter))
	ctx, lane := testwait.Context(t), bus.KeptRoleSubject(nextKeptRole)
	first := s.storeOne(t, lane)
	s.storeOne(t, lane)
	last := s.storeOne(t, lane)
	s.reads.Block(t, bus.KeptGap{From: first + 1, Through: first + 1})
	counted := func(what string, want int64) {
		t.Helper()
		if got := bus.UnreadableCount(t, registry, bus.Stream, unreadableReadsWriter); got != want {
			t.Errorf("%s left the count of unreadable subjects at %d, want %d", what, got, want)
		}
	}
	_, err := s.client.NextKeptOfAnyRole(bus.WithUnreadableUnreported(ctx), first+1)
	unread, ok := errors.AsType[*bus.UnreadableSubjectError](err)
	if !ok {
		t.Fatalf("the search from %d answered %v, want an UnreadableSubjectError", first+1, err)
	}
	counted("a search whose caller reports it", 0)
	unread.Report()
	unread.Report()
	counted("its report, twice", 1)
	if _, _, err := s.client.NextKeptMessageWithin(ctx, lane, first, bus.KeptSearch{}, last, last); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the limited search answered %v, want bus.ErrUnreadableSubject", err)
	}
	counted("a limited search that stopped at the block", 1)
	if _, _, err := s.client.NextKeptMessage(ctx, lane, first, bus.KeptSearch{}); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the search with no limit answered %v, want bus.ErrUnreadableSubject", err)
	}
	counted("a search with no limit that stopped at the block", 2)
}

func TestAWaitForADirectSendRecordInABlockTheServerCannotOpenGoesOnToItsEndRead(t *testing.T) {
	t.Parallel()
	block := startUnopenableBlock(t)
	block.requireUnreadAnswers(t)
	const wait, poll = time.Second, 25 * time.Millisecond
	fake := clocktest.New(time.Now())
	reads := bustest.StartUnreadableReads(t, block.url)
	registry := metrics.New()
	client, err := bus.Connect([]string{reads.URL()}, bus.WithClock(fake), bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), unreadableReadsWriter))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.LastRead && read.Subject == block.origin && !read.NoHeader {
			fake.Advance(poll)
		}
	})
	ctx, cancel := fake.WithTimeout(testwait.Context(t), wait)
	defer cancel()
	end := fake.Now().Add(wait)
	at, eventID, err := client.DirectSendReceivedAt(storedWaitDeadline{Context: ctx, clock: fake, end: end}, unopenableSendSession, block.message, 1, uuid.NewString(), rand.Text())
	if got := bus.UnreadableCount(t, registry, bus.Stream, unreadableReadsWriter); !errors.Is(err, bus.ErrUnreadableSubject) || !at.IsZero() || eventID != "" || got != 1 {
		t.Errorf("the wait for a record in a block the server cannot open answered %v, %q, %v with %s of its %s left and %d counted; want bus.ErrUnreadableSubject from its end read, counted once", at, eventID, err, end.Sub(fake.Now()), wait, got)
	}
}

func TestAKeptSearchBeginsAgainWhereTheServerCannotReadItsWitness(t *testing.T) {
	t.Parallel()
	block := startUnopenableBlock(t)
	block.requireUnreadAnswers(t)
	client, err := bus.Connect([]string{block.url})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	leader, err := client.StreamLeader(ctx)
	if err != nil || leader.Name == "" {
		t.Fatalf("read the stream's leader = %+v, %v; want its name, without which no search goes on from another", leader, err)
	}
	first, witness := block.kept[0], block.kept[1]
	after := first.Sequence - 1
	stored, _, err := client.NextKeptMessage(ctx, block.lane, after, bus.KeptSearch{After: after, Through: first.Sequence, Witness: witness, Leader: leader})
	if err != nil || stored.Sequence != first.Sequence {
		t.Errorf("the search past %d whose witness at %d the server cannot read found the message at %d (%v), want it to begin again and find the one at %d", after, witness.Sequence, stored.Sequence, err, first.Sequence)
	}
}
