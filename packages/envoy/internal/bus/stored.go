package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
)

const storedMessageAPI = "$JS.API.STREAM.MSG.GET." + Stream

const storedMessageWait = 10 * time.Second

type readTry struct {
	again time.Duration
	turn  chan struct{}
}

var (
	leaderReadTry = readTry{again: time.Second}
	searchReadTry = readTry{again: 5 * time.Second}
)

// ErrStreamWentBack is a read whose answer shows a stream without a message that the reader knows of:
// the stream lost its newest messages, or a server answered that no longer leads it.
var ErrStreamWentBack = errors.New("bus: the stream went back behind a message the reader knows of, or a former leader answered")

type streamReachKey struct{}

// WithStreamReach carries a sequence that the stream is known to have reached. A server whose stream
// ends before it leads the stream no more, or has lost its newest messages, so what it does not hold
// proves nothing: under ctx its list of subjects, its end of a subject and its "no message found"
// answer ErrStreamWentBack. The farthest sequence that ctx carries counts.
func WithStreamReach(ctx context.Context, sequence uint64) context.Context {
	return context.WithValue(ctx, streamReachKey{}, max(sequence, streamReach(ctx)))
}

func streamReach(ctx context.Context) uint64 {
	reach, _ := ctx.Value(streamReachKey{}).(uint64)
	return reach
}

type StoredMessage struct {
	Sequence      uint64
	Subject       string
	Time          time.Time
	Data          []byte
	MsgID         string
	Keep          Keep
	TTL           string
	HeaderBlock   []byte
	serverWritten bool
}

// StoredReadOwnerKind distinguishes owners that a shared stored-read filter cannot identify.
type StoredReadOwnerKind uint8

const (
	KeptRoleReadOwner StoredReadOwnerKind = iota + 1
	RoleWakeReadOwner
	SessionWakeReadOwner
	AgentReadOwner
)

type storedReadOwner struct {
	kind StoredReadOwnerKind
	id   string
}

type storedReadOwnerKey struct{}

// WithStoredReadOwner carries caller-known identity through stored-read retries without changing
// the query. Only writer "listener" uses it to choose a metric family; other writers keep theirs.
func WithStoredReadOwner(ctx context.Context, kind StoredReadOwnerKind, id string) context.Context {
	return context.WithValue(ctx, storedReadOwnerKey{}, storedReadOwner{kind: kind, id: id})
}

// NextStoredMessage reads the first message on subject at or after stream sequence seq. It answers
// nats.ErrMsgNotFound only at the subject's end: where the stream's leader returns no message,
// because it finds none or its store cannot read it, the read asks the leader for the subject's end
// and, where the leader lists a message at or after seq, reads once more, answering
// ErrUnreadableSubject where that read returns none either and the end, read again, still lists
// one. An end it cannot read answers that error. Each request the read sends is asked again while
// ctx lasts, and the first answer to any of them taken, so a server that has lost its leader holds
// the read for one try. The search's own try is five seconds long, so a ctx that ends sooner gets
// no second one.
//
// The server holds the stream's publishes back while it searches, the longer the further the
// message lies from seq. A read of the kept lanes whose message can lie far goes through
// NextKeptMessage, and a read of the kept messages of every role through NextKeptOfAnyRole.
func (c *Client) NextStoredMessage(ctx context.Context, subject string, seq uint64) (StoredMessage, error) {
	return c.nextStoredMessage(ctx, subject, seq, searchReadTry)
}

func (c *Client) nextStoredMessage(ctx context.Context, subject string, seq uint64, try readTry) (StoredMessage, error) {
	return c.storedPastMiss(ctx, storedRead{subject: subject, read: "next", from: seq}, func() (StoredMessage, error) {
		return c.searchStored(ctx, subject, seq, try)
	}, func(end storedEnd) bool { return end.seq != 0 && end.seq >= seq })
}

func (c *Client) searchStored(ctx context.Context, subject string, seq uint64, try readTry) (StoredMessage, error) {
	return c.storedMessage(ctx, struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{Seq: seq, NextFor: subject}, try)
}

type lastStoredMessageRequest struct {
	LastFor  string `json:"last_by_subj"`
	NoHeader bool   `json:"no_hdr,omitempty"`
}

// LastStoredMessage reads the newest message on subject, by NextStoredMessage's rule: it answers
// nats.ErrMsgNotFound only where the stream's leader lists no message on subject.
func (c *Client) LastStoredMessage(ctx context.Context, subject string) (StoredMessage, error) {
	return c.storedPastMiss(ctx, storedRead{subject: subject, read: "end"}, func() (StoredMessage, error) {
		return c.lastStoredMessageOnce(ctx, subject)
	}, func(end storedEnd) bool { return end.seq != 0 })
}

func (c *Client) lastStoredMessageOnce(ctx context.Context, subject string) (StoredMessage, error) {
	return c.storedMessage(ctx, lastStoredMessageRequest{LastFor: subject}, leaderReadTry)
}

// LastStoredSequence is the stream sequence of the newest message on subject, or 0 where the
// stream's leader lists no message. A listed message that stays unreadable answers ErrUnreadableSubject.
func (c *Client) LastStoredSequence(ctx context.Context, subject string) (uint64, error) {
	end, err := c.storedEnd(ctx, storedRead{subject: subject, read: "end"})
	return end.seq, err
}

