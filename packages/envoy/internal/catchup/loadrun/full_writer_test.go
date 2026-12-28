//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
)

const (
	fullAlive   = "fan.alive"
	fullControl = "full.control."

	fullOpenBatches = 8
	// fullBatchMost is how many copies one batch holds at most. The server takes 1,000.
	fullBatchMost = 500
	fullSendWait  = 5 * time.Second

	fullConditionFails = "the condition does not hold"

	fullWrongLast = 10071
	fullUnderWay  = 10164
	fullTooMany   = 10210
)

// The points at which a write of the writer is on its way without its answer, or its answer is not noted
// yet. A writer can be told to stand still at the nth time that it comes to one.
var fullPoints = []string{"decided", "opened", "sent", "stored", "noted", "numbers-sent", "numbers-stored"}

// fullWriter is one process of fan-out: it owns all slices, or waits until their owner has not renewed its
// mark for the length of a lease.
type fullWriter struct {
	c             fullConfig
	name          string
	logID, mailID string
	fault         string
	nc            *natsgo.Conn
	js            jetstream.JetStream
	rows          *fullRows

	// single is the session whose copies go one by one, or -1, and heldUntil the moment until which each
	// batch of copies is held back.
	single    atomic.Int64
	heldUntil atomic.Int64

	pauseMu sync.Mutex
	pauseAt string
	pauseIn int
	arm     *fullArm

	linkMu   sync.Mutex
	link     context.Context
	linkDown context.CancelFunc

	termMu sync.Mutex
	term   *fullTerm

	outstanding plainOutstanding
}

// fullArm is the order to stand still with stored copies stored whose numbers are not, and decided more
// decided and not sent.
type fullArm struct {
	stored, decided         int
	storedNow, decidedNow   int
	released                chan struct{}
	standing                bool
	withoutCondition, ended bool
}

type fullOrder struct {
	Do      string        `json:"do"`
	Point   string        `json:"point,omitempty"`
	Nth     int           `json:"nth,omitempty"`
	For     time.Duration `json:"for,omitempty"`
	Session int64         `json:"session,omitempty"`
	Stored  int           `json:"stored,omitempty"`
	Decided int           `json:"decided,omitempty"`
}

// fullStanding is what a writer says of itself.
type fullStanding struct {
	Owner bool `json:"owner"`
	// Behind is how many copies it still owes, and Read the last message that it has read.
	Behind int    `json:"behind"`
	Read   uint64 `json:"read"`
	// Marked is the message up to which every slice's numbers are stored.
	Marked uint64 `json:"marked"`
	// Waits is how long the oldest of its writes has had no answer.
	Waits time.Duration `json:"waits"`
	Error string        `json:"error,omitempty"`
}

// TestFullWriterProcess is one writer, and does nothing in an ordinary run.
func TestFullWriterProcess(t *testing.T) {
	name := os.Getenv("FULL_WRITER")
	if name == "" {
		return
	}
	w := &fullWriter{
		c: must(fullDecode(os.Getenv("FULL_CONFIG"))), name: name, logID: os.Getenv("FULL_LOG"), mailID: os.Getenv("FULL_MAILBOX"),
		fault: os.Getenv("FULL_FAULT"), rows: newFullRows(os.Getenv("FULL_ROWS"), name),
	}
	defer w.rows.close()
	w.single.Store(-1)
	w.connected()
	// What was handed to a connection that broke is never sent on the next one, so a write that has no
	// answer is decided again.
	w.nc = must(natsgo.Connect(os.Getenv("PLAIN_URLS"), append(plainOptions(name), natsgo.ReconnectBufSize(-1),
		natsgo.DisconnectErrHandler(func(*natsgo.Conn, error) { w.disconnected() }), natsgo.ReconnectHandler(func(*natsgo.Conn) { w.connected() }))...))
	defer w.nc.Close()
	w.js = must(jetstream.New(w.nc))
	must(w.nc.Subscribe(fullControl+name, func(msg *natsgo.Msg) { _ = msg.Respond(encodePlain(w.order(msg.Data))) }))
	must(0, w.nc.Flush())
	ctx, stop := context.WithCancel(context.Background())
	var serving sync.WaitGroup
	serving.Go(func() { w.serve(ctx) })
	fmt.Println(plainReady)
	_, _ = io.Copy(io.Discard, os.Stdin)
	stop()
	serving.Wait()
}

