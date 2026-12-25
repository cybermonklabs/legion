//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// contextCapRefusals is the series of the registrations refused too_many_contexts, as an operator
// queries it.
const contextCapRefusals = "envoy_catchup_context_cap_refusals_total"

// capOf2 is a replica's environment at a context cap of 2.
var capOf2 = []string{catchup.ContextCapSetting + "=2"}

// slotSubject is the subject of session sid's slot key.
func slotSubject(t *testing.T, sid string) string {
	t.Helper()
	key, err := native.ContextSlotKey(sid)
	if err != nil {
		t.Fatal(err)
	}
	return "$KV." + native.ContextRecordsBucket + "." + key
}

// slotRecord is session sid's slot record at the leader and its revision: an empty record at 0
// where the key holds no message.
func slotRecord(t *testing.T, r *rig, sid string) (listenerwire.CatchupSlotRecord, uint64) {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, slotSubject(t, sid))
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.CatchupSlotRecord{}, 0
	}
	if err != nil {
		t.Fatalf("read the slot record of %s: %v", sid, err)
	}
	slots, err := listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](msg.Data)
	if err != nil {
		t.Fatalf("the slot record of %s at %d: %v", sid, msg.Sequence, err)
	}
	return slots, msg.Sequence
}

// listsExactly fails t unless session sid's slot record lists contexts alone, each once, with the
// change id of the registration its head holds in force.
func listsExactly(t *testing.T, r *rig, what, sid string, contexts ...*contextClient) {
	t.Helper()
	slots, revision := slotRecord(t, r, sid)
	want := map[string]string{}
	for _, c := range contexts {
		h := r.writer.Head(c.sid, c.ctx)
		if h.Value == nil {
			t.Errorf("%s: the head of %s holds %+v, want a registration", what, c.ctx, h)
			continue
		}
		want[c.ctx] = h.Value.Registration.ID
	}
	got := map[string]string{}
	for _, slot := range slots.Slots {
		if _, twice := got[slot.Context]; twice {
			t.Errorf("%s: the slot record at %d lists %s twice", what, revision, slot.Context)
		}
		got[slot.Context] = slot.Change
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s: the slot record at %d lists %v, want %v", what, revision, got, want)
	}
}

// capRefusalsOf is the sum of replicas' counts of the registrations refused too_many_contexts.
func capRefusalsOf(t *testing.T, replicas ...*replica) int64 {
	t.Helper()
	var n int64
	for _, p := range replicas {
		n += counter(t, p.service, contextCapRefusals)
	}
	return n
}

// expectedRevisionOf fails t unless the commit of the registration c's head holds in force, as the
// bucket's source copied it into ENVOY_NOTIFICATIONS, names as its expected_revision the head key
// revision its batch expected, above 0: that of the head key's message just before it, which the
// source copied too. The bucket keeps one message of a key, so a later write of the head, the
// registration's confirmation, has replaced the commit there.
func expectedRevisionOf(t *testing.T, r *rig, what string, c *contextClient) {
	t.Helper()
	change := r.writer.Head(c.sid, c.ctx).Value.Registration.ID
	var previous uint64
	for _, record := range r.writer.Records(c.sid, c.ctx) {
		if record.Value != nil && record.Value.Change.Kind == listenerwire.CatchupChangeRegistration && record.Value.Change.ID == change {
			if got := record.Value.ExpectedRevision; got == 0 || got != previous {
				t.Errorf("%s: the commit of %s at %d names expected_revision %d, want %d, the head key's revision before it", what, c.ctx, record.Revision, got, previous)
			}
			return
		}
		previous = record.Revision
	}
	t.Errorf("%s: no record of %s commits the registration %s", what, c.ctx, change)
}

// acknowledged is a registration of c accepting topics, sent again with acknowledges set to the
// binding of the challenge its first sending was answered.
func acknowledged(t *testing.T, c *contextClient, topics ...string) listenerwire.CatchupRegisterRequest {
	t.Helper()
	request := c.registerRequest(topics...)
	return acknowledging(request, challenged(t, "the first registration of "+c.ctx, c.registerWith(request)).Challenge)
}

