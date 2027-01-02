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
	"strconv"
	"strings"
	"sync"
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

// StoredMessageAtOn is KeptMessageAtInTurn for a sequence the caller knows was stored on subject.
// When the exact read misses and the leader still lists seq as subject's newest message, it reads
// once more and answers ErrUnreadableSubject if that read misses too. A miss below subject's newest
// message stays nats.ErrMsgNotFound: telling a deleted message from an unreadable one there would
// take a read by subject from seq, the walk StoredMessageAtInTurn exists to avoid.
func (c *Client) StoredMessageAtOn(ctx context.Context, subject string, seq uint64) (StoredMessage, error) {
	return c.storedPastMiss(ctx, storedRead{subject: subject, read: "at", from: seq}, func() (StoredMessage, error) {
		return c.KeptMessageAtInTurn(ctx, seq)
	}, func(end storedEnd) bool { return end.seq != 0 && end.seq == seq })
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
	}{StartTime: state.lastTime.Add(-window).UTC(), NoHeader: true}, leaderReadTry)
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
	}{Seq: floor, NoHeader: true}, leaderReadTry)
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
// range: a reader reads the lane there with NextKeptMessage. Base is the lowest sequence the sweep's
// coverage starts at: the stream's first sequence read after the listing or walk that began the
// coverage, raised whenever a later listing or walk found the stream's first sequence past where it
// started reading. From Base through Through, a lane Held does not name, or names no copy or range
// of, held no copy past its cursor; below Base nothing is known. ThroughAt is the store time of the
// message at Through, which a reader reads back to tell that the stream still holds what the pass
// read, since a stream restored under the same identity can hold other messages at that sequence.
// Passed names each stretch at or below Through that the pass read through while the stream's leader
// could not read it, as main's walk passes over such a stretch: the record says nothing of the
// lanes' copies there, so a reader reads a lane across one by its subject, as a lane with no record.
// Relist is set on a record that leaves out the lanes no read had read yet (unseen), to fit the
// server's max_payload: a reader lists the lanes through Through again, as a pass with no record
// does, and holds each one Held does not name as unseen. Leader and LeaderSince name the stream's
// leader that answered the pass's reads (StreamLeader): a leader passes over a message that is
// damaged on its own disk, so what the record says of a stretch that holds no copy counts only
// while that leader leads, and a copy it names counts under any leader once it is read back at its
// sequence with its store time (KeptMessageAt).
type KeptSweepStart struct {
	Version     int             `json:"version"`
	Stream      string          `json:"stream"`
	Base        uint64          `json:"base"`
	Through     uint64          `json:"through"`
	ThroughAt   time.Time       `json:"through_at"`
	Held        []KeptSweepLane `json:"held,omitempty"`
	Passed      []KeptGap       `json:"passed,omitempty"`
	Relist      bool            `json:"relist,omitempty"`
	Leader      string          `json:"leader,omitempty"`
	LeaderSince time.Time       `json:"leader_since,omitzero"`
}

