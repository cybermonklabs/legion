//go:build catchupload

package loadrun

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

const (
	plainMail     = "PLAIN_MAIL"
	plainMessages = "PLAIN_MESSAGES"
	plainState    = "KV_plain_state"
	plainPosition = "KV_plain_position"

	plainMailPrefix   = "plain.mail."
	plainSignalPrefix = "plain.signal."
	plainRead         = "plain.read"
	plainReceipt      = "plain.receipt"
	plainClear        = "plain.clear"
	plainIDHeader     = "Plain-Id"

	plainByPurge  = "purge"
	plainByDelete = "delete"

	// A replica runs plainHandlers requests at once and lets plainQueued more wait, and answers any
	// further one busy at once. Each request says in its header plainUntil how long its sender waits: a
	// replica drops one whose sender has given up, and asks the store nothing more for it.
	plainHandlers = 64
	plainQueued   = 192
	plainPageMax  = 100
	plainUntil    = "Plain-Until"
)

// plainCopy is a copy as the store holds it: its sequence, its id and the time it was stored.
type plainCopy struct {
	Seq    uint64    `json:"seq"`
	ID     string    `json:"id"`
	Stored time.Time `json:"stored"`
	Data   []byte    `json:"data,omitempty"`
}

// plainReadRequest asks for the copies of sid but those it holds, read and not confirmed yet, and those
// up to its place, the name of the last copy that it confirmed. With Stored it names neither, and the
// replica takes the session's position from the store.
type plainReadRequest struct {
	SID    string   `json:"sid"`
	Held   []string `json:"held,omitempty"`
	Place  string   `json:"place,omitempty"`
	Stored bool     `json:"stored,omitempty"`
}

type plainReadAnswer struct {
	Replica string      `json:"replica"`
	Busy    bool        `json:"busy,omitempty"`
	Error   string      `json:"error,omitempty"`
	Copies  []plainCopy `json:"copies"`
	More    bool        `json:"more"`
	// Unfound is how many copies the list named that were not there when they were read.
	Unfound int `json:"unfound,omitempty"`
	// Mark is the position that the store held for the read, and Revision its revision.
	Mark     plainMark `json:"mark,omitzero"`
	Revision uint64    `json:"revision,omitempty"`
}

type plainReceiptRequest struct {
	SID string `json:"sid"`
	plainCopy
	// Position asks for a write of the session's position in place of the delete.
	Position bool `json:"position,omitempty"`
	// Move asks for that write on the revision that the replica reads, and only to a later position.
	Move bool `json:"move,omitempty"`
}

type plainReceiptAnswer struct {
	Replica string `json:"replica"`
	Busy    bool   `json:"busy,omitempty"`
	Error   string `json:"error,omitempty"`
	// Ended is how many copies the receipt removed: one, or none where the store held no such copy,
	// as after a receipt whose answer was lost. A position write removes none.
	Ended uint64 `json:"ended"`
	// Took is the time from the request of the delete, or of the position write, to its answer.
	Took time.Duration `json:"took"`
	// Before and After are the stored position when the receipt came and once it was answered, each with
	// its revision.
	Before         plainMark `json:"before,omitzero"`
	BeforeRevision uint64    `json:"before_revision,omitempty"`
	After          plainMark `json:"after,omitzero"`
	Revision       uint64    `json:"revision,omitempty"`
}

// plainClearRequest asks for the end of every copy of sid below the sequence Before: those that it has
// confirmed, up to the first that is unfinished.
type plainClearRequest struct {
	SID    string `json:"sid"`
	Before uint64 `json:"before"`
}

type plainClearAnswer struct {
	Replica string `json:"replica"`
	Busy    bool   `json:"busy,omitempty"`
	Error   string `json:"error,omitempty"`
	// Listed is how many copies the session's list had before the purge, and Ended how many the purge
	// removed. ListTook and Took are the times of the two calls.
	Listed   int           `json:"listed"`
	Ended    uint64        `json:"ended"`
	ListTook time.Duration `json:"list_took"`
	Took     time.Duration `json:"took"`
}

