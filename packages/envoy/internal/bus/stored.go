package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

const storedMessageAPI = "$JS.API.STREAM.MSG.GET." + Stream

const storedMessageWait = 10 * time.Second

type StoredMessage struct {
	Sequence      uint64
	Subject       string
	Time          time.Time
	Data          []byte
	MsgID         string
	Keep          Keep
	serverWritten bool
}

func (c *Client) NextStoredMessage(ctx context.Context, subject string, seq uint64) (StoredMessage, error) {
	return c.storedMessage(ctx, struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{Seq: seq, NextFor: subject})
}

// StoredMessageAt reads the message the notification stream holds at sequence seq, with one
// STREAM.MSG.GET that names that sequence alone, so the leader loads the one block that holds it.
// It answers nats.ErrMsgNotFound when the stream holds nothing there. A read of a known sequence
// must not go through NextStoredMessage: a next_by_subj read whose message is gone walks every
// block after it, under the stream's read lock, to the subject's next message or the stream's
// end, and every publish to the stream waits behind that walk.
func (c *Client) StoredMessageAt(ctx context.Context, seq uint64) (StoredMessage, error) {
	stored, err := c.storedMessage(ctx, struct {
		Seq uint64 `json:"seq"`
	}{Seq: seq})
	if err == nil && stored.Sequence != seq {
		return StoredMessage{}, fmt.Errorf("bus: the stored-message answer from %s for sequence %d names sequence %d", Stream, seq, stored.Sequence)
	}
	return stored, err
}

// ReadFloor is the lowest sequence a filtered read of the notification stream may start at so that
// it walks no more than window of the stream's newest messages and, by the stream's mean message
// size, no more than maxBytes of them, with that message's store time; false when the stream holds
// no message. A filtered read loads every block from its start to its next match under the
// stream's read lock, and only its start bounds that walk. The time bound is a start-time read
// that names no subject, so the leader finds the sequence by each block's time range and loads
// one block; the byte bound comes from the stream's info, and its message is read at its exact
// sequence. The stored time is zero when the stream no longer holds the message at the byte
// bound. An answer of no message to the start-time read is an error, not the end of the stream:
// the newest message lies within every window, so that answer means the stream changed under the
// read, and a caller that took it as the end would skip every copy.
func (c *Client) ReadFloor(ctx context.Context, window time.Duration, maxBytes uint64) (uint64, time.Time, bool, error) {
	state, err := c.readStreamState(ctx)
	if err != nil || state.lastSeq == 0 || state.lastTime.IsZero() {
		return 0, time.Time{}, false, err
	}
	type sequenceAndTime struct {
		Sequence uint64    `json:"seq"`
		Time     time.Time `json:"time"`
	}
	first, err := requestStoredMessage[sequenceAndTime](ctx, c, struct {
		StartTime time.Time `json:"start_time"`
		NoHeader  bool      `json:"no_hdr"`
	}{StartTime: state.lastTime.Add(-window).UTC(), NoHeader: true})
	if err != nil {
		return 0, time.Time{}, false, fmt.Errorf("bus: read the first sequence %s stored within %v of its newest message: %w", Stream, window, err)
	}
	if state.bytes <= maxBytes || state.messages == 0 {
		return first.Sequence, first.Time, true, nil
	}
	within := maxBytes * state.messages / state.bytes
	if within >= state.lastSeq || state.lastSeq+1-within <= first.Sequence {
		return first.Sequence, first.Time, true, nil
	}
	floor := state.lastSeq + 1 - within
	at, err := requestStoredMessage[sequenceAndTime](ctx, c, struct {
		Seq      uint64 `json:"seq"`
		NoHeader bool   `json:"no_hdr"`
	}{Seq: floor, NoHeader: true})
	if errors.Is(err, nats.ErrMsgNotFound) {
		return floor, time.Time{}, true, nil
	}
	if err != nil {
		return 0, time.Time{}, false, fmt.Errorf("bus: read the message at %d, the byte bound of the reads of %s: %w", floor, Stream, err)
	}
	return floor, at.Time, true, nil
}

// KeptSweepSubject holds the kept-role sweep's state: the record each completed pass of any
// listener writes (KeptSweepStart), which a listener that starts reads back.
const KeptSweepSubject = KeptTopicPrefix + "sweep"

