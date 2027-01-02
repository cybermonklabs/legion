package calls

import (
	"context"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (c *listCall) wakes(ctx context.Context, at lists.State, behind []string) (lists.State, error) {
	_, end, err := c.settings.Keeper.Way(ctx, c.store, at)
	if err != nil {
		return at, err
	}
	numbers, err := forms.Numbers(at.Session, at.Record)
	if err != nil {
		return at, c.failed(at.Session, "the session's record is not readable", err)
	}
	var handled mailrules.LogPosition
	if end.End != "" {
		if handled, err = c.handledBy(ctx, end.End, at.Log); err != nil {
			return at, err
		}
	}
	edit := func(record *stores.Session) error {
		forms.PutUnfinished(record, behind)
		return changeNumbers(at.Session, record, func(numbers *mailrules.MailboxNumbers) {
			notesFormer(at.Log, numbers, handled)
		})
	}
	gap := mailrules.WayGap{Session: at.Session, Kind: native.SessionMailGapKindWentTo, To: end.End}
	var next lists.State
	if end.End == "" || mailrules.WayGapNoted(numbers.Gaps, gap, at.Session) {
		next, err = c.settings.Keeper.Note(ctx, c.store, at, edit)
	} else {
		next, err = c.settings.Keeper.NoteGap(ctx, c.store, at, mailrules.Gap{
			Kind: gap.Kind, Session: at.Session, MailboxID: at.Mailboxes.Name, Since: at.NewestList.Handover.Since, To: gap.To,
		}, edit)
	}
	if err != nil {
		return at, err
	}
	next.Gap = at.Gap
	if end.End == "" {
		return next, nil
	}
	return next, c.looksForFormer(ctx, at, end.End)
}

func notesFormer(log stores.Identity, numbers *mailrules.MailboxNumbers, handled mailrules.LogPosition) {
	now := numbersUnder(log, *numbers, log.Name)
	if noted := mailrules.NoteFormerHandled(now, handled); noted.FormerHandled != now.FormerHandled {
		numbers.FormerHandled = noted.FormerHandled
	}
}

func (c *listCall) handledBy(ctx context.Context, reader string, log stores.Identity) (mailrules.LogPosition, error) {
	_, record, err := c.store.ReadSession(ctx, reader)
	if err != nil {
		return mailrules.LogPosition{}, c.failed(reader, "the record of the former reader was not read", err)
	}
	handled, err := forms.HandledThrough(record, log)
	return handled, c.failed(reader, "the record of the former reader is not readable", err)
}

func (c *listCall) looksForFormer(ctx context.Context, at lists.State, former string) error {
	lookAt, stored, err := c.store.ReadLook(ctx, at.Session)
	if err != nil {
		return c.failed(at.Session, "the look for the session was not read", err)
	}
	var held *mailrules.Look
	if lookAt.Value.Data != nil {
		look := forms.Look(stored)
		held = &look
	}
	next := mailrules.WakingLook(held, former, *at.Newest, c.settings.Clock.Now().UnixMilli())
	if held != nil && held.Over == next.Over && held.Former == next.Former && slices.Equal(held.Sessions(), next.Sessions()) {
		return nil
	}
	return c.putLook(ctx, c.store, at.Session, lookAt, forms.StoredLook(stored, next))
}
