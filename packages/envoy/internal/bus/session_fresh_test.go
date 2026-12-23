package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// freshSessionConsumersOnStream is the shared server's stream in the test's own account, the
// selection bucket with its sentinel saying the cutover is done (consumernames.CreateSessionBucket,
// as the operator's create-bucket writes it), and SessionConsumers in the fresh mode beside it.
// The create is made under the shared wait's context (testwait.Context): with no deadline its
// requests take nats.go's five seconds and its wait for the new stream createBucketWait's thirty.
func freshSessionConsumersOnStream(t *testing.T) (*Client, *SessionConsumers, *consumernames.KVStore) {
	t.Helper()
	owner, consumers, conn := freshSessionConsumersWithoutBucket(t)
	store, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1})
	if err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	return owner, consumers, store
}

// freshSessionConsumersWithoutBucket is freshSessionConsumersOnStream with no selection bucket, and
// a plain connection of the test's own to the server. Both clients are built through answered, as
// sessionConsumersOnStream's are, so, while the test's give-up is still ahead, their request wait
// (WithRequestWait) and start hang guard are the time left to that give-up, not the bus's ten
// seconds and 36 s.
func freshSessionConsumersWithoutBucket(t *testing.T) (*Client, *SessionConsumers, *natsgo.Conn) {
	t.Helper()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithConsumerNames(consumernames.ModeFresh))...)
	if err != nil {
		t.Fatalf("connect session consumers in the fresh mode: %v", err)
	}
	t.Cleanup(consumers.Close)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	return owner, consumers, conn
}

// streamConsumers names every consumer of the stream.
func streamConsumers(t *testing.T, owner *Client) []string {
	t.Helper()
	var names []string
	for name := range owner.JS().ConsumerNames(Stream) {
		names = append(names, name)
	}
	return names
}

// selectionRecord reads sessionID's selection record, under the shared wait's context
// (testwait.Context) rather than the five seconds the store bounds a read with no deadline by.
func selectionRecord(t *testing.T, store *consumernames.KVStore, sessionID string) consumernames.Record {
	t.Helper()
	record, _, err := store.Read(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the selection record of %s: %v", sessionID, err)
	}
	return record
}

// The fixed mode is the default: it creates today's s-<session id> and reads no selection bucket,
// which the server here does not hold.
func TestTheFixedModeIsTheDefaultAndReadsNoSelectionBucket(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	if consumers.Fresh() {
		t.Fatal("SessionConsumers connected with no mode runs the fresh mode")
	}
	ctx := testwait.Context(t)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, "ses_fixed_default", []string{contracts.LegacyAgentSubject("ses_fixed_default")}, 0)
		return err
	}); err != nil {
		t.Fatalf("Ensure in the fixed mode with no selection bucket: %v", err)
	}
	if start.Name != "s-ses_fixed_default" || !start.Created {
		t.Fatalf("Ensure = %+v, want s-ses_fixed_default created", start)
	}
	if _, err := owner.JS().StreamInfo("KV_" + consumernames.SessionBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the selection bucket's stream: %v, want none", err)
	}
	if err := consumers.CheckSelection(ctx); err != nil || consumers.SelectionHealth(ctx) != nil {
		t.Fatalf("the fixed mode's selection check = %v, health %v; want nothing read", err, consumers.SelectionHealth(ctx))
	}
}

// The fresh mode refuses every call where its selection state is lost, unread, or before the
// cutover, and never falls back to the fixed name: the stream holds no consumer after each.
func TestTheFreshModeRefusesWithoutItsSelectionStateAndNeverUsesTheFixedName(t *testing.T) {
	t.Parallel()
	const session = "ses_fresh_refused"
	filters := []string{contracts.LegacyAgentSubject(session)}
	for name, setup := range map[string]func(t *testing.T, conn *natsgo.Conn){
		"no bucket": func(*testing.T, *natsgo.Conn) {},
		"no sentinel": func(t *testing.T, conn *natsgo.Conn) {
			js, _ := jetstream.New(conn, testnats.RequestTimeout(t))
			if _, err := js.CreateKeyValue(testwait.Context(t), consumernames.SessionBucketConfig(1)); err != nil {
				t.Fatal(err)
			}
		},
		"before the cutover": func(t *testing.T, conn *natsgo.Conn) {
			if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatal(err)
			}
		},
		"rolled back": func(t *testing.T, conn *natsgo.Conn) {
			if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverRolledBack, Boundary: 1}); err != nil {
				t.Fatal(err)
			}
		},
		"key deleted": func(t *testing.T, conn *natsgo.Conn) {
			ctx := testwait.Context(t)
			if _, err := consumernames.CreateSessionBucket(ctx, conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
				t.Fatal(err)
			}
			js, _ := jetstream.New(conn, testnats.RequestTimeout(t))
			kv, err := js.KeyValue(ctx, consumernames.SessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := kv.Delete(ctx, session); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			owner, consumers, conn := freshSessionConsumersWithoutBucket(t)
			setup(t, conn)
			ctx := testwait.Context(t)
			err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.Ensure(ctx, session, filters, 0)
				return err
			})
			if err == nil {
				t.Fatal("Ensure in the fresh mode was served")
			}
			if !errors.Is(err, consumernames.ErrCutoverNotRun) && !consumernames.IsSelectionStateLost(err) {
				t.Fatalf("Ensure = %v, want a refusal for the cutover or lost selection state", err)
			}
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.RestartAtFloor(ctx, session, filters, SessionFence{})
				return err
			}); err == nil {
				t.Fatal("RestartAtFloor in the fresh mode was served")
			}
			if health := madeAgainOnceBack(ctx, func() error { return consumers.SelectionHealth(ctx) }); health == nil {
				t.Fatal("SelectionHealth names nothing after a refusal")
			}
			if names := streamConsumers(t, owner); len(names) != 0 {
				t.Fatalf("the stream holds %v after the refusals; want no consumer, fixed or fresh", names)
			}
		})
	}
}

