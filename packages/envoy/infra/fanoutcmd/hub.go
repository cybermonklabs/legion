package fanoutcmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	askLimit = 2 * time.Second
	askPause = 250 * time.Millisecond
	// noteAsks is how often a note is asked for before the command believes that there is none. Each time a server
	// taken at random answers, and that can be a leader that cannot open the note's storage block.
	noteAsks = 5
	// leadAsks is how often a server is asked to take a lead that it does not take. A server that is away
	// hands the lead to any other, so each more ask is one more turn of the lead for nothing.
	leadAsks = 5
	// provenLead is under the shortest time after which a server stands for election, 4 seconds, so a
	// server that leads at both its ends led all the way.
	provenLead = 3 * time.Second
)

var (
	errTakesNoLead = errors.New("it does not take the lead")
	errLeadMoved   = errors.New("the lead moved during the read")
	errElsewhere   = errors.New("the connection is not to it")
)

// side is one set of the hub's servers, its record, and the operator's login there. It calls only what the
// operator may: that holds no information of the mailboxes or of fan-out's bucket, so no call may ask for
// it first. mover is the login that moves a lead, which can be the operator's. alone is for the one server of a
// hub that has no cluster.
type side struct {
	conn    *nats.Conn
	mover   *nats.Conn
	js      nats.JetStreamContext
	servers []string
	alone   bool
	sets    []topology.ServerSet
	record  record
}

// hub is the side on which each set of servers stands, which is the same one in a hub with one set.
type hub map[topology.ServerSet]*side

func (h hub) of(stream string) (*side, error) {
	set, err := topology.ServersOf(stream)
	if err != nil {
		return nil, err
	}
	return h[set], nil
}

func (h hub) sides() []*side {
	log, mail := h[topology.LogServers], h[topology.NativeServers]
	if log == mail {
		return []*side{log}
	}
	return []*side{log, mail}
}

func (h hub) close() {
	for _, s := range h {
		s.conn.Close()
		if s.mover != nil {
			s.mover.Close()
		}
	}
}

// needs is how many servers the check has to ask.
func (s *side) needs() int {
	if s.alone {
		return 1
	}
	return hubServers
}

func (s *side) mayHold(stream string) bool {
	set, err := topology.ServersOf(stream)
	return err != nil || slices.Contains(s.sets, set)
}

// hubClock is the hub's time at an answer, from which this process counts on.
type hubClock struct{ told, heard time.Time }

func (c hubClock) now() time.Time { return c.told.Add(time.Since(c.heard)) }

// notes gives every note that it can read, and an error for each slice of which it does not know. A
// missing right ends it at once, since the hub leaves each such request without an answer.
func (h hub) notes(ctx context.Context) ([]note, error) {
	bucket, err := h.of("KV_" + native.FanoutBucket)
	if err != nil {
		return nil, err
	}
	var notes []note
	var unknown []error
	for slice := range native.FanoutSlices {
		n, found, err := bucket.note(ctx, slice)
		if errors.Is(err, nats.ErrPermissionViolation) {
			return nil, err
		}
		if err != nil {
			unknown = append(unknown, err)
		} else if found {
			notes = append(notes, n)
		}
	}
	return notes, errors.Join(unknown...)
}

func (s *side) note(ctx context.Context, slice int) (n note, found bool, err error) {
	n.slice = slice
	if n.key, err = native.FanoutSignKey(slice); err != nil {
		return note{}, false, err
	}
	if n.subject, err = signkey.Subject(slice); err != nil {
		return note{}, false, err
	}
	stored, err := s.newest(ctx, n.subject)
	if err != nil {
		return note{}, false, fmt.Errorf("it is unknown whether %s holds a note: %w", n.key, s.refusal(err))
	}
	if stored == nil || stored.Header.Get("KV-Operation") != "" {
		return note{}, false, nil
	}
	if n.sign, err = native.DecodeFanoutSign(stored.Data); err != nil {
		return note{}, false, fmt.Errorf("%s stays: its note has a form that this release does not know", n.key)
	}
	n.revision, n.notedAt, n.answers = stored.Sequence, stored.Time, map[string]signkey.Answer{}
	return n, true, nil
}