func (w *fullWriter) connected() {
	w.linkMu.Lock()
	defer w.linkMu.Unlock()
	w.link, w.linkDown = context.WithCancel(context.Background())
}

func (w *fullWriter) disconnected() {
	w.linkMu.Lock()
	defer w.linkMu.Unlock()
	w.linkDown()
}

// sending ends with ctx, after the time that a write waits for its answer, and with the connection.
func (w *fullWriter) sending(ctx context.Context) (context.Context, context.CancelFunc) {
	w.linkMu.Lock()
	link := w.link
	w.linkMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, fullSendWait)
	stop := context.AfterFunc(link, cancel)
	return ctx, func() { stop(); cancel() }
}

func (w *fullWriter) order(data []byte) fullStanding {
	var order fullOrder
	if err := json.Unmarshal(data, &order); err != nil {
		return fullStanding{Error: err.Error()}
	}
	w.pauseMu.Lock()
	switch order.Do {
	case "pause":
		w.pauseAt, w.pauseIn = order.Point, order.Nth
	case "arm":
		w.arm = &fullArm{stored: order.Stored, decided: order.Decided, released: make(chan struct{}), withoutCondition: w.fault == "condition"}
	case "hold":
		w.heldUntil.Store(time.Now().Add(order.For).UnixNano())
	case "single":
		w.single.Store(order.Session)
	case "say":
	default:
		w.pauseMu.Unlock()
		return fullStanding{Error: "no such order: " + order.Do}
	}
	w.pauseMu.Unlock()
	w.termMu.Lock()
	term := w.term
	w.termMu.Unlock()
	if term == nil {
		return fullStanding{}
	}
	said := term.standing()
	said.Waits, _ = w.outstanding.oldest()
	return said
}

// stand stops the whole process, as one that the machine takes the processor from, until it is told to go
// on.
func (w *fullWriter) stand() {
	_ = w.nc.Flush()
	w.rows.flush()
	_ = syscall.Kill(os.Getpid(), syscall.SIGSTOP)
	// The signal can reach the process a moment after the call returns.
	time.Sleep(20 * time.Millisecond)
}

// at stands still where the order names point and this is the nth time.
func (w *fullWriter) at(point string) {
	w.pauseMu.Lock()
	stand := false
	if point != "" && w.pauseAt == point {
		if w.pauseIn--; w.pauseIn <= 0 {
			w.pauseAt, stand = "", true
		}
	}
	w.pauseMu.Unlock()
	if stand {
		w.stand()
	}
}

// decided notes that copies are ready to be sent, and says whether to send them with their condition. Once
// the order to stand still has its stored copies, further ones wait here until the process goes on.
func (w *fullWriter) decided(copies int) (conditional bool) {
	w.pauseMu.Lock()
	arm := w.arm
	if arm == nil || arm.ended || arm.storedNow < arm.stored {
		w.pauseMu.Unlock()
		return true
	}
	arm.decidedNow += copies
	stand := arm.decidedNow >= arm.decided && !arm.standing
	arm.standing = arm.standing || stand
	w.pauseMu.Unlock()
	if stand {
		w.rows.row("stands", time.Now(), arm.storedNow, arm.decidedNow)
		w.stand()
		w.pauseMu.Lock()
		arm.ended = true
		w.pauseMu.Unlock()
		close(arm.released)
	}
	<-arm.released
	return !arm.withoutCondition
}

func (w *fullWriter) storedCopies(copies int) {
	w.pauseMu.Lock()
	defer w.pauseMu.Unlock()
	if w.arm != nil && !w.arm.ended {
		w.arm.storedNow += copies
	}
}

// keepsNumbers says that the numbers wait, since the writer is to stand still with some that are not stored.
func (w *fullWriter) keepsNumbers() bool {
	w.pauseMu.Lock()
	defer w.pauseMu.Unlock()
	return w.arm != nil && !w.arm.ended
}

// serve waits for the slices to be free, owns them until another writer has taken them, and waits again.
func (w *fullWriter) serve(ctx context.Context) {
	var seen uint64
	since := time.Now()
	for ctx.Err() == nil {
		var alive fullOwner
		wait, cancel := w.sending(ctx)
		revision, err := fullRecordOf(wait, w.nc, fullFanout, fullAlive, &alive)
		cancel()
		switch {
		case err != nil:
		case revision != seen:
			seen, since = revision, time.Now()
		case revision == 0 || time.Since(since) >= w.c.Lease:
			term, err := w.takeOver(ctx, revision, alive.Term+1)
			if err != nil {
				w.rows.row("takeovers", time.Now(), "failed: "+strings.ReplaceAll(err.Error(), "\t", " "), 0, 0, 0)
				seen = 0
				break
			}
			term.run()
			seen, since = 0, time.Now()
		}
		select {
		case <-ctx.Done():
		case <-time.After(w.c.Lease / 7):
		}
	}
}