type storedEnd struct {
	seq    uint64
	time   time.Time
	leader StreamLeader
}

type storedRead struct {
	subject string
	read    string
	from    uint64
	since   time.Time
}

func (c *Client) storedPastMiss(ctx context.Context, asked storedRead, read func() (StoredMessage, error), listed func(storedEnd) bool) (StoredMessage, error) {
	stored, err := read()
	for reread := false; LeaderReturnedNoMessage(err); reread = true {
		end, endErr := c.storedEnd(ctx, asked)
		switch {
		case endErr != nil:
			return StoredMessage{}, endErr
		case !listed(end):
			return StoredMessage{}, nats.ErrMsgNotFound
		case reread:
			return StoredMessage{}, c.unreadableSubject(ctx, asked, end.seq)
		}
		stored, err = read()
	}
	if err == nil {
		err = cmp.Or(RefuseOutside(asked.subject, stored.Subject), refuseBefore(asked.from, stored.Sequence))
	}
	if err != nil {
		return StoredMessage{}, err
	}
	return stored, nil
}

func (c *Client) storedEnd(ctx context.Context, asked storedRead) (storedEnd, error) {
	end, err := c.storedEndOnce(ctx, asked.subject)
	if !LeaderReturnedNoMessage(err) {
		return end, err
	}
	end, err = c.storedEndOnce(ctx, asked.subject)
	if LeaderReturnedNoMessage(err) {
		return storedEnd{}, c.unreadableSubject(ctx, asked, 0)
	}
	return end, err
}

func (c *Client) storedEndOnce(ctx context.Context, subject string) (storedEnd, error) {
	info, err := c.filteredStreamInfo(ctx, subject, math.MaxInt32)
	if err != nil {
		return storedEnd{}, err
	}
	if *info.Total == 0 {
		return storedEnd{leader: info.leader()}, nil
	}
	type newestMessage struct {
		Subject  string    `json:"subject"`
		Sequence uint64    `json:"seq"`
		Time     time.Time `json:"time"`
	}
	last, err := requestStoredMessage[newestMessage](ctx, c, lastStoredMessageRequest{LastFor: subject, NoHeader: true}, leaderReadTry)
	if err != nil {
		return storedEnd{}, err
	}
	if err := RefuseOutside(subject, last.Subject); err != nil {
		return storedEnd{}, fmt.Errorf("bus: the stored-message answer from %s: %w", Stream, err)
	}
	if last.Sequence == 0 {
		return storedEnd{}, fmt.Errorf("bus: the stored-message answer from %s holds no valid sequence", Stream)
	}
	if last.Time.IsZero() {
		return storedEnd{}, fmt.Errorf("bus: the stored-message answer from %s holds no valid timestamp", Stream)
	}
	return storedEnd{seq: last.Sequence, time: last.Time, leader: info.leader()}, nil
}

// StreamEnd is the sequence of the stream's newest message and the time at which the server stored it.
type StreamEnd struct {
	Sequence uint64
	Stored   time.Time
}

// StoredSubjects is each subject under filter that the stream holds a message on, and the stream's
// end, from one STREAM.INFO. The server reads that end before it lists the subjects,
// so a subject the answer leaves out held no message at or below it. More subjects than one answer
// lists, or an answer that is not the stream leader's, is an error, never a shorter list. A client
// can publish on a literal * or >, so a listed subject can be a wildcard to a read: a caller that
// reads by the names leaves out each one that ConcreteSubject refuses.
func (c *Client) StoredSubjects(ctx context.Context, filter string) ([]string, StreamEnd, error) {
	info, err := c.filteredStreamInfo(ctx, filter, 0)
	if err != nil {
		return nil, StreamEnd{}, err
	}
	if len(info.State.Subjects) != *info.Total {
		return nil, StreamEnd{}, fmt.Errorf("bus: %s lists %d of the %d subjects it holds under %s", Stream, len(info.State.Subjects), *info.Total, filter)
	}
	return slices.Collect(maps.Keys(info.State.Subjects)), StreamEnd{Sequence: info.State.LastSeq, Stored: info.State.LastTime}, nil
}

type leaderStreamInfo struct {
	Type    string                 `json:"type"`
	Config  *leaderStreamConfig    `json:"config"`
	Total   *int                   `json:"total"`
	State   *streamState           `json:"state"`
	Cluster *jetstream.ClusterInfo `json:"cluster"`
	Error   *nats.APIError         `json:"error"`
}

type leaderStreamConfig struct {
	Name     string            `json:"name"`
	Replicas int               `json:"num_replicas"`
	Metadata map[string]string `json:"metadata"`
}

type streamState struct {
	FirstSeq   uint64            `json:"first_seq"`
	LastSeq    uint64            `json:"last_seq"`
	LastTime   time.Time         `json:"last_ts"`
	NumDeleted uint64            `json:"num_deleted"`
	Deleted    []uint64          `json:"deleted"`
	Subjects   map[string]uint64 `json:"subjects"`
}

func (c *Client) filteredStreamInfo(ctx context.Context, filter string, offset int) (leaderStreamInfo, error) {
	info, err := c.leaderStreamInfo(ctx, "filtered info", struct {
		Filter string `json:"subjects_filter"`
		Offset int    `json:"offset"`
	}{Filter: filter, Offset: offset})
	if err != nil {
		return leaderStreamInfo{}, err
	}
	if info.Total == nil || *info.Total < 0 {
		return leaderStreamInfo{}, fmt.Errorf("bus: filtered info of %s has no valid subject count", Stream)
	}
	if reach := streamReach(ctx); info.State.LastSeq < reach {
		return leaderStreamInfo{}, fmt.Errorf("%w: %s ends at %d, before %d", ErrStreamWentBack, Stream, info.State.LastSeq, reach)
	}
	return info, nil
}

