//go:build catchupload

package loadrun

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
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

	fullSendWait = 5 * time.Second
	// fullLowerTries is how often in a row the store may name a lower number and give out the writer's own copy, and
	// fullLowerWait lies between two of these. It reads by the number and checks the condition at one leader, on one
	// store, so one that does both that often does not lag.
	fullLowerTries = 3
	fullLowerWait  = time.Second

	fullConditionFails = "the condition does not hold"

	fullWrongLast = 10071
	fullUnderWay  = 10164
	fullNoBatches = 10174
)

// What a writer finds where the store names a lower number than its own as the session's last. A copy that is there under
// its own number makes it a lag, and after fullLowerTries in a row a wrong search. One that ended was dropped at the
// mailbox's front, which is no fault. With another copy or none under it, the numbers of that server have shifted.
const (
	fullLag         = "lag"
	fullSearchWrong = "search wrong"
	fullShifted     = "shifted"
	fullEnded       = "ended"
)

// The points at which a write of the writer is on its way without its answer, or its answer is not noted
// yet. A writer can be told to stand still at the nth time that it comes to one.
var fullPoints = []string{"decided", "sent", "stored", "noted", "row-sent", "row-stored", "place-sent", "place-stored"}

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

	// heldUntil is the moment until which each copy is held back.
	heldUntil atomic.Int64
	// first and missed are how often this writer had every server asked for a copy that a search had missed: at the first
	// lower number, and where it found a fault. A lag that comes often leaves the second its own share.
	first, missed atomic.Int64

	pauseMu sync.Mutex
	pauseAt string
	pauseIn int
	arm     *fullArm
	// renewed is when this writer sent the owner's mark that the store took last from it.
	renewed time.Time
	// halt is what happens at the point that an order names: the process stands still, and a test has its writer die.
	halt func()

	linkMu   sync.Mutex
	link     context.Context
	linkDown context.CancelFunc

	termMu sync.Mutex
	term   *fullTerm

	outstanding plainOutstanding

	// copies and records are the gates of the two streams that the writer writes to. A writer that stands for two processes
	// uses both of a stream while paired is set, and else the first.
	copies, records [2]fullGate
	paired          atomic.Bool
}

// fullArm is the order to stand still with stored copies stored whose numbers are not, and decided more
// decided and not sent.
type fullArm struct {
	stored, decided         int
	storedNow, decidedNow   int
	released                chan struct{}
	standing                bool
	withoutCondition, ended bool
	// afterMark has it wait for the next renewal of the owner's mark, and marked says that this one has come.
	afterMark, marked bool
}

// due says once that it is time to stand still. The caller holds pauseMu.
func (a *fullArm) due() bool {
	if a.standing || a.decidedNow == 0 || a.decidedNow < a.decided || a.afterMark && !a.marked {
		return false
	}
	a.standing = true
	return true
}

type fullOrder struct {
	Do    string        `json:"do"`
	Point string        `json:"point,omitempty"`
	Nth   int           `json:"nth,omitempty"`
	For   time.Duration `json:"for,omitempty"`
	// One leaves the writer one gate for each stream.
	One     bool  `json:"one,omitempty"`
	Session int64 `json:"session,omitempty"`
	Stored  int   `json:"stored,omitempty"`
	Decided int   `json:"decided,omitempty"`
	// AfterMark has the writer stand still only once it has renewed the owner's mark after the order.
	AfterMark bool `json:"after_mark,omitempty"`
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
	// Renewed is when it sent the mark that the store took last from it.
	Renewed time.Time `json:"renewed"`
	Error   string    `json:"error,omitempty"`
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
	w.halt = w.stand
	w.openGates()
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
	fmt.Fprintf(os.Stderr, "FULL_PROCESSORS %s uses at most %d\n", name, runtime.GOMAXPROCS(0))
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
	return w.linked(ctx, fullSendWait)
}

// linked ends with ctx, after wait, and with the connection.
func (w *fullWriter) linked(ctx context.Context, wait time.Duration) (context.Context, context.CancelFunc) {
	w.linkMu.Lock()
	link := w.link
	w.linkMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, wait)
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
		w.arm = &fullArm{stored: order.Stored, decided: order.Decided, released: make(chan struct{}), withoutCondition: w.fault == "condition", afterMark: order.AfterMark}
	case "hold":
		w.heldUntil.Store(time.Now().Add(order.For).UnixNano())
	case "gate":
		for i := range w.copies {
			w.copies[i].setLeast(order.For)
			w.records[i].setLeast(order.For)
		}
		if order.One {
			w.paired.Store(false)
		}
	case "say":
	default:
		w.pauseMu.Unlock()
		return fullStanding{Error: "no such order: " + order.Do}
	}
	renewed := w.renewed
	w.pauseMu.Unlock()
	w.termMu.Lock()
	term := w.term
	w.termMu.Unlock()
	if term == nil {
		return fullStanding{}
	}
	said := term.standing()
	said.Renewed = renewed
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
		w.halt()
	}
}