// admittedOrCapped sends request through c, acknowledging the challenge of a creation record the
// request left when another write refused its commit (acknowledgementRounds), and answers whether it
// was admitted; it fails t on any answer but a result and too_many_contexts.
func admittedOrCapped(t *testing.T, what string, c *contextClient, request listenerwire.CatchupRegisterRequest, answer asked[registrationReply]) bool {
	t.Helper()
	if answer.err != nil {
		t.Fatalf("%s: %v", what, answer.err)
	}
	got := answer.answer
	for range acknowledgementRounds {
		if got.Challenge == nil {
			break
		}
		request = acknowledging(request, got.Challenge.Challenge)
		got = c.registerWith(request)
	}
	switch {
	case got.Result != nil:
		return true
	case got.Refusal != nil && got.Refusal.Refused == native.ContextRefusalTooManyContexts:
		return false
	}
	t.Fatalf("%s was answered %+v, want a result or too_many_contexts", what, got)
	return false
}

// The last slot goes to one of two registrations on two replicas (case 33, first run): at a context
// cap of 2, a session with one registered context sends two acknowledged registrations of new
// contexts at once, each held at its commit until both have read the slot record. One commits and
// the other answers too_many_contexts, the replicas' count of such refusals rises by one, the slot
// record lists exactly the registered contexts, and the committed head's expected_revision is the
// head key revision its batch expected. Rounds of fresh sessions go on until one has run its two
// registrations on both replicas.
func TestTheLastSlotGoesToOneOfTwoRegistrationsOnTwoReplicas(t *testing.T) {
	const rounds = 8
	var sessions []string
	for i := range rounds {
		sessions = append(sessions, fmt.Sprintf("ses_last_slot_%d", i))
	}
	r := newRig(t, rigConfig{sessions: sessions})
	race := &barrier{}
	a := r.start("a", 0, replicaConfig{env: capOf2, hooks: catchup.Hooks{RecordWriting: race.hook("a")}})
	b := r.start("b", 1, replicaConfig{env: capOf2, hooks: catchup.Hooks{RecordWriting: race.hook("b")}})
	bothReplicas := false
	for round := 0; round < rounds && !bothReplicas; round++ {
		sid := sessions[round]
		first := r.contextOf(0, sid, 0)
		first.registered(alphaTopic)
		racers := []*contextClient{r.contextOf(0, sid, 1), r.contextOf(1, sid, 2)}
		var requests []listenerwire.CatchupRegisterRequest
		var subjects []string
		for _, c := range racers {
			requests = append(requests, acknowledged(t, c, alphaTopic))
			subjects = append(subjects, c.contextSubject())
		}
		before := capRefusalsOf(t, a, b)
		race.arm(subjects)
		var answers []<-chan asked[registrationReply]
		for i, c := range racers {
			answers = append(answers, askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, requests[i])))
		}
		var holders []*contextClient
		for i, ch := range answers {
			what := fmt.Sprintf("round %d's registration %d", round, i)
			if admittedOrCapped(t, what, racers[i], requests[i], testwait.Receive(t, what+"'s answer", ch)) {
				holders = append(holders, racers[i])
			}
		}
		if len(holders) != 1 {
			t.Fatalf("round %d: %d of the two registrations committed, want one", round, len(holders))
		}
		if got := capRefusalsOf(t, a, b) - before; got != 1 {
			t.Errorf("round %d: %s rose by %d, want 1 for the refused registration", round, contextCapRefusals, got)
		}
		listsExactly(t, r, fmt.Sprintf("round %d", round), sid, first, holders[0])
		expectedRevisionOf(t, r, fmt.Sprintf("round %d's committed registration", round), holders[0])
		bothReplicas = race.bothReplicas()
	}
	if !bothReplicas {
		t.Errorf("no round of %d ran its two registrations on both replicas", rounds)
	}
}

