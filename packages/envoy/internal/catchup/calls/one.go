package calls

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cicopy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	goneAgain = time.Second

	ciEvents = contracts.GithubTopicPrefix + "*.*." + contracts.GithubCIKind + ".*.*"
)

// StoredOne is the answer to a request for one stored message. Texts has how long each read of a text took, also where
// the call has failed.
type StoredOne struct {
	Result native.SessionReadOneResult
	Texts  []time.Duration
}

// ReadOne answers the call read for one CI event, by the number of its reference in the log. The caller may have it if
// a copy in a mailbox that it reads names that number, so that the end of a follow takes away no event that was owed,
// or if its list follows the CI events of the repository. Of what stands at any other number it says nothing.
//
// A text counts as ended only once the leader has said twice, a second apart, that its number holds none, since one that
// has just taken over can lack it for a moment.
//
// All calls of ReadOne on c read one text at a time, since each such read can hold a thread with which a NATS server
// answers every call of its stores. Their turn is not that of the pages, so no event waits behind a wide search. Each
// session has one such call at a time, beside its search, so that none can fill the turn alone. And where a session
// names no copy that counts and its list names no CI events, nothing is read for it.
func (c *Calls) ReadOne(ctx context.Context, conns stores.Conns, caller Caller, asked native.SessionReadOneRequest) (StoredOne, error) {
	if _, busy := c.singles.LoadOrStore(caller.Session, struct{}{}); busy {
		return StoredOne{}, &lists.TryAgain{Why: "another CI event is under way for the session", Err: ErrBusy}
	}
	defer c.singles.Delete(caller.Session)
	store, err := stores.New(conns, c.settings.Places, stores.TopicRead, new(bus.LeaderAsks))
	if err != nil {
		return StoredOne{}, err
	}
	call := &oneCall{Calls: c, store: store, conns: conns, caller: caller, asked: asked}
	result, err := readAnew(func() (native.SessionReadOneResult, error) {
		message, status, err := call.try(ctx)
		return native.SessionReadOneResult{Status: status, Message: message}, err
	})
	return StoredOne{Result: result, Texts: call.texts}, err
}

type oneCall struct {
	*Calls
	store  *stores.Store
	conns  stores.Conns
	caller Caller
	asked  native.SessionReadOneRequest
	texts  []time.Duration
}

func (o *oneCall) try(ctx context.Context) (*native.SessionMailCopy, string, error) {
	own, err := o.settings.Keeper.Finished(ctx, o.store, o.caller.Session, nil)
	if err != nil {
		return nil, "", err
	}
	viewer, err := o.viewer(ctx, o.conns, o.store, o.caller)
	if err != nil {
		return nil, "", err
	}
	owed, ended, err := o.owed(ctx, own.State, viewer)
	switch {
	case err != nil:
		return nil, "", err
	case ended:
		return nil, native.SessionReadOneStatusEnded, nil
	case owed == "" && !follows(own.State, ciEvents):
		return nil, native.SessionReadOneStatusNotForYou, nil
	}
	nothing := native.SessionReadOneStatusNotForYou
	if owed != "" {
		nothing = native.SessionReadOneStatusEnded
	}
	stored, stands, err := o.inLog(ctx, own.Log)
	if err != nil {
		return nil, "", err
	}
	if !stands || owed == "" && !follows(own.State, stored.Subject, o.settings.Renames.CanonicalTopic(stored.Subject)) {
		return nil, nothing, nil
	}
	found, is, err := o.referenceIn(stored.Subject, stored.Data)
	if err != nil {
		return nil, "", err
	}
	if !is || owed != "" && found.Envelope.EventID != owed {
		return nil, nothing, nil
	}
	if sees, err := o.sees(viewer, found.Present, stored.Data); err != nil || sees == nil {
		return nil, native.SessionReadOneStatusNotForYou, err
	}
	return o.event(ctx, viewer, stored, found)
}

func (o *oneCall) owed(ctx context.Context, own lists.State, viewer copies.Viewer) (eventID string, ended bool, err error) {
	named := o.asked.Copy
	if named == nil {
		return "", false, nil
	}
	if named.MailboxID != own.Mailboxes.Name {
		return "", false, &Refused{Code: native.SessionCallRefusalOtherMailbox, MailboxID: own.Mailboxes.Name}
	}
	at, reads, err := o.mailboxOf(ctx, o.store, own, named.Session)
	if err != nil || !reads {
		return "", false, err
	}
	got, err := o.copyAt(ctx, o.store, own, at, named.Seq)
	if err != nil {
		return "", false, err
	}
	entry := got.Entry
	stands, ended, err := got.stands()
	switch {
	case err != nil || !stands:
		return "", ended, err
	case entry.Body == nil || entry.Header.LogID != o.asked.LogID || entry.Header.LogSeq != o.asked.LogSeq:
		return "", false, nil
	}
	reference, is, err := o.referenceIn(entry.Body.OriginSubject, []byte(entry.Body.Body))
	if err != nil || !is {
		return "", false, err
	}
	if sees, err := o.sees(viewer, reference.Present, []byte(entry.Body.Body)); err != nil || sees == nil {
		return "", false, err
	}
	return reference.Envelope.EventID, false, nil
}

