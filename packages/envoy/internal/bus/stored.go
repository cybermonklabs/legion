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

// storedMessageAPI is the JetStream API subject of a stored-message read of the notification
// stream. It is the one grant the read needs beyond STREAM.INFO: a read that cannot create, change
// or delete anything (packages/envoy/infra/core/permissions.go, ListenerPermissions).
const storedMessageAPI = "$JS.API.STREAM.MSG.GET." + Stream

// storedMessageWait bounds a requestConfirmed whose ctx has no deadline, on a client that set no
// WithRequestWait (confirmedWait). It also bounds a RequestCore whose ctx has none.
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
// connection the read went out on is lost before the answer comes (requestConfirmed), though a
// close, and so the replacement that follows one, can answer nats.ErrConnectionClosed instead;
// and ctx's error when ctx ends first, unless the read's publish could not be confirmed, which
// then answers the error wrapping ErrPublishUnconfirmed. A read made while nats.go connects or
// reconnects the connection waits for it within ctx, and fails as ErrReconnecting when ctx ends
// first or when the read fails while the connection is still not connected (requestConfirmed).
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
// lost before the answer comes, though a close, and so the replacement that follows one, can
// answer nats.ErrConnectionClosed instead; ctx's error when ctx ends first, unless the read's
// publish could not be confirmed, which then answers the error wrapping ErrPublishUnconfirmed; and
// ErrReconnecting while NATS is reconnecting (requestConfirmed).
func (c *Client) LastStoredMessage(ctx context.Context, subject string) (StoredMessage, error) {
	return c.storedMessage(ctx, lastStoredMessageRequest{LastFor: subject})
}

