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

	"github.com/sjawhar/envoy/internal/contracts"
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
// connection the read went out on is lost before the answer comes (requestConfirmed), a close of a
// running client's connection among them; nats.ErrConnectionClosed on a client that was stopped
// (Close, Drain); and ctx's error when ctx ends first, unless the read's publish could not be
// confirmed, which then answers the error wrapping ErrPublishUnconfirmed. A read made while
// nats.go connects or reconnects the connection waits for it within ctx, and fails as
// ErrReconnecting when ctx ends first or when the read fails while the connection is still not
// connected (requestConfirmed).
func (c *Client) NextStoredMessage(ctx context.Context, subject string, seq uint64) (StoredMessage, error) {
	return c.NextStoredMessageBy(ctx, CallerStoredRead, subject, seq)
}

// NextStoredMessageBy is NextStoredMessage's read made by caller, whose raw request and operation
// count under caller in place of stored_read: the listener's kept lane passes CallerKeptLane
// (docs/architecture.md, "JetStream API families and callers").
func (c *Client) NextStoredMessageBy(ctx context.Context, caller JetStreamCaller, subject string, seq uint64) (StoredMessage, error) {
	return c.storedMessage(ctx, caller, struct {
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
	return c.LastStoredMessageBy(ctx, CallerStoredRead, subject)
}

// LastStoredMessageBy is LastStoredMessage's read made by caller, whose raw request and operation
// count under caller in place of stored_read: the kept lane's lane-head and cursor reads pass
// CallerKeptLane.
func (c *Client) LastStoredMessageBy(ctx context.Context, caller JetStreamCaller, subject string) (StoredMessage, error) {
	return c.storedMessage(ctx, caller, lastStoredMessageRequest{LastFor: subject})
}

// LastStoredSequence returns the newest stored sequence on subject (wildcards allowed), or zero
// when it holds no messages. Filtered stream info distinguishes an empty subject from a failed
// read without sending a message request that JetStream would count as an error. Its two requests
// are raw requests of the caller stored_read, each with an operation of its own: the info's
// (storedSubjectTotal) and the message's (requestStoredMessage).
func (c *Client) LastStoredSequence(ctx context.Context, subject string) (uint64, error) {
	return c.LastStoredSequenceBy(ctx, CallerStoredRead, subject)
}

// LastStoredSequenceBy is LastStoredSequence's read made by caller: both of its requests, and
// their operations, count under caller in place of stored_read. The kept-role sweep's walk of the
// kept copies passes CallerKeptLane.
func (c *Client) LastStoredSequenceBy(ctx context.Context, caller JetStreamCaller, subject string) (uint64, error) {
	total, err := c.storedSubjectTotal(ctx, caller, subject)
	if err != nil || total == 0 {
		return 0, err
	}
	type sequenceOnly struct {
		Sequence uint64 `json:"seq"`
	}
	last, err := requestStoredMessage[sequenceOnly](ctx, c, caller, lastStoredMessageRequest{LastFor: subject, NoHeader: true})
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

// storedSubjectTotal is LastStoredSequence's filtered stream info: how many of the stream's
// subjects subject matches, one operation of caller, stored_read unless the read's caller passed
// its own (LastStoredSequenceBy).
func (c *Client) storedSubjectTotal(ctx context.Context, caller JetStreamCaller, subject string) (total int, err error) {
	defer func() { c.apiBank().operationReturned(caller, OperationAPI, err) }()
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
	reply, err := c.requestConfirmed(ctx, caller, streamInfoSubject, data)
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
	stored, err := requestStoredMessage[sequenceOnly](ctx, c, CallerStoredRead, struct {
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
	return c.KeptRoleForLaneSubjectsBy(ctx, CallerStreamSubjects, role)
}

// KeptRoleForLaneSubjectsBy keeps KeptRoleForLaneSubjects' SDK request at caller none, but counts
// its StreamInfo operation under caller instead of stream_subjects. The listener's kept lane
// passes CallerKeptLane.
func (c *Client) KeptRoleForLaneSubjectsBy(ctx context.Context, caller JetStreamCaller, role string) (map[string]uint64, error) {
	info, err := RequestOnConnection(ctx, c, func(ctx context.Context) (*nats.StreamInfo, error) {
		js, bank := withoutOperations(c.JS())
		info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: KeptRoleForSubjects(role)}, nats.Context(ctx))
		return countedOperation(bank, caller, info, err)
	})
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
// Its errors are LastStoredMessage's, named with the role and wrapped, and a cursor body no read
// can decode is one of them.
func (c *Client) ReadKeptRoleCursor(ctx context.Context, role string) (StoredKeptRoleCursor, error) {
	return c.ReadKeptRoleCursorAt(ctx, role, KeptRoleCursorSubject(role))
}

// ReadKeptRoleCursorAt reads a default or keep-time drain cursor by subject, with the same
// interpretation of absence, stored time and cursor body as ReadKeptRoleCursor.
func (c *Client) ReadKeptRoleCursorAt(ctx context.Context, role, subject string) (StoredKeptRoleCursor, error) {
	return c.ReadKeptRoleCursorAtBy(ctx, CallerStoredRead, role, subject)
}

// ReadKeptRoleCursorAtBy is ReadKeptRoleCursorAt's read made by caller, whose raw request and
// operation count under caller in place of stored_read: the listener's kept lane passes
// CallerKeptLane, and Dispatch's outbox reads through ReadKeptRoleCursor as stored_read.
func (c *Client) ReadKeptRoleCursorAtBy(ctx context.Context, caller JetStreamCaller, role, subject string) (StoredKeptRoleCursor, error) {
	stored, err := c.LastStoredMessageBy(ctx, caller, subject)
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

// storedMessage reads the full message for NextStoredMessage, LastStoredMessage,
// and FirstStoredMessageSince, as a read of caller (requestStoredMessage).
func (c *Client) storedMessage(ctx context.Context, caller JetStreamCaller, request any) (StoredMessage, error) {
	type fullMessage struct {
		Subject  string    `json:"subject"`
		Sequence uint64    `json:"seq"`
		Header   []byte    `json:"hdrs"`
		Data     []byte    `json:"data"`
		Time     time.Time `json:"time"`
	}
	message, err := requestStoredMessage[fullMessage](ctx, c, caller, request)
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
// Its request is a raw request of caller, and what it returns one operation of that caller: every
// stored-message read is one (storedMessage, StoredMessageExists, LastStoredSequence). caller is
// stored_read but for a read whose caller passed its own (NextStoredMessageBy,
// LastStoredMessageBy, LastStoredSequenceBy, ReadKeptRoleCursorAtBy).
func requestStoredMessage[T any](ctx context.Context, c *Client, caller JetStreamCaller, request any) (message *T, err error) {
	defer func() { c.apiBank().operationReturned(caller, OperationAPI, err) }()
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	reply, err := c.requestConfirmed(ctx, caller, storedMessageAPI, body)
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
// A request whose connection is lost before its reply comes - nats.go reporting the connection
// dropped, or the connection replaced, closed, or reconnected in place (connWatch) - returns
// ErrRequestLostWithConnection at that loss rather than waiting out ctx: the server holds the old
// connection's subscriptions, the reply's route among them, until it reads that connection's
// close, so the reply can go into a socket nobody reads, and nats.go wakes no sync subscription
// when its connection drops, so the reply may never come. That covers the request whose publish
// and flush passed before the connection dropped, which nothing else fails, and a flush the drop
// failed is the same loss, sent (publishConfirmedOn). nats.go's close does wake the sync
// subscription itself, and NextMsgWithContext returns nats.ErrConnectionClosed before nats.go
// reports the close: on a running client that answer is the same loss (connWatch.lossOf,
// closedUnder). On a client that was stopped (Close, Drain) the request answers
// nats.ErrConnectionClosed instead, which its caller reads as lasting (lostOrClosed), as a request
// made on a stopped client does (closedIfStopped). A responder message already queued in the inbox
// when the loss ends the wait is returned rather than the loss (readyReply). A request whose
// connection drops or closes between its wait for the connection and its send sends nothing: while
// the connection is down it waits for it again and sends once it is back, as a request made while
// the connection is down does (sentNothingWhileDown); once the connection is closed it answers the
// loss, unsent (RequestUnsent), on a running client, and nats.ErrConnectionClosed on a stopped one
// (unsentAtLoss, refusedAtSend, publishConfirmedOn).
//
// Every request SessionConsumers sends goes through it or through its gated form (request with
// gated set, consumerRequest), and so does each stored-message read (storedMessage): both send
// through request, so it is the one place their errors are named when NATS is reconnecting. A
// request made while nats.go connects or reconnects the connection waits for it within ctx
// (ensureConnWithContext) and sends once it is back, and a ctx that ends first is
// `bus: NATS is reconnecting: context deadline exceeded`, with nothing sent. So is a request made
// while nats.go holds its connection lock through a reconnect's handshake: the wait reads the
// connection's state within ctx (readWithin), and ends at ctx's end. On the session consumers'
// client none of that waits: a request made while the connection is down, before its first send or
// again after a send nats.go refused, answers the loss at once, unsent, and the wait for the
// connection is its caller's to make with what it holds let go (withLossAtOnce, connForRequest,
// Reconnected). Any error the request returns once it is made, while the connection reports that
// state, or while a read of that state within ctx has not answered, is `bus: NATS is reconnecting`
// (namedOn), with nats.go's error kept in the chain; a request lost with its connection answers
// that loss as it is, unnamed (namedOn). A ctx with no deadline waits the client's confirmedWait:
// WithRequestWait's, or storedMessageWait.
//
// Each request is a JetStream API request of caller, the fixed caller of the method that sends it,
// a raw request the client's bank counts at its send and reply (requestConfirmedOn).
func (c *Client) requestConfirmed(ctx context.Context, caller JetStreamCaller, subject string, data []byte) (*nats.Msg, error) {
	return c.requestConfirmedMsg(ctx, caller, &nats.Msg{Subject: subject, Data: data})
}

// requestConfirmedMsg is requestConfirmed of msg, whose header it sends: the conditional write of
// a selection record carries its expected last sequence there (consumernames.KVStore). msg's
// reply subject is set to the request's own inbox.
func (c *Client) requestConfirmedMsg(ctx context.Context, caller JetStreamCaller, msg *nats.Msg) (*nats.Msg, error) {
	return c.request(ctx, caller, msg, false)
}

// request is requestConfirmedMsg, and when gated is set the request of a consumer call
// (consumerRequest): on a client with a marker gate (GateOnMarker) that one is refused with
// ErrMarkerUnread, unsent, unless the gate is open for the connection it would go out on, as that
// connection is right before the publish.
func (c *Client) request(ctx context.Context, caller JetStreamCaller, msg *nats.Msg, gated bool) (*nats.Msg, error) {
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
		reply, err := c.requestConfirmedOn(ctx, watch, caller, msg, gated)
		if !sentNothingWhileDown(ctx, err) {
			return reply, namedOn(ctx, watch.conn, err)
		}
	}
}

// watchForSend waits within ctx for c's connection to take a request (connForRequest, which on a
// client that answers the loss at once waits for nothing), watches it, and runs
// beforeRequestSend. A wait on a stopped client answers nats.ErrConnectionClosed too
// (closedIfStopped).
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
// subscription's reply waits are none this package can end at the loss. It counts nothing in any
// client's bank, having no client (requestConfirmedOn), so a caller that counts its request, such
// as kvrecords, counts it at its own boundary.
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
		reply, err := unowned.requestConfirmedOn(ctx, watch, callerNone, msg, false)
		if sentNothingWhileDown(ctx, err) {
			continue
		}
		return reply, namedOn(ctx, conn, err)
	}
}

// watchUnowned is the watch of a request on conn, a connection no client owns
// (RequestConfirmedOnConn): conn's life (lifeOf), taken before its reconnect count is read, as
// watchConnection takes them, with no client and no client's connection events. Both reads wait
// for nats.go's connection lock, so its caller makes them within ctx (readWithin).
func watchUnowned(conn *nats.Conn) connWatch {
	watch := connWatch{conn: conn, life: lifeOf(conn).current()}
	watch.reconnects = conn.Stats().Reconnects
	return watch
}

// requestConfirmedOn is request's request of msg on the connection watch follows, once that
// connection can take it, with its publish's flush and its wait for the reply ended by that
// connection's loss (connWatch.bound, publishConfirmedOn), and when gated is set it is refused
// with ErrMarkerUnread, unsent, unless the marker gate (GateOnMarker) admits that connection, read
// within ctx (markerUnreadWithin). Its error is left for request to name. A nil c is a connection
// no client owns (RequestConfirmedOnConn), whose watch has no client either. A send nats.go
// refuses while the connection is down is retried there within ctx (sentNothingWhileDown). Its
// reply subscription ends with the wait (endReplies). The request unsubscribes on the caller's
// goroutine only for a reply it took while the connection was still in the life the watch took
// before the subscribe (connWatch.life). Once nats.go reports the connection lost, a reconnect's
// handshake can hold nats.go's connection lock, which the unsubscribe waits for. So a reply taken
// then, also one that was waiting in the inbox, ends the inbox off the caller's goroutine. A
// responder message already queued in the inbox when the loss ends the wait is the server's
// answer, and the request answers it rather than the loss (readyReply).
//
// It is the raw boundary of the request in the client's bank, under caller: the attempt counts as
// the request is published (rawSend), past every check publishConfirmed makes first and past the
// marker gate, so a request the gate refuses unsent is no attempt, and so does a refusal nats.go's
// own send proves, before the client names it (Client.refused); the answer counts as it is taken,
// a queued reply the loss did not keep from being answered among them, unless it is the
// no-responders status, which is no answer, as it is none of the SDK's. A request on a subject
// outside $JS.API. (apiRequest), a selection record's write to its key that the bucket's stream
// acknowledges, is no API request and counts nothing here; its caller counts its operation as a
// publish. publishConfirmed's other sends, a core publish's, a forward's and a core request's, are
// no API requests and count nothing. A nil c counts nothing.
func (c *Client) requestConfirmedOn(ctx context.Context, watch connWatch, caller JetStreamCaller, msg *nats.Msg, gated bool) (*nats.Msg, error) {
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
	var send *rawSend
	if apiRequest(msg.Subject) {
		send = newRawSend(c.apiBank(), caller, conn)
	}
	publish := conn.PublishMsg
	if send != nil {
		publish = send.publishMsg
	}
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	err = c.publishConfirmedOn(ctx, requestCtx, watch, &nats.Msg{Subject: msg.Subject, Reply: inbox, Header: msg.Header, Data: msg.Data}, publish)
	if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
		// A reply already queued answers a request the connection's loss cut off in its flush.
		// replied stays false: the connection was lost, so the inbox ends off the caller's
		// goroutine (endReplies).
		if errors.Is(err, ErrRequestLostWithConnection) {
			if reply := readyReply(replies); reply != nil {
				send.answered(reply)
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
	send.answered(reply)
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

// requestCoreOn is RequestCore's request on the connection watch follows, once that connection can
// take it, as requestConfirmedOn is requestConfirmed's.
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
	err = c.publishConfirmedOn(ctx, requestCtx, watch, &nats.Msg{Subject: subject, Reply: reply, Header: header}, watch.conn.PublishMsg)
	if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
		// A reply already queued answers a request the connection's loss cut off in its flush, as
		// requestConfirmedOn's does.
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
// (`>` alone when the first tokens differ), until no two overlap. Two that both name the copies'
// kind on GitHub's lane (contracts.NamesGithubCI) are replaced by the least filter that contains
// both, which names it too. Where the common prefix would take a CI delivery's copy and neither of
// the two does, they are replaced by the filters of every other kind of the lane that contain both
// instead (mergeTokens). `X` and `X.>` do not overlap (one matches X alone, the other only what
// lies under X), so both stay. The result is sorted and holds each subject once, so the same set
// always reduces to the same list.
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
				var fed []int
				if a.fed != nil || b.fed != nil {
					fed = slices.Concat(a.fed, b.fed)
				}
				subjects = slices.Delete(subjects, j, j+1)
				subjects = slices.Delete(subjects, i, i+1)
				for k, tokens := range mergeTokens(a, b) {
					part := fed
					if k > 0 {
						part = slices.Clone(fed)
					}
					subjects = append(subjects, filterSubject{subject: strings.Join(tokens, "."), tokens: tokens, fed: part})
				}
				return subjects, true, weighed
			}
		}
	}
	return subjects, false, weighed
}

// ciKindTokens cover every subject under the CI kind on GitHub's lane.
var ciKindTokens = strings.Split(contracts.GithubTopicPrefix+"*.*."+contracts.GithubCIKind+".>", ".")

// mergeTokens is what a and b, two filters that overlap with neither containing the other, merge
// into: their longest common prefix followed by `>`, one filter. Two filters that both name the
// CI kind (contracts.NamesGithubCI) merge into their generalization (generalTokens), which keeps
// the kind and the tokens after it they share. Where the common prefix would take a subject under
// the CI kind (ciKindTokens), neither a nor b takes one, and their generalization is a filter of
// GitHub's lane, it is that generalization's filters of every kind of the lane but ci
// (contracts.GithubTopicWithoutCI): a session that names the CI kind nowhere gets none of its
// subjects from a merge, as it gets none from a topic of its own (cmd/listener sessionFilter). A
// pair whose generalization is no filter of GitHub's lane, such as one with a wildcard where the
// lane's name goes, merges into the common prefix and `>`.
func mergeTokens(a, b filterSubject) [][]string {
	if contracts.NamesGithubCI(a.subject) && contracts.NamesGithubCI(b.subject) {
		return [][]string{generalTokens(a.tokens, b.tokens)}
	}
	merged := append(commonTokenPrefix(a.tokens, b.tokens), ">")
	if !tokensOverlap(merged, ciKindTokens) || tokensOverlap(a.tokens, ciKindTokens) || tokensOverlap(b.tokens, ciKindTokens) {
		return [][]string{merged}
	}
	general := strings.Join(generalTokens(a.tokens, b.tokens), ".")
	if !strings.HasPrefix(general, contracts.GithubTopicPrefix) {
		return [][]string{merged}
	}
	parts := contracts.GithubTopicWithoutCI(general)
	split := make([][]string, 0, len(parts))
	for _, part := range parts {
		tokens := strings.Split(part, ".")
		if tokensOverlap(tokens, ciKindTokens) {
			return [][]string{merged}
		}
		split = append(split, tokens)
	}
	return split
}

// generalTokens is the least filter that contains both a and b, two filters that overlap: at each
// place the token they share, or `*` where they differ, up to the first `>` of either, which ends
// it. Two filters that overlap differ in a place only where one has `*` there, and are as long
// as each other unless one ends in `>`.
func generalTokens(a, b []string) []string {
	general := make([]string, 0, max(len(a), len(b)))
	for index := 0; index < len(a) && index < len(b); index++ {
		switch {
		case a[index] == ">" || b[index] == ">":
			return append(general, ">")
		case a[index] == b[index]:
			general = append(general, a[index])
		default:
			general = append(general, "*")
		}
	}
	if len(a) != len(b) {
		general = append(general, ">")
	}
	return general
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