type plainAPIError struct {
	Code        int    `json:"code"`
	ErrCode     int    `json:"err_code"`
	Description string `json:"description"`
}

func (e *plainAPIError) Error() string { return fmt.Sprintf("%s (%d)", e.Description, e.ErrCode) }

var errPlainNoCopy = errors.New("the store holds no such copy")

func plainAPI(ctx context.Context, nc *natsgo.Conn, subject string, request, answer any) error {
	return plainRequest(ctx, nc, "$JS.API."+subject, request, answer)
}

// plainRequest sends request on subject and decodes what JetStream answers, or the error it names.
func plainRequest(ctx context.Context, nc *natsgo.Conn, subject string, request, answer any) error {
	reply, err := nc.RequestWithContext(ctx, subject, encodePlain(request))
	if err != nil {
		return err
	}
	var failed struct {
		Error *plainAPIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &failed); err != nil {
		return err
	}
	if failed.Error != nil {
		return failed.Error
	}
	if answer == nil {
		return nil
	}
	return json.Unmarshal(reply.Data, answer)
}

// plainMailbox is how many streams the copies lie in. All copies of one session lie in one of them.
type plainMailbox int

// or is one where the copies lie in one stream, and several where they lie in more.
func (m plainMailbox) or(one, several string) string {
	if m == 1 {
		return one
	}
	return several
}

// tell is the name of stream behind before, and nothing where there is one stream alone.
func (m plainMailbox) tell(before, stream string) string { return m.or("", before+stream) }

func (m plainMailbox) name(i int) string {
	if m == 1 {
		return plainMail
	}
	return fmt.Sprintf("%s_%d", plainMail, i+1)
}

func (m plainMailbox) names() []string {
	names := make([]string, m)
	for i := range names {
		names[i] = m.name(i)
	}
	return names
}

// prefix is what the subject of every copy in the ith stream begins with.
func (m plainMailbox) prefix(i int) string {
	if m == 1 {
		return plainMailPrefix
	}
	return fmt.Sprintf("%s%d.", plainMailPrefix, i+1)
}

// index is the stream of the copies of sid, by the hash that nats-server's own partition of a subject
// takes.
func (m plainMailbox) index(sid string) int {
	hash := fnv.New32a()
	_, _ = io.WriteString(hash, sid)
	return int(hash.Sum32() % uint32(m))
}

func (m plainMailbox) of(sid string) string { return m.name(m.index(sid)) }

// at is the sequence of a copy of sid as an event tells it.
func (m plainMailbox) at(sid string, seq uint64) string {
	return fmt.Sprintf("%d%s", seq, m.tell(" of ", m.of(sid)))
}

// subject is the subject of the copy id of sid. Each copy has one of its own.
func (m plainMailbox) subject(sid, id string) string { return m.prefix(m.index(sid)) + sid + "." + id }

// parse is the session and the id that the subject of a copy names.
func (m plainMailbox) parse(subject string) (sid, id string) {
	sid, id, _ = strings.Cut(strings.TrimPrefix(subject, plainMailPrefix), ".")
	if m > 1 {
		sid, id, _ = strings.Cut(id, ".")
	}
	return sid, id
}

// plainID is the id of the copy at place in its source: the place in fixed width, so that the names
// of a session's copies sort in the order of the source, and a digest, whose first letter is kind.
func plainID(place uint64, kind byte) string {
	digest := sha256.Sum256(binary.BigEndian.AppendUint64(nil, place))
	return fmt.Sprintf("%020d-%c%s", place, kind, base64.RawURLEncoding.EncodeToString(digest[:])[1:])
}

func plainKind(id string) byte { return id[21] }

// plainGetAt and plainGetOf read one message at the leader of the stream that holds the copies of sid:
// the one at seq, and the one on subject. owner is the session that the message names.
func plainGetAt(ctx context.Context, nc *natsgo.Conn, mail plainMailbox, sid string, seq uint64) (stored plainCopy, owner string, err error) {
	return plainGet(ctx, nc, mail, sid, map[string]any{"seq": seq})
}