// KeptSweepStart is the kept-role sweep's state in the stream named Stream, as the pass that
// wrote it left it: that pass read every kept message through Through, and Held names, by exact
// sequence, every copy at or below Through that the lane's cursor had not passed when the pass
// read the lane. A lane whose copies in Open through OpenThrough are not all named carries that
// range: a reader reads the lane there by subject. Base is the lowest sequence the sweep's
// coverage starts at: the stream's first sequence read after the listing or walk that began the
// coverage, raised whenever a later listing or walk found the stream's first sequence past where it
// started reading. From Base through Through, a lane Held does not name, or names no copy or range
// of, held no copy past its cursor; below Base nothing is known. ThroughAt is the store time of the
// message at Through, which a reader reads back to tell that the stream still holds what the pass
// read, since a stream restored under the same identity can hold other messages at that sequence.
// Relist is set on a record that leaves out the lanes no read had read yet (unseen), to fit the
// server's max_payload: a reader lists the lanes through Through again, as a pass with no record
// does, and holds each one Held does not name as unseen.
type KeptSweepStart struct {
	Version   int             `json:"version"`
	Stream    string          `json:"stream"`
	Base      uint64          `json:"base"`
	Through   uint64          `json:"through"`
	ThroughAt time.Time       `json:"through_at"`
	Held      []KeptSweepLane `json:"held,omitempty"`
	Relist    bool            `json:"relist,omitempty"`
}

// KeptSweepLane is one lane's held copies in a KeptSweepStart.
type KeptSweepLane struct {
	Subject     string          `json:"subject"`
	Open        uint64          `json:"open,omitempty"`
	OpenThrough uint64          `json:"open_through,omitempty"`
	Unseen      bool            `json:"unseen,omitempty"`
	Copies      []KeptSweepCopy `json:"copies,omitempty"`
}

// KeptSweepCopy is one held copy: its sequence, store time and keep window.
type KeptSweepCopy struct {
	Seq    uint64        `json:"seq"`
	Stored time.Time     `json:"stored"`
	Window time.Duration `json:"window"`
}

// KeptLaneSubjects lists the subject of every kept role lane the stream named stream holds through
// sequence through, from the stream's per-subject index alone (filtered STREAM.INFO), so the list
// loads no message block. Each answer must name stream and reach through: a member that lags the
// stream's leader can answer a stream info while the stream elects one, from a state that predates
// a lane. Each filter's list must also come in one page: the server builds each page from the
// subjects it holds when that page is asked for, so a subject that leaves between pages moves a
// later one past the next page's offset, and a list read in pages can leave a lane out. A filter
// past the server's page size (100,000 subjects) therefore fails every list.
func (c *Client) KeptLaneSubjects(ctx context.Context, stream string, through uint64) ([]string, error) {
	var subjects []string
	for _, filter := range [...]string{KeptRoleSubject(">"), KeptRoleForSubjects(">")} {
		data, err := json.Marshal(struct {
			Filter string `json:"subjects_filter"`
		}{Filter: filter})
		if err != nil {
			return nil, err
		}
		reply, err := c.requestConfirmed(ctx, streamInfoSubject, data)
		if err != nil {
			return nil, fmt.Errorf("bus: list the kept lanes under %s: %w", filter, err)
		}
		var info struct {
			Total  int            `json:"total"`
			Error  *nats.APIError `json:"error"`
			Config struct {
				Metadata map[string]string `json:"metadata"`
			} `json:"config"`
			State struct {
				LastSeq  uint64            `json:"last_seq"`
				Subjects map[string]uint64 `json:"subjects"`
			} `json:"state"`
		}
		if err := json.Unmarshal(reply.Data, &info); err != nil {
			return nil, fmt.Errorf("bus: list the kept lanes under %s: %w", filter, err)
		}
		if info.Error != nil {
			return nil, fmt.Errorf("bus: list the kept lanes under %s: %w", filter, info.Error)
		}
		if id := info.Config.Metadata[StreamIDMetadataKey]; id != stream || info.State.LastSeq < through {
			return nil, fmt.Errorf("bus: list the kept lanes under %s: the answer is of stream %q through %d, want %q through at least %d", filter, id, info.State.LastSeq, stream, through)
		}
		if len(info.State.Subjects) != info.Total {
			return nil, fmt.Errorf("bus: list the kept lanes under %s: the stream holds %d subjects there and its first page lists %d", filter, info.Total, len(info.State.Subjects))
		}
		for subject := range info.State.Subjects {
			subjects = append(subjects, subject)
		}
	}
	slices.Sort(subjects)
	return subjects, nil
}

