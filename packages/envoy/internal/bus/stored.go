package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
)

const storedMessageAPI = "$JS.API.STREAM.MSG.GET." + Stream

const storedMessageWait = 10 * time.Second

// StoredMessage is one message the notification stream holds: its stream sequence, the concrete
// subject it was published on, when the stream stored it, its body, and the Nats-Msg-Id it was
// published under (empty for one published under none). Keep holds the requested keep time
// and the send's dedupe key (KeepOf). Readers use the default window when Keep is zero.
type StoredMessage struct {
	Sequence uint64
	Subject  string
	Time     time.Time
	Data     []byte
	MsgID    string
	Keep     Keep
}

// NextStoredMessage reads the first message the notification stream holds at or after sequence seq
// on a subject that subject matches (wildcards allowed), with STREAM.MSG.GET and next_by_subj. A
// sequence below the stream's first one reads from the first message it still holds.
//
// Its errors are the stream's own API errors as *nats.APIError, so errors.Is matches
// nats.ErrMsgNotFound (nothing at or after seq on subject) and nats.ErrStreamNotFound (no such
// stream); nats.ErrNoResponders when no JetStream answers; ErrPublishDenied, wrapping the server's
// permissions violation, when the connection's user may not make the read, reported as soon as the
// server refuses it rather than once the wait runs out; ErrRequestLostWithConnection when the
// connection the read went out on is lost before the answer comes (requestConfirmed), a close of a
// running client's connection among them; nats.ErrConnectionClosed on a client that was stopped
// (Close, Drain); and ctx's error when ctx ends first, unless the read's publish could not be
// confirmed, which then answers the error wrapping ErrPublishUnconfirmed. A read made while
// nats.go connects or reconnects the connection waits for it within ctx, and fails as
// ErrReconnecting when ctx ends first or when the read fails while the connection is still not
// connected (requestConfirmed).
func (c *Client) NextStoredMessage(ctx context.Context, subject string, seq uint64) (StoredMessage, error) {
	return c.storedMessage(ctx, struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{Seq: seq, NextFor: subject})
}

type lastStoredMessageRequest struct {
	LastFor  string `json:"last_by_subj"`
	NoHeader bool   `json:"no_hdr,omitempty"`
}

// LastStoredMessage reads the newest message the notification stream holds on a subject that
// subject matches (wildcards allowed), with STREAM.MSG.GET and last_by_subj. The listener's kept
// lanes are read this way: a role's kept subject and its drain cursor each hold the one message
// that counts, and that is the newest. It is the same request NextStoredMessage makes, over the
// same stored-message API subject (storedMessageAPI), so it needs no grant beyond the one the
// listener already holds for that read.
//
// Its errors are NextStoredMessage's: the stream's own API errors as *nats.APIError, so errors.Is
// matches nats.ErrMsgNotFound (the stream holds nothing on subject) and nats.ErrStreamNotFound (no
// such stream); nats.ErrNoResponders when no JetStream answers; ErrPublishDenied when the
// connection's user may not make the read; ErrRequestLostWithConnection when its connection is
// lost before the answer comes, a close of a running client's connection among them;
// nats.ErrConnectionClosed on a client that was stopped (Close, Drain); ctx's error when ctx ends
// first, unless the read's publish could not be confirmed, which then answers the error wrapping
// ErrPublishUnconfirmed; and ErrReconnecting while NATS is reconnecting (requestConfirmed).
func (c *Client) LastStoredMessage(ctx context.Context, subject string) (StoredMessage, error) {
	return c.storedMessage(ctx, lastStoredMessageRequest{LastFor: subject})
}

// LastStoredSequence returns the newest stored sequence on subject (wildcards allowed), or zero
// when it holds no messages. Filtered stream info distinguishes an empty subject from a failed
// read without sending a message request that JetStream would count as an error.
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
		eventline.APIErrorCode("Client.LastStoredSequence", "STREAM.INFO", int(info.Error.ErrorCode))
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
		return 0, nil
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
	eventline.APIError("Client.KeptRoleForLaneSubjects", "STREAM.INFO", err)
	if err != nil {
		return nil, fmt.Errorf("bus: list role %s's keep-time lanes: %w", role, err)
	}
	return info.State.Subjects, nil
}