// decided notes that a copy is ready to be sent, and says whether to send it with its condition. Once
// the order to stand still has its stored copies, further ones wait here until the process goes on.
func (w *fullWriter) decided() (conditional bool) {
	w.pauseMu.Lock()
	arm := w.arm
	if arm == nil || arm.ended || arm.storedNow < arm.stored {
		w.pauseMu.Unlock()
		return true
	}
	arm.decidedNow++
	w.standWhereDue(arm)
	<-arm.released
	return !arm.withoutCondition
}

// standWhereDue is called with pauseMu held, and gives it back.
func (w *fullWriter) standWhereDue(arm *fullArm) {
	due, stored, decided, renewed := arm.due(), arm.storedNow, arm.decidedNow, w.renewed
	w.pauseMu.Unlock()
	if !due {
		return
	}
	w.rows.row("stands", time.Now(), stored, decided, renewed)
	w.halt()
	w.pauseMu.Lock()
	arm.ended = true
	w.pauseMu.Unlock()
	close(arm.released)
}

// marked notes that the store took the owner's mark that this writer sent at the time sent.
func (w *fullWriter) marked(sent time.Time) {
	w.pauseMu.Lock()
	w.renewed = sent
	if w.arm == nil {
		w.pauseMu.Unlock()
		return
	}
	w.arm.marked = true
	w.standWhereDue(w.arm)
}

