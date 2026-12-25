package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

type lastStoredMessageRequest struct {
	LastFor  string `json:"last_by_subj"`
	NoHeader bool   `json:"no_hdr,omitempty"`
}

func (c *Client) LastStoredMessage(ctx context.Context, subject string) (StoredMessage, error) {
	return c.storedMessage(ctx, lastStoredMessageRequest{LastFor: subject})
}

func (c *Client) LastStoredSequence(ctx context.Context, subject string) (uint64, error) {
	total, err := c.storedSubjectCount(ctx, subject)
	if err != nil || total == 0 {
		return 0, err
	}
	type sequenceOnly struct {
		Sequence uint64 `json:"seq"`
	}
	last, err := requestStoredMessage[sequenceOnly](ctx, c, lastStoredMessageRequest{LastFor: subject, NoHeader: true})
	if errors.Is(err, nats.ErrMsgNotFound) {
		// Retention can remove the last matching message after the info read.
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

// ExactStoredMessage reads the one message the notification stream holds on subject, a literal
// subject with no wildcard, in at most two requests: a filtered STREAM.INFO, which answers absence
// alone, and, only when the subject holds a message, one complete STREAM.MSG.GET of its newest
// message (LastStoredMessage). found is false only after that first read answered, validated, that the
// subject holds nothing. A subject the info names whose message retention removed before the read
// is absence too. Every other answer is the read's error, never absence: a failed or unvalidated
// info read, a refused subject and a GET that failed or named another subject. It is the read of the
// listener's withdrawal index (cmd/listener/role_withdrawal_index.go), whose subject names one
// role's one original frame, so it never composes LastStoredSequence, whose sequence-only GET a
// complete read would follow with a third request.
func (c *Client) ExactStoredMessage(ctx context.Context, subject string) (StoredMessage, bool, error) {
	if err := checkSubject(subject); err != nil {
		return StoredMessage{}, false, err
	}
	if strings.ContainsAny(subject, "*>") {
		return StoredMessage{}, false, fmt.Errorf("bus: an exact stored-message read takes a literal subject, not %q", subject)
	}
	total, err := c.storedSubjectCount(ctx, subject)
	if err != nil || total == 0 {
		return StoredMessage{}, false, err
	}
	if total != 1 {
		return StoredMessage{}, false, fmt.Errorf("bus: exact subject %s matched %d subjects", subject, total)
	}
	stored, err := c.LastStoredMessage(ctx, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return StoredMessage{}, false, nil
	}
	if err != nil {
		return StoredMessage{}, false, err
	}
	if stored.Subject != subject || stored.Sequence == 0 {
		return StoredMessage{}, false, fmt.Errorf("bus: the stored-message answer for %s names sequence %d of %q", subject, stored.Sequence, stored.Subject)
	}
	return stored, true, nil
}

// storedSubjectCount is how many subjects the stream holds messages on that subject matches, read
// with one filtered STREAM.INFO. It distinguishes an empty subject from a failed read without
// sending a message request that JetStream would count as an error, and it validates the answer:
// one that does not decode, carries an API error or names no nonnegative total is an error.
func (c *Client) storedSubjectCount(ctx context.Context, subject string) (int, error) {
	// The server reports the total number of matching subjects even past the last page.
	// Skip the subject list, which can otherwise hold up to 100,000 entries in one reply.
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
	return *info.Total, nil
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

type KeptRoleCursor struct {
	Kept               uint64 `json:"kept"`
	Claiming           uint64 `json:"claiming"`
	DeadLetter         string `json:"dead_letter,omitempty"`
	ForwardUnconfirmed uint64 `json:"forward_unconfirmed,omitempty"`
	EndID              string `json:"end_id,omitempty"`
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