// LastStoredSequence returns the newest stored sequence on subject (wildcards allowed), or zero
// when it holds no messages. Filtered stream info distinguishes an empty subject from a failed
// read without sending a message request that JetStream would count as an error.
func (c *Client) LastStoredSequence(ctx context.Context, subject string) (uint64, error) {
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
	if *info.Total == 0 {
		return 0, nil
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

// KeptRoleForLaneSubjects lists the keep-time copy subjects the stream holds for role in both
// public and private forms. Each form under one project has at most 180 valid keep-time
// subjects; nats.go pages the filtered stream info for private forms under all projects.
// Each STREAM.INFO waits under a watch of the connection it went out on (RequestOnConnection), as
// TakeoverRecords' does: nats.go fails no request whose connection drops, so a read whose answer
// was lost with its connection fails at the reconnect with ErrRequestLostWithConnection rather
// than holding its caller to ctx's end. The listener bounds this read by roleKeepDrainWindow,
// one KeptRoleClaimWindow.
func (c *Client) KeptRoleForLaneSubjects(ctx context.Context, role string) (map[string]uint64, error) {
	if err := c.ensureConnWithContext(ctx); err != nil {
		return nil, err
	}
	subjects := make(map[string]uint64)
	_, err := c.eachHeldSubject(ctx, InEitherForm(KeptRoleForSubjects(role)), func(subject string, held uint64) {
		subjects[subject] = held
	})
	if err != nil {
		return nil, fmt.Errorf("bus: list role %s's keep-time lanes: %w", role, err)
	}
	return subjects, nil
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
	Kept     uint64 `json:"kept"`
	Claiming uint64 `json:"claiming"`
	// DeadLetter names the terminal claim's reason: "delivery_mode", "expired" or "key_conflict".
	// The optional "_unconfirmed" suffix means an earlier forward may have reached a holder.
	// An older listener treats an unknown reason as expiry. See keptRoleDrop.claimReason and
	// keptCopyClaimOf in cmd/listener/role_keep.go.
	//
	// An empty value is a forward's claim where Claiming names a copy, and no claim at all where
	// it is 0, and it is left out of the body then, so those bodies are written exactly as before
	// the field existed. Dispatch's outbox decodes this same struct, so it compiles the field, but
	// it reads only Kept and Claiming; an earlier listener's struct has no such field, and
	// encoding/json drops it when that listener decodes the body.
	DeadLetter string `json:"dead_letter,omitempty"`
	// ForwardUnconfirmed is the copy after Kept, by its stream sequence, whose forward a walk
	// began and no walk confirmed, once the claim that showed it was given up: a walk whose
	// forward failed releases its claim with Claiming 0 so the next walk reads the copy at once,
	// and writes this where the stream may hold a forward of the copy - the walk took over a
	// forward's claim, or its own forward may have stored the copy - so the next walk still
	// judges the copy as one under a forward's claim, and the dead letter or the expiry notice
	// the copy turns out to be owed says that it may have reached the session that held the role
	// then (cmd/listener/role_keep.go: roleKeepLaneCursor.release, keptCopyClaimOf). Every write
	// that moves Kept past the copy, or claims it, leaves it out. It is no claim: ClaimOutstanding
	// reads Claiming alone, so the lane is not held by it.
	//
	// 0 names no copy, and it is left out of the body then, so every other body is written
	// exactly as before the field existed. Dispatch's outbox reads only Kept and Claiming; an
	// earlier listener's struct has no such field and drops it, and a walk of that listener judges
	// the copy as one no walk claimed.
	ForwardUnconfirmed uint64 `json:"forward_unconfirmed,omitempty"`
	// EndID is the id of the one write that finished a copy no walk claimed
	// (cmd/listener/role_keep.go: roleKeepLaneCursor.end), so the walk that wrote it can tell its
	// own write from another walk's when the stream's answer to it was lost: two walks that end one
	// copy from one cursor write the same Kept and Claiming, and only one of the two writes lands
	// (Client.PublishCursorAt). Every other write leaves it out.
	//
	// An empty value is left out of the body, so every other body is written exactly as before
	// the field existed. Dispatch's outbox reads only Kept and Claiming; an earlier listener's
	// struct has no such field, and encoding/json drops it when that listener decodes the body.
	EndID string `json:"end_id,omitempty"`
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
	// Cursor is the cursor's body, its zero value for a lane that has never been drained.
	Cursor KeptRoleCursor
	// Sequence is the stream sequence of the cursor message itself, which the next
	// compare-and-swap write of the cursor must name (Client.PublishCursorAt); 0 for a lane
	// whose cursor has never been written.
	Sequence uint64
	// Written is the time the stream stored the cursor, which is how old the claim it carries is
	// (KeptRoleCursor.ClaimOutstanding); the zero time when there is no cursor.
	Written time.Time
}

// ReadKeptRoleCursor reads role's default drain cursor: the one read of it both writers of that
// role's default kept lane make - the listener's own pass over the lane (cmd/listener/role_keep.go) and the
// handover behind Dispatch's outbox's own keep (internal/dispatch/outbox) - so that the two
// decode one body one way. A lane no walk has written a cursor for is no error but the zero
// StoredKeptRoleCursor its fields describe: every copy on such a lane is past its cursor, so a
// reader must take the zero cursor as a lane to be read from its first copy rather than as a
// lane with nothing to read.
//
// The cursor is read in both forms (LastInEitherForm): KeptRoleCursorSubject and its private form
// under any project, which a walk of a private project's lane writes, and the newer of the two,
// by stream sequence, is the cursor. It reads
// no project for role: the role's own form is the bucket's to say, which this package does not
// read.
//
// Its errors are LastStoredMessage's, named with the role and wrapped, and a cursor body no read
// can decode is one of them.
func (c *Client) ReadKeptRoleCursor(ctx context.Context, role string) (StoredKeptRoleCursor, error) {
	return c.ReadKeptRoleCursorInEitherForm(ctx, role, KeptRoleCursorSubject(role))
}

// ReadKeptRoleCursorInEitherForm reads the newest cursor on subject, a default or keep-time
// cursor's public subject, or its private form under any project (LastInEitherForm), and decodes
// the same body as ReadKeptRoleCursorAt.
func (c *Client) ReadKeptRoleCursorInEitherForm(ctx context.Context, role, subject string) (StoredKeptRoleCursor, error) {
	stored, err := LastInEitherForm(ctx, c, subject)
	return decodeKeptRoleCursor(role, stored, err)
}

// ReadKeptRoleCursorAt reads a default or keep-time drain cursor by its concrete subject, with
// the same interpretation of absence, stored time and cursor body as ReadKeptRoleCursor.
func (c *Client) ReadKeptRoleCursorAt(ctx context.Context, role, subject string) (StoredKeptRoleCursor, error) {
	stored, err := c.LastStoredMessage(ctx, subject)
	return decodeKeptRoleCursor(role, stored, err)
}

// decodeKeptRoleCursor interprets a cursor read in either form or at a concrete subject.
func decodeKeptRoleCursor(role string, stored StoredMessage, err error) (StoredKeptRoleCursor, error) {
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

// eachHeldSubject makes one STREAM.INFO of the notification stream for each of filters, in order,
// with that filter as its SubjectsFilter, and hands each every subject the answer names with how
// many messages the stream holds on it: the state carries a subject only while a message is stored
// on it, and nats.go pages each answer itself. Each STREAM.INFO waits under a watch of the
// connection it went out on (RequestOnConnection), so one whose answer was lost with its
// connection fails at the reconnect with ErrRequestLostWithConnection rather than at ctx's end. It
// answers the stream's per-subject limit (MaxMsgsPerSubject) as the last answer names it, and the
// first read's error as it is, for its caller to name.
func (c *Client) eachHeldSubject(ctx context.Context, filters []string, each func(subject string, held uint64)) (int64, error) {
	var maxPerSubject int64
	for _, filter := range filters {
		info, err := RequestOnConnection(ctx, c, func(ctx context.Context) (*nats.StreamInfo, error) {
			return c.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: filter}, nats.Context(ctx))
		})
		if err != nil {
			return 0, err
		}
		for subject, held := range info.State.Subjects {
			each(subject, held)
		}
		maxPerSubject = info.Config.MaxMsgsPerSubject
	}
	return maxPerSubject, nil
}

// storedMessage reads the full message for NextStoredMessage, LastStoredMessage,
// and FirstStoredMessageSince.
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
	// A header that does not decode leaves the message id empty, as a message published under
	// none has it. The id of a takeover's copy names the key of the frame it was taken from, and
	// the only reader is cmd/listener's walk, which names the message by that key in an exception
	// about the copy (takenFrameOriginal); no reader judges a copy's owner, wake or dead letter by it.
	if len(message.Header) > 0 {
		if header, err := nats.DecodeHeadersMsg(message.Header); err == nil {
			stored.MsgID = header.Get(nats.MsgIdHdr)
			stored.Keep = KeepOf(header)
		}
	}
	return stored, nil
}