// KeptRoleClaimWindow is how long one walk's claim of a kept copy holds that role's kept lane
// against every other writer of the lane (KeptRoleCursor.Claiming, KeptRoleCursor.ClaimOutstanding):
// the walks of the other listeners of the deployment, and the handover Dispatch's outbox makes
// behind a keep of its own. A claim younger than it may still belong to a walk that is
// forwarding that copy right now, which nothing else must forward a second time, and a claim
// older than it belongs to a walk whose context has ended, so the copy it claimed is free for
// the next walk to forward.
//
// It lives here, in the one package both writers of a kept lane import, because two durations
// meant to be equal are how two writers of a lane drift apart. The listener bounds one walk of a
// lane by it too (cmd/listener/role_keep.go): a walk must not outlive its own claim, or a second
// walk would take a copy over while this one is still forwarding it, and a claim must not
// outlive the walk that wrote it, or a lane would stay held longer than the work behind the
// claim.
//
// The age is one process's clock against the time the stream stored the cursor, which is the
// server's: this window assumes the two are within a minute of each other, which a deployment
// whose hosts run NTP holds to by orders of magnitude. A listener an hour out of step drops every
// copy as past its own keep window anyway, and a clock that runs ahead costs one live claim taken
// over early - the duplicate the design already accepts - so no reader spends a round trip on the
// stream's own time.
const KeptRoleClaimWindow = 60 * time.Second

// KeptRoleCursor is the body of a role's drain cursor (KeptRoleCursorSubject): the two numbers
// that say how far that role's kept lane has been drained, and what the claim one of them names
// is for. Kept is the stream sequence on the role's kept subject the lane is finished with -
// every copy up to it was forwarded, dropped as expired or passed over - and a walk starts at the
// copy after it. Claiming is a copy one walk has claimed and not yet confirmed delivered, 0 when
// none is outstanding: a walk writes it before it forwards that copy and clears it with the same
// write that moves Kept past the copy, so a walk that ends between the two leaves Kept short of
// the copy and the next walk reads that copy again. A claim is also the lane's lock while it is
// outstanding (ClaimOutstanding). ForwardUnconfirmed names, beside a Claiming of 0, the copy after
// Kept as one whose forward a walk began and no walk confirmed, and EndID the one write that
// finished the copy at Kept with no claim before it (below).
//
// The listener's drain is its only writer, which writes it with Client.PublishCursorAt as this
// small body rather than an envelope (cmd/listener/role_keep.go). It lives here because
// Dispatch's outbox reads it as well, to tell whether the copy it has just kept is the one that
// lane's drain would hand over next (internal/dispatch/outbox): a body each package spelled out
// for itself would decode a drifted tag as zero, which reads as a lane drained to its start and
// leads every handover astray. A writer of this body writes every field at once, since a reader
// of any takes the whole body as one answer.
type KeptRoleCursor struct {
	Kept               uint64 `json:"kept"`
	Claiming           uint64 `json:"claiming"`
	DeadLetter         string `json:"dead_letter,omitempty"`
	ForwardUnconfirmed uint64 `json:"forward_unconfirmed,omitempty"`
	EndID              string `json:"end_id,omitempty"`
}

// ClaimOutstanding reports whether the copy this cursor claims is still one walk's to forward: a
// claim is outstanding while it names a copy and is younger than KeptRoleClaimWindow. written is
// the time the stream stored the cursor, which is how old the claim it carries is.
//
// now is the reader's clock rather than a time already read, and it is called only while a claim
// is named at all, so a lane nothing claims costs no read of the clock: a caller that judges
// many copies against one cursor reads its clock once per copy it judges and once more for the
// claim it found.
func (c KeptRoleCursor) ClaimOutstanding(written time.Time, now func() time.Time) bool {
	return c.Claiming != 0 && now().Sub(written) < KeptRoleClaimWindow
}

// StoredKeptRoleCursor is a role's drain cursor as the stream holds it (Client.ReadKeptRoleCursor).
type StoredKeptRoleCursor struct {
	Cursor   KeptRoleCursor
	Sequence uint64
	Written  time.Time
}