// A batch killed before its commit stores nothing (case 33, third run): at a context cap of 2, with
// one context registered, a registration of a new context is held once its replica has sent the
// head of its commit, and the replica is then cut off. The slot record stays as it was, and once the
// server has dropped the open batch the next registration, through another replica, takes the slot:
// the slot record lists it and the first context, and the killed registration's context holds no
// registration.
func TestABatchKilledBeforeItsCommitStoresNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{env: capOf2})
	first := r.contextOf(1, rigSession, 0)
	first.registered(alphaTopic)
	_, before := slotRecord(t, r, rigSession)
	killed := r.contextOf(1, rigSession, 1)
	request := acknowledged(t, killed, alphaTopic)
	held := a.pinned.Withhold(catchuptest.HeadKey(t, killed.sid, killed.ctx), request.Change)
	defer held.Release()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := killed.conn.RequestWithContext(ctx, killed.subject(listenerwire.CatchupVerbRegister), encode(t, request))
		done <- err
	}()
	testwait.Receive(t, "the registration's commit to reach the head key", held.Held())
	a.proxy.Cut()
	a.pinned.Cut()
	cancel()
	testwait.Receive(t, "the library to lose the cut replica's answer", done)
	if _, after := slotRecord(t, r, rigSession); after != before {
		t.Errorf("the registration cut off before its commit moved the slot record from %d to %d", before, after)
	}

	r.start("b", 2, replicaConfig{env: capOf2})
	next := r.contextOf(1, rigSession, 2)
	next.registered(alphaTopic)
	listsExactly(t, r, "the registration after the cut batch", rigSession, first, next)
	if h := r.writer.Head(killed.sid, killed.ctx); h.Value != nil {
		t.Errorf("the registration cut off before its commit left its head %+v, want its creation record alone", h)
	}
}

// Two retirements of one session succeed and the next registration removes both (case 33, fourth
// run): at a context cap of 2, two registered contexts retire at once on two replicas, each held at
// its commit until both have read their heads. Both answer success within a second, and the slot
// record stays as it was; the session's next registration, at the cap, removes both entries in its
// batch and commits, and the slot record lists it alone.
func TestTwoRetirementsOfOneSessionSucceedAndTheNextRegistrationRemovesBoth(t *testing.T) {
	r := newRig(t, rigConfig{})
	race := &barrier{}
	r.start("a", 0, replicaConfig{env: capOf2, hooks: catchup.Hooks{RecordWriting: race.hook("a")}})
	r.start("b", 1, replicaConfig{env: capOf2, hooks: catchup.Hooks{RecordWriting: race.hook("b")}})
	retiring := []*contextClient{r.contextOf(0, rigSession, 0), r.contextOf(1, rigSession, 1)}
	for _, c := range retiring {
		c.registered(alphaTopic)
	}
	_, before := slotRecord(t, r, rigSession)
	race.arm([]string{retiring[0].contextSubject(), retiring[1].contextSubject()})
	sent := time.Now()
	var answers []<-chan asked[changeReply]
	for _, c := range retiring {
		answers = append(answers, askContextAsync[native.ContextCommitAnswer](c, listenerwire.CatchupVerbRetire, encode(t, listenerwire.CatchupRetireRequest{RequestID: newRequestID(), Change: newChangeID()})))
	}
	for i, ch := range answers {
		got := testwait.Receive(t, "a retirement's answer", ch)
		if got.err != nil {
			t.Fatalf("retirement %d: %v", i, got.err)
		}
		stored(t, fmt.Sprintf("retirement %d", i), got.answer.Result, got.answer.Refusal)
	}
	if took := time.Since(sent); took > time.Second {
		t.Errorf("the two retirements took %s to answer, want both within a second", took)
	}
	if _, after := slotRecord(t, r, rigSession); after != before {
		t.Errorf("the retirements moved the slot record from %d to %d, want no write of it", before, after)
	}
	next := r.contextOf(0, rigSession, 2)
	next.registered(alphaTopic)
	listsExactly(t, r, "the registration at the cap after the two retirements", rigSession, next)
}