func (c *Client) leaderStreamInfo(ctx context.Context, what string, request any) (leaderStreamInfo, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return leaderStreamInfo{}, err
	}
	reply, err := c.requestRead(ctx, streamInfoSubject, data, leaderReadTry)
	if err != nil {
		return leaderStreamInfo{}, err
	}
	var info leaderStreamInfo
	if err := json.Unmarshal(reply.Data, &info); err != nil {
		return leaderStreamInfo{}, fmt.Errorf("bus: read %s of %s: %w", what, Stream, err)
	}
	if info.Error != nil {
		eventline.APIErrorCode("Client.leaderStreamInfo", "STREAM.INFO", int(info.Error.ErrorCode))
		return leaderStreamInfo{}, fmt.Errorf("bus: read %s of %s: %w", what, Stream, info.Error)
	}
	if info.Type != "io.nats.jetstream.api.v1.stream_info_response" || info.Config == nil {
		return leaderStreamInfo{}, fmt.Errorf("bus: read %s of %s: %w: it has another type or no config", what, Stream, ErrOtherAnswer)
	}
	if err := RefuseCrossed(Stream, info.Config.Name); err != nil {
		return leaderStreamInfo{}, fmt.Errorf("bus: read %s of %s: %w", what, Stream, err)
	}
	if err := answeredByLeader(info.Cluster, info.Config.Replicas); err != nil {
		return leaderStreamInfo{}, fmt.Errorf("bus: read %s of %s: %w", what, Stream, err)
	}
	if info.State == nil {
		return leaderStreamInfo{}, fmt.Errorf("bus: %s of %s holds no state", what, Stream)
	}
	return info, nil
}

const unreadableSubjectLine = "envoy nats the stream's leader lists a message on the subject but cannot read it"

func (c *Client) unreadableSubject(ctx context.Context, asked storedRead, newest uint64) error {
	unreadable := &UnreadableSubjectError{Stream: Stream, Subject: asked.subject}
	unreadable.unreported = func() { c.reportUnreadable(ctx, asked, newest) }
	if ctx.Value(unreportedKey{}) == nil {
		unreadable.Report()
	}
	return unreadable
}

func (c *Client) reportUnreadable(ctx context.Context, asked storedRead, newest uint64) {
	owner, _ := ctx.Value(storedReadOwnerKey{}).(storedReadOwner)
	listenerWriter := listenerUnreadableWriter(asked.subject)
	kind, identityKey := "", ""
	if owner.id != "" {
		switch owner.kind {
		case KeptRoleReadOwner:
			kind, identityKey, listenerWriter = "kept role lane", "role", listenerRoleUnreadableWriter
		case RoleWakeReadOwner:
			kind, identityKey, listenerWriter = "legion wake", "role", listenerRoleUnreadableWriter
		case SessionWakeReadOwner:
			kind, identityKey, listenerWriter = "legion wake", "session_id", listenerSessionUnreadableWriter
		case AgentReadOwner:
			kind, identityKey, listenerWriter = "agent", "session_id", listenerSessionUnreadableWriter
		}
	}
	writer := c.unreadable.count(listenerWriter)
	attrs := []slog.Attr{
		slog.String("name", c.name),
		slog.String("stream", Stream),
		slog.String("subject", asked.subject),
	}
	if kind != "" {
		attrs = append(attrs, slog.String("kind", kind), slog.String(identityKey, owner.id))
	} else {
		attrs = append(attrs, storedSubjectOwner(asked.subject)...)
	}
	attrs = append(attrs, slog.String("read", asked.read))
	switch asked.read {
	case "next":
		attrs = append(attrs, slog.Uint64("from_sequence", asked.from))
	case "sequence":
		attrs = append(attrs, slog.Uint64("sequence", asked.from))
	}
	if newest != 0 {
		attrs = append(attrs, slog.Uint64("newest_sequence", newest))
	}
	if !asked.since.IsZero() {
		attrs = append(attrs, slog.Time("since", asked.since.UTC()))
	}
	if writer != "" {
		attrs = append(attrs, slog.String("writer", writer))
	}
	c.log().LogAttrs(context.Background(), slog.LevelError, unreadableSubjectLine, attrs...)
}

func listenerUnreadableWriter(subject string) string {
	if strings.HasPrefix(subject, KeptTopicPrefix) || strings.HasPrefix(subject, TakeoverSubjectPrefix) || strings.HasPrefix(subject, contracts.RoleTopicPrefix) {
		return listenerRoleUnreadableWriter
	}
	return listenerSessionUnreadableWriter
}

