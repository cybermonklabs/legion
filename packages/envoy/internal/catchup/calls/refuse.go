package calls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const refusalWriteWithin = 3 * time.Second

// Refuse notes that a session's host can never take one copy, leaves a record for the operator and tells the sender. It
// answers refused only once both stand. Until then each repeat sends them again under the word that the session's record
// keeps, so the log takes each of them once. The notice does not name the session, since whoever publishes to a topic
// need not know who follows it.
func (c *Calls) Refuse(ctx context.Context, conn *nats.Conn, caller Caller, request native.SessionRefuseRequest) (native.SessionRefuseResult, error) {
	store, err := stores.New(conn, c.settings.Places, stores.Refuse)
	if err != nil {
		return native.SessionRefuseResult{}, err
	}
	call := &refuseCall{Calls: c, store: store, conn: conn, caller: caller, request: request}
	return readAnew(func() (native.SessionRefuseResult, error) {
		status, err := call.try(ctx)
		return native.SessionRefuseResult{Status: status}, err
	})
}

type refuseCall struct {
	*Calls
	store   *stores.Store
	conn    *nats.Conn
	caller  Caller
	request native.SessionRefuseRequest
}

func (c *refuseCall) try(ctx context.Context) (string, error) {
	own, err := c.settings.Keeper.Finished(ctx, c.store, c.caller.Session, nil)
	if err != nil {
		return "", err
	}
	if c.request.MailboxID != own.Mailboxes.Name {
		return "", &Refused{Code: native.SessionCallRefusalOtherMailbox, MailboxID: own.Mailboxes.Name}
	}
	at, reads, err := c.mailboxOf(ctx, c.store, own.State, c.request.Session)
	if err != nil {
		return "", err
	}
	numbers, err := forms.Numbers(at.Session, at.Record)
	if err != nil {
		return "", err
	}
	facts := mailrules.RefusalFacts{
		MailboxID: own.Mailboxes.Name, Session: at.Session, Read: reads, Place: numbers.Place.Seq, Newest: newestIn(at),
		CopyState: "unread", Reservations: numbers.Refused,
	}
	if at.Session != c.caller.Session {
		facts.Place = max(facts.Place, numbers.OthersPlace.Seq)
	}
	first := mailrules.JudgeRefusal(facts, c.request.MailboxID, c.request.Seq, "")
	switch first.Status {
	case native.SessionRefuseStatusRefused, native.SessionRefuseStatusNotHere:
		return first.Status, nil
	case "later":
		return "", &lists.TryAgain{Why: "fan-out's row does not name the refused copy yet"}
	case "read":
		best := facts
		best.CopyState, best.CopySession, best.Visibility = "present", at.Session, "allow"
		if mailrules.JudgeRefusal(best, c.request.MailboxID, c.request.Seq, "").Status == "later" {
			return "", &lists.TryAgain{Why: "the record has no room for one more refused number"}
		}
	}

	entry, err := c.look(ctx, own.State, at, &facts)
	if err != nil {
		return "", err
	}
	word, repeated := first.Notice, first.Status == "reserved"
	if !repeated {
		word = newID()
	}
	facts.Reservations = slices.DeleteFunc(slices.Clone(numbers.Refused), func(saved mailrules.RefusalReservation) bool { return saved.Seq == c.request.Seq })
	decision := mailrules.JudgeRefusal(facts, c.request.MailboxID, c.request.Seq, word)
	switch decision.Status {
	case native.SessionRefuseStatusNotHere:
		return decision.Status, nil
	case "later":
		return "", &lists.TryAgain{Why: "the refused copy cannot be judged now"}
	}

	sent, err := c.sent(ctx, own.State, entry)
	if err != nil {
		return "", err
	}
	letters, err := c.lettersOf(own.State, entry, sent, word)
	if err != nil {
		return "", err
	}
	if !repeated {
		if at, err = c.keep(ctx, at, decision.Reservations); err != nil {
			return "", err
		}
	}
	if err := c.send(ctx, letters, repeated); err != nil {
		return "", err
	}
	decision.Reservations[len(decision.Reservations)-1].Told = true
	if _, err := c.keep(ctx, at, decision.Reservations); err == nil {
		c.settings.Copies(Rejected, 1)
	}
	return native.SessionRefuseStatusRefused, nil
}

func (c *Calls) mailboxOf(ctx context.Context, store *stores.Store, own lists.State, session string) (at lists.State, reads bool, err error) {
	at, reads = own, readsItsOwn(own)
	if session != own.Session {
		if !slices.Contains(own.Record.Unfinished, session) {
			return own, false, nil
		}
		found, err := c.readReplaced(ctx, store, own, session)
		if err != nil {
			return own, false, err
		}
		at, reads = found.At.State, found.Here
	}
	if reads && at.RecordAt.Value.Data != nil && at.Record.MailboxID != at.Mailboxes.Name {
		at, err = c.settings.Keeper.Cut(ctx, store, at, nil, nil)
	}
	return at, reads, err
}