// A stale head read removes no entry (case 33, fifth run): at a context cap of 2, of two registered
// contexts the first retires, and a registration of a third, at the cap, reads the retired
// context's head through the store seam: from before its retirement, and, in a second run, as no
// message, its key unlisted by the index too. Each run answers too_many_contexts, stores nothing,
// and leaves the slot record as it was.
func TestAStaleHeadReadRemovesNoEntry(t *testing.T) {
	for _, row := range []struct {
		name   string
		answer func(before bus.SubjectMessage) (bus.SubjectMessage, error)
	}{
		{"a head from before the retirement", func(before bus.SubjectMessage) (bus.SubjectMessage, error) { return before, nil }},
		{"no message", func(bus.SubjectMessage) (bus.SubjectMessage, error) { return bus.SubjectMessage{}, noMessage }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			retired := r.contextOf(1, rigSession, 0)
			headKey := catchuptest.HeadKey(t, retired.sid, retired.ctx)
			var stale atomic.Bool
			a := r.start("a", 0, replicaConfig{env: capOf2, hooks: catchup.Hooks{
				// A leader that lost its quorum before the retirement lists no head key where it
				// answers no message.
				EvidenceStatus: func(_ context.Context, subject string, status bus.StreamStatus) (bus.StreamStatus, error) {
					if stale.Load() && subject == headKey {
						status.Subjects = maps.Clone(status.Subjects)
						delete(status.Subjects, subject)
					}
					return status, nil
				},
			}})
			retired.registered(alphaTopic)
			held := r.contextOf(1, rigSession, 1)
			held.registered(alphaTopic)
			before := headMessage(t, r, retired)
			retired.retired()
			_, revision := slotRecord(t, r, rigSession)
			stale.Store(true)
			answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream == catchuptest.ContextRecordsStream && read.Subject == headKey && read.Seq == 0 {
					return row.answer(before)
				}
				return leader()
			})
			past := r.contextOf(1, rigSession, 2)
			if answer, _ := past.admit(past.registerRequest(alphaTopic)); answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalTooManyContexts {
				t.Errorf("the registration at the cap whose read of the retired head answered %s was answered %+v, want too_many_contexts", row.name, answer)
			}
			past.noRecords("the registration at the cap")
			if _, after := slotRecord(t, r, rigSession); after != revision {
				t.Errorf("the registration at the cap whose read of the retired head answered %s moved the slot record from %d to %d", row.name, revision, after)
			}
		})
	}
}

// A retirement of a registration later than an entry's own frees the entry: at a context cap of 2,
// a registered context registers again with another topic set and then retires, while the store
// seam answers the next registration's first read of the slot record with the record from before
// that re-registration, which lists the context under its first change. Read at the cap, the
// context's head holds a retirement of the later registration, whose commit is above that record's
// revision, so the registration takes the slot; its batch, conditional on the older record, is
// decided again from fresh reads and commits, and the slot record lists it and the kept context.
func TestARetirementOfALaterRegistrationThanItsEntryFreesTheSlot(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{env: capOf2})
	kept := r.contextOf(1, rigSession, 0)
	kept.registered(alphaTopic)
	moved := r.contextOf(1, rigSession, 1)
	moved.registered(alphaTopic)
	older, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, slotSubject(t, rigSession))
	if err != nil {
		t.Fatalf("read the slot record: %v", err)
	}
	moved.registered(alphaTopic, betaTopic)
	moved.retired()
	subject := slotSubject(t, rigSession)
	var served atomic.Int64
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == subject && read.Seq == 0 && served.CompareAndSwap(0, 1) {
			return older, nil
		}
		return leader()
	})
	third := r.contextOf(1, rigSession, 2)
	third.registered(alphaTopic)
	if served.Load() != 1 {
		t.Fatalf("the registration read no slot record through the seam, want its first read answered with the record at %d", older.Sequence)
	}
	listsExactly(t, r, "the registration beside the retired re-registration", rigSession, kept, third)
}

