//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

const (
	fullReadSubject    = "full.read"
	fullReceiptSubject = "full.receipt"
	fullOldSubject     = "full.old"
	fullPagePrefix     = "full.page."
)

// fullText is a copy as a session gets it.
type fullText struct {
	Number  uint64 `json:"number"`
	Before  uint64 `json:"before"`
	Message uint64 `json:"message"`
	// Stored is when the mailbox stored the copy, and Logged when the log stored its message.
	Stored int64  `json:"stored"`
	Logged int64  `json:"logged"`
	Body   []byte `json:"body,omitempty"`
}

func fullTextOf(copied fullCopy) (fullText, error) {
	logged, err := fullBodyStored(copied.Data)
	return fullText{Number: copied.number, Before: copied.before, Message: copied.message, Stored: copied.at, Logged: logged.UnixNano(), Body: copied.Data}, err
}

// fullReadRequest asks for the copies of SID behind the one with the number Have, up to the newest one or to
// Reach, of which the session had a live text. With Stored it holds none, and the replica takes its place
// from the store.
type fullReadRequest struct {
	SID    string `json:"sid"`
	Have   uint64 `json:"have"`
	Reach  uint64 `json:"reach,omitempty"`
	Stored bool   `json:"stored,omitempty"`
	Why    string `json:"why"`
}

type fullReadAnswer struct {
	Replica string `json:"replica"`
	Busy    bool   `json:"busy,omitempty"`
	Error   string `json:"error,omitempty"`
	// Place is the copy up to which the session has handled all: the one that it named, or the stored one.
	Place uint64     `json:"place"`
	Texts []fullText `json:"texts,omitempty"`
	More  bool       `json:"more,omitempty"`
	// Old says that the older copies come from the reader, and that the session asks again after them.
	Old bool `json:"old,omitempty"`
	// Gone is the number of a copy behind Place that has left the mailbox: the session has lost it, and
	// each one between it and Place.
	Gone uint64 `json:"gone,omitempty"`
	// Unknown says that fan-out keeps no number for the session, which is never "nothing new".
	Unknown bool `json:"unknown,omitempty"`
}

type fullReceiptRequest struct {
	SID    string `json:"sid"`
	Number uint64 `json:"number"`
}

// fullOldRequest asks the reader for the copies of SID from the one with the number From back to Have.
type fullOldRequest struct {
	SID  string `json:"sid"`
	From uint64 `json:"from"`
	Have uint64 `json:"have"`
}

type fullPage struct {
	Texts []fullText `json:"texts,omitempty"`
	Gone  uint64     `json:"gone,omitempty"`
	Last  bool       `json:"last,omitempty"`
}

type fullReplica struct {
	plainReplica
	c     fullConfig
	fault string
	rows  *fullRows

	lastMu sync.Mutex
	lastAt time.Time
	last   uint64
}