func plainGetOf(ctx context.Context, nc *natsgo.Conn, mail plainMailbox, sid, subject string) (stored plainCopy, owner string, err error) {
	return plainGet(ctx, nc, mail, sid, map[string]any{"last_by_subj": subject})
}

func plainGet(ctx context.Context, nc *natsgo.Conn, mail plainMailbox, sid string, request map[string]any) (stored plainCopy, owner string, err error) {
	var answer struct {
		Message struct {
			Subject string    `json:"subject"`
			Seq     uint64    `json:"seq"`
			Data    []byte    `json:"data"`
			Time    time.Time `json:"time"`
		} `json:"message"`
	}
	err = plainAPI(ctx, nc, "STREAM.MSG.GET."+mail.of(sid), request, &answer)
	var refused *plainAPIError
	if errors.As(err, &refused) && refused.ErrCode == 10037 {
		return plainCopy{}, "", errPlainNoCopy
	}
	if err != nil {
		return plainCopy{}, "", err
	}
	owner, id := mail.parse(answer.Message.Subject)
	return plainCopy{Seq: answer.Message.Seq, ID: id, Stored: answer.Message.Time, Data: answer.Message.Data}, owner, nil
}

// plainList is the subjects on which the store holds a copy of sid.
func plainList(ctx context.Context, nc *natsgo.Conn, mail plainMailbox, sid string) (map[string]uint64, error) {
	var answer struct {
		State struct {
			Subjects map[string]uint64 `json:"subjects"`
		} `json:"state"`
	}
	err := plainAPI(ctx, nc, "STREAM.INFO."+mail.of(sid), map[string]string{"subjects_filter": mail.subject(sid, ">")}, &answer)
	return answer.State.Subjects, err
}

// plainEnd removes the copy at seq of stream on subject, and answers how many it removed. By its form it
// is one purge of that subject up to and with seq, or a delete of that sequence.
func plainEnd(ctx context.Context, nc *natsgo.Conn, form, stream, subject string, seq uint64) (ended uint64, err error) {
	if form == plainByDelete {
		if err := plainDelete(ctx, nc, stream, seq); isGone(err) {
			return 0, nil
		} else if err != nil {
			return 0, err
		}
		return 1, nil
	}
	var answer struct {
		Purged uint64 `json:"purged"`
	}
	err = plainAPI(ctx, nc, "STREAM.PURGE."+stream, map[string]any{"filter": subject, "seq": seq + 1}, &answer)
	return answer.Purged, err
}

// isGone reports whether err says that the store holds no message at the sequence of a delete.
func isGone(err error) bool {
	var refused *plainAPIError
	return errors.As(err, &refused) && refused.ErrCode == 10043
}

func plainDelete(ctx context.Context, nc *natsgo.Conn, stream string, seq uint64) error {
	return plainAPI(ctx, nc, "STREAM.MSG.DELETE."+stream, map[string]any{"seq": seq, "no_erase": true}, nil)
}

// plainFault is what a replica does wrong on purpose, for the run that shows that the program sees
// it: lose removes the last copy of every nth page and leaves it out of the answer, so that no
// receipt ever names it; slow holds every nth delete, or every nth move of a position, for 1.5 s; far has
// every purge over a branch go on to its end, whatever is unfinished there; forget answers the receipt of
// every nth copy and stores no position.
type plainFault struct {
	lose, slow, forget uint64
	far                bool
	pages, deletes     atomic.Uint64
}

type plainReplica struct {
	name  string
	nc    *natsgo.Conn
	form  string
	mail  plainMailbox
	fault plainFault
	slots chan struct{}
	held  atomic.Int64
}