// newest gives the newest message on subject in the bucket of the notes, and nil where there is none. The
// operator's login may read there only by a direct get, which any server answers, also one that is behind. So the
// leader has to name the same number, which it does as it refuses a write that it can never take. That write is
// empty, so nobody could take it for a note. A leader that cannot open the message's storage block answers as if
// there were none, so no answer takes back a number that a server has shown.
func (s *side) newest(ctx context.Context, subject string) (*nats.RawStreamMsg, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	var newest *nats.RawStreamMsg
	var number uint64
	var unconfirmed error
	for {
		for range noteAsks {
			shown, err := s.js.GetLastMsg("KV_"+native.FanoutBucket, subject, nats.DirectGet(), nats.Context(ctx))
			if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
				return nil, cmp.Or(unconfirmed, err)
			}
			if shown != nil && shown.Sequence > number {
				newest, number = shown, shown.Sequence
			}
			if number != 0 {
				break
			}
		}
		_, err := s.js.PublishMsg(nats.NewMsg(subject), nats.ExpectLastSequencePerSubject(math.MaxInt64), nats.Context(ctx))
		if bus.NamedLastSequence(err) == number && (number != 0 || bus.WrongLastSequenceAtZero(err)) {
			return newest, nil
		}
		if unconfirmed == nil || ctx.Err() == nil {
			unconfirmed = fmt.Errorf("the highest number that a server shows is %d, and the leader does not confirm it: %w", number, err)
		}
		if clock.Real().Sleep(ctx, askPause) != nil {
			return nil, unconfirmed
		}
	}
}

// end ends n on the revision at which it was read, so that a note written since stays. Where the answer
// does not come, the key itself says whether the note ended.
func (h hub) end(ctx context.Context, n note) error {
	bucket, err := h.of("KV_" + native.FanoutBucket)
	if err != nil {
		return err
	}
	asked, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	marker := &nats.Msg{Subject: n.subject, Header: nats.Header{"KV-Operation": {"DEL"}}}
	_, err = bucket.js.PublishMsg(marker, nats.ExpectLastSequencePerSubject(n.revision), nats.Context(asked))
	if err == nil {
		return nil
	}
	now, found, unread := bucket.note(ctx, n.slice)
	switch {
	case unread != nil:
		return errors.Join(bucket.refusal(err), unread)
	case !found:
		return nil
	case now.revision != n.revision:
		return errors.New("it was written anew since it was read")
	}
	return bucket.refusal(err)
}

// told is what the hub says of itself: what shows the present identities of the log and of the mailboxes, its
// time, and the servers that hold the log. The operator may not ask which ones hold the mailboxes.
type told struct {
	present    signkey.Identities
	clock      hubClock
	logHolders []string
}

func (h hub) identities(ctx context.Context) (t told, err error) {
	log, err := h.of(bus.Stream)
	if err != nil {
		return told{}, err
	}
	mail, err := h.of(native.MailboxStream)
	if err != nil {
		return told{}, err
	}
	var info jetstream.StreamInfo
	if err := log.ask(ctx, "STREAM.INFO."+bus.Stream, nil, &info); err != nil {
		return told{}, fmt.Errorf("read the log's identity: %w", err)
	}
	t.clock = hubClock{told: info.TimeStamp, heard: time.Now()}
	if err := bus.AnsweredByLeader(info.Cluster, info.Config.Replicas); err != nil {
		return told{}, fmt.Errorf("read the log's identity: %w", err)
	}
	if info.Cluster != nil {
		t.logHolders = append(t.logHolders, info.Cluster.Leader)
		for _, peer := range info.Cluster.Replicas {
			t.logHolders = append(t.logHolders, peer.Name)
		}
	}
	t.present.LogStream = info.Config.Metadata[bus.StreamIDMetadataKey]
	if t.present.LogStream == "" || t.clock.told.IsZero() {
		return told{}, errors.New("read the log's identity: the log's leader names no identity or no time")
	}
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	newest, err := mail.js.GetLastMsg(native.MailboxStream, native.SessionMailboxPrefix+">", nats.Context(ctx))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return t, nil
	}
	if err != nil {
		return told{}, fmt.Errorf("read the newest session copy: %w", mail.refusal(err))
	}
	t.present.LogID, t.present.MailboxID = newest.Header.Get(native.HeaderLogID), newest.Header.Get(native.HeaderMailboxID)
	t.present.CopiedAt = newest.Time
	return t, nil
}