// fullTerm is the time in which a writer owns the slices.
type fullTerm struct {
	w     *fullWriter
	ctx   context.Context
	stop  context.CancelFunc
	term  uint64
	alive uint64
	work  sync.WaitGroup

	mu       sync.Mutex
	targets  []*fullTarget
	slices   []*fullSlice
	read     uint64
	acked    uint64
	followed uint64
	follows  bool
}

// fullTarget is a session as the owner of its slice knows it.
type fullTarget struct {
	index  int
	name   string
	slice  *fullSlice
	newest fullNumber
	dirty  bool
	busy   bool
	queued bool
	owed   []fullOwed
}

// fullOwed is a copy that a session still has to get.
type fullOwed struct {
	message      uint64
	stored, read time.Time
	rights       string
}

type fullSlice struct {
	number   int
	revision uint64
	open     int
	waiting  []*fullTarget
	members  []*fullTarget
	// parts is each message that the slice is not through with, and how many copies of it are owed.
	parts []fullPart
	// floors is for each batch under way a number that all of its copies will lie above.
	floors map[*fullTarget]uint64
	marked fullMark
}

type fullPart struct {
	message uint64
	left    int
}

// takeOver makes w the owner of every slice, step by step: the owner keys first, so that the former
// owner's numbers are refused from then on, then the numbers as they stand, then the end of the mailbox,
// which can hold copies whose numbers were never stored.
func (w *fullWriter) takeOver(ctx context.Context, alive, number uint64) (*fullTerm, error) {
	began := time.Now()
	step := func(name string, copies, raised int) {
		w.rows.row("takeovers", time.Now(), name, fmt.Sprintf("%.6f", time.Since(began).Seconds()), copies, raised)
	}
	revision, err := w.keep(ctx, fullAlive, fullOwner{w.name, number}, alive)
	if err != nil {
		return nil, fmt.Errorf("take the mark of the owner: %w", err)
	}
	t := &fullTerm{w: w, term: number, alive: revision, follows: true}
	t.ctx, t.stop = context.WithCancel(ctx)
	fail := func(what string, err error) (*fullTerm, error) {
		t.stop()
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	t.work.Go(t.renew)
	for i := range w.c.Slices {
		slice := &fullSlice{number: i, floors: map[*fullTarget]uint64{}}
		var owner fullOwner
		wait, cancel := w.sending(ctx)
		before, err := fullRecordOf(wait, w.nc, fullFanout, fullOwnerSubject(i), &owner)
		cancel()
		if err != nil {
			return fail("read an owner key", err)
		}
		if slice.revision, err = w.keep(ctx, fullOwnerSubject(i), fullOwner{w.name, number}, before); err != nil {
			return fail("take an owner key", err)
		}
		t.slices = append(t.slices, slice)
	}
	step("owns every slice", 0, 0)

	byName := map[string]*fullTarget{}
	for i := range w.c.sessions() {
		slice := t.slices[w.c.slice(i)]
		target := &fullTarget{index: i, name: w.c.name(i), slice: slice}
		slice.members = append(slice.members, target)
		t.targets = append(t.targets, target)
		byName[fullNumberSubject(target.name)] = target
	}
	marks := 0
	if err := fullEachLast(ctx, w.js, fullFanout, []string{"fan.s.>", "fan.m.>"}, false, func(msg jetstream.Msg, _ uint64) error {
		if target := byName[msg.Subject()]; target != nil {
			return json.Unmarshal(msg.Data(), &target.newest)
		}
		slice, err := strconv.Atoi(strings.TrimPrefix(msg.Subject(), "fan.m."))
		if err != nil || slice >= len(t.slices) {
			return fmt.Errorf("a record on %s", msg.Subject())
		}
		marks++
		return json.Unmarshal(msg.Data(), &t.slices[slice].marked)
	}); err != nil {
		return fail("read the numbers", err)
	}
	if marks != len(t.slices) {
		return fail("read the numbers", fmt.Errorf("%d slices have a mark, want %d", marks, len(t.slices)))
	}
	from := t.slices[0].marked
	for _, slice := range t.slices {
		if slice.marked.Mailbox != w.mailID || slice.marked.Log != w.logID {
			return fail("read the numbers", fmt.Errorf("slice %d stands in another mailbox or log: %+v", slice.number, slice.marked))
		}
		from.Number, from.Message = min(from.Number, slice.marked.Number), min(from.Message, slice.marked.Message)
	}
	step("has the numbers", len(t.targets), 0)

	copies, raised, err := t.follow(from.Number+1, step)
	if err != nil {
		return fail("read the end of the mailbox", err)
	}
	step("has the end of the mailbox", copies, raised)
	t.read = from.Message
	w.termMu.Lock()
	w.term = t
	w.termMu.Unlock()
	t.work.Go(func() { t.consume(from.Message + 1) })
	for _, slice := range t.slices {
		t.work.Go(func() { t.keepNumbers(slice) })
	}
	return t, nil
}

func (t *fullTerm) run() {
	<-t.ctx.Done()
	t.work.Wait()
	t.w.termMu.Lock()
	t.w.term = nil
	t.w.termMu.Unlock()
	t.w.rows.row("takeovers", time.Now(), "is no longer the owner", 0, 0, 0)
}

// keep writes value on subject of fan-out's state while its last revision is before.
func (w *fullWriter) keep(ctx context.Context, subject string, value any, before uint64) (uint64, error) {
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(before, 10))
	msg.Data = encodePlain(value)
	wait, cancel := w.sending(ctx)
	defer cancel()
	return plainWriteMark(wait, w.nc, msg)
}