// requestStoredMessage decodes the fields the caller needs from a stored-message reply.
// It returns the stream's API error as-is and rejects a reply with neither a message nor an error.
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

// requestConfirmed sends data to subject as a request and returns its one reply. The publish is
// confirmed as a forward's publish is (publishConfirmed), so a request the server refuses under the
// connection's publish permissions returns ErrPublishDenied at once; a plain request would wait
// out its whole deadline, since core NATS answers a denied publish to no one but the async error
// callback. One publishConfirmed cannot confirm for another reason still waits for its reply, and
// returns that reason if ctx ends first. A no-responders status reply is nats.ErrNoResponders.
//
// A request whose connection is lost before its reply comes - the connection replaced, closed,
// or reconnected in place (connWatch.lostRequest) - returns ErrRequestLostWithConnection at that
// event rather than waiting out ctx: the server holds the old connection's subscriptions, the
// reply's route among them, until it reads that connection's close, so the reply can go into a
// socket nobody reads, and nats.go wakes no sync subscription when its connection drops, so the
// reply may never come. That covers the request whose publish and flush passed before the
// connection dropped, which nothing else fails. A close, and so the replacement that follows one,
// is the exception: nats.go's close wakes the sync subscription itself, and NextMsgWithContext
// returns nats.ErrConnectionClosed before nats.go runs the close callback the watch hears, so
// this returns that error when the watch has not seen the close yet.
// On a reconnect in place, a queued responder message is returned even when the loss ends the
// wait (readyReply).
//
// Every request SessionConsumers sends goes through it or through its gated form (requestGated),
// and so does each stored-message read (storedMessage): both send through request, so it is the
// one place their errors are named when NATS is reconnecting. A request made while nats.go
// connects or reconnects the connection waits for it within ctx (ensureConnWithContext) and sends
// once it is back, and a ctx that ends first is
// `bus: NATS is reconnecting: context deadline exceeded`, with nothing sent. So is a request made
// while nats.go holds its connection lock through a reconnect's handshake: the wait reads the
// connection's state within ctx (readWithin), and ends at ctx's end. A request whose connection
// drops between that wait and its send sends nothing while the connection is down: nats.go refuses
// the send, and this waits for the connection again within ctx and sends once it is back
// (sentNothingWhileDown). Any error the request returns once it is made, while the connection
// reports that state, or while a read of that state within ctx has not answered, is
// `bus: NATS is reconnecting` (namedOn), with nats.go's error kept in the chain; a request lost
// with its connection still wraps ErrRequestLostWithConnection there. A ctx with no deadline waits
// the client's confirmedWait: WithRequestWait's, or storedMessageWait.
func (c *Client) requestConfirmed(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return c.requestConfirmedMsg(ctx, &nats.Msg{Subject: subject, Data: data})
}

