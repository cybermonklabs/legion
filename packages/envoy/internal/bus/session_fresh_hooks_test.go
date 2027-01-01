//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestNoConsumerNameIsCreatedTwice(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	t.Run("the fresh mode", func(t *testing.T) {
		owner, consumers, _ := freshSessionConsumersOnStream(t)
		spyConn := testnats.Connect(t, testnats.URL(t))
		t.Cleanup(spyConn.Close)
		spy := spyOnConsumerCalls(t, spyConn)
		const session = "ses_spy_fresh"
		agent := contracts.LegacyAgentSubject(session)
		filters := []string{agent}
		publishStored(t, owner, agent, "one")
		var start SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			start, err = consumers.Ensure(ctx, session, filters, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			pull := pullSessionNamed(t, consumers, session, start.Name, PullRequeued(2))
			next(t, pull)
			waitForAckPending(t, consumers, session, 1)
			if err := madeAgainOnceBack(ctx, func() (err error) {
				start, err = consumers.RestartAtFloor(ctx, session, filters)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		pull := pullSessionNamed(t, consumers, session, start.Name, PullRequeued(2))
		next(t, pull)
		waitForAckPending(t, consumers, session, 1)
		consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.RestartAtFloor(ctx, session, filters)
			return err
		}); err == nil {
			t.Fatal("the faulted restart succeeded")
		}
		consumers.SetCreateFault(nil)
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.RestartAtFloor(ctx, session, filters)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Delete(ctx, session, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Ensure(ctx, session, filters, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		spy.settle(t, spyConn)
		repeated, fixed := spy.sawTwice()
		if repeated != "" || len(fixed) != 0 {
			t.Fatalf("the fresh mode sent %q to create twice and created the fixed names %v", repeated, fixed)
		}
		spy.mu.Lock()
		creates := len(spy.creates)
		spy.mu.Unlock()
		if creates < 6 {
			t.Fatalf("the spy saw %d creates, want at least 6: it heard too little to judge", creates)
		}
	})
}

func TestAFreshRestartCreatesAnOpenReplacesCandidateAtItsSavedStartAfterTheServerRemovedTheCurrent(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_fresh_restart_open_replace"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}
	first := publishStored(t, owner, agent, "one")
	var created SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		created, err = consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil || !created.Created {
		t.Fatalf("Ensure = %+v, %v; want the session's consumer created", created, err)
	}
	pull := pullSessionNamed(t, consumers, session, created.Name, PullRequeued(2))
	if msg := next(t, pull); msg.StreamSeq != first {
		t.Fatalf("the session's consumer delivered %d, want %d", msg.StreamSeq, first)
	}
	waitForAckPending(t, consumers, session, 1)

	consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
	var faulted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		faulted, err = consumers.RestartAtFloor(ctx, session, filters)
		return err
	}); err == nil {
		t.Fatalf("the faulted restart = %+v, want its create's error", faulted)
	}
	record := selectionRecord(t, store, session)
	if op := record.Op; op == nil || op.Kind != consumernames.OpReplace || op.Old != created.Name || op.StartPending || record.Start != first {
		t.Fatalf("record after the faulted restart %+v, want an open replace of %s with the start %d saved", record, created.Name, first)
	}
	saved := record.Start
	if err := owner.JS().DeleteConsumer(Stream, created.Name); err != nil {
		t.Fatalf("the server's removal of %s: %v", created.Name, err)
	}
	consumers.SetCreateFault(nil)

	var restarted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		restarted, err = consumers.RestartAtFloor(ctx, session, filters)
		return err
	}); err != nil {
		t.Fatalf("the restart after the server removed %s: %v", created.Name, err)
	}
	if !restarted.Created || restarted.Name == created.Name || restarted.StartSeq != saved {
		t.Fatalf("RestartAtFloor = %+v, want a fresh name in place of %s created at the saved start %d", restarted, created.Name, saved)
	}
	if record := selectionRecord(t, store, session); record.Current != restarted.Name || record.Op != nil {
		t.Fatalf("record %+v, want %s current with no op", record, restarted.Name)
	}
	again := pullSessionNamed(t, consumers, session, restarted.Name)
	if msg := next(t, again); msg.StreamSeq != first {
		t.Fatalf("the replacement %s first delivered %d, want the unacknowledged %d", restarted.Name, msg.StreamSeq, first)
	}
}