func fullRefusal(err error) int {
	var refused *plainAPIError
	if errors.As(err, &refused) {
		return refused.ErrCode
	}
	return 0
}

func (t *fullTerm) renew() {
	ticker := time.NewTicker(t.w.c.Renew)
	defer ticker.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-ticker.C:
		}
		revision, err := t.w.keep(t.ctx, fullAlive, fullOwner{t.w.name, t.term}, t.alive)
		switch {
		case err == nil:
			t.alive = revision
		case fullRefusal(err) == fullWrongLast:
			var alive fullOwner
			wait, cancel := t.w.sending(t.ctx)
			revision, err := fullRecordOf(wait, t.w.nc, fullFanout, fullAlive, &alive)
			cancel()
			if err != nil {
				continue
			}
			// A renewal whose answer was lost is its own.
			if alive.Writer == t.w.name && alive.Term == t.term {
				t.alive = revision
				continue
			}
			t.stop()
			return
		}
	}
}

// follow reads the mailbox from the copy from on, its headers alone, and raises each number that lies below
// a copy. It answers once it has come to the end, and then goes on for as long as a late copy of the former
// owner can still come.
func (t *fullTerm) follow(from uint64, step func(string, int, int)) (copies, raised int, err error) {
	wait, cancel := t.w.sending(t.ctx)
	_, last, err := fullFirst(wait, t.w.nc)
	cancel()
	if err != nil {
		return 0, 0, err
	}
	t.acked, t.followed = max(last, from-1), from-1
	consumer, err := t.w.js.OrderedConsumer(t.ctx, plainMail, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: from, HeadersOnly: true})
	if err != nil {
		return 0, 0, err
	}
	messages, err := consumer.Messages(jetstream.PullMaxMessages(2000))
	if err != nil {
		return 0, 0, err
	}
	next := func(ctx context.Context) error {
		msg, err := messages.Next(jetstream.NextContext(ctx))
		if err != nil {
			return err
		}
		meta, err := msg.Metadata()
		if err != nil {
			return err
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(msg.Subject(), fullMailPrefix), ".")
		index, err := t.w.c.index(name)
		if err != nil {
			return err
		}
		log, message, err := fullParseFrom(msg.Headers().Get(fullFromHeader))
		if err != nil {
			return err
		}
		copies++
		t.mu.Lock()
		defer t.mu.Unlock()
		t.followed = meta.Sequence.Stream
		if target := t.targets[index]; meta.Sequence.Stream > target.newest.Number {
			target.newest = fullNumber{meta.Sequence.Stream, log, message}
			target.dirty = !t.forgets(target, message)
			raised++
		}
		return nil
	}
	for t.followed < last {
		if err := next(t.ctx); err != nil {
			messages.Stop()
			return copies, raised, err
		}
	}
	until := time.Now().Add(t.w.c.Follow)
	t.work.Go(func() {
		defer messages.Stop()
		ctx, cancel := context.WithDeadline(t.ctx, until)
		defer cancel()
		for next(ctx) == nil {
		}
		t.mu.Lock()
		t.follows = false
		t.mu.Unlock()
		step("has followed the mailbox", copies, raised)
	})
	return copies, raised, nil
}