// Each creation of the fresh mode gets a name of its own: a registration, a registration after a
// delete, which starts at the floor the delete recorded, and the repair of a current past the
// stream's end, which replaces it. A relay restart of a consumer with a message awaiting an ack
// creates nothing: it resets the current, which keeps its name, and deletes no predecessor.
func TestTheFreshModeCreatesAFreshNameAtEachCreation(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_fresh_names"
	agent := contracts.LegacyAgentSubject(session)
	filters := []string{agent}
	first := publishStored(t, owner, agent, "one")
	var created SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		created, err = consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !created.Created || !strings.HasPrefix(created.Name, SessionConsumerNamePrefix+"~") || created.StartSeq != first {
		t.Fatalf("Ensure = %+v, want a fresh session~ name created at %d", created, first)
	}
	if record := selectionRecord(t, store, session); record.Current != created.Name || record.Start != first {
		t.Fatalf("record %+v, want %s current at %d", record, created.Name, first)
	}
	var again SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		again, err = consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil || again.Created || again.Name != created.Name {
		t.Fatalf("a second Ensure = %+v, %v; want %s kept", again, err, created.Name)
	}
	createdInfo := consumerInfo(t, consumers, session)

	pull := pullSessionNamed(t, consumers, session, created.Name)
	if msg := next(t, pull); msg.StreamSeq != first {
		t.Fatalf("pulled %d, want %d", msg.StreamSeq, first)
	}
	pull.Stop()
	waitForAckPending(t, consumers, session, 1)
	var restarted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		restarted, err = consumers.RestartAtFloor(ctx, session, filters, SessionFence{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if restarted.Created || restarted.Name != created.Name || restarted.StartSeq != first {
		t.Fatalf("RestartAtFloor = %+v, want %s kept and reset to %d", restarted, created.Name, first)
	}
	record := selectionRecord(t, store, session)
	if record.Current != created.Name || record.Op != nil || len(record.Retired) != 0 {
		t.Fatalf("record %+v, want %s still current with no op and nothing retired", record, created.Name)
	}
	if info, err := owner.JS().ConsumerInfo(Stream, created.Name); err != nil || !info.Created.Equal(createdInfo.Created) {
		t.Fatalf("the current %s after the restart: %v; want it kept, created at %s", created.Name, err, createdInfo.Created)
	}

	pull = pullSessionNamed(t, consumers, session, restarted.Name)
	msg := next(t, pull)
	if err := msg.Ack(); err != nil {
		t.Fatal(err)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, first)
	var floor uint64
	if err := madeAgainOnceBack(ctx, func() (err error) {
		floor, err = consumers.Delete(ctx, session, nil)
		return err
	}); err != nil || floor != first {
		t.Fatalf("Delete = %d, %v; want floor %d", floor, err, first)
	}
	if record := selectionRecord(t, store, session); record.Current != "" || record.Start != first+1 {
		t.Fatalf("record after the delete %+v, want no current and start %d", record, first+1)
	}
	// The delete's resume record took the stream's next sequence, so the message stored after it
	// is past the record's start, and the next create starts at that start, first+1, and delivers it.
	second := publishStored(t, owner, agent, "two")
	var back SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		back, err = consumers.Ensure(ctx, session, filters, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !back.Created || back.Name == created.Name || back.Name == restarted.Name || back.StartSeq != first+1 {
		t.Fatalf("Ensure after the delete = %+v, want a third fresh name at the record's start %d", back, first+1)
	}
	pull = pullSessionNamed(t, consumers, session, back.Name)
	msg = next(t, pull)
	if msg.StreamSeq != second {
		t.Fatalf("the consumer after the delete first delivered %d, want %d", msg.StreamSeq, second)
	}
	if err := msg.Ack(); err != nil {
		t.Fatal(err)
	}
	pull.Stop()

	// The current is made past the stream's end, as an earlier build's create left a consumer
	// (freshCurrentPastTheEnd). Its repair is a replace under a fresh name, at the stream's first
	// sequence, and the predecessor is deleted.
	freshCurrentPastTheEnd(t, owner, consumers, session, back.Name, filters)
	var repaired SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		repaired, err = consumers.RestartAtFloor(ctx, session, filters, SessionFence{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !repaired.Created || repaired.Name == back.Name || repaired.Name == created.Name || repaired.StartSeq != 1 {
		t.Fatalf("RestartAtFloor of a current past the end = %+v, want a fourth fresh name at the stream's first sequence", repaired)
	}
	if _, err := owner.JS().ConsumerInfo(Stream, back.Name); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the predecessor %s past the end: %v, want it deleted", back.Name, err)
	}
}

// A fresh restart whose filter drops a subject with messages waiting on it reports them to the
// narrowed hook (SetNarrowed) once the update after its RESET lands, as the fixed mode's restart
// reports them: the current then filters without the subject, so it never delivers them. The count
// is the stream's on that subject from the sequence the RESET answers, the old ack floor plus one,
// on. The consumer filters on the session's agent subject and on dropped, delivers both messages
// stored on dropped and leaves them unacked, so the restart resets it rather than keep it, and it
// keeps its name. The hook hears it once, with both messages, confirmed: the hook runs within the
// restart, so the row reads it as soon as the restart returns.
func TestAFreshRestartThatNarrowsTheFilterReportsWhatItPassesOver(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	type report struct {
		sessionID  string
		passedOver map[string]uint64
		confirmed  bool
	}
	var mu sync.Mutex
	var reports []report
	consumers.SetNarrowed(func(sessionID string, passedOver map[string]uint64, confirmed bool) {
		mu.Lock()
		defer mu.Unlock()
		reports = append(reports, report{sessionID: sessionID, passedOver: maps.Clone(passedOver), confirmed: confirmed})
	})
	ctx := testwait.Context(t)
	const (
		session = "ses_fresh_narrowing_restart"
		dropped = "notifications.team.fresh-narrowing-dropped"
	)
	agent := contracts.LegacyAgentSubject(session)
	var created SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		created, err = consumers.Ensure(ctx, session, []string{agent, dropped}, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	publishStored(t, owner, dropped, "one")
	publishStored(t, owner, dropped, "two")
	pull := pullSessionNamed(t, consumers, session, created.Name)
	next(t, pull)
	next(t, pull)
	pull.Stop()
	waitForAckPending(t, consumers, session, 2)

	var restarted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		restarted, err = consumers.RestartAtFloor(ctx, session, []string{agent}, SessionFence{})
		return err
	}); err != nil {
		t.Fatalf("restart the consumer of %s: %v", session, err)
	}
	if restarted.Created || restarted.Name != created.Name {
		t.Fatalf("RestartAtFloor = %+v, want %s kept", restarted, created.Name)
	}
	if record := selectionRecord(t, store, session); record.Current != created.Name || record.Op != nil {
		t.Fatalf("record %+v, want %s current with no op", record, created.Name)
	}
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if filters := append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject); slices.Contains(filters, dropped) {
		t.Fatalf("the current %s filters on %v: the restart narrowed nothing", info.Name, filters)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reports) != 1 {
		t.Fatalf("the narrowed hook heard %d reports (%+v), want one for the restart", len(reports), reports)
	}
	want := report{sessionID: session, passedOver: map[string]uint64{dropped: 2}, confirmed: true}
	if got := reports[0]; got.sessionID != want.sessionID || !maps.Equal(got.passedOver, want.passedOver) || got.confirmed != want.confirmed {
		t.Fatalf("the narrowed hook heard %+v, want %+v: both messages on %s from the old consumer's ack floor on", got, want, dropped)
	}
}

// pullSessionNamed starts a pull of sessionID's consumer name, stopped when the test ends. A pull
// started while the session consumers' client reads its connection down sends nothing and answers
// the loss at once (Pull), which a loaded runner can read for a connection that is up
// (connForRequest), so the pull is started again once the connection is back (madeAgainOnceBack).
func pullSessionNamed(t *testing.T, consumers *SessionConsumers, sessionID, name string) *SessionPull {
	t.Helper()
	var pull *SessionPull
	if err := madeAgainOnceBack(testwait.Context(t), func() (err error) {
		pull, err = consumers.Pull(testwait.Context(t), sessionID, name)
		return err
	}); err != nil {
		t.Fatalf("pull %s: %v", name, err)
	}
	t.Cleanup(pull.Stop)
	return pull
}

// consumerCreateSpy records the consumer names the server is asked to create and delete: a
// subscription of the test's own on $JS.API.CONSUMER.>, in the stream's account, which sees each
// such request any client of the account sends. sub is that subscription, whose count of messages
// still pending settle reads.
type consumerCreateSpy struct {
	mu      sync.Mutex
	creates []string
	deletes []string
	sub     *natsgo.Subscription
}

func spyOnConsumerCalls(t *testing.T, conn *natsgo.Conn) *consumerCreateSpy {
	t.Helper()
	spy := &consumerCreateSpy{}
	sub, err := conn.Subscribe("$JS.API.CONSUMER.>", func(msg *natsgo.Msg) {
		tokens := strings.Split(msg.Subject, ".")
		if len(tokens) < 6 || tokens[4] != Stream {
			return
		}
		spy.mu.Lock()
		defer spy.mu.Unlock()
		switch tokens[3] {
		case "CREATE":
			spy.creates = append(spy.creates, tokens[5])
		case "DELETE":
			spy.deletes = append(spy.deletes, tokens[5])
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	spy.sub = sub
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return spy
}

// settle returns once the spy has recorded every request the server routed to it before the call.
// The spy's connection reaches the package's one shared server, which routes a request another
// connection sends to the spy while it takes that request in, before the request is answered, so
// each request a call made that returned is queued to the spy ahead of anything the spy sends
// after it. A flush of the spy's own connection ends with the server's PONG, which the server
// writes after every message it queued to that connection before the PING, and nats.go queues
// each of those messages on the subscription before it reads the PONG. nats.go counts a message
// pending until the spy's callback for it has returned (Subscription.Pending, waitForMsgs), so once
// the count is 0 the callback has recorded each of them: the wait is for that fact, through the
// shared wait, and not a span of the wall clock.
func (s *consumerCreateSpy) settle(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the spy's callback to record every request routed to it before its flush", func() (string, bool) {
		pending, _, err := s.sub.Pending()
		return fmt.Sprintf("%d messages pending, %v", pending, err), err == nil && pending == 0
	})
}

// sawTwice is the first name the spy saw sent to create more than once, and every fixed name
// (s-<session id>) it saw created.
func (s *consumerCreateSpy) sawTwice() (string, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{}
	var repeated string
	var fixed []string
	for _, name := range s.creates {
		if seen[name] && repeated == "" {
			repeated = name
		}
		seen[name] = true
		if strings.HasPrefix(name, sessionConsumerPrefix) {
			fixed = append(fixed, name)
		}
	}
	return repeated, fixed
}

func (s *consumerCreateSpy) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.creates, s.deletes = nil, nil
}

// TestNoConsumerNameIsCreatedTwice is the fixed-name spy: a spy on $JS.API.CONSUMER.> sees the
// fresh mode create no fixed name and no name twice, at every creation site of the session family:
// a registration, a relay restart, which resets its current and creates nothing, the repair of a
// current past the stream's end, whose create faults, and its recovery, and a registration after a
// delete. Its control is the fixed mode's own repair of a consumer past the stream's end, which the
// spy sees create s-<session id> twice. A current is made past the end by creating it again under
// its name (freshCurrentPastTheEnd), a create the row makes itself, so the spy judges the creates
// before it and after it apart.
func TestNoConsumerNameIsCreatedTwice(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	t.Run("control: the fixed mode's repair past the end", func(t *testing.T) {
		owner, consumers := sessionConsumersOnStream(t)
		spyConn := testnats.Connect(t, testnats.URL(t))
		t.Cleanup(spyConn.Close)
		spy := spyOnConsumerCalls(t, spyConn)
		const session = "ses_spy_control"
		agent := contracts.LegacyAgentSubject(session)
		publishStored(t, owner, agent, "one")
		createAsAnEarlierBuild(t, consumers, session, []string{agent}, 3)
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.RestartAtFloor(ctx, session, []string{agent}, SessionFence{})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		spy.settle(t, spyConn)
		if repeated, fixed := spy.sawTwice(); repeated != "s-"+session || len(fixed) != 2 {
			t.Fatalf("the spy saw repeated %q and fixed %v; it cannot see the fixed mode's same-name re-creation", repeated, fixed)
		}
	})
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
			pull := pullSessionNamed(t, consumers, session, start.Name)
			next(t, pull)
			pull.Stop()
			waitForAckPending(t, consumers, session, 1)
			if err := madeAgainOnceBack(ctx, func() (err error) {
				start, err = consumers.RestartAtFloor(ctx, session, filters, SessionFence{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		spy.settle(t, spyConn)
		if repeated, fixed := spy.sawTwice(); repeated != "" || len(fixed) != 0 {
			t.Fatalf("the registration and the restarts sent %q to create twice and created the fixed names %v", repeated, fixed)
		}
		spy.mu.Lock()
		creates := len(spy.creates)
		spy.mu.Unlock()
		freshCurrentPastTheEnd(t, owner, consumers, session, start.Name, filters)
		spy.settle(t, spyConn)
		spy.reset()
		// A repair whose create faults before it is sent, and the recovery that follows.
		consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.RestartAtFloor(ctx, session, filters, SessionFence{})
			return err
		}); err == nil {
			t.Fatal("the faulted repair succeeded")
		}
		consumers.SetCreateFault(nil)
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.RestartAtFloor(ctx, session, filters, SessionFence{})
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
		creates += len(spy.creates)
		spy.mu.Unlock()
		if creates < 3 {
			t.Fatalf("the spy saw %d creates, want at least 3: it heard too little to judge", creates)
		}
	})
}

// A session id of 253 bytes is a key, and one of 254 is refused with the server's 10102 answer
// before anything is written, as its fixed name s-<id> was refused at its create.
func TestTheFreshModeRefusesALongSessionIDAsTheFixedNameWasRefused(t *testing.T) {
	t.Parallel()
	_, consumers, store := freshSessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	ok := strings.Repeat("a", 253)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, ok, []string{contracts.LegacyAgentSubject(ok)}, 0)
		return err
	}); err != nil {
		t.Fatalf("a 253-byte id: %v", err)
	}
	long := strings.Repeat("a", 254)
	err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, long, []string{contracts.LegacyAgentSubject(long)}, 0)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "consumer name is too long, maximum allowed is 255") {
		t.Fatalf("a 254-byte id: %v, want the server's 10102 answer", err)
	}
	if _, _, err := store.Read(ctx, long); !errors.Is(err, consumernames.ErrNoRecord) {
		t.Fatalf("the 254-byte id's record: %v, want none written", err)
	}
	// The fixed mode answers the same text, from the server.
	_, fixed := sessionConsumersOnStream(t)
	err = madeAgainOnceBack(ctx, func() error {
		_, err := fixed.Ensure(ctx, long, []string{contracts.LegacyAgentSubject(long)}, 0)
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "consumer name is too long, maximum allowed is 255") {
		t.Fatalf("the fixed mode's 254-byte id: %v, want the server's 10102 answer", err)
	}
}