func (l copyLook) stands() (here, ended bool, err error) {
	switch {
	case l.Found == chains.Here || l.Found == chains.Foreign:
		return l.Found == chains.Here, false, nil
	case l.Found == chains.Nowhere || l.Found == chains.Unread || l.Found == chains.Below && l.ended:
		return false, true, nil
	}
	return false, false, &lists.TryAgain{Why: "the copy that names the event is unread"}
}

func follows(own lists.State, names ...string) bool {
	return hasList(own) && slices.ContainsFunc(own.NewestList.Topics, func(topic string) bool {
		return contracts.NamesGithubNamedOnlyKind(topic) && slices.ContainsFunc(names, func(name string) bool { return bus.SubjectsOverlap(topic, name) })
	})
}

func (o *oneCall) inLog(ctx context.Context, log stores.Identity) (bus.StreamValue, bool, error) {
	if !sameEntry(log, mailrules.LogPosition{LogID: o.asked.LogID, LogSeq: o.asked.LogSeq}) {
		return bus.StreamValue{}, false, nil
	}
	return o.twice(ctx, "the reference is unread in the log", func() (bus.StreamValue, error) {
		got, err := o.store.ReadLog(ctx, o.asked.LogSeq)
		if got.Info.ID != "" && got.Info.ID != log.Info.ID {
			return bus.StreamValue{}, lists.ErrChanged
		}
		return got.Value, err
	})
}

func (o *oneCall) twice(ctx context.Context, unread string, read func() (bus.StreamValue, error)) (bus.StreamValue, bool, error) {
	inTurn := func() (bus.StreamValue, error) {
		select {
		case o.oneTurn <- struct{}{}:
			defer func() { <-o.oneTurn }()
		case <-ctx.Done():
			return bus.StreamValue{}, ctx.Err()
		}
		began := o.settings.Clock.Now()
		defer func() { o.texts = append(o.texts, o.settings.Clock.Now().Sub(began)) }()
		return read()
	}
	value, err := inTurn()
	if bus.NothingStored(err) {
		if err = o.settings.Clock.Sleep(ctx, goneAgain); err == nil {
			value, err = inTurn()
		}
	}
	switch {
	case bus.NothingStored(err):
		return bus.StreamValue{}, false, nil
	case errors.Is(err, lists.ErrChanged):
		return bus.StreamValue{}, false, err
	case err != nil && !errors.Is(err, bus.ErrBrokenHeader):
		return bus.StreamValue{}, false, &lists.TryAgain{Why: unread, Err: err}
	}
	return value, true, nil
}

func (o *oneCall) referenceIn(subject string, data []byte) (cicopy.Reference, bool, error) {
	reference, found := cicopy.ReferenceIn(o.settings.Renames, subject, data)
	if found == cicopy.FormerUnknown {
		return cicopy.Reference{}, false, &lists.TryAgain{Why: "the settings do not know the former name of a repository"}
	}
	return reference, found == cicopy.Good, nil
}

func (o *oneCall) sees(viewer copies.Viewer, subject string, text []byte) ([]byte, error) {
	shown, sight := textFor(viewer, subject, subject, text)
	if sight == seesLater {
		return nil, &lists.TryAgain{Why: "the right to a CI event is unread"}
	}
	return shown, nil
}

func (o *oneCall) event(ctx context.Context, viewer copies.Viewer, stored bus.StreamValue, found cicopy.Reference) (*native.SessionMailCopy, string, error) {
	raw, stands, err := o.twice(ctx, "the CI event is unread in its store", func() (bus.StreamValue, error) { return o.store.ReadCIEvent(ctx, found.RawSequence) })
	if err != nil {
		return nil, "", err
	}
	event, is := found.Event(stored.StoredAt, raw)
	if !stands || !is {
		return nil, native.SessionReadOneStatusEnded, nil
	}
	event.Topic = stored.Subject
	text, err := json.Marshal(event)
	if err != nil {
		return nil, "", err
	}
	if text, err = o.sees(viewer, found.Present, text); err != nil || text == nil {
		return nil, native.SessionReadOneStatusNotForYou, err
	}
	header, _ := nats.DecodeHeadersMsg(stored.Header)
	frame, _ := copyrules.ReadStoredFrame(stored.Subject, stored.Data)
	copied, err := copyFrom(viewer, copyform.Message{
		LogID: o.asked.LogID, Seq: stored.Seq, StoredAt: stored.StoredAt.UnixNano(), Header: header, Frame: frame,
	}, stored.Subject, text)
	switch {
	case err != nil:
		return nil, native.SessionReadOneStatusEnded, nil
	case copied.Kind == native.SessionMailCopyKindTooLarge:
		return nil, native.SessionReadOneStatusTooLarge, nil
	}
	return &copied, native.SessionReadOneStatusMessage, nil
}
