package calls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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
		MailboxID: own.Mailboxes.Name, Session: at.Session, Read: reads, Place: numbers.PlaceFor(at.Session != c.caller.Session).Seq, Newest: newestIn(at),
		CopyState: "unread", Reservations: numbers.Refused,
	}
	first := mailrules.JudgeRefusal(facts, c.request.MailboxID, c.request.Seq, "")
	switch first.Status {
	case native.SessionRefuseStatusRefused, native.SessionRefuseStatusNotHere:
		return first.Status, nil
	case "later":
		return "", &lists.TryAgain{Why: "fan-out's row does not name the refused copy yet", Err: ErrPlaceTooHigh}
	case "full":
		return "", &lists.TryAgain{Why: "the record has no room for one more refused number"}
	}

	entry, err := c.look(ctx, own.State, at, &facts)
	if err != nil {
		return "", err
	}
	word, repeated := first.Notice, first.Status == "reserved"
	if !repeated {
		word = newID()
	}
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
	if at, err = c.keep(ctx, at, mailrules.TellRefusal(decision.Reservations, c.request.Seq)); err == nil && at.Wrote {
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
		if found.turning {
			return own, false, &lists.TryAgain{Why: "a list on the way of the refused copy is being written"}
		}
		at, reads = found.At.State, found.Here
	}
	if reads && at.RecordAt.Value.Data != nil && at.Record.MailboxID != at.Mailboxes.Name {
		at, err = c.settings.Keeper.Cut(ctx, store, at, nil)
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
	known, err := c.settings.Keeper.Names(ctx, c.store, own.Session)
	if err != nil {
		return "", err
	}
	var here []string
	if at.Session != own.Session {
		here = []string{at.Session}
	}
	return accessOf(copies.Judge(copies.Viewer{
		Reader: readerOf(own, scope, c.settings.Member, known, here), Private: c.settings.Private.List(ctx, c.conn, c.store), Move: valueOf(at.NewestList.CameBy), MayFollow: c.settings.MayFollow,
	}, entry)), nil
}

func (c *refuseCall) sent(ctx context.Context, own lists.State, entry copies.Entry) (publication, error) {
	if entry.Body != nil && entry.Header.Kind == native.SessionMailCopyKindMessage {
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
	first, _ := entry.FirstSubject(got.Value.Subject)
	project, _, _ := contracts.SubjectProject(first)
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
	stored, err := c.store.WriteRefusal(ctx, stores.WriteTimeout(ctx), c.caller.Session, c.caller.ContextID, l.word, l.record, repeated)
	if stored.Operation == stores.Stored {
		writes.DeadLetterNotice = l.word
		if l.notice != nil {
			stored, err = c.store.WriteNotice(ctx, stores.WriteTimeout(ctx), l.lane, l.word, l.notice, repeated)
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