// TestFullReplicaProcess is one replica of the read service, and does nothing in an ordinary run.
func TestFullReplicaProcess(t *testing.T) {
	name := os.Getenv("FULL_REPLICA")
	if name == "" {
		return
	}
	r := &fullReplica{plainReplica: plainReplica{name: name, slots: make(chan struct{}, plainHandlers)}, c: must(fullDecode(os.Getenv("FULL_CONFIG"))), fault: os.Getenv("FULL_FAULT"), rows: newFullRows(os.Getenv("FULL_ROWS"), name)}
	defer r.rows.close()
	r.nc = must(natsgo.Connect(os.Getenv("PLAIN_URLS"), plainOptions(name)...))
	defer r.nc.Close()
	must(r.nc.QueueSubscribe(fullReadSubject, "full", r.admit(r.read)))
	must(r.nc.QueueSubscribe(fullReceiptSubject, "full", r.admit(r.receipt)))
	must(0, r.nc.Flush())
	fmt.Println(plainReady)
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// end is the last number of the mailbox, at most a second old.
func (r *fullReplica) end(ctx context.Context) (uint64, error) {
	r.lastMu.Lock()
	defer r.lastMu.Unlock()
	if time.Since(r.lastAt) > time.Second {
		_, last, err := fullFirst(ctx, r.nc)
		if err != nil {
			return 0, err
		}
		r.last, r.lastAt = last, time.Now()
	}
	return r.last, nil
}

// newest is the number of the session's newest copy as fan-out keeps it. The planted fault has a heartbeat
// look for the copy itself.
func (r *fullReplica) newest(ctx context.Context, request fullReadRequest) (uint64, error) {
	if r.fault == "search" && request.Why == "heartbeat" {
		found, err := fullSearch(ctx, r.nc, r.c, r.rows, request.Why, map[string]any{"last_by_subj": fullMailPrefix + request.SID + ".*"})
		if errors.Is(err, errPlainNoCopy) {
			return 0, nil
		}
		return found.number, err
	}
	var kept fullNumber
	_, err := fullRecordOf(ctx, r.nc, fullFanout, fullNumberSubject(request.SID), &kept)
	return kept.Number, err
}

// read compares the session's place with the number of its newest copy, and where that lies behind it goes
// back from this copy along the names. It hands the oldest ones out first.
func (r *fullReplica) read(ctx context.Context, msg *natsgo.Msg) any {
	asked := time.Now()
	answer := fullReadAnswer{Replica: r.name}
	var request fullReadRequest
	steps := 0
	newest, err := func() (newest uint64, err error) {
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			return 0, err
		}
		answer.Place = request.Have
		if request.Stored {
			mark, _, err := plainMarkOf(ctx, r.nc, request.SID)
			if err != nil {
				return 0, err
			}
			answer.Place = mark.Seq
		}
		if newest, err = r.newest(ctx, request); err != nil {
			return 0, err
		}
		if newest == 0 {
			answer.Unknown = r.fault != "search"
			return 0, nil
		}
		newest = max(newest, request.Reach)
		if newest <= answer.Place {
			return newest, nil
		}
		last, err := r.end(ctx)
		if err != nil {
			return newest, err
		}
		for next := newest; next > answer.Place; {
			if r.fault != "pace" && next+r.c.Near < last {
				return newest, r.askReader(ctx, fullOldRequest{SID: request.SID, From: next, Have: answer.Place}, &answer)
			}
			steps++
			found, err := fullCopyAt(ctx, r.nc, r.c, r.rows, request.SID, next)
			if errors.Is(err, errPlainNoCopy) {
				answer.Gone = next
				break
			}
			if err != nil {
				return newest, err
			}
			text, err := fullTextOf(found)
			if err != nil {
				return newest, err
			}
			answer.Texts = append(answer.Texts, text)
			next = found.before
		}
		slices.Reverse(answer.Texts)
		if len(answer.Texts) > plainPageMax {
			answer.Texts, answer.More = answer.Texts[:plainPageMax], true
		}
		return newest, nil
	}()
	if err != nil {
		answer = fullReadAnswer{Replica: r.name, Error: err.Error()}
	}
	if request.Why != "heartbeat" || len(answer.Texts) != 0 || time.Since(asked) > 100*time.Millisecond {
		r.rows.row("reads", request.SID, request.Why, asked, time.Now(), newest, answer.Place, len(answer.Texts), steps, answer.Old)
	}
	return answer
}

func (r *fullReplica) askReader(ctx context.Context, request fullOldRequest, answer *fullReadAnswer) error {
	reply, err := r.nc.RequestWithContext(ctx, fullOldSubject, encodePlain(request))
	if err != nil {
		return fmt.Errorf("ask the reader of old copies: %w", err)
	}
	if len(reply.Data) != 0 {
		return fmt.Errorf("the reader of old copies answers %q", reply.Data)
	}
	answer.Texts, answer.Old = nil, true
	return nil
}