// Other sessions' writes refuse no registration (case 33, seventh run): while 50 other sessions
// each write a head of their own throughout, each registration of the session's cap of contexts
// commits on its first attempt, its commit written once.
func TestOtherSessionsWritesRefuseNoRegistration(t *testing.T) {
	const others = 50
	r := newRig(t, rigConfig{})
	var mu sync.Mutex
	attempts := map[string]int{}
	r.start("a", 0, replicaConfig{hooks: catchup.Hooks{RecordWriting: func(_ context.Context, subject string) {
		mu.Lock()
		defer mu.Unlock()
		attempts[subject]++
	}}})
	ctx, stop := context.WithCancel(testnats.Context(t))
	var writers sync.WaitGroup
	written := &atomic.Int64{}
	sids, cids := make([]string, others), make([]string, others)
	for i := range others {
		sids[i] = fmt.Sprintf("ses_other_%02d", i)
		cids[i] = contextIDOf(t, sids[i], 0)
	}
	writers.Go(func() {
		// The fifty sessions write in turn, one write a millisecond, so the bucket's last sequence
		// moves about once a millisecond and a commit conditional on it meets another session's
		// write. Fifty writers on tickers of their own write together, in bursts with quiet gaps
		// that such a commit can fall in.
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		revisions := make([]uint64, others)
		for n := 0; ; n++ {
			i := n % others
			revisions[i] = r.writer.WriteHead(sids[i], cids[i], listenerwire.CatchupContextCreation{Create: true}, revisions[i])
			written.Add(1)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	})
	t.Cleanup(func() {
		stop()
		writers.Wait()
	})
	testwait.Until(t, "the other sessions to write their heads", func() (int64, bool) {
		n := written.Load()
		return n, n >= 2*others
	})
	var contexts []*contextClient
	for i := range catchuptest.ContextCap {
		c := r.contextOf(1, rigSession, i)
		c.registered(alphaTopic)
		contexts = append(contexts, c)
	}
	stop()
	writers.Wait()
	mu.Lock()
	defer mu.Unlock()
	for _, c := range contexts {
		if n := attempts[c.contextSubject()]; n != 1 {
			t.Errorf("the registration of %s wrote its commit %d times among the other sessions' writes, want once", c.ctx, n)
		}
	}
	listsExactly(t, r, "the registrations among the other sessions' writes", rigSession, contexts...)
}

// A racing re-registration of a retired listed context keeps every entry (case 33, eighth run): at a
// context cap of 2, of two registered contexts the second retires, and its acknowledged
// re-registration races a registration of a third context at the cap, each held at its commit until
// both have read the slot record. One commits; the other is refused, decides again from fresh reads
// and answers too_many_contexts; and the slot record lists every registered context.
func TestARacingReRegistrationOfARetiredListedContextKeepsEveryEntry(t *testing.T) {
	r := newRig(t, rigConfig{})
	race := &barrier{}
	r.start("a", 0, replicaConfig{env: capOf2, hooks: catchup.Hooks{RecordWriting: race.hook("a")}})
	r.start("b", 1, replicaConfig{env: capOf2, hooks: catchup.Hooks{RecordWriting: race.hook("b")}})
	kept := r.contextOf(0, rigSession, 0)
	kept.registered(alphaTopic)
	listed := r.contextOf(1, rigSession, 1)
	listed.registered(alphaTopic)
	listed.retired()
	third := r.contextOf(0, rigSession, 2)
	racers := []*contextClient{listed, third}
	requests := []listenerwire.CatchupRegisterRequest{acknowledged(t, listed, betaTopic), acknowledged(t, third, alphaTopic)}
	race.arm([]string{listed.contextSubject(), third.contextSubject()})
	var answers []<-chan asked[registrationReply]
	for i, c := range racers {
		answers = append(answers, askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, requests[i])))
	}
	var holders []*contextClient
	for i, ch := range answers {
		what := fmt.Sprintf("racing registration %d", i)
		if admittedOrCapped(t, what, racers[i], requests[i], testwait.Receive(t, what+"'s answer", ch)) {
			holders = append(holders, racers[i])
		}
	}
	if len(holders) != 1 {
		t.Fatalf("%d of the racing registrations committed, want one", len(holders))
	}
	registered := 0
	for _, c := range []*contextClient{kept, listed, third} {
		if h := r.writer.Head(c.sid, c.ctx); h.Value != nil && h.Value.Status == listenerwire.CatchupStatusRegistered {
			registered++
		}
	}
	if registered != 2 {
		t.Errorf("%d contexts are registered after the race, want the cap of 2", registered)
	}
	listsExactly(t, r, "the race of a re-registration and a registration at the cap", rigSession, kept, holders[0])
}