// requestConfirmedMsg is requestConfirmed of msg, whose header it sends: the conditional write of
// a selection record carries its expected last sequence there (consumernames.KVStore). msg's
// reply subject is set to the request's own inbox.
func (c *Client) requestConfirmedMsg(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return c.request(ctx, msg, false)
}

// requestGated is requestConfirmedMsg of a consumer call (SessionConsumers): on a client with a
// marker gate (GateOnMarker) it is refused with ErrMarkerUnread, unsent, unless the gate is open
// for the connection it would go out on, as that connection is right before the publish.
func (c *Client) requestGated(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return c.request(ctx, msg, true)
}

// request is requestConfirmedMsg, and requestGated when gated is set.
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

// watchForSend waits within ctx for c's connection to take a request, watches it, and runs
// beforeRequestSend.
func (c *Client) watchForSend(ctx context.Context) (connWatch, error) {
	if err := c.ensureConnWithContext(ctx); err != nil {
		return connWatch{}, err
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

// requestConfirmedOn is request's request of msg on the connection watch follows, once that
// connection can take it, with its wait for the reply ended by that connection's loss
// (connWatch.bound), and when gated is set it is refused with ErrMarkerUnread, unsent, unless the
// marker gate (GateOnMarker) admits that connection. Its error is left for request to name.
// A send nats.go refuses while the connection is down is retried there within ctx
// (sentNothingWhileDown). On a reconnect in place, a queued responder message is returned
// when the loss ends the wait (readyReply).
// Its reply subscription ends with the wait (endReplies). The request unsubscribes on the caller's
// goroutine only for a reply it took while the connection was still in the life it subscribed in
// (connLife). Once nats.go reports the connection lost, a reconnect's handshake can hold nats.go's
// connection lock, which the unsubscribe waits for. So a reply taken then, also one that was
// waiting in the inbox, ends the inbox off the caller's goroutine.
func (c *Client) requestConfirmedOn(ctx context.Context, watch connWatch, msg *nats.Msg, gated bool) (*nats.Msg, error) {
	conn := watch.conn
	life := lifeOf(conn).current()
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, err
	}
	replied := false
	defer func() { endReplies(replies, replied && lifeCurrent(life)) }()
	if gated {
		if err := c.markerUnreadOn(conn); err != nil {
			return nil, err
		}
	}
	err = c.publishConfirmed(ctx, conn, &nats.Msg{Subject: msg.Subject, Reply: inbox, Header: msg.Header, Data: msg.Data}, conn.PublishMsg)
	if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
		return nil, err
	}
	waitCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	if begins := c.replyWaitBegins.Load(); begins != nil {
		(*begins)()
	}
	reply, waitErr := replies.NextMsgWithContext(waitCtx)
	if waitErr != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, cmp.Or(err, ctxErr)
		}
		if !lostWithConnection(waitCtx) {
			return nil, waitErr
		}
		reply = readyReply(replies)
		if reply == nil {
			return nil, fmt.Errorf("bus: request to %q: %w", msg.Subject, ErrRequestLostWithConnection)
		}
	}
	replied = true
	return reply, nil
}