func (r *fullReplica) receipt(ctx context.Context, msg *natsgo.Msg) any {
	var request fullReceiptRequest
	if err := json.Unmarshal(msg.Data, &request); err != nil {
		return plainReceiptAnswer{Replica: r.name, Error: err.Error()}
	}
	answer := r.move(ctx, plainReceiptRequest{SID: request.SID, plainCopy: plainCopy{Seq: request.Number, ID: fullPlaceID(request.Number)}})
	// A write without an answer has its time as well: it is the one that waited for longest.
	if answer.Took != 0 {
		r.rows.row("places", request.SID, request.Number, time.Now(), int64(answer.Took), answer.Before.Seq, answer.After.Seq, answer.Revision)
	}
	return answer
}

// fullReader is the one replica that reads the old copies for all.
type fullReader struct {
	c    fullConfig
	nc   *natsgo.Conn
	rows *fullRows
	held atomic.Int64

	mu      sync.Mutex
	waiting map[string]*fullWaiting
	asked   chan struct{}
}

type fullWaiting struct {
	sid        string
	next, have uint64
	texts      []fullText
	gone       uint64
	done       bool
}

// TestFullReaderProcess is the reader of old copies, and does nothing in an ordinary run.
func TestFullReaderProcess(t *testing.T) {
	name := os.Getenv("FULL_READER")
	if name == "" {
		return
	}
	r := &fullReader{c: must(fullDecode(os.Getenv("FULL_CONFIG"))), rows: newFullRows(os.Getenv("FULL_ROWS"), name), waiting: map[string]*fullWaiting{}, asked: make(chan struct{}, 1)}
	defer r.rows.close()
	r.nc = must(natsgo.Connect(os.Getenv("PLAIN_URLS"), plainOptions(name)...))
	defer r.nc.Close()
	must(r.nc.Subscribe(fullOldSubject, func(msg *natsgo.Msg) {
		var request fullOldRequest
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			_ = msg.Respond([]byte(err.Error()))
			return
		}
		r.mu.Lock()
		// A session asks again when no answer came in time, and is not read for twice.
		if r.waiting[request.SID] == nil {
			r.waiting[request.SID] = &fullWaiting{sid: request.SID, next: request.From, have: request.Have}
		}
		r.mu.Unlock()
		_ = msg.Respond(nil)
		select {
		case r.asked <- struct{}{}:
		default:
		}
	}))
	must(0, r.nc.Flush())
	ctx, stop := context.WithCancel(context.Background())
	var reading sync.WaitGroup
	reading.Go(func() { r.serve(ctx) })
	fmt.Println(plainReady)
	_, _ = io.Copy(io.Discard, os.Stdin)
	stop()
	reading.Wait()
}

// fullPass is one way of the reader through the mailbox. It goes on at the newest copy that somebody waits
// for, and while it has read no more than back blocks it goes back for a session that asks when it has passed
// that one's newest copy: of the sessions that return at once nearly all ask after the first block. A later one
// waits for the next pass. To go back at any time would let a stream of late ones keep the first ones waiting
// without an end; so nobody waits for more than two passes and those blocks.
type fullPass struct {
	position   uint64
	read, back int
}

func (p *fullPass) next(waiting map[string]*fullWaiting) (from uint64) {
	for {
		if p.position == 0 {
			p.read = 0
		}
		behind := false
		for _, each := range waiting {
			switch {
			case each.done:
			case p.position == 0 || each.next <= p.position || p.read <= p.back:
				from = max(from, each.next)
			default:
				behind = true
			}
		}
		if from != 0 {
			return from
		}
		if p.position = 0; !behind {
			return 0
		}
	}
}

// passed notes that every copy down to until is read. The position 0 is that of a pass that has not begun,
// and nobody waits for a copy before the first one.
func (p *fullPass) passed(until uint64) { p.position, p.read = max(1, until)-1, p.read+1 }