// consume reads the log from the message from on, in its order, and notes for each recipient the copy that
// it is owed.
func (t *fullTerm) consume(from uint64) {
	for t.ctx.Err() == nil {
		err := t.consumeOnce(from)
		if t.ctx.Err() != nil {
			return
		}
		t.w.rows.row("alerts", time.Now(), "", fmt.Sprintf("the log is read again: %v", err))
		time.Sleep(200 * time.Millisecond)
		t.mu.Lock()
		from = t.read + 1
		t.mu.Unlock()
	}
}

func (t *fullTerm) consumeOnce(from uint64) error {
	consumer, err := t.w.js.OrderedConsumer(t.ctx, plainMessages, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: from, HeadersOnly: true})
	if err != nil {
		return err
	}
	messages, err := consumer.Messages(jetstream.PullMaxMessages(1000))
	if err != nil {
		return err
	}
	defer messages.Stop()
	for {
		msg, err := messages.Next(jetstream.NextContext(t.ctx))
		if err != nil {
			return err
		}
		now := time.Now()
		meta, err := msg.Metadata()
		if err != nil {
			return err
		}
		recipients, err := t.w.c.recipients(msg.Headers().Get(fullToHeader))
		if err != nil {
			return err
		}
		t.owe(meta.Sequence.Stream, meta.Timestamp, now, recipients)
	}
}

// owe notes the copies of one message, but those that a slice is already through with and those that the
// session has: the newest copy says from which message it came, and every one up to that was copied before.
func (t *fullTerm) owe(message uint64, stored, read time.Time, recipients []fullRecipient) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if message <= t.read {
		return
	}
	t.read = message
	for _, each := range recipients {
		target := t.targets[each.session]
		slice := target.slice
		if message <= slice.marked.Message || t.has(target, message) {
			continue
		}
		target.owed = append(target.owed, fullOwed{message: message, stored: stored, read: read, rights: each.rights})
		if n := len(slice.parts); n != 0 && slice.parts[n-1].message == message {
			slice.parts[n-1].left++
		} else {
			slice.parts = append(slice.parts, fullPart{message, 1})
		}
		t.start(target)
	}
}

func (t *fullTerm) has(target *fullTarget, message uint64) bool {
	return t.w.fault != "message" && target.newest.Log == t.w.logID && message <= target.newest.Message
}

// start opens a batch for target, or has it wait while its slice has no room. The caller holds t.mu.
func (t *fullTerm) start(target *fullTarget) {
	if target.busy || target.queued || len(target.owed) == 0 || t.ctx.Err() != nil {
		return
	}
	if target.slice.open >= fullOpenBatches {
		target.queued = true
		target.slice.waiting = append(target.slice.waiting, target)
		return
	}
	target.slice.open++
	target.busy = true
	t.work.Go(func() { t.write(target) })
}

// through notes that slice is through with a copy of each of owed.
func (s *fullSlice) through(owed []fullOwed) {
	for _, each := range owed {
		i := sort.Search(len(s.parts), func(i int) bool { return s.parts[i].message >= each.message })
		s.parts[i].left--
	}
	for len(s.parts) != 0 && s.parts[0].left == 0 {
		s.parts = s.parts[1:]
	}
}

// write stores what target is owed, one batch after another, until nothing is left or the term ends.
func (t *fullTerm) write(target *fullTarget) {
	for {
		t.mu.Lock()
		for len(target.owed) != 0 && t.has(target, target.owed[0].message) {
			target.slice.through(target.owed[:1])
			target.owed = target.owed[1:]
		}
		if len(target.owed) == 0 || t.ctx.Err() != nil {
			target.busy = false
			target.slice.open--
			if len(target.slice.waiting) != 0 {
				next := target.slice.waiting[0]
				target.slice.waiting = target.slice.waiting[1:]
				next.queued = false
				t.start(next)
			}
			t.mu.Unlock()
			return
		}
		most := fullBatchMost
		if t.w.single.Load() == int64(target.index) {
			most = 1
		}
		owed := target.owed[:min(most, len(target.owed))]
		target.owed = target.owed[len(owed):]
		target.slice.floors[target] = t.acked
		newest := target.newest
		t.mu.Unlock()

		stored, skipped := t.store(target, owed, newest)

		t.mu.Lock()
		if stored != nil {
			t.acked = max(t.acked, stored.Number)
			if stored.Number >= target.newest.Number {
				target.newest = *stored
				target.dirty = !t.forgets(target, stored.Message)
			}
		}
		if stored != nil || skipped == len(owed) {
			target.slice.through(owed)
		}
		delete(target.slice.floors, target)
		t.mu.Unlock()
		t.w.at("noted")
	}
}