// A fixed-mode start refuses a selection bucket the cutover converted, naming the setting; starts
// over a store the cutover did not convert (no bucket, no marker, a rollback's marker); and over a
// bucket whose marker it cannot read - one that exists with no sentinel, or with a value under the
// sentinel's key that is not the sentinel (the server's STREAM.INFO answer stored there through a
// request's reply subject, another key's record) - answers an error that is no conversion, which
// the listener reads again rather than run today's names unread. The rows that start are the
// controls of the refusal; each unread row's control is today's reading of the same bytes, a
// lenient decode that takes them for a sentinel with no marker, on which the start went on.
func TestTheFixedModeRefusesAStoreTheCutoverConverted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   *consumernames.StoreState
		bucket  bool
		raw     func(t *testing.T, conn *natsgo.Conn)
		refused bool
		unread  bool
	}{
		{name: "converted", bucket: true, state: &consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}, refused: true},
		{name: "no bucket"},
		{name: "not converted", bucket: true, state: &consumernames.StoreState{Boundary: 1}},
		{name: "rolled back", bucket: true, state: &consumernames.StoreState{Cutover: consumernames.CutoverRolledBack, Boundary: 1}},
		{name: "no sentinel", bucket: true, unread: true},
		{name: "a STREAM.INFO answer as the sentinel", bucket: true, unread: true, raw: func(t *testing.T, conn *natsgo.Conn) {
			if err := conn.PublishRequest("$JS.API.STREAM.INFO.KV_"+consumernames.SessionBucket, "$KV."+consumernames.SessionBucket+"."+consumernames.SentinelKey, nil); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "another key's record as the sentinel", bucket: true, unread: true, raw: func(t *testing.T, conn *natsgo.Conn) {
			if err := conn.Publish("$KV."+consumernames.SessionBucket+"."+consumernames.SentinelKey, []byte(`{"key":"ses_other","current":"session~A"}`)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, consumers := sessionConsumersOnStream(t)
			conn := testnats.Connect(t, testnats.URL(t))
			t.Cleanup(conn.Close)
			ctx := testwait.Context(t)
			if tc.bucket {
				js, _ := jetstream.New(conn, testnats.RequestTimeout(t))
				if _, err := js.CreateKeyValue(ctx, consumernames.SessionBucketConfig(1)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.state != nil {
				state := *tc.state
				state.Family = consumernames.SessionFamily
				if _, err := consumernames.NewKVStore(ConnRequester{Conn: conn}).WriteSentinel(ctx, state, 0); err != nil {
					t.Fatal(err)
				}
			}
			if tc.raw != nil {
				tc.raw(t, conn)
				data := awaitSentinelValue(t, conn)
				var lenient consumernames.StoreState
				if err := json.Unmarshal(data, &lenient); err != nil || lenient.Cutover != "" {
					t.Fatalf("control: today's reading of %s = %+v, %v; want a sentinel with no marker, on which the start went on", data, lenient, err)
				}
			}
			err := madeAgainOnceBack(ctx, func() error { return consumers.ReadMarker(ctx) })
			switch {
			case tc.refused:
				if err == nil || !strings.Contains(err.Error(), consumernames.ModeEnvVar) {
					t.Fatalf("ReadMarker over a converted bucket = %v; want a refusal naming %s", err, consumernames.ModeEnvVar)
				}
			case tc.unread:
				// No sentinel is the missing one; a value under its key that is no sentinel is malformed,
				// never a missing sentinel.
				unread := consumernames.ErrNoSentinel
				if tc.raw != nil {
					unread = consumernames.ErrMalformedSentinel
				}
				if err == nil || errors.Is(err, ErrConvertedStore) || !errors.Is(err, unread) {
					t.Fatalf("ReadMarker over a bucket whose marker it cannot read = %v; want %v, no conversion, so the start reads again", err, unread)
				}
			default:
				if err != nil {
					t.Fatalf("ReadMarker over a store the cutover did not convert = %v; want the start to go on", err)
				}
			}
		})
	}
}

// awaitSentinelValue waits through the shared wait (testwait.Until) until the selection bucket's
// sentinel key holds a value, and returns it. Its reads are made under the shared wait's context
// (testwait.Context) on a JetStream handle that takes testnats.RequestTimeout, so no read ends at
// the five seconds nats.go gives a request whose context has no deadline.
func awaitSentinelValue(t *testing.T, conn *natsgo.Conn) []byte {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(ctx, consumernames.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	var value []byte
	testwait.Until(t, "the selection bucket's sentinel key to hold the row's value", func() (string, bool) {
		entry, err := kv.Get(ctx, consumernames.SentinelKey)
		if err != nil {
			return fmt.Sprintf("the read answered %v", err), false
		}
		value = entry.Value()
		return fmt.Sprintf("%d bytes", len(value)), true
	})
	return value
}

// A fresh-mode listener started before its selection bucket exists reports the missing bucket,
// and clears it at the next health read once the operator has made the bucket, with no session
// call between: the health read reads the sentinel again while a store refusal stands.
func TestTheSelectionHealthClearsOnceTheBucketIsMade(t *testing.T) {
	t.Parallel()
	_, consumers, conn := freshSessionConsumersWithoutBucket(t)
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error { return consumers.CheckSelection(ctx) }); !consumernames.IsSelectionStateLost(err) {
		t.Fatalf("CheckSelection with no bucket = %v, want the missing bucket", err)
	}
	// Control: while the bucket is missing, the health read names it.
	if err := madeAgainOnceBack(ctx, func() error { return consumers.SelectionHealth(ctx) }); err == nil || !strings.Contains(err.Error(), "KV_"+consumernames.SessionBucket) {
		t.Fatalf("SelectionHealth with no bucket = %v, want the bucket named", err)
	}
	if _, err := consumernames.CreateSessionBucket(ctx, conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	if err := madeAgainOnceBack(ctx, func() error { return consumers.SelectionHealth(ctx) }); err != nil {
		t.Fatalf("SelectionHealth once the bucket is made = %v, want nil with no session call", err)
	}
}

// A session whose key was found deleted stays named by the health read after another session's
// call is admitted: that success says nothing of the lost key.
func TestASessionsLostKeyStaysNamedAfterAnotherSessionsSuccess(t *testing.T) {
	t.Parallel()
	owner, consumers, _ := freshSessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(ctx, consumernames.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	const lost, other = "ses_lost_key", "ses_other_key"
	if err := kv.Delete(ctx, lost); err != nil {
		t.Fatal(err)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, lost, []string{contracts.LegacyAgentSubject(lost)}, 0)
		return err
	}); !errors.Is(err, consumernames.ErrRecordDeleted) {
		t.Fatalf("Ensure of the deleted key = %v, want ErrRecordDeleted", err)
	}
	publishStored(t, owner, contracts.LegacyAgentSubject(other), "one")
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, other, []string{contracts.LegacyAgentSubject(other)}, 0)
		return err
	}); err != nil {
		t.Fatalf("Ensure of another session: %v", err)
	}
	if err := madeAgainOnceBack(ctx, func() error { return consumers.SelectionHealth(ctx) }); !errors.Is(err, consumernames.ErrRecordDeleted) || !strings.Contains(err.Error(), lost) {
		t.Fatalf("SelectionHealth after another session's success = %v, want the lost key of %s named", err, lost)
	}
}