func storedSubjectOwner(subject string) []slog.Attr {
	if strings.ContainsAny(subject, "*>") {
		return []slog.Attr{slog.String("kind", "subject")}
	}
	if form, ok := contracts.PerSessionFormOf(subject); ok {
		return []slog.Attr{slog.String("kind", "agent"), slog.String("session_id", form.Session)}
	}
	if rest, legion := strings.CutPrefix(subject, contracts.LegionNoticeTopicPrefix); legion {
		project, session, handoff := strings.Cut(rest, ".agents.")
		if handoff && project != "" && session != "" && !strings.Contains(project, ".") && !strings.Contains(session, ".") {
			return []slog.Attr{slog.String("kind", "legion handoff"), slog.String("session_id", session)}
		}
	}
	if role, _, ok := ParseKeptRoleSubject(subject); ok {
		return []slog.Attr{slog.String("kind", "kept role lane"), slog.String("role", role)}
	}
	if role, ok := strings.CutPrefix(subject, KeptTopicPrefix+"cursor."); ok {
		return []slog.Attr{slog.String("kind", "kept role cursor"), slog.String("role", role)}
	}
	if lane, ok := strings.CutPrefix(subject, KeptRoleForPrefix); ok {
		if _, role, cursor := strings.Cut(lane, ".cursor."); cursor {
			return []slog.Attr{slog.String("kind", "kept role cursor"), slog.String("role", role)}
		}
	}
	if role, ok := strings.CutPrefix(subject, KeptExpiredSubjectPrefix); ok {
		return []slog.Attr{slog.String("kind", "kept expiry notice"), slog.String("role", role)}
	}
	if role, previous, successor, ok := handoverOf(subject); ok {
		return []slog.Attr{slog.String("kind", "handover record"), slog.String("role", role), slog.String("previous_session_id", previous), slog.String("session_id", successor)}
	}
	if record, ok := strings.CutPrefix(subject, TakeoverSubjectPrefix); ok {
		owner := []slog.Attr{slog.String("kind", "takeover record")}
		if rest, _, found := cutLast(record); found {
			if role, previous, found := cutLast(rest); found {
				owner = append(owner, slog.String("role", role), slog.String("previous_session_id", previous))
			}
		}
		return owner
	}
	if session, ok := strings.CutPrefix(subject, SessionResumeSubjectPrefix); ok {
		return []slog.Attr{slog.String("kind", "session resume record"), slog.String("session_id", session)}
	}
	if record, ok := strings.CutPrefix(subject, DirectSendReceiptPrefix); ok {
		owner := []slog.Attr{slog.String("kind", "direct send record")}
		if tokens := strings.Split(record, "."); len(tokens) > 1 {
			owner = append(owner, slog.String("session_id", tokens[1]))
		}
		return owner
	}
	if legacy, ok := contracts.LegacyTwin(subject); ok {
		subject = legacy
	}
	if session, ok := strings.CutPrefix(subject, contracts.AgentTopicPrefix); ok {
		return []slog.Attr{slog.String("kind", "agent"), slog.String("session_id", session)}
	}
	if role, ok := strings.CutPrefix(subject, contracts.RoleTopicPrefix); ok {
		return []slog.Attr{slog.String("kind", "role"), slog.String("role", role)}
	}
	return []slog.Attr{slog.String("kind", "subject")}
}

func cutLast(subject string) (before, after string, found bool) {
	i := strings.LastIndexByte(subject, '.')
	if i <= 0 || i == len(subject)-1 {
		return "", "", false
	}
	return subject[:i], subject[i+1:], true
}

const listedDeletedMax = 100_000

// StoredMessageAt reads the message at stream sequence seq by that sequence alone, so the server
// opens the one storage block that covers it and never searches the stream for a subject. subject
// is the one the caller expects there. It names the read in the report of an unreadable message and
// is not compared with the answer's: the caller judges a message on another subject.
//
// The server can give one answer for a message it removed and for one it holds and cannot read, or
// answer the second with its store's error. Both answers are a miss, which the leader's own state
// judges. It is nats.ErrMsgNotFound where seq lies outside the stream or the leader lists it among the
// messages removed from inside it. Every other miss is read once more and then answers
// ErrUnreadableSubject.
//
// The server's removal by age passes over a message that it cannot read. That one stays the stream's
// first, and those that leave after it count as removed from inside the stream. The server lists them
// all, however many they are, so with more than listedDeletedMax of them this read asks for no list. It
// then takes a seq below the first message that the server can read as removed, unless it is the
// stream's first. That is wrong for the other damaged messages at the start of the stream, which the
// server still holds. Any other miss then answers ErrUnreadableSubject, until the first readable
// message passes it.
func (c *Client) StoredMessageAt(ctx context.Context, subject string, seq uint64) (StoredMessage, error) {
	for reread := false; ; reread = true {
		stored, err := c.storedMessage(ctx, struct {
			Seq uint64 `json:"seq"`
		}{Seq: seq}, leaderReadTry)
		switch {
		case err == nil && stored.Sequence != seq:
			return StoredMessage{}, otherSequence(Stream, seq, stored.Sequence)
		case !LeaderReturnedNoMessage(err):
			return stored, err
		}
		held, stateErr := c.holdsSequence(ctx, seq)
		switch {
		case stateErr != nil:
			return StoredMessage{}, stateErr
		case !held:
			return StoredMessage{}, nats.ErrMsgNotFound
		case reread:
			return StoredMessage{}, fmt.Errorf("bus: read sequence %d: %w", seq, c.unreadableSubject(ctx, storedRead{subject: subject, read: "sequence", from: seq}, 0))
		}
	}
}

type removedRequest struct {
	Listed bool `json:"deleted_details"`
}