func (c *Calls) copyAt(ctx context.Context, store *stores.Store, own, at lists.State, seq uint64) (entry copies.Entry, found chains.Found, ended bool, err error) {
	page := store.OpenMailboxPage(own.Mailboxes)
	entry, found = c.settings.Walker.One(ctx, page, at.Session, seq)
	closed, err := page.Close(ctx)
	if errors.Is(err, bus.ErrStreamIdentityChanged) {
		err = fmt.Errorf("%w: %w", lists.ErrChanged, err)
	}
	if err == nil && found == chains.Below {
		ended, _ = hasEnded(c.settings.Clock.Now().UnixMilli(), seq, chains.Index(at.Row, at.Mailboxes), at.Row, closed.Info)
	}
	return entry, found, ended, err
}

func (c *refuseCall) look(ctx context.Context, own, at lists.State, facts *mailrules.RefusalFacts) (copies.Entry, error) {
	entry, found, ended, err := c.copyAt(ctx, c.store, own, at, c.request.Seq)
	if err != nil {
		return entry, err
	}
	facts.CopyState = ""
	switch {
	case ended:
		facts.CopyState = "ended"
	case found == chains.Foreign:
		facts.CopyState = "present"
	case found == chains.Here:
		facts.CopyState, facts.CopySession = "present", entry.Session
		facts.Visibility, err = c.visibility(ctx, own, at, entry)
	}
	return entry, err
}

func (c *refuseCall) visibility(ctx context.Context, own, at lists.State, entry copies.Entry) (string, error) {
	if entry.Gap != nil {
		return "deny", nil
	}
	scope, err := scopeOf(own)
	if err != nil {
		return "", &lists.TryAgain{Why: "the rights of the last list are unread", Err: err}
	}
	_, names, err := c.store.ReadReplaced(ctx, own.Session)
	if err != nil {
		return "", err
	}
	reader := visible.ReaderOf(own.Session, scope, visible.LimitedMember)
	reader.Replaced = slices.Clone(own.Record.Unfinished)
	for _, name := range names.Sessions {
		reader.Replaced = append(reader.Replaced, name.Session)
	}
	private, channels := c.settings.Private.Look(ctx, c.conn, c.store)
	return accessOf(copies.Judge(copies.Viewer{
		Reader: reader, Private: private, Channels: channels, Move: valueOf(at.NewestList.CameBy), MayFollow: c.settings.MayFollow,
	}, entry)), nil
}

func (c *refuseCall) sent(ctx context.Context, own lists.State, entry copies.Entry) (publication, error) {
	if entry.Body != nil && entry.Header.Kind == native.CopyKindMessage {
		return publicationOf(entry.Body.OriginProject, entry.Body.OriginSubject, []byte(entry.Body.Body)), nil
	}
	if entry.Header.LogID != own.Log.Name {
		return publication{}, nil
	}
	got, err := c.store.ReadLog(ctx, entry.Header.LogSeq)
	switch {
	case got.Info.ID != "" && got.Info.ID != own.Log.Info.ID:
		return publication{}, lists.ErrChanged
	case errors.Is(err, bus.ErrNoMessage) && entry.Header.LogSeq < got.Info.State.FirstSeq:
		return publication{}, nil
	case err != nil:
		return publication{}, &lists.TryAgain{Why: "the refused message was not read in the log", Err: err}
	}
	project, _, _ := contracts.SubjectProject(got.Value.Subject)
	if entry.Body != nil {
		project = entry.Body.OriginProject
	}
	return publicationOf(project, got.Value.Subject, got.Value.Data), nil
}

type letters struct {
	publication
	word   string
	record []byte
	notice []byte
}

func (c *refuseCall) lettersOf(own lists.State, entry copies.Entry, sent publication, word string) (letters, error) {
	out := letters{publication: sent, word: word}
	reason := c.request.Reason.DeadLetterReason
	var err error
	if out.record, err = native.EncodeDeadLetter(recordOf(c.caller, own.Mailboxes.Info.ID, entry, sent, reason)); err != nil {
		return out, err
	}
	if sent.sender != "" {
		out.notice, err = json.Marshal(noticeOf(word, sent, reason, c.settings.Clock.Now()))
	}
	return out, err
}

func (c *refuseCall) send(ctx context.Context, l letters, repeated bool) error {
	writes := mailrules.RefusalWrites{Reservation: mailrules.RefusalReservation{Seq: c.request.Seq, Notice: l.word}}
	stored, err := c.store.WriteRefusal(ctx, writeWithin(ctx), c.caller.Session, c.caller.ContextID, l.word, l.record, repeated)
	if stored.Operation == stores.Stored {
		writes.DeadLetterNotice = l.word
		if l.notice != nil {
			stored, err = c.store.WriteNotice(ctx, writeWithin(ctx), l.project, l.sender, l.word, l.notice, repeated)
		}
		if stored.Operation == stores.Stored {
			writes.SenderNotice = l.word
		}
	}
	if mailrules.FinishRefusal(writes) != native.SessionRefuseStatusRefused {
		return &lists.TryAgain{Why: "the record of the refusal or its notice is not stored", Err: err}
	}
	return nil
}

func (c *refuseCall) keep(ctx context.Context, at lists.State, refused []mailrules.RefusalReservation) (lists.State, error) {
	return c.settings.Keeper.Note(ctx, c.store, at, func(record *stores.Session) error {
		return changeNumbers(at.Session, record, func(numbers *mailrules.MailboxNumbers) { numbers.Refused = refused })
	})
}

func writeWithin(ctx context.Context) time.Duration {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return refusalWriteWithin
	}
	return min(refusalWriteWithin, time.Until(deadline)/2)
}