// term is the time for which a server provably leads a stream.
type term struct {
	s              *side
	stream, server string
	proven         time.Time
}

// isFinal says whether no further try follows err.
func isFinal(err error) bool {
	return errors.Is(err, errTakesNoLead) || errors.Is(err, errElsewhere) || errors.Is(err, nats.ErrPermissionViolation)
}

// lead gives server the lead of stream.
func (s *side) lead(ctx context.Context, stream, server string) (*term, error) {
	pause, asks := askPause, 0
	for {
		asked := time.Now()
		leads, err := s.leads(ctx, stream, server)
		if leads {
			return &term{s: s, stream: stream, server: server, proven: asked}, nil
		}
		if isFinal(err) {
			return nil, err
		}
		var refused *nats.APIError
		if err == nil || errors.As(err, &refused) {
			asks++
		}
		if asks == leadAsks {
			return nil, errors.Join(errTakesNoLead, err)
		}
		if paused := clock.Real().Sleep(ctx, pause); paused != nil {
			return nil, errors.Join(errTakesNoLead, paused, err)
		}
		pause = min(2*pause, askLimit)
	}
}

// leads asks the leader of stream to hand the lead to server, and says whether server had it already. Only
// the leader answers, and it refuses a hand-over to itself by these words, without a turn. A server that stands
// alone refuses every hand-over and is the only one that answers on its connections, so there the name of the
// connection's server says it.
func (s *side) leads(ctx context.Context, stream, server string) (bool, error) {
	if s.alone {
		if connected := s.conn.ConnectedServerName(); connected != server {
			return false, fmt.Errorf("%w, but to %s", errElsewhere, cmp.Or(connected, "none"))
		}
		return true, nil
	}
	request := map[string]any{"placement": map[string]string{"preferred": server}}
	err := ask(ctx, s.mover, "STREAM.LEADER.STEPDOWN."+stream, request, &struct{}{})
	var refused *nats.APIError
	if errors.As(err, &refused) && refused.Description == fmt.Sprintf("preferred server %q is already leader", server) {
		return true, nil
	}
	return false, err
}

func (t *term) prove(ctx context.Context) error {
	asked := time.Now()
	leads, err := t.s.leads(ctx, t.stream, t.server)
	if err != nil {
		return err
	}
	if !leads || time.Since(t.proven) >= provenLead {
		return errLeadMoved
	}
	t.proven = asked
	return nil
}

// show reads what server shows of sign while it leads stream. No answer names the server that gave it, so
// one counts only inside a proven term.
func (s *side) show(ctx context.Context, stream, server string, sign native.FanoutSign) (signkey.Shown, error) {
	for {
		shown, err := s.showInTerm(ctx, stream, server, sign)
		if err == nil || isFinal(err) {
			return shown, err
		}
		if paused := clock.Real().Sleep(ctx, askPause); paused != nil {
			return signkey.Shown{}, errors.Join(paused, err)
		}
	}
}