// forgets is the planted fault in which the number of one in ten of the copies whose live text is lost is
// not stored.
func (t *fullTerm) forgets(target *fullTarget, message uint64) bool {
	return t.w.fault == "number" && fullHeldBack(target.name, message, t.w.c.Lose)
}

func fullHeldBack(name string, message uint64, lose int) bool {
	lost, second := fullLot("live", name, message, lose)
	return lost && second%10 == 0
}

// store stores a copy of each of owed behind the newest one of the session, and answers the newest one
// then. The condition holds while the last copy on any name of the session is the one that the writer
// knows. A refusal names the last copy that the store has.
func (t *fullTerm) store(target *fullTarget, owed []fullOwed, newest fullNumber) (stored *fullNumber, skipped int) {
	w := t.w
	var sent time.Time
	condition, before := newest.Number, newest.Number
	refused := func(reason string, named uint64) {
		w.rows.row("refusals", time.Now(), target.name, reason, condition, named, len(owed)-skipped)
	}
	for tries := 1; t.ctx.Err() == nil; tries++ {
		left := owed[skipped:]
		if len(left) == 0 {
			newest := fullNumber{before, newest.Log, newest.Message}
			return &newest, skipped
		}
		if held := time.Until(time.Unix(0, w.heldUntil.Load())); held > 0 {
			time.Sleep(1500 * time.Millisecond)
		}
		conditional := w.decided(len(left))
		w.at("decided")
		if sent.IsZero() {
			sent = time.Now()
		}
		last, err := t.send(target, left, condition, before, conditional)
		if err == nil {
			answered := time.Now()
			w.storedCopies(len(left))
			w.at("stored")
			for i, each := range left {
				number := last - uint64(len(left)-1-i)
				behind := number - 1
				if i == 0 {
					behind = before
				}
				w.rows.row("appends", target.name, each.message, number, behind, each.read, sent, answered, len(left), tries)
			}
			return &fullNumber{last, w.logID, left[len(left)-1].message}, skipped
		}
		switch code := fullRefusal(err); code {
		case fullWrongLast:
			named, parseErr := fullNamed(err)
			if parseErr != nil {
				refused("a refusal without a number: "+err.Error(), 0)
				continue
			}
			refused(fullConditionFails, named)
			if named > before {
				newest = t.learn(target, named)
				condition, before = named, named
				for skipped < len(owed) && newest.Log == w.logID && owed[skipped].message <= newest.Message {
					w.rows.row("found", target.name, owed[skipped].message, owed[skipped].read, time.Now())
					skipped++
				}
				continue
			}
			// The copy that the writer names is gone. The mailbox loses copies only at its front, so one
			// that lies at or behind its first is damaged.
			if t.damaged(before) {
				w.rows.row("alerts", time.Now(), target.name, fmt.Sprintf("copy %d is not there, and the mailbox begins before it", before))
			}
			condition = named
		case fullUnderWay:
			refused("another write is under way", 0)
			fullSleep(t.ctx, 20*time.Millisecond)
		case fullTooMany:
			refused("too many open batches", 0)
			fullSleep(t.ctx, 50*time.Millisecond)
		default:
			refused("no answer: "+strings.ReplaceAll(err.Error(), "\t", " "), 0)
			fullSleep(t.ctx, 100*time.Millisecond)
		}
	}
	return nil, skipped
}

func fullSleep(ctx context.Context, wait time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(wait):
	}
}

// fullNamed is the number that a refused condition names.
func fullNamed(err error) (uint64, error) {
	var refused *plainAPIError
	if !errors.As(err, &refused) {
		return 0, err
	}
	number, ok := strings.CutPrefix(refused.Description, "wrong last sequence: ")
	if !ok {
		return 0, fmt.Errorf("the refusal says %q", refused.Description)
	}
	return strconv.ParseUint(number, 10, 64)
}