// Sixty registrations on twenty replicas stay below the stream's batch limit (case 33, ninth run):
// sixty registrations of different sessions across twenty replicas each store their topic's text
// and index keys in a batch of its own, which commits, then are held at their commits until all
// have reached them and sent at once, with every commit batch held at its replica's pinned
// connection once sent (its last message, the head, withheld), so each commit batch a replica opens
// stays open. No replica opens more than two batches, none is refused for the stream's limit of open
// batches, so no replica sends a batch again for it, and every registration commits once the
// commits are released.
func TestSixtyRegistrationsOnTwentyClientsStayBelowTheBatchLimit(t *testing.T) {
	const replicas, registrations = 20, 60
	var sessions []string
	for i := range registrations {
		sessions = append(sessions, fmt.Sprintf("ses_batches_%02d", i))
	}
	r := newRig(t, rigConfig{sessions: sessions})
	gate := &barrier{}
	var all []*replica
	var logs []*logLines
	var holds []*testnats.Withheld
	for i := range replicas {
		name := fmt.Sprintf("r%02d", i)
		lines := &logLines{}
		all = append(all, r.made(name, i%3, replicaConfig{logger: slog.New(slog.NewJSONHandler(lines, nil)), hooks: catchup.Hooks{RecordWriting: gate.hook(name)}}))
		logs = append(logs, lines)
	}
	startTogether(t, r, all)
	release := func() {
		for _, held := range holds {
			held.Release()
		}
	}
	defer release()
	var contexts []*contextClient
	var requests []listenerwire.CatchupRegisterRequest
	var subjects []string
	for _, sid := range sessions {
		c := r.contextOf(len(contexts)%3, sid, 0)
		contexts = append(contexts, c)
		requests = append(requests, acknowledged(t, c, alphaTopic))
		subjects = append(subjects, c.contextSubject())
	}
	// A registration's text batch ends before its commit batch opens; only the commit batch, whose
	// last message is the head, is held.
	for _, p := range all {
		for _, c := range contexts {
			holds = append(holds, p.pinned.Withhold(catchuptest.HeadKey(t, c.sid, c.ctx), "Nats-Batch-Commit"))
		}
	}
	gate.arm(subjects)
	var answers []<-chan asked[registrationReply]
	for i, c := range contexts {
		answers = append(answers, askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, requests[i])))
	}
	slotsSent := func(p *replica) int {
		n := 0
		for _, subject := range p.pinnedSubjects(t) {
			if strings.HasPrefix(subject, "$KV."+native.ContextRecordsBucket+"."+native.ContextSlotKeyToken+".") {
				n++
			}
		}
		return n
	}
	testwait.Receive(t, "every registration to reach its commit", gate.complete)
	gate.mu.Lock()
	reached := map[string]int{}
	for _, name := range gate.arrived {
		reached[name]++
	}
	gate.mu.Unlock()
	// Each slot record a replica sent opens a batch whose commit is held, so it stays open. A head
	// that holds a commit before the release was written outside a held batch, which ends the wait too.
	committed := func() []string {
		var heads []string
		for _, c := range contexts {
			if h := r.writer.Head(c.sid, c.ctx); h.Value != nil {
				heads = append(heads, c.ctx)
			}
		}
		return heads
	}
	testwait.Until(t, "each replica to open the batches it may", func() (string, bool) {
		if heads := committed(); len(heads) > 0 {
			return fmt.Sprintf("%d heads hold a commit", len(heads)), true
		}
		opened, want := 0, 0
		for _, p := range all {
			sent := slotsSent(p)
			if sent > 2 {
				return fmt.Sprintf("replica %s opened %d batches", p.name, sent), true
			}
			opened += sent
			want += min(2, reached[p.name])
		}
		return fmt.Sprintf("%d of %d batches opened", opened, want), opened == want
	})
	if heads := committed(); len(heads) > 0 {
		t.Fatalf("the heads of %v hold a commit while every batch's commit is held, want each commit in a held batch", heads)
	}
	for _, p := range all {
		if sent := slotsSent(p); sent > 2 {
			t.Errorf("replica %s opened %d batches at once, want at most 2", p.name, sent)
		}
	}
	release()
	for i, ch := range answers {
		got := testwait.Receive(t, "a registration's answer", ch)
		if got.err != nil {
			t.Fatalf("registration %d: %v", i, got.err)
		}
		admitted(t, fmt.Sprintf("registration %d", i), got.answer)
	}
	for i, lines := range logs {
		if n := lines.batchesSentAgain(); n != 0 {
			t.Errorf("replica %s sent %d batches again after the stream refused them busy, want none", all[i].name, n)
		}
	}
}