func (s *side) showInTerm(ctx context.Context, stream, server string, sign native.FanoutSign) (shown signkey.Shown, err error) {
	t, err := s.lead(ctx, stream, server)
	if err != nil {
		return signkey.Shown{}, err
	}
	if shown.Standing, err = s.message(ctx, stream, sign.Seq); err != nil {
		return signkey.Shown{}, err
	}
	if shown.First, _, err = s.next(ctx, stream, 1); err != nil {
		return signkey.Shown{}, err
	}
	if sign.LookAt != 0 {
		if shown.Start, err = s.message(ctx, stream, sign.LookSeq); err != nil {
			return signkey.Shown{}, err
		}
	}
	if sign.LookSum != "" && shown.First != 0 && shown.First <= sign.LookSeq+1 {
		if shown.Sum, err = t.sum(ctx, sign.LookSeq, sign.Seq); err != nil {
			return signkey.Shown{}, err
		}
	}
	return shown, t.prove(ctx)
}

// sum forms the sum of the messages that stand above from and up to through.
func (t *term) sum(ctx context.Context, from, through uint64) (sum signkey.Sum, err error) {
	for from < through {
		seq, storedAt, err := t.s.next(ctx, t.stream, from+1)
		if err != nil {
			return 0, err
		}
		if seq == 0 || seq > through {
			break
		}
		sum, from = sum.With(seq, storedAt.UnixNano()), seq
		if time.Since(t.proven) >= provenLead/3 {
			if err := t.prove(ctx); err != nil {
				return 0, err
			}
		}
	}
	return sum, nil
}

// message gives the message at seq, and nil where the leader has none.
func (s *side) message(ctx context.Context, stream string, seq uint64) (*signkey.Message, error) {
	ctx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	read, err := bus.ReadExactValue(ctx, bus.JetStreamAPI{Requests: s.conn}, stream, seq)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, nil
	}
	if err != nil && !errors.Is(err, bus.ErrBrokenHeader) {
		return nil, s.refusal(err)
	}
	stands := &signkey.Message{Subject: read.Value.Subject, Data: read.Value.Data, StoredAt: read.Value.StoredAt}
	if err == nil && len(read.Value.Header) != 0 {
		if stands.Header, err = nats.DecodeHeadersMsg(read.Value.Header); err != nil {
			return nil, err
		}
	}
	return stands, nil
}

// next gives the number of the first message at or above seq, and 0 where the leader shows none. It asks
// for no header, since any client can store one that cannot be decoded.
func (s *side) next(ctx context.Context, stream string, seq uint64) (uint64, time.Time, error) {
	var answer struct {
		Message struct {
			Seq  uint64    `json:"seq"`
			Time time.Time `json:"time"`
		} `json:"message"`
	}
	err := s.ask(ctx, "STREAM.MSG.GET."+stream, map[string]any{"seq": seq, "next_by_subj": ">", "no_hdr": true}, &answer)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, time.Time{}, nil
	}
	if err == nil && answer.Message.Seq < seq {
		err = fmt.Errorf("the leader of %s answered number %d for one from %d on", stream, answer.Message.Seq, seq)
	}
	return answer.Message.Seq, answer.Message.Time, err
}

func (s *side) ask(ctx context.Context, call string, request, answer any) error {
	return ask(ctx, s.conn, call, request, answer)
}

func ask(ctx context.Context, conn *nats.Conn, call string, request, answer any) error {
	var body []byte
	if request != nil {
		var err error
		if body, err = json.Marshal(request); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, askLimit)
	defer cancel()
	reply, err := conn.RequestWithContext(ctx, jetstream.DefaultAPIPrefix+call, body)
	if err != nil {
		return refusal(conn, err)
	}
	var refused struct {
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &refused); err != nil {
		return err
	}
	if refused.Error != nil {
		return refused.Error
	}
	return json.Unmarshal(reply.Data, answer)
}

func (s *side) refusal(err error) error { return refusal(s.conn, err) }

// refusal names a missing right, of which the server tells only the connection: the request itself just
// gets no answer.
func refusal(conn *nats.Conn, err error) error {
	if last := conn.LastError(); errors.Is(last, nats.ErrPermissionViolation) {
		return last
	}
	return err
}