// ReadKeptRoleCursor reads role's default drain cursor: the one read of it both writers of that
// role's default kept lane make - the listener's own pass over the lane (cmd/listener/role_keep.go) and the
// handover behind Dispatch's outbox's own keep (internal/dispatch/outbox) - so that the two
// decode one body one way. A lane no walk has written a cursor for is no error but the zero
// StoredKeptRoleCursor its fields describe: every copy on such a lane is past its cursor, so a
// reader must take the zero cursor as a lane to be read from its first copy rather than as a
// lane with nothing to read.
//
// Its errors are LastStoredMessage's, named with the role and wrapped, and a cursor body no read
// can decode is one of them.
func (c *Client) ReadKeptRoleCursor(ctx context.Context, role string) (StoredKeptRoleCursor, error) {
	return c.ReadKeptRoleCursorAt(ctx, role, KeptRoleCursorSubject(role))
}

// ReadKeptRoleCursorAt reads a default or keep-time drain cursor by subject, with the same
// interpretation of absence, stored time and cursor body as ReadKeptRoleCursor.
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
		eventline.APIErrorCode("requestStoredMessage", "STREAM.MSG.GET", int(response.Error.ErrorCode))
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
			return reply, namedOn(ctx, watch.conn, err)
		}
	}
}

func (c *Client) watchForSend(ctx context.Context) (connWatch, error) {
	if err := c.connForRequest(ctx); err != nil {
		return connWatch{}, closedIfStopped(err)
	}
	watch, read := c.watchConnectionWithin(ctx)
	if !read {
		return connWatch{}, reconnectWaitEnded(ctx)
	}
	if c.beforeRequestSend != nil {
		c.beforeRequestSend()
	}
	return watch, nil
}

// RequestConfirmedOnConn is RequestConfirmedMsgOnConn of data sent to subject, with no header: the
// operator's records copy (internal/bus/kvrecords) and the page reads of the key list of a
// KeyValue no client owns (KeyValue.StoredKeys).
func RequestConfirmedOnConn(ctx context.Context, conn *nats.Conn, subject string, data []byte) (*nats.Msg, error) {
	return RequestConfirmedMsgOnConn(ctx, conn, &nats.Msg{Subject: subject, Data: data})
}

// RequestConfirmedMsgOnConn is requestConfirmedMsg's request on conn, a connection no bus client
// owns: RequestConfirmedOnConn's, and the selection store's on such a connection (ConnRequester),
// whose conditional write carries its expected last sequence in msg's header. It sends msg, its
// header and data, as a request from a reply inbox of conn's own (conn.NewInbox), which takes the
// connection's inbox prefix, the one its grant subscribes (natsgrant.OperatorInbox for the
// operator's), and returns its one reply; msg's own reply subject is not used.
// Its publish is confirmed (publishConfirmed), so a request the server refuses under the
// connection's publish permissions returns ErrPublishDenied at once; one publishConfirmed cannot
// confirm for another reason still waits for its reply. A no-responders status reply is
// nats.ErrNoResponders.
//
// Its wait for the reply ends at the loss the connection's own life reads, with no client to
// compare: nats.go's report of the connection reconnecting (not a failed reconnect handshake's),
// disconnected or closed (lifeOf), which
// the drop before a reconnect in place and a ForceReconnect make too, and nats.go's close answer of
// the wait read once its life has ended, or while it is not connected or has reconnected since the
// watch began (closedUnder, which reads its status and its reconnect count). It answers
// ErrRequestLostWithConnection then, a close of the connection among them, and a flush of its
// publish that the drop failed is the same loss, sent (publishConfirmedOn). The loss names no
// client (lostOrClosed), so Reconnected reports false for it, and its caller answers it as it is.
// A reply already in the inbox when the loss is seen wins over it (readyReply).
//
// A request made while nats.go connects or reconnects conn waits for it within ctx
// (awaitConnected) and sends once it is back, and one whose connection drops between that wait and
// its send sends nothing and waits again (sentNothingWhileDown); a ctx that ends first answers
// `bus: NATS is reconnecting: context deadline exceeded`. A request on a closed connection answers
// the loss, unsent. Its errors are named as requestConfirmed's are (namedOn), and a ctx with no
// deadline waits storedMessageWait.
//
// Each request subscribes its own inbox, flushes its publish and unsubscribes the inbox, where
// nats.Conn.RequestWithContext shares one subscription among a connection's requests: that
// subscription's reply waits are none this package can end at the loss.
func RequestConfirmedMsgOnConn(ctx context.Context, conn *nats.Conn, msg *nats.Msg) (*nats.Msg, error) {
	var unowned *Client
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, unowned.confirmedWait())
		defer cancel()
	}
	for {
		if err := awaitConnected(ctx, conn); err != nil {
			return nil, err
		}
		watch, read := readWithin(ctx, func() connWatch { return watchUnowned(conn) })
		if !read {
			return nil, reconnectWaitEnded(ctx)
		}
		reply, err := unowned.requestConfirmedOn(ctx, watch, msg, false)
		if sentNothingWhileDown(ctx, err) {
			continue
		}
		return reply, namedOn(ctx, conn, err)
	}
}