// A fixed-mode start whose grant refuses every read of the selection bucket learns nothing of a
// conversion: the refusal is the grant's (ErrConsumerNotGranted), on which the listener warns and
// starts, since a hub that never gave its listener the window's grants holds no bucket the window
// made. The control is the same converted bucket read with a grant that allows the read, which
// refuses the start.
func TestAFixedModeStartRefusedTheBucketsReadIsNoConversion(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv (NATS_NKEY_SEED).
	seed, public := testnats.User(t)
	stream := "KV_" + consumernames.SessionBucket
	uri := testnats.StartNkeyDenied(t, public, "$JS.API.STREAM.MSG.GET."+stream, "$JS.API.DIRECT.GET."+stream+".>")
	admin := WithEnvironment(func(string) (string, bool) { return "", false })
	ctx := testwait.Context(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	if _, err := consumernames.CreateSessionBucket(ctx, conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	owner, err := ConnectOwningStream([]string{uri}, answered(t, admin)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)

	// Control: a read the grant allows sees the conversion and refuses the start.
	granted, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, admin)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(granted.Close)
	if err := madeAgainOnceBack(ctx, func() error { return granted.ReadMarker(ctx) }); err == nil || errors.Is(err, ErrConsumerNotGranted) || !strings.Contains(err.Error(), consumernames.ModeEnvVar) {
		t.Fatalf("a granted read of a converted bucket = %v, want the start refused naming %s", err, consumernames.ModeEnvVar)
	}

	t.Setenv("NATS_NKEY_SEED", seed)
	refused, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(refused.Close)
	if err := madeAgainOnceBack(ctx, func() error { return refused.ReadMarker(ctx) }); !errors.Is(err, ErrConsumerNotGranted) || !errors.Is(err, ErrPublishDenied) {
		t.Fatalf("a read the grant refuses = %v, want ErrConsumerNotGranted, on which the listener warns and starts", err)
	}
}

// A fixed-mode process reads the selection bucket's marker again at every connection it makes, and
// stops once the marker says the cutover converted the store. The control is the same reconnect
// over a server that holds no bucket, which stops nothing.
func TestAFixedModeReconnectReadsTheMarkerAgainAndStopsOnAConversion(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	converted := make(chan error, 4)
	consumers.GateOnMarker(func(err error) { converted <- err })
	// runs counts the reconnect hook runs, each after the marker gate's hook of the same run.
	runs := make(chan struct{}, 16)
	consumers.client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		runs <- struct{}{}
		return nil
	})
	awaitRun := func() {
		t.Helper()
		testwait.Receive(t, "a run of the reconnect hooks after the restart", runs)
	}

	// Control: a reconnect with no bucket on the server stops nothing.
	srv.Stop(t)
	srv.Start(t)
	awaitRun()
	select {
	case err := <-converted:
		t.Fatalf("a reconnect with no bucket stopped the process: %v", err)
	default:
	}

	conn := testnats.Connect(t, uri)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	srv.Stop(t)
	srv.Start(t)
	awaitRun()
	select {
	case err := <-converted:
		if !errors.Is(err, ErrConvertedStore) || !strings.Contains(err.Error(), consumernames.ModeEnvVar) {
			t.Fatalf("the reconnect's refusal = %v, want ErrConvertedStore naming %s", err, consumernames.ModeEnvVar)
		}
	default:
		t.Fatal("a reconnect over a converted bucket did not stop the process")
	}
}