// readyReply returns a responder message nats.go can take from the inbox now, or nil when it
// reports no message or an error. A no-responders status is an error, not a responder message.
// NextMsgWithContext checks ctx.Err() before its inbox, so a loss-cancelled wait can miss a
// queued answer. NextMsg(0) reads the queue without nats.go's connection lock or waiting for
// a reconnect's handshake.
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
// connection's publish permissions returns ErrPublishDenied at once; one publishConfirmed cannot
// confirm for another reason still waits for its reply, and returns that reason if ctx ends
// first. A no-responders status reply is nats.ErrNoResponders, as requestConfirmed maps it, and a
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
// A request whose connection is lost before its reply comes - the connection replaced, closed, or
// reconnected in place (connWatch.lostRequest) - returns ErrRequestLostWithConnection at that
// event, as requestConfirmed's does, rather than waiting out ctx: nats.go leaves a channel
// subscription's channel open when its connection closes, and wakes no subscription when its
// connection drops, so the reply would never come. A responder message already queued on the
// reply channel when the connection is lost is still returned rather than failing with
// ErrRequestLostWithConnection. A request whose connection drops between its wait for the
// connection (ensureConnWithContext) and its send sends nothing while the connection is down:
// nats.go refuses the send, and this waits for the connection again within ctx and sends once it
// is back (sentNothingWhileDown).
//
// Its reply subscription ends as requestConfirmedOn's does (endReplies): on the caller's goroutine
// only for a reply taken while the connection was still in the life it subscribed in, and off it
// otherwise.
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

// requestCoreOn is RequestCore's request on the connection watch follows, once that connection can
// take it, as requestConfirmedOn is requestConfirmed's.
func (c *Client) requestCoreOn(ctx context.Context, watch connWatch, subject, reply string, header nats.Header) (*nats.Msg, error) {
	conn := watch.conn
	life := lifeOf(conn).current()
	replies := make(chan *nats.Msg, nats.RequestChanLen)
	subscription, err := conn.ChanSubscribe(reply, replies)
	if err != nil {
		return nil, err
	}
	replied := false
	defer func() { endReplies(subscription, replied && lifeCurrent(life)) }()
	err = c.publishConfirmed(ctx, conn, &nats.Msg{Subject: subject, Reply: reply, Header: header}, conn.PublishMsg)
	if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
		return nil, err
	}
	waitCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	if begins := c.replyWaitBegins.Load(); begins != nil {
		(*begins)()
	}
	var answer *nats.Msg
	select {
	case answer = <-replies:
	case <-waitCtx.Done():
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, cmp.Or(err, ctxErr)
		}
		if !lostWithConnection(waitCtx) {
			return nil, waitCtx.Err()
		}
		select {
		case answer = <-replies:
		default:
			return nil, fmt.Errorf("bus: request to %q: %w", subject, ErrRequestLostWithConnection)
		}
	}
	replied = true
	if len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
		return nil, nats.ErrNoResponders
	}
	return answer, nil
}

// CheckFilterSubject refuses a subject a stored-message read cannot filter on: one NATS does not
// accept in a subject (checkSubject), or one with a `>` anywhere but as its last token.
func CheckFilterSubject(subject string) error {
	if err := checkSubject(subject); err != nil {
		return err
	}
	tokens := strings.Split(subject, ".")
	for _, token := range tokens[:len(tokens)-1] {
		if token == ">" {
			return fmt.Errorf("%w: %q has a `>` before its last token", ErrInvalidSubject, subject)
		}
	}
	return nil
}