// TestPlainReplicaProcess is one replica of the stand-in, and does nothing in an ordinary run.
func TestPlainReplicaProcess(t *testing.T) {
	name := os.Getenv("PLAIN_REPLICA")
	if name == "" {
		return
	}
	r := &plainReplica{name: name, form: os.Getenv("PLAIN_RECEIPT"), mail: plainMailbox(must(strconv.Atoi(os.Getenv("PLAIN_STREAMS")))), slots: make(chan struct{}, plainHandlers)}
	if kind, every, ok := strings.Cut(os.Getenv("PLAIN_FAULT"), ":"); ok {
		n := must(strconv.ParseUint(every, 10, 64))
		switch kind {
		case "lose":
			r.fault.lose = n
		case "slow":
			r.fault.slow = n
		case "far":
			r.fault.far = true
		case "forget":
			r.fault.forget = n
		}
	}
	r.nc = must(natsgo.Connect(os.Getenv("PLAIN_URLS"), plainOptions(name)...))
	defer r.nc.Close()
	must(r.nc.QueueSubscribe(plainRead, "plain", r.admit(r.read)))
	must(r.nc.QueueSubscribe(plainReceipt, "plain", r.admit(r.receipt)))
	must(r.nc.QueueSubscribe(plainClear, "plain", r.admit(r.clear)))
	if err := r.nc.Flush(); err != nil {
		t.Fatal(err)
	}
	fmt.Println(plainReady)
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func plainOptions(name string) []natsgo.Option {
	return []natsgo.Option{
		natsgo.Name(name), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(250 * time.Millisecond), natsgo.ReconnectJitter(500*time.Millisecond, 500*time.Millisecond),
		natsgo.Timeout(30 * time.Second), natsgo.RetryOnFailedConnect(false), natsgo.ErrorHandler(func(*natsgo.Conn, *natsgo.Subscription, error) {}),
	}
}

// plainAsk sends body to a replica and waits for the answer no longer than wait, which the request says
// too.
func plainAsk(ctx context.Context, nc *natsgo.Conn, subject string, body []byte, wait time.Duration) (*natsgo.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	until, _ := ctx.Deadline()
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(plainUntil, until.Format(time.RFC3339Nano))
	msg.Data = body
	return nc.RequestMsgWithContext(ctx, msg)
}

func (r *plainReplica) admit(serve func(context.Context, *natsgo.Msg) any) natsgo.MsgHandler {
	return func(msg *natsgo.Msg) {
		if r.held.Add(1) > plainHandlers+plainQueued {
			r.held.Add(-1)
			_ = msg.Respond(encodePlain(map[string]any{"replica": r.name, "busy": true}))
			return
		}
		go func() {
			defer r.held.Add(-1)
			ctx, cancel := context.WithDeadline(context.Background(), must(time.Parse(time.RFC3339Nano, msg.Header.Get(plainUntil))))
			defer cancel()
			select {
			case r.slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-r.slots }()
			if ctx.Err() != nil {
				return
			}
			_ = msg.Respond(encodePlain(serve(ctx, msg)))
		}()
	}
}

// read answers the session's copies that it does not hold, in the order of their names. It asks the
// leader of its stream for the list of the session's subjects, and then for each copy by its own subject.
func (r *plainReplica) read(ctx context.Context, msg *natsgo.Msg) any {
	answer := plainReadAnswer{Replica: r.name, Copies: []plainCopy{}}
	fail := func(err error) any { return plainReadAnswer{Replica: r.name, Error: err.Error()} }
	var request plainReadRequest
	if err := json.Unmarshal(msg.Data, &request); err != nil {
		return fail(err)
	}
	if request.Stored {
		var err error
		if answer.Mark, answer.Revision, err = plainMarkOf(ctx, r.nc, request.SID); err != nil {
			return fail(err)
		}
	}
	listed, err := plainList(ctx, r.nc, r.mail, request.SID)
	if err != nil {
		return fail(err)
	}
	for _, id := range request.Held {
		delete(listed, r.mail.subject(request.SID, id))
	}
	if request.Place != "" {
		place := r.mail.subject(request.SID, request.Place)
		maps.DeleteFunc(listed, func(name string, _ uint64) bool { return name <= place })
	}
	if request.Stored {
		maps.DeleteFunc(listed, func(name string, _ uint64) bool {
			_, id := r.mail.parse(name)
			return plainPlaceOf(id) <= answer.Mark.Place
		})
	}
	names := slices.Sorted(maps.Keys(listed))
	if len(names) > plainPageMax {
		names, answer.More = names[:plainPageMax], true
	}
	for _, name := range names {
		stored, _, err := plainGetOf(ctx, r.nc, r.mail, request.SID, name)
		if errors.Is(err, errPlainNoCopy) {
			answer.Unfound++
			continue
		}
		if err != nil {
			return fail(err)
		}
		answer.Copies = append(answer.Copies, stored)
	}
	if n := len(answer.Copies); r.fault.lose != 0 && n != 0 && r.fault.pages.Add(1)%r.fault.lose == 0 {
		_ = plainDelete(ctx, r.nc, r.mail.of(request.SID), answer.Copies[n-1].Seq)
		answer.Copies = answer.Copies[:n-1]
	}
	return answer
}

// receipt ends the copy that the receipt names: by one purge of the copy's own subject, or in the form
// of the delete by a read of its sequence, a comparison of the session, the id and the time, and the
// delete of that sequence. With Position it writes the session's position and ends nothing.
func (r *plainReplica) receipt(ctx context.Context, msg *natsgo.Msg) any {
	answer := plainReceiptAnswer{Replica: r.name}
	var request plainReceiptRequest
	if err := json.Unmarshal(msg.Data, &request); err != nil {
		answer.Error = err.Error()
		return answer
	}
	if request.Move {
		return r.move(ctx, request)
	}
	if r.form == plainByDelete {
		stored, sid, err := plainGetAt(ctx, r.nc, r.mail, request.SID, request.Seq)
		if errors.Is(err, errPlainNoCopy) {
			return answer
		}
		if err != nil {
			answer.Error = err.Error()
			return answer
		}
		if sid != request.SID || stored.ID != request.ID || !request.Stored.IsZero() && !stored.Stored.Equal(request.Stored) {
			answer.Error = fmt.Sprintf("the receipt names %s of %s at %s, and the store holds %s of %s at %s", request.ID, request.SID, request.Stored, stored.ID, sid, stored.Stored)
			return answer
		}
	}
	var err error
	began := time.Now()
	if request.Position {
		err = plainRequest(ctx, r.nc, "$KV."+strings.TrimPrefix(plainPosition, "KV_")+"."+request.SID, map[string]uint64{"seq": request.Seq}, nil)
	} else {
		n := r.fault.deletes.Add(1)
		if r.fault.slow != 0 && n%r.fault.slow == 0 {
			time.Sleep(1500 * time.Millisecond)
		}
		answer.Ended, err = plainEnd(ctx, r.nc, r.form, r.mail.of(request.SID), r.mail.subject(request.SID, request.ID), request.Seq)
	}
	answer.Took = time.Since(began)
	if err != nil {
		answer.Error = err.Error()
	}
	return answer
}

// clear lists the session's copies and purges its whole branch below the sequence that the request
// names.
func (r *plainReplica) clear(ctx context.Context, msg *natsgo.Msg) any {
	answer := plainClearAnswer{Replica: r.name}
	var request plainClearRequest
	err := json.Unmarshal(msg.Data, &request)
	if err == nil {
		began := time.Now()
		var listed map[string]uint64
		listed, err = plainList(ctx, r.nc, r.mail, request.SID)
		answer.Listed, answer.ListTook = len(listed), time.Since(began)
	}
	if err == nil {
		before := request.Before
		if r.fault.far {
			before = 1 << 62
		}
		var purged struct {
			Purged uint64 `json:"purged"`
		}
		began := time.Now()
		err = plainAPI(ctx, r.nc, "STREAM.PURGE."+r.mail.of(request.SID), map[string]any{"filter": r.mail.subject(request.SID, ">"), "seq": before}, &purged)
		answer.Ended, answer.Took = purged.Purged, time.Since(began)
	}
	if err != nil {
		answer.Error = err.Error()
	}
	return answer
}