// A fresh Delete of a consumer that still owes its session messages answers what the fixed mode's
// Delete answers: the floor it recorded, that it deleted the consumer, and what the consumer owed,
// the messages it delivered that await an acknowledgement and those it had yet to deliver, from
// the info its floor was read from: the delete's own read, or the caller's listed info. The listener
// counts those messages expired, session_gone, only on that answer (cmd/listener deleteConsumer).
// A Delete that then finds no current answers no deletion and nothing owed. A Delete whose own
// delete went unanswered leaves its operation open, and the next Delete, whose Step 0 deletes the
// consumer, answers that delete as its own, as the fixed mode's next Delete deletes a consumer the
// failed one left. A fresh mode that dropped this evidence answers Deleted unset and nothing owed
// for the delete that took them.
func TestAFreshDeleteOfAConsumerThatOwesMessagesReportsTheDeleteAndWhatItOwed(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	ctx := context.Background()
	owing := func(t *testing.T, session string) (string, *jetstream.ConsumerInfo) {
		t.Helper()
		agent := contracts.LegacyAgentSubject(session)
		created, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		if err != nil || !created.Created {
			t.Fatalf("Ensure = %+v, %v; want the session's consumer created", created, err)
		}
		stored := []uint64{publishStored(t, owner, agent, "owed 1"), publishStored(t, owner, agent, "owed 2")}
		pull := pullSessionNamed(t, consumers, session, created.Name)
		for _, owed := range stored {
			if msg := next(t, pull); msg.StreamSeq != owed {
				t.Fatalf("the session's consumer delivered %d, want %d", msg.StreamSeq, owed)
			}
		}
		waitForAckPending(t, consumers, session, len(stored))
		pull.Stop()
		publishStored(t, owner, agent, "owed 3")
		var info *jetstream.ConsumerInfo
		waitUntil(t, "the consumer of "+session+" to owe all three messages", func() (bool, string) {
			info = consumerInfo(t, consumers, session)
			return info.NumPending+uint64(info.NumAckPending) == 3, fmt.Sprintf("it owes %d pending and %d awaiting an ack", info.NumPending, info.NumAckPending)
		})
		return created.Name, info
	}

	t.Run("its own read", func(t *testing.T) {
		t.Parallel()
		const session = "ses_fresh_delete_owed_read"
		name, info := owing(t, session)
		deleted, err := consumers.Delete(ctx, session, nil)
		if want := (SessionConsumerDelete{Floor: 0, CreatedAt: info.Created, Deleted: true, Owed: 3}); err != nil || differ(deleted, want) {
			t.Fatalf("the fresh Delete of a consumer that acked nothing and owes three messages = %+v, %v; want %+v", deleted, err, want)
		}
		if _, err := owner.JS().ConsumerInfo(Stream, name); !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Fatalf("the deleted consumer %s: %v, want it gone", name, err)
		}
		if record := selectionRecord(t, store, session); record.Current != "" || record.Op != nil {
			t.Fatalf("record after the delete %+v, want no current and no op", record)
		}
		if deleted, err := consumers.Delete(ctx, session, nil); err != nil || differ(deleted, SessionConsumerDelete{}) {
			t.Fatalf("a second fresh Delete, with no current = %+v, %v; want nothing deleted, nothing owed and no error", deleted, err)
		}
	})

	t.Run("the caller's listed info", func(t *testing.T) {
		t.Parallel()
		const session = "ses_fresh_delete_owed_listed"
		name, info := owing(t, session)
		deleted, err := consumers.Delete(ctx, session, info)
		if want := (SessionConsumerDelete{Floor: 0, CreatedAt: info.Created, Deleted: true, Owed: 3}); err != nil || differ(deleted, want) {
			t.Fatalf("the fresh Delete handed the listed info of a consumer that owes three messages = %+v, %v; want %+v", deleted, err, want)
		}
		if _, err := owner.JS().ConsumerInfo(Stream, name); !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Fatalf("the deleted consumer %s: %v, want it gone", name, err)
		}
		if deleted, err := consumers.Delete(ctx, session, info); err != nil || differ(deleted, SessionConsumerDelete{}) {
			t.Fatalf("a fresh Delete handed the info of a consumer since deleted = %+v, %v; want nothing deleted, nothing owed and no error", deleted, err)
		}
	})

	t.Run("an earlier delete left open", func(t *testing.T) {
		t.Parallel()
		const session = "ses_fresh_delete_owed_open"
		name, info := owing(t, session)
		consumers.SetDeleteSendFault(func(consumer string) error {
			if consumer == name {
				return errors.New("the delete's request was lost")
			}
			return nil
		})
		_, err := consumers.Delete(ctx, session, nil)
		consumers.SetDeleteSendFault(nil)
		if !errors.Is(err, errDeleteUnanswered) {
			t.Fatalf("the fresh Delete whose request was lost = %v, want %v", err, errDeleteUnanswered)
		}
		if record := selectionRecord(t, store, session); record.Op == nil || record.Op.Kind != consumernames.OpDelete || record.Op.Old != name {
			t.Fatalf("record after the lost delete %+v, want the delete of %s open", record, name)
		}
		deleted, err := consumers.Delete(ctx, session, nil)
		if want := (SessionConsumerDelete{Floor: 0, CreatedAt: info.Created, Deleted: true, Owed: 3}); err != nil || differ(deleted, want) {
			t.Fatalf("the next fresh Delete, whose Step 0 deletes the consumer the lost delete left = %+v, %v; want %+v", deleted, err, want)
		}
		if _, err := owner.JS().ConsumerInfo(Stream, name); !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Fatalf("the deleted consumer %s: %v, want it gone", name, err)
		}
	})
}