func (w *fullWriter) storedCopy() {
	w.pauseMu.Lock()
	defer w.pauseMu.Unlock()
	if w.arm != nil && !w.arm.ended {
		w.arm.storedNow++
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

	// shifts is how many sessions have found that the numbers of the mailbox's leader have shifted. While there is one, no
	// copy is stored: each would get a number that belongs to another.
	shifts atomic.Int64
}

// fullTarget is a session as the owner of its slice knows it.
type fullTarget struct {
	index  int
	name   string
	slice  *fullSlice
	newest fullNumber
	// listed is the numbers of its newest copies as the row names them, the oldest first.
	listed []uint64
	// revision is that of the session's row, and dirty says that the row does not hold newest.
	revision uint64
	dirty    bool
	// rowMu is held while the row is written, and rowed is the newest copy that it names since then.
	rowMu sync.Mutex
	rowed fullNumber
	busy  bool
	// owed is what the session still has to get, with the copy that is under way.
	owed []fullOwed
	// queued is what the gate knows: whether more than one copy waits.
	queued bool
}

// last is the last number of the list, or 0.
func (t *fullTarget) last() uint64 {
	if len(t.listed) == 0 {
		return 0
	}
	return t.listed[len(t.listed)-1]
}

// lists adds a copy that names before as the one before it. Where that is not the last one of the list, others can lie
// between, and the list begins anew with these two.
func (t *fullTarget) lists(before, number uint64) {
	if number <= t.last() {
		return
	}
	if len(t.listed) == 0 || before != t.last() {
		t.listed = []uint64{before}
	}
	if t.listed = append(t.listed, number); len(t.listed) > fullRowNames {
		t.listed = t.listed[1:]
	}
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
	members  []*fullTarget
	// floors is for each copy under way a number that it will lie above.
	floors map[*fullTarget]uint64
	marked fullMark
}

// takeOver makes w the owner of every slice, step by step: the owner keys first, so that the former
// owner's numbers are refused from then on, then the numbers as they stand, then the end of the mailbox,
// which can hold copies whose numbers were never stored.
func (w *fullWriter) takeOver(ctx context.Context, alive, number uint64) (*fullTerm, error) {
	began := time.Now()
	step := func(name string, copies, raised int) {
		w.rows.row("takeovers", time.Now(), name, fmt.Sprintf("%.6f", time.Since(began).Seconds()), copies, raised)
	}
	revision, err := w.keep(ctx, fullAlive, 0, fullOwner{w.name, number}, alive)
	if err != nil {
		return nil, fmt.Errorf("take the mark of the owner: %w", err)
	}
	w.marked(began)
	t := &fullTerm{w: w, term: number, alive: revision, follows: true}
	t.ctx, t.stop = context.WithCancel(ctx)
	fail := func(what string, err error) (*fullTerm, error) {
		t.stop()
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	t.work.Go(t.renew)
	if t.slices, err = w.ownSlices(ctx, number); err != nil {
		return fail("own every slice", err)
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
	places := 0
	if err := fullEachLast(ctx, w.js, fullFanout, []string{"fan.s.>", "fan.m.>"}, false, func(msg jetstream.Msg, revision uint64) error {
		if target := byName[msg.Subject()]; target != nil {
			target.revision = revision
			var row fullRow
			if err := json.Unmarshal(msg.Data(), &row); err != nil {
				return err
			}
			target.newest, target.listed = row.fullNumber, row.names()
			slices.Reverse(target.listed)
			return nil
		}
		slice, err := strconv.Atoi(strings.TrimPrefix(msg.Subject(), "fan.m."))
		if err != nil || slice >= len(t.slices) {
			return fmt.Errorf("a record on %s", msg.Subject())
		}
		places++
		return json.Unmarshal(msg.Data(), &t.slices[slice].marked)
	}); err != nil {
		return fail("read the numbers", err)
	}
	if places != len(t.slices) {
		return fail("read the numbers", fmt.Errorf("%d slices have a place, want %d", places, len(t.slices)))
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

// ownSlices takes the owner key of every slice, and comes back once each is answered: until then the former owner can still
// store numbers of that slice. Each key is a write on a condition of its own, so none has to wait for another.
func (w *fullWriter) ownSlices(ctx context.Context, number uint64) ([]*fullSlice, error) {
	owned, errs := make([]*fullSlice, w.c.Slices), make([]error, w.c.Slices)
	own := func(slice *fullSlice) error {
		var owner fullOwner
		wait, cancel := w.sending(ctx)
		before, err := fullRecordOf(wait, w.nc, fullFanout, fullOwnerSubject(slice.number), &owner)
		cancel()
		if err != nil {
			return fmt.Errorf("read an owner key: %w", err)
		}
		if slice.revision, err = w.keep(ctx, fullOwnerSubject(slice.number), slice.number, fullOwner{w.name, number}, before); err != nil {
			return fmt.Errorf("take an owner key: %w", err)
		}
		return nil
	}
	var keys sync.WaitGroup
	for i := range owned {
		owned[i] = &fullSlice{number: i, floors: map[*fullTarget]uint64{}}
		if w.c.KeysTogether {
			keys.Go(func() { errs[i] = own(owned[i]) })
		} else if err := own(owned[i]); err != nil {
			return nil, err
		}
	}
	keys.Wait()
	return owned, cmp.Or(errs...)
}

func (t *fullTerm) run() {
	<-t.ctx.Done()
	t.work.Wait()
	t.w.termMu.Lock()
	t.w.term = nil
	t.w.termMu.Unlock()
	t.w.rows.row("takeovers", time.Now(), "is no longer the owner", 0, 0, 0)
}

// keep writes value on subject of fan-out's state, which belongs to slice, while its last revision is before.
func (w *fullWriter) keep(ctx context.Context, subject string, slice int, value any, before uint64) (uint64, error) {
	wait, cancel := w.sending(ctx)
	defer cancel()
	return w.write(wait, fullRecordMessage(subject, value, subject, before), "", slice)
}

// fullRecordMessage is value on subject of fan-out's state, for a store in which the last revision on the subject on is
// last.
func fullRecordMessage(subject string, value any, on string, last uint64) *natsgo.Msg {
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(last, 10))
	if on != subject {
		msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, on)
	}
	msg.Data = encodePlain(value)
	return msg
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
		sent := time.Now()
		revision, err := t.w.keep(t.ctx, fullAlive, 0, fullOwner{t.w.name, t.term}, t.alive)
		switch {
		case err == nil:
			t.alive = revision
			t.w.marked(sent)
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
		before, err := strconv.ParseUint(msg.Headers().Get(fullBeforeHeader), 10, 64)
		if err != nil {
			return err
		}
		copies++
		t.mu.Lock()
		defer t.mu.Unlock()
		t.followed = meta.Sequence.Stream
		if target := t.targets[index]; meta.Sequence.Stream > target.newest.Number {
			target.newest = fullNumber{meta.Sequence.Stream, log, message}
			target.lists(before, meta.Sequence.Stream)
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
		if message <= target.slice.marked.Message || t.has(target, message) {
			continue
		}
		target.owed = append(target.owed, fullOwed{message: message, stored: stored, read: read, rights: each.rights})
		if !target.busy && t.ctx.Err() == nil {
			target.busy = true
			t.work.Go(func() { t.write(target) })
		}
		t.queue(target)
	}
}

// queue tells the gate when target comes to have more than one copy waiting, and when no longer. The caller holds mu.
func (t *fullTerm) queue(target *fullTarget) {
	if queued := target.busy && len(target.owed) > 1; queued != target.queued {
		target.queued = queued
		t.w.gateOf(fullMailPrefix, t.w.c.slice(target.index)).queue(queued)
	}
}

func (t *fullTerm) has(target *fullTarget, message uint64) bool {
	return t.w.fault != "message" && target.newest.Log == t.w.logID && message <= target.newest.Message
}

// write stores what target is owed, one copy after another, until nothing is left or the term ends.
func (t *fullTerm) write(target *fullTarget) {
	for {
		t.mu.Lock()
		for len(target.owed) != 0 && t.has(target, target.owed[0].message) {
			target.owed = target.owed[1:]
		}
		if len(target.owed) == 0 || t.ctx.Err() != nil {
			target.busy = false
			t.queue(target)
			t.mu.Unlock()
			return
		}
		t.queue(target)
		owed, newest := target.owed[0], target.newest
		target.slice.floors[target] = t.acked
		t.mu.Unlock()

		stored, before, ok := t.store(target, owed, newest)

		t.mu.Lock()
		if ok {
			t.acked = max(t.acked, stored.Number)
			if stored.Number >= target.newest.Number {
				target.newest = stored
				target.lists(before, stored.Number)
				target.dirty = !t.forgets(target, stored.Message)
			}
			target.owed = target.owed[1:]
		}
		delete(target.slice.floors, target)
		t.mu.Unlock()
		t.w.at("noted")
		if ok && t.w.c.GateMost != 0 && !t.w.keepsNumbers() {
			t.work.Go(func() { t.bringRow(target, stored) })
		}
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

// store stores the copy owed behind the newest one of the session, and answers the newest one then with the number that it
// names before it, or false where the term ends first. The condition holds while the last copy on any name of the session
// is the one that the writer knows. A refusal names the last copy that the store has. The writer never takes a lower number
// than its own: where the store's search is wrong the session waits, and where the store's numbers have shifted every
// session does.
func (t *fullTerm) store(target *fullTarget, owed fullOwed, newest fullNumber) (stored fullNumber, before uint64, ok bool) {
	w := t.w
	var sent time.Time
	condition := newest.Number
	refused := func(reason string, named uint64) {
		w.rows.row("refusals", time.Now(), target.name, reason, condition, named)
	}
	var lower struct {
		since      time.Time
		named      uint64
		times      int
		finding    string
		try, inRow int
	}
	tell := func(ended time.Time) {
		if lower.times != 0 {
			w.rows.row("lower", lower.since, ended, target.name, newest.Number, lower.named, lower.times, lower.finding)
			lower.times = 0
		}
	}
	defer func() { tell(time.Time{}) }()
	for tries := 1; t.ctx.Err() == nil; tries++ {
		if t.shifts.Load() != 0 {
			fullSleep(t.ctx, 100*time.Millisecond)
			continue
		}
		if held := time.Until(time.Unix(0, w.heldUntil.Load())); held > 0 {
			time.Sleep(1500 * time.Millisecond)
		}
		conditional := w.decided()
		w.at("decided")
		if sent.IsZero() {
			sent = time.Now()
		}
		number, err := t.send(target, owed, condition, newest.Number, conditional)
		if err == nil {
			answered := time.Now()
			tell(answered)
			w.storedCopy()
			w.at("stored")
			w.rows.row("appends", target.name, owed.message, number, newest.Number, owed.read, sent, answered, tries)
			return fullNumber{number, w.logID, owed.message}, newest.Number, true
		}
		switch fullRefusal(err) {
		case fullWrongLast:
		case fullUnderWay:
			refused("another write is under way", 0)
			fullSleep(t.ctx, 20*time.Millisecond)
			continue
		default:
			refused("no answer: "+strings.ReplaceAll(err.Error(), "\t", " "), 0)
			fullSleep(t.ctx, 100*time.Millisecond)
			continue
		}
		named, err := fullNamed(err)
		if err != nil {
			refused("a refusal without a number: "+err.Error(), 0)
			fullSleep(t.ctx, 100*time.Millisecond)
			continue
		}
		refused(fullConditionFails, named)
		if named > newest.Number {
			tell(time.Now())
			learned, stranger := t.learn(target, named)
			if stranger != nil {
				t.shifted(target, newest, named, *stranger)
				condition = newest.Number
				continue
			}
			newest, condition = learned, named
			if newest.Log == w.logID && owed.message <= newest.Message {
				w.rows.row("found", target.name, owed.message, owed.read, time.Now())
				return newest, newest.Number, true
			}
			continue
		}
		if named == newest.Number {
			condition = named
			fullSleep(t.ctx, 20*time.Millisecond)
			continue
		}

		if lower.times == 0 {
			lower.since, lower.finding = time.Now(), fullLag
		}
		lower.named = named
		lower.times++
		if tries != lower.try+1 {
			lower.inRow = 0
		}
		lower.try = tries
		lower.inRow++
		finding, copied := t.own(target, newest)
		if finding == "" {
			break
		}
		switch finding {
		case fullLag:
			condition = newest.Number
		case fullEnded:
			// The mailbox loses its copies from the front on, so with the writer's own every older one has left it.
			condition = 0
		}
		if finding != fullShifted && lower.inRow >= fullLowerTries {
			finding = fullSearchWrong
		}
		lower.finding = finding
		own := newest.Number
		switch finding {
		case fullLag:
			if lower.times == 1 && w.first.Add(1) <= fullSearchesMost {
				t.work.Go(func() { t.searched(target, finding, own, copied.before) })
			}
			fullSleep(t.ctx, fullLowerWait)
		case fullEnded:
			if lower.inRow > 1 {
				fullSleep(t.ctx, fullLowerWait)
			}
		case fullSearchWrong:
			if lower.inRow == fullLowerTries {
				w.rows.row("alerts", time.Now(), target.name, fmt.Sprintf("the store named copy %d as the last one, %d times in a row, and copy %d is newer: its search is wrong, and the session waits", named, fullLowerTries, own))
				tell(time.Time{})
				if w.missed.Add(1) <= fullSearchesMost {
					t.searched(target, finding, own, copied.before)
				}
			}
			lower.times = 0
			fullSleep(t.ctx, w.c.Again)
		case fullShifted:
			tell(time.Time{})
			t.shifted(target, newest, named, copied)
		}
	}
	return fullNumber{}, 0, false
}

// shifted keeps every copy from the mailbox until the writer's own newest copy of target stands at its number, as it does
// once a sound server leads. A session without a copy has nothing to look for, and only waits.
func (t *fullTerm) shifted(target *fullTarget, newest fullNumber, named uint64, there fullCopy) {
	t.shifts.Add(1)
	defer t.shifts.Add(-1)
	at, what := newest.Number, "no copy"
	if there.number != 0 {
		at = there.number
		what = fmt.Sprintf("a copy of %s from message %s", t.w.c.name(int(there.session)), fullFrom(there.log, there.message))
	}
	t.w.rows.row("alerts", time.Now(), target.name, fmt.Sprintf("at %d, where the newest copy has to be, stands %s: the numbers have shifted, and no session gets a copy", at, what))
	if t.w.missed.Add(1) <= fullSearchesMost {
		t.searched(target, fullShifted, at, min(named, newest.Number))
	}
	for finding := fullShifted; finding == fullShifted; {
		fullSleep(t.ctx, t.w.c.Again)
		if newest.Number == 0 {
			return
		}
		finding, _ = t.own(target, newest)
	}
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

// learn says from which message the copy with a number above the writer's own came. The lead can move between the refusal
// and this read, to a server whose numbers have shifted or away from one. A copy of another session then stands there,
// perhaps for good. It proves nothing about the owed one, so learn answers with it as a stranger.
func (t *fullTerm) learn(target *fullTarget, number uint64) (newest fullNumber, stranger *fullCopy) {
	t.mu.Lock()
	known := target.newest
	t.mu.Unlock()
	if known.Number == number {
		return known, nil
	}
	for t.ctx.Err() == nil {
		wait, cancel := t.w.sending(t.ctx)
		found, err := fullCopyAt(wait, t.w.nc, t.w.c, t.w.rows, target.name, number)
		cancel()
		if err == nil && int(found.session) != target.index {
			return fullNumber{}, &found
		}
		if err == nil {
			t.mu.Lock()
			target.lists(found.before, number)
			t.mu.Unlock()
			return fullNumber{number, found.log, found.message}, nil
		}
		if errors.Is(err, errPlainNoCopy) {
			break
		}
		fullSleep(t.ctx, 100*time.Millisecond)
	}
	return fullNumber{Number: number}, nil
}

// own reads the writer's own newest copy of target at the leader, by its number, and says what it finds, or nothing
// where the term ends first. The store's word that the session's last copy is an older one proves no loss: its search
// by subject can miss a copy that it holds.
func (t *fullTerm) own(target *fullTarget, newest fullNumber) (finding string, got fullCopy) {
	for t.ctx.Err() == nil {
		wait, cancel := t.w.linked(t.ctx, t.w.c.OwnWait)
		got, err := fullCopyAt(wait, t.w.nc, t.w.c, t.w.rows, target.name, newest.Number)
		cancel()
		switch {
		case err == nil && int(got.session) == target.index && (newest.Log == "" || got.log == newest.Log && got.message == newest.Message):
			return fullLag, got
		case err == nil, errors.Is(err, errFullAbsent), errors.Is(err, errFullBeyond):
			return fullShifted, got
		case errors.Is(err, errPlainNoCopy):
			return fullEnded, got
		}
		fullSleep(t.ctx, 100*time.Millisecond)
	}
	return "", got
}

// send stores the copy owed, and answers its number.
func (t *fullTerm) send(target *fullTarget, owed fullOwed, condition, before uint64, conditional bool) (uint64, error) {
	ctx, cancel := t.w.sending(context.WithoutCancel(t.ctx))
	defer cancel()
	msg := natsgo.NewMsg(fullSubject(target.name, owed.rights))
	msg.Header.Set(fullFromHeader, fullFrom(t.w.logID, owed.message))
	msg.Header.Set(fullBeforeHeader, strconv.FormatUint(before, 10))
	if conditional {
		msg.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(condition, 10))
		msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, fullMailPrefix+target.name+".*")
	}
	msg.Data = fullBody(owed.message, owed.stored, t.w.c.CopyBytes)
	return t.w.write(ctx, msg, "sent", t.w.c.slice(target.index))
}

// fullGate lets the writes to one stream go in groups. A write goes at once where no answer is missing and the last group
// left at least the time least ago. Else it waits with the others, at the longest until the time most after the last
// group, so that one late answer holds nobody back for long. A gate without a time most is always open.
type fullGate struct {
	least, most time.Duration
	// queued, where it is not 0 and shorter, takes the place of least while a session has more than one write waiting.
	queued time.Duration
	// left is told of each group: its writes, how long the first one waited, and whether an answer was still missing.
	left func(writes int, shut time.Duration, latest bool)

	mu      sync.Mutex
	missing int
	// queues is how many sessions have more than one write waiting.
	queues int
	last   time.Time
	// group is closed when the writes that wait may go. It is nil where none waits.
	group   chan struct{}
	waiting int
	shut    time.Time
	timer   *time.Timer
}

func (g *fullGate) setLeast(least time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.least = least
}

// queue notes that one session more, or one less, has more than one write waiting.
func (g *fullGate) queue(more bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if more {
		g.queues++
	} else {
		g.queues--
	}
	g.look()
}

// enter returns once the write may go. The caller says with answered that its answer is here or no longer waited for.
func (g *fullGate) enter() (answered func()) {
	if g.most == 0 {
		return func() {}
	}
	g.mu.Lock()
	if g.group == nil {
		g.group, g.shut = make(chan struct{}), time.Now()
	}
	group := g.group
	g.waiting++
	g.look()
	g.mu.Unlock()
	<-group
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.missing--
		g.look()
	}
}

// look lets the writes that wait go where they may, or comes back when they may. The caller holds mu.
func (g *fullGate) look() {
	if g.group == nil {
		return
	}
	if g.timer != nil {
		g.timer.Stop()
	}
	now := time.Now()
	opens := g.last.Add(g.most)
	if g.missing == 0 {
		least := g.least
		if g.queues != 0 && g.queued != 0 {
			least = min(least, g.queued)
		}
		opens = g.last.Add(least)
	}
	if opens.After(now) {
		g.timer = time.AfterFunc(opens.Sub(now), func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.look()
		})
		return
	}
	g.left(g.waiting, now.Sub(g.shut), g.missing != 0)
	g.missing += g.waiting
	g.last, g.waiting = now, 0
	close(g.group)
	g.group = nil
}

func (w *fullWriter) openGates() {
	w.paired.Store(w.c.Gates == 2)
	for stream, gates := range map[string]*[2]fullGate{plainMail: &w.copies, fullFanout: &w.records} {
		for i := range gates {
			gates[i].least, gates[i].most = w.c.GateLeast, w.c.GateMost
			gates[i].left = func(writes int, shut time.Duration, latest bool) {
				w.rows.row("gates", time.Now(), stream, i, writes, uint64(shut), latest)
			}
		}
	}
	for i := range w.copies {
		w.copies[i].queued = w.c.GateQueued
	}
}

// gateOf is the gate of a write that belongs to slice. A process owns whole slices, so all that is written for one slice
// goes through the same gate of its stream.
func (w *fullWriter) gateOf(subject string, slice int) *fullGate {
	half := 0
	if w.paired.Load() {
		half = slice % 2
	}
	if strings.HasPrefix(subject, fullMailPrefix) {
		return &w.copies[half]
	}
	return &w.records[half]
}

// write stores msg, which belongs to slice, and answers its number. A writer that is to stand still at the point sent does
// so with msg on its way.
func (w *fullWriter) write(ctx context.Context, msg *natsgo.Msg, sent string, slice int) (uint64, error) {
	id := nuid.Next()
	w.outstanding.begin(id)
	defer w.outstanding.end(id)
	defer w.gateOf(msg.Subject, slice).enter()()
	if !w.stands(sent) {
		reply, err := w.nc.RequestMsgWithContext(ctx, msg)
		if err != nil {
			return 0, err
		}
		return fullStoredAt(reply.Data)
	}
	msg.Reply = w.nc.NewInbox()
	answers, err := w.nc.SubscribeSync(msg.Reply)
	if err != nil {
		return 0, err
	}
	defer func() { _ = answers.Unsubscribe() }()
	if err := w.nc.PublishMsg(msg); err != nil {
		return 0, err
	}
	_ = w.nc.Flush()
	w.at(sent)
	reply, err := answers.NextMsgWithContext(ctx)
	if err != nil {
		return 0, err
	}
	return fullStoredAt(reply.Data)
}

func (w *fullWriter) stands(point string) bool {
	w.pauseMu.Lock()
	defer w.pauseMu.Unlock()
	return point != "" && w.pauseAt == point
}

// fullStoredAt is the number that data, the store's answer to a write, says.
func fullStoredAt(data []byte) (uint64, error) {
	var answer struct {
		Error *plainAPIError `json:"error"`
		Seq   uint64         `json:"seq"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return 0, fmt.Errorf("the store answered %q: %w", data, err)
	}
	if answer.Error != nil {
		return 0, answer.Error
	}
	if answer.Seq == 0 {
		return 0, fmt.Errorf("the store answered %q", data)
	}
	return answer.Seq, nil
}

// keepNumbers stores, about once a second, what round answers, in an order in which a stop between any two writes loses
// nothing: the next owner begins at the slice's place, so each session has its row before the place passes its message.
// The rows go side by side, each on a condition of its own.
func (t *fullTerm) keepNumbers(slice *fullSlice) {
	fullSleep(t.ctx, time.Second*time.Duration(slice.number)/time.Duration(t.w.c.Slices))
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-ticker.C:
		}
		if t.w.keepsNumbers() {
			continue
		}
		changed, place := t.round(slice)
		if len(changed) == 0 && place == slice.marked {
			continue
		}
		sent := time.Now()
		var rows sync.WaitGroup
		for target, newest := range changed {
			rows.Go(func() { t.bringRow(target, newest) })
		}
		rows.Wait()
		if !t.keepPlace(slice, place) {
			return
		}
		t.w.rows.row("numbers", slice.number, sent, time.Now(), len(changed), place.Number, place.Message)
	}
}

// bringRow has the session's row name newest or a later copy. A row stands on the one before it, so one is written at a
// time, and one that waited meanwhile names the newest copy of all.
func (t *fullTerm) bringRow(target *fullTarget, newest fullNumber) {
	target.rowMu.Lock()
	defer target.rowMu.Unlock()
	t.mu.Lock()
	due := target.dirty && target.rowed.Number < newest.Number
	newest = target.newest
	t.mu.Unlock()
	if !due {
		return
	}
	t.keepRow(target, newest)
	if t.ctx.Err() == nil {
		target.rowed = newest
	}
}

// keepRow stores the row of target on the condition that nobody has changed it. What an owner before this one adds late is
// true for the copy that it wrote, so of two rows the one with the higher number stays.
func (t *fullTerm) keepRow(target *fullTarget, newest fullNumber) {
	subject := fullNumberSubject(target.name)
	t.mu.Lock()
	row := fullRowOf(newest, target.listed)
	t.mu.Unlock()
	sent := time.Now()
	for tries := 1; t.ctx.Err() == nil; tries++ {
		wait, cancel := t.w.sending(t.ctx)
		revision, err := t.w.write(wait, fullRecordMessage(subject, row, subject, target.revision), "row-sent", t.w.c.slice(target.index))
		cancel()
		kept := newest
		if err != nil {
			t.refusedRecord(subject, target.revision, err)
			if fullRefusal(err) != fullWrongLast {
				fullSleep(t.ctx, 50*time.Millisecond)
				continue
			}
			wait, cancel := t.w.sending(t.ctx)
			kept = fullNumber{}
			revision, err = fullRecordOf(wait, t.w.nc, fullFanout, subject, &kept)
			cancel()
			if err != nil {
				fullSleep(t.ctx, 50*time.Millisecond)
				continue
			}
		}
		target.revision = revision
		if kept.Number < newest.Number {
			continue
		}
		t.w.at("row-stored")
		t.mu.Lock()
		target.dirty = target.dirty && target.newest != newest
		t.mu.Unlock()
		t.w.rows.row("kept", "row", subject, sent, time.Now(), tries)
		return
	}
}

// keepPlace stores the place of slice on the condition that this writer owns the slice. The store takes one write at a time
// on that condition. While another is under way it refuses this one without a number, which takes the slice from nobody.
// A higher number than the writer's own says that the slice has another owner, and the term is over. A lower one is never
// right, since a key's number only grows: the store's search is wrong, and the slice gets no row and no place any more.
func (t *fullTerm) keepPlace(slice *fullSlice, place fullMark) bool {
	subject := fullSliceSubject(slice.number)
	sent := time.Now()
	for tries := 1; t.ctx.Err() == nil; tries++ {
		wait, cancel := t.w.sending(t.ctx)
		_, err := t.w.write(wait, fullRecordMessage(subject, place, fullOwnerSubject(slice.number), slice.revision), "place-sent", slice.number)
		cancel()
		if err == nil {
			t.w.at("place-stored")
			t.w.rows.row("kept", "place", subject, sent, time.Now(), tries)
			t.mu.Lock()
			slice.marked = place
			t.mu.Unlock()
			return true
		}
		t.refusedRecord(subject, slice.revision, err)
		if fullRefusal(err) == fullWrongLast {
			if named, err := fullNamed(err); err != nil || named < slice.revision {
				t.w.rows.row("alerts", time.Now(), subject, fmt.Sprintf("the store named %d as the last number of slice %d's owner, %v, and the owner wrote %d: its search is wrong, and the slice stops", named, slice.number, err, slice.revision))
			} else {
				t.stop()
			}
			return false
		}
		fullSleep(t.ctx, 50*time.Millisecond)
	}
	return false
}

func (t *fullTerm) refusedRecord(subject string, condition uint64, err error) {
	named, _ := fullNamed(err)
	reason := strings.ReplaceAll(err.Error(), "\t", " ")
	if fullRefusal(err) == fullWrongLast {
		reason = fullConditionFails
	}
	t.w.rows.row("refusals", time.Now(), subject, "numbers: "+reason, condition, named)
}

// round is what a pass over slice has to store: the rows that have changed, and the place, which is right once they are
// stored. Its number lies below every copy that is under way and below what the follower has not read yet, and its message
// below the first one that a session is owed.
func (t *fullTerm) round(slice *fullSlice) (map[*fullTarget]fullNumber, fullMark) {
	t.mu.Lock()
	defer t.mu.Unlock()
	changed := map[*fullTarget]fullNumber{}
	place := fullMark{Mailbox: t.w.mailID, Number: t.acked, Log: t.w.logID, Message: t.read}
	for _, target := range slice.members {
		if target.dirty {
			changed[target] = target.newest
		}
		if len(target.owed) != 0 {
			place.Message = min(place.Message, target.owed[0].message-1)
		}
	}
	if t.follows {
		place.Number = min(place.Number, t.followed)
	}
	for _, floor := range slice.floors {
		place.Number = min(place.Number, floor)
	}
	place.Number, place.Message = max(place.Number, slice.marked.Number), max(place.Message, slice.marked.Message)
	return changed, place
}

func (t *fullTerm) standing() fullStanding {
	t.mu.Lock()
	defer t.mu.Unlock()
	said := fullStanding{Owner: t.ctx.Err() == nil, Read: t.read, Marked: t.read}
	for _, target := range t.targets {
		said.Behind += len(target.owed)
	}
	for _, slice := range t.slices {
		said.Marked = min(said.Marked, slice.marked.Message)
	}
	return said
}