// CanFilterOn reports whether a session's consumer filters on topic, a topic its interest row
// holds: a notification topic (NotificationTopicPrefix) a stored-message read can filter on
// (CheckFilterSubject) that is no role lane or exception lane of one. It asks nothing of the
// stream's subjects. nats-server (v2.15.1) takes a consumer filter subject no stream subject
// captures, on create and on update alike, since its consumer check (checkConsumerCfg) asks only
// that each filter be a valid subject that overlaps no other, and such a filter matches what the
// stream stores on it once a subject captures it. A topic out of the filter when that happens
// would lose every message stored on it before the filter took it in, because the consumer moves
// past a message its filter does not match as soon as it looks for its next one, at a pull request
// or a message on a subject it does filter on, and a filter update keeps that position. A role
// lane reaches its holder as a forward on the holder's agent subject, which the filter carries, and
// the stream never stores a role lane itself. Each topic it takes is filtered on in every form a
// reader takes it in (SessionConsumerFilters).
func CanFilterOn(topic string) bool {
	return strings.HasPrefix(topic, NotificationTopicPrefix) && CheckFilterSubject(topic) == nil &&
		!subjectsCapture(roleLaneSubjects, topic)
}

// SubjectContains reports whether every subject that subject matches is also matched by pattern,
// under NATS wildcard rules: `*` matches one token and `>`, as the last token, one or more. Either
// may hold wildcards; a wildcard in subject is contained only by a wildcard in pattern at least as
// wide (`a.>` contains `a.*.b` and `a.>`, `a.*` contains `a.*` but not `a.>`).
func SubjectContains(pattern, subject string) bool {
	return tokensContain(strings.Split(pattern, "."), strings.Split(subject, "."))
}

// tokensContain is SubjectContains on two subjects already split into their tokens, for a caller
// that weighs each subject against many others and splits it once.
func tokensContain(patternTokens, subjectTokens []string) bool {
	for index, patternToken := range patternTokens {
		if patternToken == ">" {
			return index < len(subjectTokens)
		}
		if index >= len(subjectTokens) {
			return false
		}
		subjectToken := subjectTokens[index]
		if subjectToken == ">" {
			return false
		}
		if patternToken != "*" && patternToken != subjectToken {
			return false
		}
	}
	return len(patternTokens) == len(subjectTokens)
}

// ReduceFilterSubjects returns subjects as a set of consumer filters no two of which overlap, which
// JetStream requires of one consumer's filters, matching every subject any of them matched: a
// subject another contains (SubjectContains) is dropped, and two that overlap without either
// containing the other are replaced by their longest common prefix of whole tokens followed by `>`
// (`>` alone when the first tokens differ), until no two overlap. `X` and `X.>` do not overlap (one
// matches X alone, the other only what lies under X), so both stay. The result is sorted and holds
// each subject once, so the same set always reduces to the same list.
//
// A registration reduces its topics twice (sessionConsumerTarget), inside the request's own time
// budget, and a session can register hundreds of them. So each subject is split into its tokens
// once, and every pair is weighed on those tokens; a drop does not restart the scan of the pairs
// (reduceFilterPairs). SessionConsumerReduction makes the same reduction, through the same body
// (reduceFilters), and says which subjects fed each filter.
func ReduceFilterSubjects(subjects []string) []string {
	// An empty list reduces to itself, given back nil or empty as it came.
	if len(subjects) == 0 {
		return slices.Clone(subjects)
	}
	reduced := reduceFilters(subjects, nil)
	filters := make([]string, len(reduced))
	for index, filter := range reduced {
		filters[index] = filter.subject
	}
	return filters
}

// reduceFilters is the reduction ReduceFilterSubjects makes of subjects, which are not empty, with
// the provenance of each filter when fedBy is given: fedBy[i] is what subjects[i] stands for, and
// a filter's fed holds the fedBy of each subject it stands for, its own where it is that subject
// as it came, and every one each merge that made it took in, through each merge before it. A
// subject another contains is dropped with its provenance, since nothing of it went into the
// filter that contains it, and two equal subjects are kept once with the provenance of both
// (compactFilters). With a nil fedBy every fed stays nil, and the reduction allocates nothing for
// it.
func reduceFilters(subjects []string, fedBy []int) []filterSubject {
	reduced := make([]filterSubject, 0, len(subjects))
	for index, subject := range subjects {
		filter := filterSubject{subject: subject, tokens: strings.Split(subject, ".")}
		if fedBy != nil {
			filter.fed = []int{fedBy[index]}
		}
		reduced = append(reduced, filter)
	}
	for merged := true; merged; {
		slices.SortFunc(reduced, func(a, b filterSubject) int { return strings.Compare(a.subject, b.subject) })
		reduced = compactFilters(reduced)
		reduced, merged, _ = reduceFilterPairs(reduced)
	}
	return reduced
}