// StreamLeader is the leader the record names, of the stream the record names, which never Is any
// leader when the record names none.
func (s KeptSweepStart) StreamLeader() StreamLeader {
	return StreamLeader{Stream: s.Stream, Name: s.Leader, Since: s.LeaderSince}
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
// Lost, which form 3's own readers need. Form 5 added Leader, without which a reader of form 4
// would count the empty stretches of a record that another leader's reads wrote. Form 6 added Passed,
// without which a reader of form 5 would count a stretch the pass read through unread as holding no
// copy.
const KeptSweepVersion = 6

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
// (LastStoredSequence), so a stream that holds no record answers no API error. A record the stream
// lists as its newest but cannot read answers ErrUnreadableSubject.
func (c *Client) ReadKeptSweepStart(ctx context.Context) (KeptSweepStart, bool, error) {
	seq, err := c.LastStoredSequence(ctx, KeptSweepSubject)
	if err != nil || seq == 0 {
		return KeptSweepStart{}, false, err
	}
	stored, err := c.StoredMessageAtOn(ctx, KeptSweepSubject, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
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

// lastStoredMessageInTurn is LastStoredMessage with each read of the message in its turn among the reads by number
// (StoredReadsAtOnce), sent once. The server loads one block for it, as for a read by number, and a publish waits for
// that load in both cases. For this read the server also keeps the store's lock through the load, and it looks into
// older blocks where the subject's newest message was deleted by itself.
func (c *Client) lastStoredMessageInTurn(ctx context.Context, subject string) (StoredMessage, error) {
	return c.storedPastMiss(ctx, storedRead{subject: subject, read: "end"}, func() (StoredMessage, error) {
		message, err := readStoredAt[storedAnswer](ctx, c, lastStoredMessageRequest{LastFor: subject})
		if err != nil {
			return StoredMessage{}, err
		}
		return message.stored(), nil
	}, func(end storedEnd) bool { return end.seq != 0 })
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
		return storedEnd{}, err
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
	Messages   uint64            `json:"messages"`
	FirstSeq   uint64            `json:"first_seq"`
	LastSeq    uint64            `json:"last_seq"`
	LastTime   time.Time         `json:"last_ts"`
	NumDeleted uint64            `json:"num_deleted"`
	Deleted    []uint64          `json:"deleted"`
	Subjects   map[string]uint64 `json:"subjects"`
	Lost       struct {
		Messages *[]uint64 `json:"msgs"`
		Bytes    *uint64   `json:"bytes"`
	} `json:"lost"`
	given, null, invalid stateKeys
}

type stateKeys uint8

const (
	stateMessages stateKeys = 1 << iota
	stateFirst
	stateLast
	stateNumDeleted
	stateDeleted
	stateLost
)

// UnmarshalJSON decodes the state as encoding/json does, and notes which of the keys messages, first_seq, last_seq,
// num_deleted, deleted and lost the answer carried, and which of them it gave as null. A messages or lost value of
// another type is noted as invalid instead of failing the decode, since only the epoch proof reads those two.
func (s *streamState) UnmarshalJSON(data []byte) error {
	type fields streamState
	answer := struct {
		*fields
		Messages   stateField `json:"messages"`
		FirstSeq   stateField `json:"first_seq"`
		LastSeq    stateField `json:"last_seq"`
		NumDeleted stateField `json:"num_deleted"`
		Deleted    stateField `json:"deleted"`
		Lost       stateField `json:"lost"`
	}{
		(*fields)(s),
		stateField{s, stateMessages, &s.Messages},
		stateField{s, stateFirst, &s.FirstSeq},
		stateField{s, stateLast, &s.LastSeq},
		stateField{s, stateNumDeleted, &s.NumDeleted},
		stateField{s, stateDeleted, &s.Deleted},
		stateField{s, stateLost, &s.Lost},
	}
	return json.Unmarshal(data, &answer)
}

func (s *streamState) carries(keys stateKeys) bool {
	return s.given&keys == keys && (s.null|s.invalid)&keys == 0
}

type stateField struct {
	state *streamState
	key   stateKeys
	into  any
}

func (f *stateField) UnmarshalJSON(data []byte) error {
	f.state.given |= f.key
	null := string(data) == "null"
	if null {
		f.state.null |= f.key
	}
	var err error
	if count, ok := f.into.(*uint64); ok {
		if !null {
			*count, err = strconv.ParseUint(string(data), 10, 64)
		}
	} else {
		err = json.Unmarshal(data, f.into)
	}
	if err != nil && f.key&(stateMessages|stateLost) != 0 {
		f.state.invalid |= f.key
		return nil
	}
	return err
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
	if info.Type != "io.nats.jetstream.api.v1.stream_info_response" || info.Config == nil || info.Config.Name != Stream {
		return leaderStreamInfo{}, fmt.Errorf("bus: read %s of %s: %w: it has another type or names another stream", what, Stream, ErrOtherAnswer)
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
	case "next", "at":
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

// StoredReadsAtOnce is how many reads by number a client has open on the server at once, all its callers together, with
// SessionReadFloorInTurn's reads of resume records among them.
// The stream's leader answers them with one worker for each of its processors, five in production. The same workers
// answer every other JetStream request, and status requests only once no other request waits, so four leave one free.
// One place is one request on the server: a read is sent once, since the server can still work on a request whose
// answer nobody waits for any more, and a second one would take a second worker.
// ReadSequencePresence and StoredMessageAt take no place. Dispatch calls them too and never calls ResumeStoredReads, so
// one read without an answer would hold all its later ones. StoredCopyAt takes none either: a request waits for it, so a
// read of others that got no answer must not hold it, and it asks again each second.
const StoredReadsAtOnce = 4

// storedReadStep is the time from the start of one read by number to the start of the next, so a client starts at most
// 1,000 in a second, whether a number holds a message or not. The steps are even because a burst holds four of the
// server's five workers for as long as it lasts, however few reads the second has in all.
const storedReadStep = time.Millisecond

var (
	// ErrStoredReadUnanswered marks a read by number that was sent and got no answer. The server can still work on it.
	ErrStoredReadUnanswered = errors.New("bus: the stream did not answer a read by number")
	// ErrStoredReadsHeld marks a read by number that was not sent, because an earlier one got no answer.
	ErrStoredReadsHeld = errors.New("bus: reads by number are held since one got no answer")
)

// StoredMessageAtInTurn reads the message at stream sequence seq from the stream's leader, by its number alone and in
// its turn (StoredReadsAtOnce), so the server searches nothing. nats.ErrMsgNotFound proves no more than
// StoredMessageExists's false does, and the other errors are the same.
func (c *Client) StoredMessageAtInTurn(ctx context.Context, seq uint64) (StoredMessage, error) {
	message, err := readStoredAt[storedAnswer](ctx, c, struct {
		Seq uint64 `json:"seq"`
	}{Seq: seq})
	if err != nil {
		return StoredMessage{}, err
	}
	if message.Sequence != seq {
		return StoredMessage{}, otherSequence(Stream, seq, message.Sequence)
	}
	return message.stored(), nil
}

// KeptMessageAtInTurn is StoredMessageAtInTurn for the kept-role sweep and drain. The read takes its
// place and its turn among the reads by number (StoredReadsAtOnce, storedReadStep), so those reads
// are paced as the expiry walk's are. But no hold stops it, and when it gets no answer it holds no
// other read. Only the expiry walk lifts a hold (ResumeStoredReads), once a presence cycle, so a
// hold would stop a role's drain until then, where main's kept reads (StoredMessageAt) take no
// place and go on.
func (c *Client) KeptMessageAtInTurn(ctx context.Context, seq uint64) (StoredMessage, error) {
	message, err := readStoredInTurn[storedAnswer](ctx, c, c.storedReads.takeUnheld, struct {
		Seq uint64 `json:"seq"`
	}{Seq: seq})
	if err != nil {
		return StoredMessage{}, err
	}
	if message.Sequence != seq {
		return StoredMessage{}, otherSequence(Stream, seq, message.Sequence)
	}
	return message.stored(), nil
}

// ReadStoredMessageAt reads exactly seq on the caller's context without taking a
// place in the listener's numbered-read gate. A miss returns nats.ErrMsgNotFound.
func (c *Client) ReadStoredMessageAt(ctx context.Context, seq uint64) (StoredMessage, error) {
	stored, err := c.storedMessage(ctx, struct {
		Seq uint64 `json:"seq"`
	}{Seq: seq}, leaderReadTry)
	if err == nil && stored.Sequence != seq {
		return StoredMessage{}, otherSequence(Stream, seq, stored.Sequence)
	}
	return stored, err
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

// StoredMessageExists reports whether the notification stream answers with the message at stream
// sequence seq, with one STREAM.MSG.GET that names that sequence alone and asks for no headers:
// true when the server answers that message, false when it returns none (LeaderReturnedNoMessage).
// Only the answer's sequence and API error are decoded.
//
// A false answer never proves the message absent on its own: nats-server v2.15.4 gives the same
// answer for a load error and from a leader that lost its quorum (ErrNoMessage). A
// caller proves expiry or absence only by a bound read after the miss, such as the stream's first
// sequence above seq.
//
// Every other answer is an error: the stream's other API errors as *nats.APIError, an answer that
// names another sequence or none, ErrStoredReadsHeld, ErrStoredReadUnanswered around the transport's
// error, NextStoredMessage's transport errors of a request that was not sent, and ctx's error.
func (c *Client) StoredMessageExists(ctx context.Context, seq uint64) (bool, error) {
	type sequenceOnly struct {
		Sequence uint64 `json:"seq"`
	}
	stored, err := readStoredAt[sequenceOnly](ctx, c, struct {
		Seq      uint64 `json:"seq"`
		NoHeader bool   `json:"no_hdr"`
	}{Seq: seq, NoHeader: true})
	if LeaderReturnedNoMessage(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if stored.Sequence != seq {
		return false, otherSequence(Stream, seq, stored.Sequence)
	}
	return true, nil
}

func otherSequence(stream string, asked, answered uint64) error {
	return fmt.Errorf("bus: %w: the stored-message answer from %s for sequence %d names sequence %d", ErrOtherAnswer, stream, asked, answered)
}

// ResumeStoredReads lets reads by number start again after one got no answer. Until this call every such read answers
// ErrStoredReadsHeld, except KeptMessageAtInTurn's, which no hold stops.
func (c *Client) ResumeStoredReads() {
	if c != nil {
		c.storedReads.resume()
	}
}

// readStoredAt sends one read in its turn, and sends it once. The request goes on when ctx ends and keeps its place until the server answers it or confirmedWait is over, because the server does
// not know that its caller has left.
func readStoredAt[T any](ctx context.Context, c *Client, request any) (*T, error) {
	return readStoredInTurn[T](ctx, c, c.storedReads.take, request)
}

// readStoredInTurn is readStoredAt with the gate's take: take returns the hold channel that a read
// without an answer closes, or nil for a read that holds nothing (takeUnheld).
func readStoredInTurn[T any](ctx context.Context, c *Client, take func(context.Context, clock.Clock) (<-chan struct{}, error), request any) (*T, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	held, err := take(ctx, c.ownClock())
	if err != nil {
		return nil, fmt.Errorf("bus: read %s by number: %w", Stream, err)
	}
	type answer struct {
		reply *nats.Msg
		err   error
	}
	answers := make(chan answer, 1)
	go func() {
		defer c.storedReads.leave()
		sent, cancel := clock.WithShownTimeout(c.ownClock(), context.WithoutCancel(ctx), c.confirmedWait())
		defer cancel()
		reply, err := c.requestConfirmed(sent, storedMessageAPI, body)
		if sentUnanswered(sent, err) {
			c.storedReads.hold(held)
			err = fmt.Errorf("%w: %w", ErrStoredReadUnanswered, err)
		}
		answers <- answer{reply: reply, err: err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case answer := <-answers:
		if answer.err != nil {
			return nil, answer.err
		}
		message, err := readStoredMessage[T](Stream, answer.reply.Data)
		eventline.APIError("readStoredAt", "STREAM.MSG.GET", err)
		return message, err
	}
}

func sentUnanswered(sent context.Context, err error) bool {
	if err == nil || errors.Is(err, ErrReconnecting) {
		return false
	}
	var lost *connectionLost
	return sent.Err() != nil || mayHaveGoneOut(err) || (errors.As(err, &lost) && !lost.unsent)
}

type storedReadGate struct {
	mu      sync.Mutex
	places  chan struct{}
	turn    chan struct{}
	held    chan struct{}
	holds   bool
	started time.Time
}

func (g *storedReadGate) open() (places, turn, held chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.places == nil {
		g.places, g.turn, g.held = make(chan struct{}, StoredReadsAtOnce), make(chan struct{}, 1), make(chan struct{})
	}
	return g.places, g.turn, g.held
}

// take waits for a place, first come first served, and then for the step after the read before it. The step is
// measured from that read's own start, so a caller that wakes late does not bring the next one forward.
func (g *storedReadGate) take(ctx context.Context, clk clock.Clock) (<-chan struct{}, error) {
	places, turn, held := g.open()
	if err := waitFor(ctx, places, held); err != nil {
		return nil, err
	}
	if err := g.takeTurn(ctx, clk, turn, held); err != nil {
		<-places
		return nil, err
	}
	return held, nil
}

// takeUnheld is take for a read that no hold stops (KeptMessageAtInTurn): it waits for a place and
// for its turn alone. It returns no hold channel, and hold closes only the gate's own, so the read
// holds nothing when it gets no answer.
func (g *storedReadGate) takeUnheld(ctx context.Context, clk clock.Clock) (<-chan struct{}, error) {
	places, turn, _ := g.open()
	if err := waitFor(ctx, places, nil); err != nil {
		return nil, err
	}
	if err := g.takeTurn(ctx, clk, turn, nil); err != nil {
		<-places
		return nil, err
	}
	return nil, nil
}

func waitFor(ctx context.Context, place chan<- struct{}, held <-chan struct{}) error {
	if err := refused(ctx, held); err != nil {
		return err
	}
	select {
	case place <- struct{}{}:
		return nil
	case <-held:
		return ErrStoredReadsHeld
	case <-ctx.Done():
		return ctx.Err()
	}
}

func refused(ctx context.Context, held <-chan struct{}) error {
	select {
	case <-held:
		return ErrStoredReadsHeld
	case <-ctx.Done():
		return ctx.Err()
	default:
		return nil
	}
}

func (g *storedReadGate) takeTurn(ctx context.Context, clk clock.Clock, turn chan struct{}, held <-chan struct{}) error {
	if err := waitFor(ctx, turn, held); err != nil {
		return err
	}
	defer func() { <-turn }()
	if wait := g.started.Add(storedReadStep).Sub(clk.Now()); wait > 0 {
		timer := clk.NewTimer(min(wait, storedReadStep))
		defer timer.Stop()
		select {
		case <-timer.C():
		case <-held:
		case <-ctx.Done():
		}
	}
	if err := refused(ctx, held); err != nil {
		return err
	}
	g.started = clk.Now()
	return nil
}

func (g *storedReadGate) leave() {
	places, _, _ := g.open()
	<-places
}

func (g *storedReadGate) hold(held <-chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held == held && !g.holds {
		g.holds = true
		close(g.held)
	}
}

func (g *storedReadGate) resume() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.holds {
		g.holds, g.held = false, make(chan struct{})
	}
}

// FirstSequenceSince is the sequence of the stream's first message, on any subject, stored at or after
// since. It is one server's answer with no read behind it: nats.ErrMsgNotFound says that this server
// finds none, and not that the stream holds none.
func (c *Client) FirstSequenceSince(ctx context.Context, since time.Time) (uint64, error) {
	type sequenceOnly struct {
		Sequence uint64 `json:"seq"`
	}
	first, err := requestStoredMessage[sequenceOnly](ctx, c, struct {
		StartTime time.Time `json:"start_time"`
		NextFor   string    `json:"next_by_subj"`
		NoHeader  bool      `json:"no_hdr"`
	}{StartTime: since.UTC(), NextFor: ">", NoHeader: true}, searchReadTry)
	if err != nil {
		return 0, err
	}
	return first.Sequence, nil
}

// KeptRoleForLaneSubjects lists the keep-time copy subjects the stream holds for role. A role
// has at most 180 valid keep-time subjects, so they fit in one filtered stream info response.
// The STREAM.INFO is asked again after a second, and then after twice as long each time, as
// TakeoverRecords' is: a server that has just stopped leading the stream answers nothing, so one
// lost answer does not hold the caller to ctx's end. It waits under a watch of the connection it
// went out on: nats.go fails no request whose connection drops, so a read whose answer was lost
// with its connection fails at nats.go's report of the drop with ErrRequestLostWithConnection. A
// caller holding the role's guard, which marks ctx so (WithLockHeld), hears the loss at once,
// unsent, while the connection is down, and waits for it with the guard let go (Reconnected). The
// listener bounds this read by roleKeepDrainWindow, one KeptRoleClaimWindow.
func (c *Client) KeptRoleForLaneSubjects(ctx context.Context, role string) (map[string]uint64, error) {
	info, err := c.subjectsHeld(ctx, KeptRoleForSubjects(role))
	if err != nil {
		return nil, fmt.Errorf("bus: list role %s's keep-time lanes: %w", role, err)
	}
	return info.State.Subjects, nil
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
// except for those in Gaps, whose later ones lie further on. Standing reads both together. A message a
// walk is done with was ended, forwarded, or given up. Kept moves past a sequence only on evidence that
// the lane holds no copy there (a copy the walk read and ended, a read by the lane's subject whose start
// the stream still held, or the sweep's coverage from its Base, KeptSweepStart), over a stretch that the
// stream's leader could not read, which it names in Gaps, or after the kept-notices stream
// (topology.KeptNoticesStream) stored a given-up notice that covers it; GivenUp names that notice's
// message id (KeptLaneGivenUp.MsgID) on the cursor that moved past it.
type KeptRoleCursor struct {
	Kept               uint64         `json:"kept"`
	Claiming           uint64         `json:"claiming"`
	DeadLetter         string         `json:"dead_letter,omitempty"`
	ForwardUnconfirmed uint64         `json:"forward_unconfirmed,omitempty"`
	EndID              string         `json:"end_id,omitempty"`
	Notice             NoticeIdentity `json:"notice,omitzero"`
	GivenUp            string         `json:"given_up,omitempty"`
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
	return c.request(ctx, msg, false, try.again)
}

func (c *Client) requestConfirmed(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return c.requestConfirmedMsg(ctx, &nats.Msg{Subject: subject, Data: data})
}

func (c *Client) requestConfirmedMsg(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return c.request(ctx, msg, false, 0)
}

func (c *Client) requestGated(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return c.request(ctx, msg, true, 0)
}

func (c *Client) request(ctx context.Context, msg *nats.Msg, gated bool, again time.Duration) (*nats.Msg, error) {
	ctx, cancel := c.withinConfirmedWait(ctx)
	defer cancel()
	for {
		watch, err := c.watchForSend(ctx)
		if err != nil {
			return nil, notSent{err}
		}
		if reply, unsent, err := c.requestOnce(ctx, watch, msg, gated, again); !unsent {
			return reply, err
		}
	}
}

func (c *Client) requestOnce(ctx context.Context, watch connWatch, msg *nats.Msg, gated bool, again time.Duration) (reply *nats.Msg, unsent bool, err error) {
	reply, err = refusedByContext(c, ctx, func() []string { return []string{msg.Subject} }, func(sends context.Context) (*nats.Msg, error) {
		return c.requestConfirmedOn(sends, watch, msg, gated, again)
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
			reply, unsent, err := c.requestOnce(asked, watch, msg, false, 0)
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
		if err := awaitConnectedFor(ctx, conn); err != nil {
			return nil, err
		}
		beforeHeldStateRead(conn)
		watch, read := readHeldWithin(ctx, held, conn, func() connWatch { return watchUnowned(conn) })
		if !read {
			return nil, unowned.unreadBeforeSend(ctx, conn)
		}
		reply, err := unowned.requestConfirmedOn(ctx, watch, msg, false, 0)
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

func (c *Client) requestConfirmedOn(ctx context.Context, watch connWatch, msg *nats.Msg, gated bool, again time.Duration) (reply *nats.Msg, err error) {
	conn, life := watch.conn, watch.life
	published := false
	defer func() {
		if err != nil && !published {
			err = notSent{err}
		}
	}()
	if !lifeCurrent(life) {
		return nil, c.unsentAtLoss(ctx, conn, msg.Subject)
	}
	if gated {
		if err := c.markerUnreadWithin(ctx, conn); err != nil {
			return nil, err
		}
		if !lifeCurrent(life) {
			return nil, c.unsentAtLoss(ctx, conn, msg.Subject)
		}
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
		var wentOut bool
		wentOut, err = c.publishConfirmedNoting(ctx, requestCtx, watch, request)
		published = published || wentOut
		if wait != again || errors.Is(err, ErrRequestLostWithConnection) {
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

// ErrNoReply is wrapped, with ctx's error, by RequestCore's answer to a request the server
// accepted whose ctx ended before any reply came: published, and unanswered. No other answer
// carries it: not a request that was never published (a window that ended before the publish,
// ErrWindowEndedBeforePublish, or a connection that was reconnecting, ErrReconnecting), not one
// whose publish is not known to have been accepted (ErrPublishUnconfirmed), and not one whose
// connection was lost before its reply came (ErrRequestLostWithConnection).
var ErrNoReply = errors.New("the request was published and no reply came")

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
		answer, err := c.requestCoreOn(ctx, watch, &nats.Msg{Subject: subject, Reply: reply, Header: header},
			func(requestCtx context.Context, request *nats.Msg) error {
				return c.publishConfirmedOn(ctx, requestCtx, watch, request)
			})
		if !sentNothingWhileDown(ctx, err) {
			return answer, err
		}
	}
}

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