func (c *Client) holdsSequence(ctx context.Context, seq uint64) (bool, error) {
	return holdsSequence(seq, func(removed removedRequest) (jetstream.StreamState, error) {
		info, err := c.leaderStreamInfo(ctx, "state info", removed)
		if err != nil {
			return jetstream.StreamState{}, err
		}
		return jetstream.StreamState{FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, NumDeleted: int(info.State.NumDeleted), Deleted: info.State.Deleted}, nil
	}, func() (uint64, error) {
		first, err := c.NextStoredMessage(ctx, ">", 1)
		return first.Sequence, err
	})
}

func holdsSequence(seq uint64, read func(removedRequest) (jetstream.StreamState, error), firstReadable func() (uint64, error)) (bool, error) {
	state, err := read(removedRequest{})
	if err != nil {
		return false, err
	}
	inside := func() bool { return seq >= state.FirstSeq && seq <= state.LastSeq }
	switch {
	case !inside() || state.NumDeleted == 0 || seq == state.FirstSeq:
		return inside(), nil
	case state.NumDeleted > listedDeletedMax:
		first, err := firstReadable()
		return err == nil && first <= seq, err
	}
	if state, err = read(removedRequest{Listed: true}); err != nil {
		return false, err
	}
	return inside() && !slices.Contains(state.Deleted, seq), nil
}

// StoredCopyAt reads the message at stream sequence seq, on whatever subject it lies, for a caller
// that was told of that message and names the subjects, or the filters, that it can lie on. The read
// names the sequence alone, so the server searches nothing for it. A server that returns none
// (LeaderReturnedNoMessage) can be one that no longer leads the stream, so a miss asks the leader how
// far the stream reaches and reads once more: ErrStreamWentBack says that the stream ends before seq.
//
// After a second miss the leader's state judges seq, by StoredMessageAt's rule: nats.ErrMsgNotFound
// says that the message left the stream. For one that stands, each filter in subjects is listed with
// StoredSubjects first and only names that ConcreteSubject accepts are kept, so NextStoredMessage
// reads concrete subjects alone from seq, and ErrUnreadableSubject names the subject that holds it.
// Where a later message on that subject hides it, the error names the first of subjects. A caller
// that names none gets nats.ErrMsgNotFound for both.
func (c *Client) StoredCopyAt(ctx context.Context, seq uint64, subjects ...string) (StoredMessage, error) {
	read := func() (StoredMessage, error) {
		return c.storedMessage(ctx, struct {
			Seq uint64 `json:"seq"`
		}{Seq: seq}, leaderReadTry)
	}
	stored, err := read()
	if LeaderReturnedNoMessage(err) {
		info, infoErr := c.leaderStreamInfo(ctx, "info", struct{}{})
		switch {
		case infoErr != nil:
			return StoredMessage{}, infoErr
		case info.State.LastSeq < seq:
			return StoredMessage{}, fmt.Errorf("%w: %s ends at %d, before %d", ErrStreamWentBack, Stream, info.State.LastSeq, seq)
		}
		ctx = WithStreamReach(ctx, info.State.LastSeq)
		stored, err = read()
	}
	if LeaderReturnedNoMessage(err) {
		stored, err = c.missedMessageAt(ctx, seq, subjects)
	}
	switch {
	case err != nil:
		return StoredMessage{}, err
	case stored.Sequence != seq:
		return StoredMessage{}, otherSequence(Stream, seq, stored.Sequence)
	}
	return stored, nil
}

func (c *Client) missedMessageAt(ctx context.Context, seq uint64, subjects []string) (StoredMessage, error) {
	if len(subjects) == 0 {
		return StoredMessage{}, nats.ErrMsgNotFound
	}
	held, err := c.holdsSequence(ctx, seq)
	switch {
	case err != nil:
		return StoredMessage{}, err
	case !held:
		return StoredMessage{}, nats.ErrMsgNotFound
	}
	for _, subject := range subjects {
		names := []string{subject}
		if strings.ContainsAny(subject, "*>") {
			listed, end, err := c.StoredSubjects(ctx, subject)
			if err != nil {
				return StoredMessage{}, err
			}
			ctx = WithStreamReach(ctx, end.Sequence)
			names = nil
			for _, name := range listed {
				if ConcreteSubject(name) {
					names = append(names, name)
				}
			}
			slices.Sort(names)
		}
		for _, name := range names {
			next, err := c.NextStoredMessage(ctx, name, seq)
			switch {
			case err == nil && next.Sequence == seq:
				return next, nil
			case err != nil && !errors.Is(err, nats.ErrMsgNotFound):
				return StoredMessage{}, err
			}
		}
	}
	return c.StoredMessageAt(ctx, subjects[0], seq)
}

func otherSequence(stream string, asked, answered uint64) error {
	return fmt.Errorf("bus: %w: the stored-message answer from %s for sequence %d names sequence %d", ErrOtherAnswer, stream, asked, answered)
}

const KeptRoleClaimWindow = 60 * time.Second