// serve goes through the mailbox from its end to its front, a stretch as long as a block at a time and with
// a pause after each. On the way it takes along each copy that somebody waits for, and since each names the
// one before it, one pass has all of them.
func (r *fullReader) serve(ctx context.Context) {
	stretch := uint64(fullBlockBytes / fullCopySize(fullSubject(r.c.name(0), fullRights("", 0)), 250, r.c.CopyBytes))
	every := time.Duration(float64(time.Second) / r.c.OldBlocks)
	pass := &fullPass{back: r.c.OldBack}
	var sending sync.WaitGroup
	defer sending.Wait()
	for ctx.Err() == nil {
		r.mu.Lock()
		from, waiting := pass.next(r.waiting), len(r.waiting)
		r.mu.Unlock()
		if from == 0 {
			select {
			case <-ctx.Done():
			case <-r.asked:
			}
			continue
		}
		until := uint64(1)
		if from > stretch {
			until = from - stretch
		}
		began := time.Now()
		taken := r.take(ctx, from, until)
		r.rows.row("stretches", from, until, began, time.Now(), taken, waiting, r.held.Load())
		// Once a session is being handed its copies it can ask for newer ones, so it waits no longer.
		r.mu.Lock()
		for sid, each := range r.waiting {
			if each.done {
				delete(r.waiting, sid)
				sending.Go(func() { r.hand(ctx, each) })
			}
		}
		r.mu.Unlock()
		pass.passed(until)
		fullSleep(ctx, max(every-time.Since(began), every/4))
	}
}

// take reads every copy with a number from from down to until that somebody waits for.
func (r *fullReader) take(ctx context.Context, from, until uint64) (taken int) {
	var wanted []*fullWaiting
	r.mu.Lock()
	for _, each := range r.waiting {
		if !each.done && each.next <= from && each.next >= until {
			wanted = append(wanted, each)
		}
	}
	r.mu.Unlock()
	work := make(chan *fullWaiting)
	var count atomic.Int64
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			for each := range work {
				for !each.done && each.next >= until && ctx.Err() == nil {
					wait, cancel := context.WithTimeout(ctx, 30*time.Second)
					found, err := fullCopyAt(wait, r.nc, r.c, r.rows, each.sid, each.next)
					cancel()
					if errors.Is(err, errPlainNoCopy) {
						each.gone, each.done = each.next, true
						break
					}
					var text fullText
					if err == nil {
						text, err = fullTextOf(found)
					}
					if err != nil {
						r.rows.row("alerts", time.Now(), each.sid, fmt.Sprintf("old copy %d: %v", each.next, err))
						fullSleep(ctx, 200*time.Millisecond)
						continue
					}
					each.texts = append(each.texts, text)
					each.next = found.before
					each.done = each.next <= each.have
					count.Add(1)
					r.held.Add(1)
				}
			}
		})
	}
	for _, each := range wanted {
		work <- each
	}
	close(work)
	readers.Wait()
	return int(count.Load())
}

// hand gives a session its old copies, the oldest first, page by page. The next page goes out once it has
// taken the one before.
func (r *fullReader) hand(ctx context.Context, each *fullWaiting) {
	defer r.held.Add(-int64(len(each.texts)))
	texts := each.texts
	slices.Reverse(texts)
	page := fullPage{Gone: each.gone}
	for first := true; first || len(texts) != 0; first = false {
		page.Texts, texts = texts[:min(plainPageMax, len(texts))], texts[min(plainPageMax, len(texts)):]
		page.Last = len(texts) == 0
		body := encodePlain(page)
		for tries := 0; ; tries++ {
			wait, cancel := context.WithTimeout(ctx, 2*time.Minute)
			_, err := r.nc.RequestWithContext(wait, fullPagePrefix+each.sid, body)
			cancel()
			if err == nil {
				break
			}
			if tries == 20 || ctx.Err() != nil {
				r.rows.row("alerts", time.Now(), each.sid, fmt.Sprintf("the session takes no page: %v", err))
				return
			}
			fullSleep(ctx, 500*time.Millisecond)
		}
		page.Gone = 0
	}
}