// learn says from which message the copy with a number above the writer's own came.
func (t *fullTerm) learn(target *fullTarget, number uint64) fullNumber {
	t.mu.Lock()
	known := target.newest
	t.mu.Unlock()
	if known.Number == number {
		return known
	}
	for t.ctx.Err() == nil {
		wait, cancel := t.w.sending(t.ctx)
		found, err := fullCopyAt(wait, t.w.nc, t.w.c, t.w.rows, target.name, number)
		cancel()
		if err == nil {
			return fullNumber{number, found.log, found.message}
		}
		if errors.Is(err, errPlainNoCopy) {
			break
		}
		fullSleep(t.ctx, 100*time.Millisecond)
	}
	return fullNumber{Number: number}
}

func (t *fullTerm) damaged(number uint64) bool {
	for t.ctx.Err() == nil {
		wait, cancel := t.w.sending(t.ctx)
		first, _, err := fullFirst(wait, t.w.nc)
		cancel()
		if err == nil {
			return number >= first
		}
		fullSleep(t.ctx, 100*time.Millisecond)
	}
	return false
}

// send stores the copies of owed as one message or as one batch, and answers the number of the last.
func (t *fullTerm) send(target *fullTarget, owed []fullOwed, condition, before uint64, conditional bool) (last uint64, err error) {
	w := t.w
	ctx, cancel := w.sending(context.WithoutCancel(t.ctx))
	defer cancel()
	guard := func(msg *natsgo.Msg) {
		if conditional {
			msg.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(condition, 10))
			msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, fullMailPrefix+target.name+".*")
		}
	}
	msgs := make([]*natsgo.Msg, len(owed))
	for i, each := range owed {
		msg := natsgo.NewMsg(fullSubject(target.name, each.rights))
		msg.Header.Set(fullFromHeader, fullFrom(w.logID, each.message))
		if i == 0 {
			msg.Header.Set(fullBeforeHeader, strconv.FormatUint(before, 10))
			guard(msg)
		} else {
			msg.Header.Set(fullBeforeHeader, fullDirectly)
		}
		msg.Data = fullBody(each.message, each.stored, w.c.CopyBytes)
		msgs[i] = msg
	}
	if w.c.Guard == fullGuardEnds {
		guard(msgs[len(msgs)-1])
	}
	return w.batch(ctx, msgs, "opened", "sent")
}

// batch stores msgs all or none, and answers the sequence of the last. The first message of a batch waits
// for its answer, since a store that has too many open batches refuses it there.
func (w *fullWriter) batch(ctx context.Context, msgs []*natsgo.Msg, opened, sent string) (last uint64, err error) {
	var id string
	wait := nuid.Next()
	w.outstanding.begin(wait)
	defer w.outstanding.end(wait)
	if len(msgs) > 1 {
		id = nuid.Next()
		for i, msg := range msgs {
			msg.Header.Set("Nats-Batch-Id", id)
			msg.Header.Set("Nats-Batch-Sequence", strconv.Itoa(i+1))
		}
		msgs[len(msgs)-1].Header.Set("Nats-Batch-Commit", "1")
	}
	for i, msg := range msgs[:len(msgs)-1] {
		if i != 0 {
			if err := w.nc.PublishMsg(msg); err != nil {
				return 0, err
			}
			continue
		}
		reply, err := w.nc.RequestMsgWithContext(ctx, msg)
		if err != nil {
			return 0, err
		}
		if len(reply.Data) != 0 {
			if _, err := fullStoredAt(reply.Data, id, len(msgs)); err != nil {
				return 0, err
			}
			return 0, fmt.Errorf("the store answered the first message of a batch with %q", reply.Data)
		}
		w.at(opened)
	}
	commit := msgs[len(msgs)-1]
	if !w.stands(sent) {
		reply, err := w.nc.RequestMsgWithContext(ctx, commit)
		if err != nil {
			return 0, err
		}
		return fullStoredAt(reply.Data, id, len(msgs))
	}
	commit.Reply = w.nc.NewInbox()
	answers, err := w.nc.SubscribeSync(commit.Reply)
	if err != nil {
		return 0, err
	}
	defer func() { _ = answers.Unsubscribe() }()
	if err := w.nc.PublishMsg(commit); err != nil {
		return 0, err
	}
	_ = w.nc.Flush()
	w.at(sent)
	reply, err := answers.NextMsgWithContext(ctx)
	if err != nil {
		return 0, err
	}
	return fullStoredAt(reply.Data, id, len(msgs))
}