// KeptGap is a stretch of the stream's sequences, From and Through in it, that a lane's cursor moved past
// while the stream's leader could not read the kept messages in it.
//
// Where the leader could not read the lane's cursor record either, From is 0, and Cursor says where to
// look for that record: it is the lane's newest one at or before the sequence Cursor. The gap begins right
// past the Kept of that record, and the gaps that the record names belong to the lane as well.
//
// Unconfirmed is the message in the gap that a walk had begun to hand over or to end when the cursor moved
// on, or 0 where there is none. DeadLetter and Notice say for it what the cursor's own say for Claiming:
// with no DeadLetter it was a forward that got no answer, so its holder can have it already, and with one
// it ends for that reason and under that identity. There is never a second one: a walk takes the messages
// of a gap in their order and stops at one that it cannot see through.
type KeptGap struct {
	From        uint64         `json:"from,omitempty"`
	Through     uint64         `json:"through"`
	Cursor      uint64         `json:"cursor,omitempty"`
	Unconfirmed uint64         `json:"unconfirmed,omitempty"`
	DeadLetter  string         `json:"dead_letter,omitempty"`
	Notice      NoticeIdentity `json:"notice,omitzero"`
}

// Holds reports whether seq lies in the gap, or, where nobody knows its start, at or before its end.
func (g KeptGap) Holds(seq uint64) bool { return g.From <= seq && seq <= g.Through }

// KeptRoleCursor is how far the walks of one kept lane got: they are done with every message up to Kept,
// except for those in Gaps, whose later ones lie further on. Standing reads both together.
type KeptRoleCursor struct {
	Kept               uint64         `json:"kept"`
	Claiming           uint64         `json:"claiming"`
	DeadLetter         string         `json:"dead_letter,omitempty"`
	ForwardUnconfirmed uint64         `json:"forward_unconfirmed,omitempty"`
	EndID              string         `json:"end_id,omitempty"`
	Notice             NoticeIdentity `json:"notice,omitzero"`
	Gaps               []KeptGap      `json:"gaps,omitempty"`
}

// KeptStanding is what a lane's cursor says of one message on the lane.
type KeptStanding uint8

const (
	// KeptOwed is a message that no walk of the lane is done with. It is still to be handed over, or to
	// end with a notice to its sender.
	KeptOwed KeptStanding = iota
	// KeptDone is a message that a walk handed over or ended. Nobody may hand it over again.
	KeptDone
	// KeptUnknown is a message that can be either: the record that says so could not be read. Whoever
	// hands it over can give it out twice, and whoever passes over it can lose it, so it waits until the
	// record named by the gap (KeptGap.Cursor) is read, or has left the stream.
	KeptUnknown
)

// Standing says for the message of the cursor's lane at stream sequence seq whether it is still owed: one
// past Kept is, and so is one in a gap. It is the one answer to that question: the listener's sweep and
// drains go by it, and so must every other program that takes over a lane or copies it. The zero cursor, of
// a lane that no walk has written one for, owes every message.
//
// The cursor knows only sequences. It does not know whether a message of the lane stands at seq, nor
// whether the stream's leader can read it. While Claiming names a message, a walk can be about to hand
// that one over (ClaimOutstanding).
func (c KeptRoleCursor) Standing(seq uint64) KeptStanding {
	if seq > c.Kept {
		return KeptOwed
	}
	for _, gap := range c.Gaps {
		switch {
		case !gap.Holds(seq):
		case gap.Cursor != 0:
			return KeptUnknown
		default:
			return KeptOwed
		}
	}
	return KeptDone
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

type storedAnswer struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Header   []byte    `json:"hdrs"`
	Data     []byte    `json:"data"`
	Time     time.Time `json:"time"`
}

func (c *Client) storedMessage(ctx context.Context, request any, try readTry) (StoredMessage, error) {
	message, err := requestStoredMessage[storedAnswer](ctx, c, request, try)
	if err != nil {
		return StoredMessage{}, err
	}
	return message.stored(), nil
}

func (message *storedAnswer) stored() StoredMessage {
	stored := StoredMessage{
		Sequence:    message.Sequence,
		Subject:     message.Subject,
		Time:        message.Time,
		Data:        message.Data,
		HeaderBlock: message.Header,
	}
	header, servers := readStoredHeaders(message.Header)
	stored.MsgID = header.Get(nats.MsgIdHdr)
	stored.TTL = header.Get(nats.MsgTTLHdr)
	if strings.HasPrefix(message.Subject, DirectSendReceiptPrefix) {
		stored.serverWritten = servers
	}
	stored.Keep = KeepOf(message.Subject, header)
	recoverOmittedKeepKey(&stored, header)
	return stored
}

func requestStoredMessage[T any](ctx context.Context, c *Client, request any, try readTry) (*T, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	reply, err := c.requestRead(ctx, storedMessageAPI, body, try)
	if err != nil {
		return nil, err
	}
	message, err := readStoredMessage[T](Stream, reply.Data)
	eventline.APIError("requestStoredMessage", "STREAM.MSG.GET", err)
	return message, err
}

func readStoredMessage[T any](stream string, answer []byte) (*T, error) {
	var response struct {
		Message *T             `json:"message"`
		Error   *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer, &response); err != nil {
		return nil, fmt.Errorf("bus: read the stored-message answer from %s: %w", stream, err)
	}
	if response.Error != nil {
		return nil, response.Error
	}
	if response.Message == nil {
		return nil, fmt.Errorf("%w: the stored-message answer from %s holds no message", jetstream.ErrInvalidJetStreamResponse, stream)
	}
	return response.Message, nil
}

func (c *Client) requestRead(ctx context.Context, subject string, data []byte, try readTry) (*nats.Msg, error) {
	msg := &nats.Msg{Subject: subject, Data: data}
	if try.turn != nil {
		return c.requestInTurn(ctx, msg, try.turn)
	}
	return c.request(ctx, msg, try.again)
}