func startTogether(t *testing.T, r *rig, replicas []*replica) {
	t.Helper()
	started := make(chan error, len(replicas))
	for _, p := range replicas {
		go func() {
			if err := p.service.Start(testnats.Context(t)); err != nil {
				started <- fmt.Errorf("start the replica %s: %w", p.name, err)
				return
			}
			started <- nil
		}()
	}
	for range replicas {
		if err := testwait.Receive(t, "the start of each replica", started); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range replicas {
		testwait.Until(t, "the replica "+p.name+" to serve its endpoints", func() (bool, bool) {
			serving := catchup.ServingForTest(p.service)
			return serving, serving
		})
	}
	for _, subject := range catchuptest.EndpointSubjects() {
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, strings.ReplaceAll(subject, "*", "interest"))
	}
}

// batchesSentAgain counts the lines that tell of a batch the stream refused busy and the replica
// sends again.
func (l *logLines) batchesSentAgain() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), "catch-up sends a context's batch again")
}

// An old idle head adds no write before the slot batch: a session's first context committed its
// registration and lost its replica before the confirmation, and that registration's record then
// left ENVOY_NOTIFICATIONS. A registration of a second context, on a replica of its own, reads the
// slot record last before its commit, and between that read and the batch writes nothing: it reads
// no other context's head, so it neither waits for that head's landing nor confirms it.
func TestAnOldIdleHeadAddsNoWriteBeforeTheSlotBatch(t *testing.T) {
	r := newRig(t, rigConfig{})
	idle := r.contextOf(1, rigSession, 0)
	_, _, cut := committedBeforeReplicaLoss(t, r, idle)
	expireUnconfirmed(t, r, cut)
	events := &recorder[string]{}
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: func(_ context.Context, subject string) { events.add("write " + subject) }}})
	slots := slotSubject(t, rigSession)
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Stream == catchuptest.ContextRecordsStream && read.Subject == slots && read.Seq == 0 {
			events.add("read " + slots)
		}
		return leader()
	})
	second := r.contextOf(1, rigSession, 1)
	second.registered(alphaTopic)
	all := events.all()
	batch := slices.Index(all, "write "+slots)
	for i := batch + 1; i < len(all); i++ {
		if all[i] == "write "+slots {
			batch = i
		}
	}
	if batch < 0 {
		t.Fatalf("the registration wrote no slot record: %v", all)
	}
	read := -1
	for i, event := range all[:batch] {
		if event == "read "+slots {
			read = i
		}
	}
	if read < 0 {
		t.Fatalf("the registration read no slot record before its batch: %v", all)
	}
	if between := all[read+1 : batch]; len(between) != 0 {
		t.Errorf("the registration wrote %v between its read of the slot record and its batch, want nothing", between)
	}
	if h := r.writer.Head(idle.sid, idle.ctx); h.Value == nil || h.Value.Registration.ContextRetirementPair != nil {
		t.Errorf("the registration beside the idle head left it %+v, want its registration unconfirmed", h)
	}
	listsExactly(t, r, "the registration beside the idle head", rigSession, idle, second)
}