// KeptSweepVersion is the form of KeptSweepStart this build writes and reads. Form 3 added Relist,
// which a reader of form 2 would read as a record that holds every lane. Form 4 added Base, which a
// reader of form 3 would read as coverage from the stream's first sequence, and dropped the lanes'
// Lost, which form 3's own readers need.
const KeptSweepVersion = 4

// PublishKeptSweepStart stores start on KeptSweepSubject, in form KeptSweepVersion.
func (c *Client) PublishKeptSweepStart(ctx context.Context, start KeptSweepStart) error {
	start.Version = KeptSweepVersion
	data, err := json.Marshal(start)
	if err != nil {
		return err
	}
	_, err = c.publishStoredRaw(ctx, KeptSweepSubject, data, nil)
	return err
}

// ReadKeptSweepStart is the last KeptSweepStart the stream holds, and false when it holds none or
// holds one of another form than KeptSweepVersion. It counts the subject's messages first
// (LastStoredSequence), so a stream that holds no record answers no API error.
func (c *Client) ReadKeptSweepStart(ctx context.Context) (KeptSweepStart, bool, error) {
	seq, err := c.LastStoredSequence(ctx, KeptSweepSubject)
	if err != nil || seq == 0 {
		return KeptSweepStart{}, false, err
	}
	stored, err := c.StoredMessageAt(ctx, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		// A record that left between the two reads is no proof of a drained lane to a caller that
		// reads a lane through the record, so this error does not wrap nats.ErrMsgNotFound.
		return KeptSweepStart{}, false, fmt.Errorf("bus: read the kept-role sweep's record at %d, which the stream listed: %v", seq, err)
	}
	if err != nil {
		return KeptSweepStart{}, false, err
	}
	var start KeptSweepStart
	if err := json.Unmarshal(stored.Data, &start); err != nil {
		return KeptSweepStart{}, false, fmt.Errorf("bus: decode the kept-role sweep's start at %d: %w", stored.Sequence, err)
	}
	if start.Version != KeptSweepVersion {
		return KeptSweepStart{}, false, nil
	}
	return start, true, nil
}

// StreamPosition is the stream's identity, "" for a stream that carries none, and its first and
// last sequences, from one stream info read.
func (c *Client) StreamPosition(ctx context.Context) (id string, first, last uint64, err error) {
	state, err := c.readStreamState(ctx)
	if err != nil {
		return "", 0, 0, err
	}
	return state.id, state.firstSeq, state.lastSeq, nil
}

type lastStoredMessageRequest struct {
	LastFor  string `json:"last_by_subj"`
	NoHeader bool   `json:"no_hdr,omitempty"`
}

func (c *Client) LastStoredMessage(ctx context.Context, subject string) (StoredMessage, error) {
	return c.storedMessage(ctx, lastStoredMessageRequest{LastFor: subject})
}

func (c *Client) LastStoredSequence(ctx context.Context, subject string) (uint64, error) {
	request := struct {
		Filter string `json:"subjects_filter"`
		Offset int    `json:"offset"`
	}{Filter: subject, Offset: math.MaxInt32}
	data, err := json.Marshal(request)
	if err != nil {
		return 0, err
	}
	reply, err := c.requestConfirmed(ctx, streamInfoSubject, data)
	if err != nil {
		return 0, err
	}
	var info struct {
		Total *int           `json:"total"`
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return 0, fmt.Errorf("bus: read filtered info of %s: %w", Stream, err)
	}
	if info.Error != nil {
		return 0, fmt.Errorf("bus: read filtered info of %s: %w", Stream, info.Error)
	}
	if info.Total == nil || *info.Total < 0 {
		return 0, fmt.Errorf("bus: filtered info of %s has no valid subject count", Stream)
	}
	if *info.Total == 0 {
		return 0, nil
	}
	type sequenceOnly struct {
		Sequence uint64 `json:"seq"`
	}
	last, err := requestStoredMessage[sequenceOnly](ctx, c, lastStoredMessageRequest{LastFor: subject, NoHeader: true})
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, fmt.Errorf("bus: %s lists %d subjects under %s, and the read of their last message answers none, so it cannot be read: %v", Stream, *info.Total, subject, err)
	}
	if err != nil {
		return 0, err
	}
	if last.Sequence == 0 {
		return 0, fmt.Errorf("bus: the stored-message answer from %s holds no valid sequence", Stream)
	}
	return last.Sequence, nil
}