func (w *fullWriter) stands(point string) bool {
	w.pauseMu.Lock()
	defer w.pauseMu.Unlock()
	return point != "" && w.pauseAt == point
}

// fullStoredAt is the sequence of the last message where data says that the store took all count of them.
func fullStoredAt(data []byte, id string, count int) (uint64, error) {
	var answer struct {
		Error *plainAPIError `json:"error"`
		Seq   uint64         `json:"seq"`
		Batch string         `json:"batch"`
		Count int            `json:"count"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return 0, fmt.Errorf("the store answered %q: %w", data, err)
	}
	if answer.Error != nil {
		return 0, answer.Error
	}
	if answer.Seq == 0 || answer.Batch != id || id != "" && answer.Count != count {
		return 0, fmt.Errorf("the store answered %q for %d messages of batch %q", data, count, id)
	}
	return answer.Seq, nil
}

// keepNumbers stores, about once a second, the numbers of the slice's sessions that have changed, with the
// numbers up to which they are right, in one batch that holds only while this writer owns the slice.
func (t *fullTerm) keepNumbers(slice *fullSlice) {
	w := t.w
	fullSleep(t.ctx, time.Second*time.Duration(slice.number)/time.Duration(w.c.Slices))
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-ticker.C:
		}
		if w.keepsNumbers() {
			continue
		}
		var sent time.Time
		for tries := 1; t.ctx.Err() == nil; tries++ {
			changed, mark := t.changed(slice)
			if len(changed) == 0 && mark == slice.marked {
				break
			}
			msgs := make([]*natsgo.Msg, 0, len(changed)+1)
			add := func(subject string, value any) {
				msg := natsgo.NewMsg(subject)
				msg.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(slice.revision, 10))
				msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, fullOwnerSubject(slice.number))
				msg.Data = encodePlain(value)
				msgs = append(msgs, msg)
			}
			for target, newest := range changed {
				add(fullNumberSubject(target.name), newest)
			}
			add(fullSliceSubject(slice.number), mark)
			if sent.IsZero() {
				sent = time.Now()
			}
			wait, cancel := w.sending(t.ctx)
			_, err := w.batch(wait, msgs, "", "numbers-sent")
			cancel()
			if err == nil {
				w.at("numbers-stored")
				t.mu.Lock()
				for target, newest := range changed {
					target.dirty = target.dirty && target.newest != newest
				}
				slice.marked = mark
				t.mu.Unlock()
				w.rows.row("numbers", slice.number, sent, time.Now(), len(changed), mark.Number, mark.Message, tries)
				break
			}
			code := fullRefusal(err)
			w.rows.row("refusals", time.Now(), fmt.Sprintf("slice %d", slice.number), "numbers: "+strings.ReplaceAll(err.Error(), "\t", " "), slice.revision, 0, len(changed))
			if code == fullWrongLast {
				t.stop()
				return
			}
			fullSleep(t.ctx, 50*time.Millisecond)
		}
	}
}

// changed is the numbers of slice that are not stored, and the numbers up to which all of them are right
// once they are: below every batch that is under way, and below what the follower has not read yet.
func (t *fullTerm) changed(slice *fullSlice) (map[*fullTarget]fullNumber, fullMark) {
	t.mu.Lock()
	defer t.mu.Unlock()
	changed := map[*fullTarget]fullNumber{}
	for _, target := range slice.members {
		if target.dirty {
			changed[target] = target.newest
		}
	}
	mark := fullMark{Mailbox: t.w.mailID, Number: t.acked, Log: t.w.logID, Message: t.read}
	if t.follows {
		mark.Number = min(mark.Number, t.followed)
	}
	for _, floor := range slice.floors {
		mark.Number = min(mark.Number, floor)
	}
	if len(slice.parts) != 0 {
		mark.Message = slice.parts[0].message - 1
	}
	mark.Number, mark.Message = max(mark.Number, slice.marked.Number), max(mark.Message, slice.marked.Message)
	return changed, mark
}

func (t *fullTerm) standing() fullStanding {
	t.mu.Lock()
	defer t.mu.Unlock()
	said := fullStanding{Owner: t.ctx.Err() == nil, Read: t.read, Marked: t.read}
	for _, slice := range t.slices {
		for _, part := range slice.parts {
			said.Behind += part.left
		}
		said.Marked = min(said.Marked, slice.marked.Message)
	}
	return said
}