// A call refused for its own key never reached the store, so it says nothing of the bucket: a
// missing bucket stays named by the health read after it. The control is the same read before the
// refused call, which names the bucket too.
func TestARefusedKeyLeavesTheSelectionHealthAsItWas(t *testing.T) {
	t.Parallel()
	_, consumers, _ := freshSessionConsumersWithoutBucket(t)
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error { return consumers.CheckSelection(ctx) }); !consumernames.IsSelectionStateLost(err) {
		t.Fatalf("CheckSelection with no bucket = %v, want the missing bucket", err)
	}
	if err := madeAgainOnceBack(ctx, func() error { return consumers.SelectionHealth(ctx) }); err == nil {
		t.Fatal("control: SelectionHealth with no bucket names nothing")
	}
	for _, key := range []string{"ses.dotted", strings.Repeat("a", 254)} {
		if err := madeAgainOnceBack(ctx, func() error {
			_, err := consumers.Info(ctx, key)
			return err
		}); err == nil {
			t.Fatalf("Info of %q was served", key)
		}
		if err := madeAgainOnceBack(ctx, func() error { return consumers.SelectionHealth(ctx) }); err == nil || !strings.Contains(err.Error(), "KV_"+consumernames.SessionBucket) {
			t.Fatalf("SelectionHealth after a refused key %.20q = %v, want the missing bucket still named", key, err)
		}
	}
}