func watchUnowned(conn *nats.Conn) connWatch {
	watch := connWatch{conn: conn, life: lifeOf(conn).current()}
	watch.reconnects = conn.Stats().Reconnects
	return watch
}

func (c *Client) requestConfirmedOn(ctx context.Context, watch connWatch, msg *nats.Msg, gated bool) (*nats.Msg, error) {
	conn, life := watch.conn, watch.life
	if !lifeCurrent(life) {
		return nil, c.unsentAtLoss(ctx, conn, msg.Subject)
	}
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, c.refusedAtSend(msg.Subject, err)
	}
	replied := false
	defer func() { endReplies(replies, replied && lifeCurrent(life)) }()
	if gated {
		if err := c.markerUnreadWithin(ctx, conn); err != nil {
			return nil, err
		}
	}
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

// RequestCore sends a core NATS request on subject carrying header and no body, and returns its
// one reply, which it takes on the reply subject reply names. It is the request the listener's
// connection probe makes (cmd/listener): one on a session's relay subject (DeliverSubject)
// carrying the Envoy-Probe header, on a reply subject that names that session
// (SessionReplySubject), whose answer says whether a plugin of that session still subscribes the
// subject. A session's own grant (natsgrant.Session) publishes SessionReplies in place of every
// _INBOX. subject, so among the sessions on such grants only that session may answer it; a
// holder of the shared session user or of a host user reads every relay subject and may publish
// to every _INBOX. subject, so it still can. Its publish is confirmed as
// requestConfirmed's is (publishConfirmed), so a request the server refuses under the
// connection's publish permissions returns ErrPublishDenied at once; one whose result wraps
// ErrPublishUnconfirmed still waits for its reply, and returns that reason if ctx ends first. A
// no-responders status reply is nats.ErrNoResponders, as requestConfirmed maps it, and a
// ctx with no deadline waits storedMessageWait.
//
// The reply is taken over a channel subscription of this request's own, not conn.SubscribeSync
// as requestConfirmed takes it: that call sizes its channel at nats.Options.SubChanLen, 65,536
// slots by default, so each request would allocate and zero half a megabyte to hold the one reply
// it waits for, and the send route probes once per send to a session with an entry. The channel
// holds nats.RequestChanLen replies, as nats.go's own request does: a request has one reply, and
// the slack is for a subject that draws a second (two processes of one session subscribed to its
// relay subject), which a one-slot channel would drop as a slow consumer and record on the whole
// connection, failing another goroutine's publish as unconfirmed.
//
// A request whose connection is lost before its reply comes - nats.go reporting the connection
// dropped, or the connection replaced, closed, or reconnected in place (connWatch) - returns
// ErrRequestLostWithConnection at that loss, as requestConfirmed's does, rather than waiting out
// ctx: nats.go leaves a channel subscription's channel open when its connection closes, and wakes
// no subscription when its connection drops, so the reply would never come. A flush the drop
// failed is that loss too, sent (publishConfirmedOn). A responder message already queued on the
// reply channel when the connection is lost is still returned rather than failing with
// ErrRequestLostWithConnection. On a client that was stopped (Close, Drain) that loss, and a
// request made on it, answer nats.ErrConnectionClosed (lostOrClosed, closedIfStopped). A request
// whose connection drops or closes between its wait for the connection and its send answers as
// requestConfirmed's does: it waits for the connection again while that is down, and answers the
// loss, unsent, once it is closed. On a client that answers a request made while its connection is
// down with the loss at once (withLossAtOnce), it waits for nothing, as requestConfirmed's does
// (connForRequest).
//
// Its reply subscription ends as requestConfirmedOn's does (endReplies): on the caller's goroutine
// only for a reply taken while the connection was still in the life the watch took before the
// subscribe, and off it otherwise.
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