// StoredMessageExists reports whether the notification stream still holds the message at stream
// sequence seq, with one STREAM.MSG.GET that names that sequence alone and asks for no headers:
// true when the server answers that message, false when it answers that it holds none there
// (nats.ErrMsgNotFound), which it answers for a sequence a DeleteMsg removed, one below the
// stream's first and one past its last. Only the answer's sequence and API error are decoded.
//
// Every other answer is an error, so a caller never reads a removal from a read that proved
// nothing: the stream's other API errors as *nats.APIError, an answer that names another sequence
// or none, and NextStoredMessage's transport errors (ErrPublishDenied, ErrRequestLostWithConnection,
// ErrReconnecting, ctx's error), since the read goes through requestConfirmed as every
// stored-message read does.
func (c *Client) StoredMessageExists(ctx context.Context, seq uint64) (bool, error) {
	type sequenceOnly struct {
		Sequence uint64 `json:"seq"`
	}
	stored, err := requestStoredMessage[sequenceOnly](ctx, c, struct {
		Seq      uint64 `json:"seq"`
		NoHeader bool   `json:"no_hdr"`
	}{Seq: seq, NoHeader: true})
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if stored.Sequence != seq {
		return false, fmt.Errorf("bus: the stored-message answer from %s for sequence %d names sequence %d", Stream, seq, stored.Sequence)
	}
	return true, nil
}

// KeptRoleForLaneSubjects lists the keep-time copy subjects the stream holds for role. A role
// has at most 180 valid keep-time subjects, so they fit in one filtered stream info response.
// The STREAM.INFO waits under a watch of the connection it went out on (RequestOnConnection), as
// TakeoverRecords' does: nats.go fails no request whose connection drops, so a read whose answer
// was lost with its connection fails at nats.go's report of the drop with
// ErrRequestLostWithConnection rather than holding its caller to ctx's end. Its one wait for the
// connection is RequestOnConnection's (connForRequest), so a caller holding the role's guard,
// which marks ctx so (WithLockHeld), hears the loss at once, unsent, while the connection is down,
// and waits for it with the guard let go (Reconnected). The listener bounds this read by
// roleKeepDrainWindow, one KeptRoleClaimWindow.
func (c *Client) KeptRoleForLaneSubjects(ctx context.Context, role string) (map[string]uint64, error) {
	info, err := RequestOnConnection(ctx, c, func(ctx context.Context) (*nats.StreamInfo, error) {
		return c.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: KeptRoleForSubjects(role)}, nats.Context(ctx))
	})
	if err != nil {
		return nil, fmt.Errorf("bus: list role %s's keep-time lanes: %w", role, err)
	}
	return info.State.Subjects, nil
}

const KeptRoleClaimWindow = 60 * time.Second

// KeptRoleCursor is a role lane's drain cursor. Kept is the sequence through which every copy of
// the lane was ended, forwarded, or given up. Kept moves past a sequence only on evidence that the
// lane holds no copy there (a copy the walk read and ended, a read by the lane's subject whose
// start the stream still held, or the sweep's coverage from its Base, KeptSweepStart), or after a
// given-up notice that covers it was stored in the same stream; GivenUp names that notice's message
// id (KeptLaneGivenUp.MsgID) on the cursor that moved past it.
type KeptRoleCursor struct {
	Kept               uint64 `json:"kept"`
	Claiming           uint64 `json:"claiming"`
	DeadLetter         string `json:"dead_letter,omitempty"`
	ForwardUnconfirmed uint64 `json:"forward_unconfirmed,omitempty"`
	EndID              string `json:"end_id,omitempty"`
	GivenUp            string `json:"given_up,omitempty"`
}

func (c KeptRoleCursor) ClaimOutstanding(written time.Time, now func() time.Time) bool {
	return c.Claiming != 0 && now().Sub(written) < KeptRoleClaimWindow
}

type StoredKeptRoleCursor struct {
	Cursor   KeptRoleCursor
	Sequence uint64
	Written  time.Time
}

func (c *Client) ReadKeptRoleCursor(ctx context.Context, role string) (StoredKeptRoleCursor, error) {
	return c.ReadKeptRoleCursorAt(ctx, role, KeptRoleCursorSubject(role))
}