// A session whose consumer the server removed (an outside delete, its inactivity removal) and
// that comes back with a resume point on the stream's identity is created again at the sequence
// after that point, as the fixed mode creates a missing consumer at the caller's start (create): it
// is handed no message at or below the resume point, though the record's safe start, the sequence
// after the last floor its relay recorded, is below it. The control is the same session with no
// resume point, created again at that safe start.
func TestAFreshSessionWhoseConsumerTheServerRemovedComesBackAtItsResumePoint(t *testing.T) {
	t.Parallel()
	// removed stores five messages for session, creates its consumer, acks the first and records
	// that floor as the relay does (RecordLastFloor), then has the server remove the consumer, with
	// no call of the listener's, so no resume record is written. It answers the session's
	// SessionConsumers, its filters, the messages' stream sequences and the removed consumer's name.
	removed := func(t *testing.T, session string) (*SessionConsumers, []string, []uint64, string) {
		t.Helper()
		owner, consumers, store := freshSessionConsumersOnStream(t)
		ctx := testwait.Context(t)
		agent := contracts.LegacyAgentSubject(session)
		filters := []string{agent}
		var seqs []uint64
		for _, body := range []string{"one", "two", "three", "four", "five"} {
			seqs = append(seqs, publishStored(t, owner, agent, body))
		}
		var current SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			current, err = consumers.Ensure(ctx, session, filters, 0)
			return err
		}); err != nil || !current.Created {
			t.Fatalf("Ensure = %+v, %v; want the first consumer created", current, err)
		}
		pull := pullSessionNamed(t, consumers, session, current.Name)
		msg := next(t, pull)
		if msg.StreamSeq != seqs[0] {
			t.Fatalf("the first consumer first delivered %d, want %d", msg.StreamSeq, seqs[0])
		}
		if err := msg.Ack(); err != nil {
			t.Fatal(err)
		}
		pull.Stop()
		waitForAckFloor(t, consumers, session, seqs[0])
		streamID := streamIDOf(t, consumers)
		if err := madeAgainOnceBack(ctx, func() error {
			return consumers.RecordLastFloor(ctx, session, current.Name, seqs[0], streamID)
		}); err != nil {
			t.Fatalf("record the last floor: %v", err)
		}
		if floor := selectionRecord(t, store, session).LastFloor; floor == nil || floor.Name != current.Name || floor.Floor != seqs[0] {
			t.Fatalf("the record's last floor is %+v, want %d read from %s", floor, seqs[0], current.Name)
		}
		if err := owner.JS().DeleteConsumer(Stream, current.Name); err != nil {
			t.Fatalf("the server's removal of %s: %v", current.Name, err)
		}
		return consumers, filters, seqs, current.Name
	}

	t.Run("a resume point above the last floor", func(t *testing.T) {
		t.Parallel()
		const session = "ses_fresh_resume_above"
		consumers, filters, seqs, gone := removed(t, session)
		resume := seqs[2]
		ctx := testwait.Context(t)
		var back SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			back, err = consumers.Ensure(ctx, session, filters, resume+1)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !back.Created || back.Name == gone || back.StartSeq != resume+1 {
			t.Fatalf("Ensure with the resume point %d = %+v, want a fresh name created at %d, not at the safe start %d", resume, back, resume+1, seqs[0]+1)
		}
		pull := pullSessionNamed(t, consumers, session, back.Name)
		for _, want := range seqs[3:] {
			msg := next(t, pull)
			if msg.StreamSeq != want {
				t.Fatalf("the consumer created again delivered %d, want %d: nothing at or below the resume point %d", msg.StreamSeq, want, resume)
			}
			if err := msg.Ack(); err != nil {
				t.Fatal(err)
			}
		}
	})

	t.Run("no resume point", func(t *testing.T) {
		t.Parallel()
		const session = "ses_fresh_resume_none"
		consumers, filters, seqs, gone := removed(t, session)
		ctx := testwait.Context(t)
		var back SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			back, err = consumers.Ensure(ctx, session, filters, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !back.Created || back.Name == gone || back.StartSeq != seqs[0]+1 {
			t.Fatalf("Ensure with no resume point = %+v, want a fresh name created at the safe start %d", back, seqs[0]+1)
		}
		pull := pullSessionNamed(t, consumers, session, back.Name)
		if msg := next(t, pull); msg.StreamSeq != seqs[1] {
			t.Fatalf("the consumer created again first delivered %d, want %d", msg.StreamSeq, seqs[1])
		}
	})
}