func (c *Client) requestConfirmed(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return c.requestConfirmedMsg(ctx, &nats.Msg{Subject: subject, Data: data})
}

func (c *Client) requestConfirmedMsg(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return c.request(ctx, msg, 0)
}

func (c *Client) request(ctx context.Context, msg *nats.Msg, again time.Duration) (*nats.Msg, error) {
	ctx, cancel := c.withinConfirmedWait(ctx)
	defer cancel()
	for {
		watch, err := c.watchForSend(ctx)
		if err != nil {
			return nil, err
		}
		if reply, unsent, err := c.requestOnce(ctx, watch, msg, again); !unsent {
			return reply, err
		}
	}
}

func (c *Client) requestOnce(ctx context.Context, watch connWatch, msg *nats.Msg, again time.Duration) (reply *nats.Msg, unsent bool, err error) {
	reply, err = refusedByContext(c, ctx, func() []string { return []string{msg.Subject} }, func(sends context.Context) (*nats.Msg, error) {
		return c.requestConfirmedOn(sends, watch, msg, again)
	})
	if sentNothingWhileDown(ctx, err) {
		return nil, true, err
	}
	return reply, false, namedHeldOn(ctx, c.lockHeld(ctx), watch.conn, err)
}

func (c *Client) requestInTurn(ctx context.Context, msg *nats.Msg, turn chan struct{}) (*nats.Msg, error) {
	type answer struct {
		reply  *nats.Msg
		err    error
		unsent bool
	}
	for {
		connecting, cancel := c.withinConfirmedWait(ctx)
		watch, err := c.watchForSend(connecting)
		cancel()
		if err != nil {
			return nil, err
		}
		if !watch.takesTurn(ctx, turn) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			continue
		}
		answered := make(chan answer, 1)
		go func() {
			defer func() { <-turn }()
			asked, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.confirmedWait())
			defer cancel()
			reply, unsent, err := c.requestOnce(asked, watch, msg, 0)
			answered <- answer{reply, err, unsent}
			if errors.Is(err, ErrRequestLostWithConnection) && !RequestUnsent(err) {
				select {
				case <-asked.Done():
				case <-c.stopCh:
				}
			}
		}()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case got := <-answered:
			if !got.unsent {
				return got.reply, got.err
			}
		}
	}
}

func (c *Client) withinConfirmedWait(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, c.confirmedWait())
}

func (c *Client) watchForSend(ctx context.Context) (connWatch, error) {
	if err := c.connForRequest(ctx); err != nil {
		return connWatch{}, closedIfStopped(err)
	}
	watch, err := c.watchConnectionWithin(ctx)
	if err != nil {
		return connWatch{}, err
	}
	c.beforeRequestSendForTest()
	return watch, nil
}

// RequestConfirmedOnConn is RequestConfirmedMsgOnConn for data alone.
func RequestConfirmedOnConn(ctx context.Context, conn *nats.Conn, subject string, data []byte) (*nats.Msg, error) {
	return RequestConfirmedMsgOnConn(ctx, conn, &nats.Msg{Subject: subject, Data: data})
}

// ErrUnanswered is wrapped by the error of RequestConfirmedMsgOnConn where no word of the hub came, whatever
// ended the wait: no reply, no word that nobody serves the subject, and none that the login has no right to
// ask. The error keeps its own cause and text. Where the caller himself ended ctx, it does not wrap this.
var ErrUnanswered = errors.New("nobody answered the request")

type noWord struct{ error }

func (e noWord) Unwrap() error { return e.error }

func (e noWord) Is(target error) bool { return target == ErrUnanswered }

func unlessHeard(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, nats.ErrNoResponders) || errors.Is(err, ErrPublishDenied) || errors.Is(ctx.Err(), context.Canceled) {
		return err
	}
	return noWord{err}
}