func (c *Client) ReadKeptRoleCursorAt(ctx context.Context, role, subject string) (StoredKeptRoleCursor, error) {
	stored, err := c.LastStoredMessage(ctx, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return StoredKeptRoleCursor{}, nil
	}
	if err != nil {
		return StoredKeptRoleCursor{}, fmt.Errorf("read role %s's kept-lane cursor: %w", role, err)
	}
	read := StoredKeptRoleCursor{Sequence: stored.Sequence, Written: stored.Time}
	if err := json.Unmarshal(stored.Data, &read.Cursor); err != nil {
		return StoredKeptRoleCursor{}, fmt.Errorf("read role %s's kept-lane cursor stored at %d: %w", role, stored.Sequence, err)
	}
	return read, nil
}

func (c *Client) storedMessage(ctx context.Context, request any) (StoredMessage, error) {
	type fullMessage struct {
		Subject  string    `json:"subject"`
		Sequence uint64    `json:"seq"`
		Header   []byte    `json:"hdrs"`
		Data     []byte    `json:"data"`
		Time     time.Time `json:"time"`
	}
	message, err := requestStoredMessage[fullMessage](ctx, c, request)
	if err != nil {
		return StoredMessage{}, err
	}
	stored := StoredMessage{
		Sequence: message.Sequence,
		Subject:  message.Subject,
		Time:     message.Time,
		Data:     message.Data,
	}
	if len(message.Header) > 0 {
		if header, err := nats.DecodeHeadersMsg(message.Header); err == nil {
			stored.MsgID = header.Get(nats.MsgIdHdr)
			stored.Keep = KeepOf(header)
			if strings.HasPrefix(message.Subject, DirectSendReceiptPrefix) {
				stored.serverWritten = serverWroteHeaders(header)
			}
		}
	}
	return stored, nil
}

func requestStoredMessage[T any](ctx context.Context, c *Client, request any) (*T, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	reply, err := c.requestConfirmed(ctx, storedMessageAPI, body)
	if err != nil {
		return nil, err
	}
	var response struct {
		Message *T             `json:"message"`
		Error   *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &response); err != nil {
		return nil, fmt.Errorf("bus: read the stored-message answer from %s: %w", Stream, err)
	}
	if response.Error != nil {
		return nil, response.Error
	}
	if response.Message == nil {
		return nil, fmt.Errorf("bus: the stored-message answer from %s holds no message", Stream)
	}
	return response.Message, nil
}

func (c *Client) requestConfirmed(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return c.requestConfirmedMsg(ctx, &nats.Msg{Subject: subject, Data: data})
}

func (c *Client) requestConfirmedMsg(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return c.request(ctx, msg, false)
}

func (c *Client) requestGated(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return c.request(ctx, msg, true)
}

func (c *Client) request(ctx context.Context, msg *nats.Msg, gated bool) (*nats.Msg, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.confirmedWait())
		defer cancel()
	}
	for {
		watch, err := c.watchForSend(ctx)
		if err != nil {
			return nil, err
		}
		reply, err := c.requestConfirmedOn(ctx, watch, msg, gated)
		if !sentNothingWhileDown(ctx, err) {
			return reply, namedHeldOn(ctx, c.lockHeld(ctx), watch.conn, err)
		}
	}
}

func (c *Client) watchForSend(ctx context.Context) (connWatch, error) {
	if err := c.connForRequest(ctx); err != nil {
		return connWatch{}, closedIfStopped(err)
	}
	watch, err := c.watchConnectionWithin(ctx)
	if err != nil {
		return connWatch{}, err
	}
	if c.beforeRequestSend != nil {
		c.beforeRequestSend()
	}
	return watch, nil
}

func RequestConfirmedOnConn(ctx context.Context, conn *nats.Conn, subject string, data []byte) (*nats.Msg, error) {
	return RequestConfirmedMsgOnConn(ctx, conn, &nats.Msg{Subject: subject, Data: data})
}

