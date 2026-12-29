//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

const (
	fullReadSubject    = "full.read"
	fullReceiptSubject = "full.receipt"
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
// from the store. Question is the session's own count of its questions, and one that is asked again keeps it.
type fullReadRequest struct {
	SID      string `json:"sid"`
	Question uint64 `json:"question"`
	Have     uint64 `json:"have"`
	Reach    uint64 `json:"reach,omitempty"`
	Stored   bool   `json:"stored,omitempty"`
	Why      string `json:"why"`
}

type fullReadAnswer struct {
	Replica string `json:"replica"`
	Busy    bool   `json:"busy,omitempty"`
	Error   string `json:"error,omitempty"`
	// Place is the copy up to which the session has handled all: the one that it named, or the stored one.
	Place uint64     `json:"place"`
	Texts []fullText `json:"texts,omitempty"`
	More  bool       `json:"more,omitempty"`
	// Old says that the answer is the word of the reader of old copies.
	Old bool `json:"old,omitempty"`
	// Gone is the number of a copy behind Place that has left the mailbox: the session has lost it, and
	// each one between it and Place.
	Gone  uint64 `json:"gone,omitempty"`
	First uint64 `json:"first,omitempty"`
	// Beside is copies that stand beside the session's chain, which it has lost as well.
	Beside []uint64 `json:"beside,omitempty"`
	// Unknown says that fan-out keeps no number for the session, which is never "nothing new".
	Unknown bool `json:"unknown,omitempty"`
	// RetryAfter says that the copies behind Place are not there yet, and in how many milliseconds to ask again.
	RetryAfter int64 `json:"retry_after_ms,omitempty"`
}

type fullReceiptRequest struct {
	SID    string `json:"sid"`
	Number uint64 `json:"number"`
}

type fullReplica struct {
	plainReplica
	c     fullConfig
	fault string
	rows  *fullRows
	pages *fullPages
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
	near := r.c.Near
	if r.fault == "pace" {
		near = 0
	}
	r.pages = newFullPages(r.c, near, &r.plainReplica)
	r.pages.copyAt = func(ctx context.Context, sid string, number uint64) (fullCopy, error) {
		return fullCopyAt(ctx, r.nc, r.c, r.rows, sid, number)
	}
	r.pages.bounds = func(ctx context.Context) (uint64, uint64, error) { return fullFirst(ctx, r.nc) }
	r.pages.row = r.row
	r.pages.mailbox = func(ctx context.Context, session int) (string, error) { return fullMailboxOf(ctx, r.nc, r.c, session) }
	r.pages.reader = r.askReader
	r.pages.alert = func(what string) { r.rows.row("alerts", time.Now(), "", what) }
	must(r.nc.QueueSubscribe(fullReadSubject, "full", r.admit(r.read)))
	must(r.nc.QueueSubscribe(fullReceiptSubject, "full", r.admit(r.receipt)))
	must(0, r.nc.Flush())
	fmt.Println(plainReady)
	_, _ = io.Copy(io.Discard, os.Stdin)
}

// fullMailboxOf is the identity of the mailbox to which fan-out writes the session's copies.
func fullMailboxOf(ctx context.Context, nc *natsgo.Conn, c fullConfig, session int) (string, error) {
	var mark fullMark
	_, err := fullRecordOf(ctx, nc, fullFanout, fullSliceSubject(c.slice(session)), &mark)
	return mark.Mailbox, err
}

// row is what fan-out's row says of the session's newest copies. The planted fault has a heartbeat look for the copy itself.
func (r *fullReplica) row(ctx context.Context, request fullReadRequest) (fullRowSays, error) {
	if r.fault == "search" && request.Why == "heartbeat" {
		found, err := fullSearch(ctx, r.nc, r.c, r.rows, request.Why, map[string]any{"last_by_subj": fullMailPrefix + request.SID + ".*"})
		if errors.Is(err, errPlainNoCopy) {
			return fullRowSays{}, nil
		}
		return fullRowSays{[]uint64{found.number}, found.at}, err
	}
	var kept fullRow
	_, at, err := fullRecordAt(ctx, r.nc, fullFanout, fullNumberSubject(request.SID), &kept)
	return fullRowSays{kept.names(), at.UnixNano()}, err
}

// read compares the session's place with what its row names, and where a copy lies behind it hands out the oldest ones.
func (r *fullReplica) read(ctx context.Context, msg *natsgo.Msg) any {
	asked := time.Now()
	answer := fullReadAnswer{Replica: r.name}
	var request fullReadRequest
	var page fullPage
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
		row, err := r.row(ctx, request)
		if err != nil {
			return 0, err
		}
		if len(row.numbers) == 0 {
			answer.Unknown = r.fault != "search"
			return 0, nil
		}
		if page, err = r.pages.next(ctx, request, answer.Place, row); err != nil {
			return row.numbers[0], err
		}
		answer.Texts, answer.Gone, answer.Beside, answer.More, answer.Old = page.texts, page.gone, page.beside, page.more, page.read
		answer.First = page.first
		answer.RetryAfter = page.wait.Milliseconds()
		return row.numbers[0], nil
	}()
	if err != nil {
		answer = fullReadAnswer{Replica: r.name, Error: err.Error()}
	}
	if request.Why != "heartbeat" || len(answer.Texts) != 0 || time.Since(asked) > 100*time.Millisecond {
		r.rows.row("reads", request.SID, request.Why, asked, time.Now(), max(newest, request.Reach), answer.Place, len(answer.Texts), answer.Old, page.reads, request.Question, answer.RetryAfter, page.why)
	}
	return answer
}

func (r *fullReplica) askReader(ctx context.Context, request fullOldRequest) (answer fullOldAnswer, err error) {
	reply, err := plainAsk(ctx, r.nc, fullOldSubject, encodePlain(request), fullOldWord)
	if err != nil {
		return answer, err
	}
	return answer, json.Unmarshal(reply.Data, &answer)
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