// RequestConfirmedMsgOnConn sends msg on conn and returns the first answer. It ends with ctx, or at
// the loss of conn, even while nats.go holds its connection lock. A publish that waits for that lock
// then can still go out, so the caller never changes msg. An error without a word of the hub wraps
// ErrUnanswered.
func RequestConfirmedMsgOnConn(ctx context.Context, conn *nats.Conn, msg *nats.Msg) (answer *nats.Msg, err error) {
	defer func(asked context.Context) { err = unlessHeard(asked, err) }(ctx)
	var unowned *Client
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, unowned.confirmedWait())
		defer cancel()
	}
	held := unowned.lockHeld(ctx)
	for {
		if err := awaitConnectedFor(ctx, conn, unowned); err != nil {
			return nil, err
		}
		beforeHeldStateRead(conn)
		watch, read := readHeldWithin(ctx, held, conn, func() connWatch { return watchUnowned(conn) })
		if !read {
			return nil, unowned.unreadBeforeSend(ctx, conn)
		}
		reply, err := unowned.requestConfirmedOn(ctx, watch, msg, 0)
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

func (c *Client) requestConfirmedOn(ctx context.Context, watch connWatch, msg *nats.Msg, again time.Duration) (reply *nats.Msg, err error) {
	conn, life := watch.conn, watch.life
	if !lifeCurrent(life) {
		return nil, c.unsentAtLoss(ctx, conn, msg.Subject)
	}
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	inbox := conn.NewInbox()
	replies, subscribed, err := subscribedWithin(requestCtx, func() (*nats.Subscription, error) { return conn.SubscribeSync(inbox) })
	if !subscribed {
		return nil, c.endedBeforeSend(ctx, conn, msg.Subject)
	}
	if err != nil {
		return nil, c.refusedAtSend(msg.Subject, err)
	}
	replied := false
	defer func() { endReplies(replies, replied && lifeCurrent(life)) }()
	request := &nats.Msg{Subject: msg.Subject, Reply: inbox, Header: msg.Header, Data: msg.Data}
	for wait := again; ; wait *= 2 {
		err = c.publishConfirmedOn(ctx, requestCtx, watch, request)
		if wait != again || err != nil {
			if reply, refused := readyReply(replies); reply != nil || refused != nil {
				return reply, refused
			}
		}
		if err != nil && !errors.Is(err, ErrPublishUnconfirmed) {
			return nil, err
		}
		replyCtx, stopHearing := endedByRefusal(requestCtx, conn, err)
		reply, unanswered, waitErr := c.nextReply(replyCtx, replies, wait)
		refused := refusalThatEnded(replyCtx)
		stopHearing()
		if waitErr != nil && refused != nil {
			return nil, refused
		}
		if unanswered {
			if reply, waitErr = readyReply(replies); reply == nil && waitErr == nil {
				continue
			}
		}
		if waitErr != nil {
			if errors.Is(waitErr, nats.ErrNoResponders) {
				return nil, waitErr
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, maybeSent{cmp.Or(err, ctxErr)}
			}
			lost, named := watch.lossOf(ctx, requestCtx, waitErr)
			if !named {
				return nil, maybeSent{waitErr}
			}
			if reply, err = readyReply(replies); reply == nil {
				return nil, cmp.Or(err, fmt.Errorf("bus: request to %q: %w", msg.Subject, lost))
			}
		}
		replied = true
		return reply, nil
	}
}

func (c *Client) nextReply(ctx context.Context, replies *nats.Subscription, wait time.Duration) (reply *nats.Msg, unanswered bool, err error) {
	if wait == 0 {
		c.replyWaitBeginsForTest()
		reply, err = replies.NextMsgWithContext(ctx)
		return reply, false, err
	}
	try, cancel := clock.WithShownTimeout(c.ownClock(), ctx, wait)
	defer cancel()
	c.replyWaitBeginsForTest()
	reply, err = replies.NextMsgWithContext(try)
	return reply, err != nil && errors.Is(err, try.Err()) && ctx.Err() == nil, err
}

func readyReply(replies *nats.Subscription) (*nats.Msg, error) {
	reply, err := replies.NextMsg(0)
	if errors.Is(err, nats.ErrNoResponders) {
		return nil, err
	}
	return reply, nil
}

// ErrNoReply is wrapped, with ctx's error, by the answer to a request (EndpointRequester) the server
// accepted whose ctx ended before any reply came: published, and unanswered. No other answer
// carries it: not a request that was never published (a window that ended before the publish,
// ErrWindowEndedBeforePublish, or a connection that was reconnecting, ErrReconnecting), not one
// whose publish is not known to have been accepted (ErrPublishUnconfirmed), and not one whose
// connection was lost before its reply came (ErrRequestLostWithConnection).
var ErrNoReply = errors.New("the request was published and no reply came")

func (c *Client) requestCoreOn(ctx context.Context, watch connWatch, request *nats.Msg, publish func(context.Context, *nats.Msg) error) (*nats.Msg, error) {
	conn, life, subject := watch.conn, watch.life, request.Subject
	if !lifeCurrent(life) {
		return nil, c.unsentAtLoss(ctx, conn, subject)
	}
	requestCtx, stopWatching := watch.bound(ctx)
	defer stopWatching()
	replies := make(chan *nats.Msg, nats.RequestChanLen)
	subscription, subscribed, err := subscribedWithin(requestCtx, func() (*nats.Subscription, error) { return conn.ChanSubscribe(request.Reply, replies) })
	if !subscribed {
		return nil, c.endedBeforeSend(ctx, conn, subject)
	}
	if err != nil {
		return nil, c.refusedAtSend(subject, err)
	}
	// The unsubscribe needs nats.go's connection lock, which another write can hold for seconds, and an
	// answer that has arrived does not wait for it.
	defer endReplies(subscription, false)
	err = publish(requestCtx, request)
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
	c.replyWaitBeginsForTest()
	replyCtx, stopHearing := endedByRefusal(requestCtx, watch.conn, err)
	defer stopHearing()
	var answer *nats.Msg
	select {
	case answer = <-replies:
	case <-replyCtx.Done():
		lost := lostWithConnection(requestCtx)
		select {
		case answer = <-replies:
		default:
			if refused := refusalThatEnded(replyCtx); refused != nil {
				return nil, refused
			}
			if lost {
				return nil, fmt.Errorf("bus: request to %q: %w", subject, c.lostOrClosed(nil, false))
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				if err == nil {
					return nil, fmt.Errorf("bus: request to %q: %w: %w", subject, ErrNoReply, ctxErr)
				}
				return nil, err
			}
			return nil, requestCtx.Err()
		}
	}
	if len(answer.Data) == 0 && answer.Header.Get("Status") == "503" {
		return nil, nats.ErrNoResponders
	}
	return answer, nil
}