func RequestConfirmedMsgOnConn(ctx context.Context, conn *nats.Conn, msg *nats.Msg) (*nats.Msg, error) {
	var unowned *Client
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, unowned.confirmedWait())
		defer cancel()
	}
	held := unowned.lockHeld(ctx)
	for {
		if err := awaitConnectedFor(ctx, conn); err != nil {
			return nil, err
		}
		beforeHeldStateRead(conn)
		watch, read := readHeldWithin(ctx, held, conn, func() connWatch { return watchUnowned(conn) })
		if !read {
			return nil, unowned.unreadBeforeSend(ctx, conn)
		}
		reply, err := unowned.requestConfirmedOn(ctx, watch, msg, false)
		if sentNothingWhileDown(ctx, err) {
			continue
		}
		return reply, namedHeldOn(ctx, held, conn, err)
	}
}

func watchUnowned(conn *nats.Conn) connWatch {
	life := lifeOf(conn)
	watch := connWatch{conn: conn, reconnects: conn.Stats().Reconnects}
	watch.life = life.settled()
	return watch
}

func (c *Client) requestConfirmedOn(ctx context.Context, watch connWatch, msg *nats.Msg, gated bool) (*nats.Msg, error) {
	conn, life := watch.conn, watch.life
	if !lifeCurrent(life) {
		return nil, c.unsentAtLoss(ctx, conn, msg.Subject)
	}
	if gated {
		if err := c.markerUnreadWithin(ctx, conn); err != nil {
			return nil, err
		}
	}
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, c.refusedAtSend(msg.Subject, err)
	}
	replied := false
	defer func() { endReplies(replies, replied && lifeCurrent(life)) }()
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	err = c.publishConfirmedOn(ctx, requestCtx, watch, &nats.Msg{Subject: msg.Subject, Reply: inbox, Header: msg.Header, Data: msg.Data})
	if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
		if errors.Is(err, ErrRequestLostWithConnection) {
			if reply := readyReply(replies); reply != nil {
				return reply, nil
			}
		}
		return nil, err
	}
	if c != nil {
		if begins := c.replyWaitBegins.Load(); begins != nil {
			(*begins)()
		}
	}
	reply, waitErr := replies.NextMsgWithContext(requestCtx)
	if waitErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, cmp.Or(err, ctxErr)
		}
		lost, named := watch.lossOf(ctx, requestCtx, waitErr)
		if !named {
			return nil, waitErr
		}
		if reply = readyReply(replies); reply == nil {
			return nil, fmt.Errorf("bus: request to %q: %w", msg.Subject, lost)
		}
	}
	replied = true
	return reply, nil
}

func readyReply(replies *nats.Subscription) *nats.Msg {
	if reply, err := replies.NextMsg(0); err == nil {
		return reply
	}
	return nil
}

func (c *Client) RequestCore(ctx context.Context, subject, reply string, header nats.Header) (*nats.Msg, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, storedMessageWait)
		defer cancel()
	}
	for {
		watch, err := c.watchForSend(ctx)
		if err != nil {
			return nil, err
		}
		answer, err := c.requestCoreOn(ctx, watch, subject, reply, header)
		if !sentNothingWhileDown(ctx, err) {
			return answer, err
		}
	}
}

func (c *Client) requestCoreOn(ctx context.Context, watch connWatch, subject, reply string, header nats.Header) (*nats.Msg, error) {
	conn, life := watch.conn, watch.life
	if !lifeCurrent(life) {
		return nil, c.unsentAtLoss(ctx, conn, subject)
	}
	replies := make(chan *nats.Msg, nats.RequestChanLen)
	subscription, err := conn.ChanSubscribe(reply, replies)
	if err != nil {
		return nil, c.refusedAtSend(subject, err)
	}
	replied := false
	defer func() { endReplies(subscription, replied && lifeCurrent(life)) }()
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	err = c.publishConfirmedOn(ctx, requestCtx, watch, &nats.Msg{Subject: subject, Reply: reply, Header: header})
	if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
		if errors.Is(err, ErrRequestLostWithConnection) {
			select {
			case answer := <-replies:
				if len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
					return nil, nats.ErrNoResponders
				}
				return answer, nil
			default:
			}
		}
		return nil, err
	}
	if begins := c.replyWaitBegins.Load(); begins != nil {
		(*begins)()
	}
	var answer *nats.Msg
	select {
	case answer = <-replies:
	case <-requestCtx.Done():
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, cmp.Or(err, ctxErr)
		}
		if !lostWithConnection(requestCtx) {
			return nil, requestCtx.Err()
		}
		select {
		case answer = <-replies:
		default:
			return nil, fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(nil, false))
		}
	}
	replied = true
	if len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
		return nil, nats.ErrNoResponders
	}
	return answer, nil
}