// A fresh relay restart that finds its session's record holding an open replace settles it with
// its own create, though the server no longer holds the current that replace replaces: the
// replace's candidate is created at the start the replace saved, the fresh mode's pending start,
// as the fixed mode's restart creates a consumer it finds missing at its pending start. The
// current is past the stream's end (freshCurrentPastTheEnd), so the first restart repairs it by a
// replace rather than keep or reset it; that restart's create faults, which leaves the replace open
// with its start saved, and the server then removes the current. The next restart creates a fresh
// name at the saved start, clamped to the stream's first sequence since it is past the end, which
// delivers the stream's first message first.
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
	pastEnd := freshCurrentPastTheEnd(t, owner, consumers, session, created.Name, filters)

	consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
	var faulted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		faulted, err = consumers.RestartAtFloor(ctx, session, filters, SessionFence{})
		return err
	}); err == nil {
		t.Fatalf("the faulted restart = %+v, want its create's error", faulted)
	}
	record := selectionRecord(t, store, session)
	if op := record.Op; op == nil || op.Kind != consumernames.OpReplace || op.Old != created.Name || op.StartPending || record.Start != pastEnd {
		t.Fatalf("record after the faulted restart %+v, want an open replace of %s with the start %d saved", record, created.Name, pastEnd)
	}
	saved := record.Start
	if err := owner.JS().DeleteConsumer(Stream, created.Name); err != nil {
		t.Fatalf("the server's removal of %s: %v", created.Name, err)
	}
	consumers.SetCreateFault(nil)

	var restarted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		restarted, err = consumers.RestartAtFloor(ctx, session, filters, SessionFence{})
		return err
	}); err != nil {
		t.Fatalf("the restart after the server removed %s: %v", created.Name, err)
	}
	if !restarted.Created || restarted.Name == created.Name || restarted.StartSeq != first {
		t.Fatalf("RestartAtFloor = %+v, want a fresh name in place of %s created at the saved start %d clamped to the stream's first sequence %d", restarted, created.Name, saved, first)
	}
	if record := selectionRecord(t, store, session); record.Current != restarted.Name || record.Op != nil {
		t.Fatalf("record %+v, want %s current with no op", record, restarted.Name)
	}
	again := pullSessionNamed(t, consumers, session, restarted.Name)
	if msg := next(t, again); msg.StreamSeq != first {
		t.Fatalf("the replacement %s first delivered %d, want the unacknowledged %d", restarted.Name, msg.StreamSeq, first)
	}
}

// freshCurrentPastTheEnd makes the fresh-mode current name of sessionID a consumer past the
// stream's end, as an earlier build's create left one: it deletes it on owner's connection and
// creates it again under its name, with the family's configuration on what subjects reduce to, at
// a start five past the stream's last sequence, which it returns. A restart then repairs it by a
// replace (freshRestartAtFloor).
func freshCurrentPastTheEnd(t *testing.T, owner *Client, consumers *SessionConsumers, sessionID, name string, subjects []string) uint64 {
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := owner.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.JS().DeleteConsumer(Stream, name); err != nil {
		t.Fatalf("delete %s to create it again past the end: %v", name, err)
	}
	filters, err := freshTarget(sessionID, subjects)
	if err != nil {
		t.Fatal(err)
	}
	start := stream.State.LastSeq + 5
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.upsert(ctx, name, consumers.freshConfig(name, sessionID, start, filters), "create")
		return err
	}); err != nil {
		t.Fatalf("create %s past the stream's end: %v", name, err)
	}
	return start
}