// filterSubject is one subject ReduceFilterSubjects weighs, with its tokens and, where its caller
// asks for it, its provenance (reduceFilters).
type filterSubject struct {
	subject string
	tokens  []string
	fed     []int
}

// compactFilters keeps each subject of subjects, which are sorted, once, with the provenance of
// every copy of it on the one kept. It changes subjects in place.
func compactFilters(subjects []filterSubject) []filterSubject {
	kept := 0
	for _, subject := range subjects {
		if kept > 0 && subjects[kept-1].subject == subject.subject {
			if subject.fed != nil {
				subjects[kept-1].fed = slices.Concat(subjects[kept-1].fed, subject.fed)
			}
			continue
		}
		subjects[kept] = subject
		kept++
	}
	clear(subjects[kept:])
	return subjects[:kept]
}

// reduceFilterPairs weighs the pairs of subjects, which are sorted and each held once, in order:
// it drops each subject another contains, and at the first pair that overlaps without either
// containing the other it merges that pair, with the provenance of both, and reports true, or
// reports false when it reaches the last pair with no merge. It changes subjects in place.
//
// It reports beside them how many pairs it weighed, which reduceFilters drops and
// TestReducingTheLargestRegistrationInProductionWeighsEachPairOnce reads. That number is the
// pass's work counted the same way on every machine: a clock reads the machine the test ran on as
// much as the reduction, and a count of allocations misses a scan that weighs pairs again on tokens
// already split, which allocates nothing.
//
// A pair that does not overlap is weighed by that test alone, which settles most pairs: a subject
// that contains another overlaps it, so such a pair is neither a drop nor a merge.
//
// A drop does not restart the scan. Every pair before the one that dropped a subject was weighed
// and holds no overlap, and a drop changes no other subject and keeps the rest in their order, so
// a scan from the first pair would weigh those pairs again to the same end. The scan goes on at
// the dropped subject's place instead: with the same first subject when the second went, and with
// the subject that follows when the first went. A merge does restart it, from a sorted list: the
// merged subject is new, so every subject must be weighed against it, and it takes its own place
// in the order.
func reduceFilterPairs(subjects []filterSubject) ([]filterSubject, bool, int) {
	weighed := 0
	for i := 0; i < len(subjects); i++ {
		for j := i + 1; j < len(subjects); {
			a, b := subjects[i], subjects[j]
			weighed++
			switch {
			case !tokensOverlap(a.tokens, b.tokens):
				j++
			case tokensContain(a.tokens, b.tokens):
				subjects = slices.Delete(subjects, j, j+1)
			case tokensContain(b.tokens, a.tokens):
				subjects = slices.Delete(subjects, i, i+1)
				j = i + 1
			default:
				tokens := append(commonTokenPrefix(a.tokens, b.tokens), ">")
				merged := filterSubject{subject: strings.Join(tokens, "."), tokens: tokens}
				if a.fed != nil || b.fed != nil {
					merged.fed = slices.Concat(a.fed, b.fed)
				}
				subjects = slices.Delete(subjects, j, j+1)
				subjects = slices.Delete(subjects, i, i+1)
				return append(subjects, merged), true, weighed
			}
		}
	}
	return subjects, false, weighed
}

// commonTokenPrefix is the tokens a and b begin with alike, up to the first that differs or is `>`,
// none when their first tokens differ. It is a's own leading tokens with no room past them, so an
// append to it copies them rather than writing over a.
func commonTokenPrefix(a, b []string) []string {
	index := 0
	for index < len(a) && index < len(b) && a[index] == b[index] && a[index] != ">" {
		index++
	}
	return a[:index:index]
}
