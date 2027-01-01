package calls

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const judgedAtOnce = 4

// Followed is what a heartbeat has read of the sessions that its session replaced.
type Followed struct {
	at       lists.State
	read     []replaced
	finished map[string]bool
}

func says(last *mailrules.ListEntry, read []replaced, finished map[string]bool) map[string]bool {
	if mailrules.KeepsNames(last) {
		return nil
	}
	look := maps.Clone(finished)
	for _, each := range read {
		if each.End.End == "" {
			delete(look, each.Session)
		}
	}
	return look
}

// FollowUp ends the look of a heartbeat at the unfinished names, after its answer has gone out. It asks for the mail of
// a session whose way leads nowhere, and notes in one write which names can go. It judges only a few such sessions at
// once, those first that an earlier look has noted. One that leads to the session leaves only once the session's names say
// so, or where they are full of newer ones. Whatever fails stays as it is and comes again with a heartbeat.
func (c *Calls) FollowUp(ctx context.Context, conns stores.Conns, read *Followed) error {
	if read == nil {
		return nil
	}
	store, err := stores.New(conns, c.settings.Places, stores.HeartbeatMail, new(bus.LeaderAsks))
	if err != nil {
		return err
	}
	look := c.mayLeave(ctx, store, read.at.Session, read.read, says(read.at.Newest, read.read, read.finished))
	noted := map[string]bool{}
	if group := read.at.Record.Leaving; group != nil {
		for _, place := range group.At {
			if place < len(read.at.Record.Unfinished) {
				noted[read.at.Record.Unfinished[place]] = true
			}
		}
	}
	first := slices.Clone(read.read)
	slices.SortStableFunc(first, func(a, b replaced) int {
		switch {
		case noted[a.Session] == noted[b.Session]:
			return 0
		case noted[a.Session]:
			return -1
		}
		return 1
	})
	gone, judging := c.judgeLost(ctx, store, read.at, first, judgedAtOnce)
	for _, name := range gone {
		look[name] = true
	}
	next := read.at.Record
	if !forms.LeaveUnfinished(&next, look, c.settings.Clock.Now().UnixMilli()) {
		return judging
	}
	_, err = c.settings.Keeper.Note(ctx, store, read.at, func(record *stores.Session) error {
		record.Unfinished, record.Leaving = next.Unfinished, next.Leaving
		return nil
	})
	return errors.Join(judging, err)
}

func (c *Calls) judgeLost(ctx context.Context, store *stores.Store, at lists.State, read []replaced, atMost int) (gone []string, err error) {
	lost := slices.DeleteFunc(slices.Clone(read), func(each replaced) bool { return each.End.End != "" })
	if len(lost) == 0 || at.Newest == nil || at.Newest.Kind != kindList {
		return nil, nil
	}
	scope, err := scopeOf(at)
	if err != nil {
		return nil, err
	}
	kept, err := c.namesOf(ctx, store, at.Session)
	if err != nil {
		return nil, err
	}
	back := map[string]bool{}
	for _, name := range kept.Sessions {
		back[name.Session] = name.BackBy != 0
	}
	by := asker{at: at, scope: scope, began: c.settings.Clock.Now()}
	var names []judgedName
	for _, each := range lost {
		if back[each.Session] {
			gone = append(gone, each.Session)
		} else if len(names) < atMost {
			names = append(names, judgedName{replaced: each})
		}
	}
	names = each(ctx, names, func(ctx context.Context, name judgedName) judgedName {
		_, stored, err := store.ReadLook(ctx, name.Session)
		if err != nil {
			return name.says(native.SessionReplacedStatusTryAgain, c.failed(name.Session, "the look for the session was not read", err))
		}
		if slices.Contains(forms.Look(stored).Sessions(), at.Session) {
			return name.says(native.SessionReplacedStatusLater, nil)
		}
		return c.judgeName(ctx, store, by, name.replaced)
	})
	var failed []error
	for _, name := range c.askLooks(ctx, store, by, names) {
		failed = append(failed, name.err)
		switch name.word.Status {
		case native.SessionReplacedStatusUnknown, native.SessionReplacedStatusLater, wordWrite:
			gone = append(gone, name.Session)
		}
	}
	return gone, errors.Join(failed...)
}

// NamesStand asks for the mail of each session that session has replaced and whose way leads nowhere, unless a move led
// that one back. It is for the renewal of the list of session, which goes through all names and not only the unfinished
// ones, and of these names. Where a handover of session was renewed, it ends that one if the session that it leads to had
// left it out. An ended session asks for nothing.
func (c *Calls) NamesStand(ctx context.Context, store *stores.Store, session string) error {
	own, err := c.settings.Keeper.Finished(ctx, store, session, nil)
	if err != nil {
		return err
	}
	if own.Newest != nil && own.Newest.Kind == kindHandover {
		return c.endsOwn(ctx, store, own.State)
	}
	if own.Newest == nil || own.Newest.Kind != kindList {
		return nil
	}
	kept, err := c.namesOf(ctx, store, session)
	if err != nil {
		return err
	}
	names := make([]judgedName, len(kept.Sessions))
	for i, name := range kept.Sessions {
		names[i].Session = name.Session
	}
	var read []replaced
	var failed []error
	for _, name := range each(ctx, names, func(ctx context.Context, name judgedName) judgedName {
		found, err := c.settleReplaced(ctx, store, own.State, []string{name.Session})
		if err != nil {
			return name.says(native.SessionReplacedStatusTryAgain, err)
		}
		return judgedName{replaced: found[0]}
	}) {
		if name.err != nil {
			failed = append(failed, name.err)
			continue
		}
		read = append(read, name.replaced)
	}
	_, err = c.judgeLost(ctx, store, own.State, read, len(read))
	return errors.Join(append(failed, err)...)
}

func (c *Calls) endsOwn(ctx context.Context, store *stores.Store, own lists.State) error {
	_, end, err := c.settings.Keeper.Way(ctx, store, own)
	if err != nil || end.End == "" {
		return err
	}
	kept, err := c.namesOf(ctx, store, end.End)
	if err != nil {
		return err
	}
	c.endLeftOut(ctx, store, own, end.End, mailrules.LeftOutOf(kept, []string{own.Session}))
	return nil
}

// GoThrough takes the open look for the mail of session one step further, if there is one: it waits, gives the mail to
// the first one that has asked and is there, or ends once the mail leads somewhere. Another writer that was first is no
// error, since the next pass goes on from there.
func (c *Calls) GoThrough(ctx context.Context, store *stores.Store, session string) error {
	err := c.goThrough(ctx, store, session)
	if overtaken(err) {
		return nil
	}
	return err
}

func (c *Calls) goThrough(ctx context.Context, store *stores.Store, session string) error {
	at, stored, err := store.ReadLook(ctx, session)
	if err != nil {
		return c.failed(session, "the look for the session was not read", err)
	}
	if at.Value.Data == nil {
		return nil
	}
	own, unread := c.settings.Keeper.Settle(ctx, store, session, lists.Ask{})
	if unread != nil {
		own = lists.State{Session: session}
	}
	record := readMove(ctx, store, session)
	facts := c.lookFacts(ctx, store, at, forms.Look(stored), own, record, unread == nil)
	decision := mailrules.JudgeLook(facts)
	if decision.Reader != "" {
		if err := c.opensLeftClosed(ctx, store, decision.Reader, session); err != nil {
			return err
		}
	}
	switch decision.Do {
	case "end":
		if decision.Reader != "" {
			if stands, err := c.bringNames(ctx, store, own, decision.Reader); err != nil || !stands {
				return err
			}
		}
		return c.endLook(ctx, store, at, facts.Look, own, record, decision)
	case "hand_over":
		return c.giveTo(ctx, store, own, decision.Reader)
	default:
		if decision.Again {
			return errors.Join(unread, c.putLook(ctx, store, session, at, stored))
		}
		return unread
	}
}

func (c *Calls) lookFacts(ctx context.Context, store *stores.Store, at stores.Record, look mailrules.Look, own lists.State, record moveRecord, read bool) mailrules.LookFacts {
	facts := mailrules.LookFacts{
		Now: c.settings.Clock.Now().UnixMilli(), WrittenAt: at.Value.StoredAt.UnixMilli(), Look: look,
		Move: record.state, OldPath: record.leadsAway(),
	}
	asked := make([]mailrules.LookAsker, len(look.Sessions()))
	for i, session := range look.Sessions() {
		asked[i].Session = session
	}
	facts.Askers = each(ctx, asked, func(ctx context.Context, one mailrules.LookAsker) mailrules.LookAsker {
		return c.lookAsker(ctx, store, own, one.Session)
	})
	if !read {
		return facts
	}
	facts.LastRead, facts.Last = true, own.Newest
	if _, end, err := c.settings.Keeper.Way(ctx, store, own); err == nil {
		facts.Way = end
	}
	facts.Where, facts.GoneSince = c.whereabouts(ctx, own.Session)
	return facts
}

func (c *Calls) lookAsker(ctx context.Context, store *stores.Store, of lists.State, session string) mailrules.LookAsker {
	out := mailrules.LookAsker{Session: session, Where: "unread", Kept: true}
	at, err := c.settings.Keeper.Finished(ctx, store, session, nil)
	if err != nil {
		return out
	}
	_, end, err := c.settings.Keeper.Way(ctx, store, at.State)
	if err != nil {
		return out
	}
	kept := at.RecordAt.Value.Data != nil
	if end.End != "" {
		if at, err = c.settings.Keeper.Finished(ctx, store, end.End, nil); err != nil {
			return out
		}
		kept = kept || at.RecordAt.Value.Data != nil
	}
	out.Way, out.Kept = end, kept
	out.Other = !ofOnePerson(at.State, of)
	if end.Nowhere || out.Other || sideOf(readMove(ctx, store, at.Session), at.State) != "new" {
		return out
	}
	out.Where, _ = c.whereabouts(ctx, at.Session)
	return out
}

func ofOnePerson(reader, replaced lists.State) bool {
	scope, err := scopeOf(reader)
	return err == nil && proof(scope, replaced) == "same"
}

func (c *Calls) giveTo(ctx context.Context, store *stores.Store, own lists.State, reader string) error {
	at, err := c.settings.Keeper.Settle(ctx, store, reader, lists.Ask{})
	if err != nil {
		return err
	}
	name := judgedName{replaced: replaced{Session: own.Session, At: lists.Reading{State: own}}}
	names, _ := c.handOver(ctx, store, asker{at: at, began: c.settings.Clock.Now()}, []judgedName{name.says(wordWrite, nil)})
	return names[0].err
}

func (c *Calls) bringNames(ctx context.Context, store *stores.Store, own lists.State, reader string) (stands bool, err error) {
	behind, err := c.namesOf(ctx, store, own.Session)
	if err != nil {
		return false, err
	}
	added, err := c.addNames(ctx, store, reader, []mailrules.TakenNames{{
		Session: own.Session, Since: own.NewestList.Handover.Since, Behind: behind, Stands: true,
	}})
	if err != nil || !added.Open {
		return false, err
	}
	if err := c.settings.Keeper.ReopenAt(ctx, store, own, reader, append([]string{own.Session}, namesIn(behind)...)); err != nil {
		return false, err
	}
	c.endLeftOut(ctx, store, own, reader, added.Out)
	return true, nil
}

func (c *Calls) closesLook(ctx context.Context, store *stores.Store, own lists.State, reader string) error {
	at, stored, err := store.ReadLook(ctx, own.Session)
	if err != nil {
		return c.failed(own.Session, "the look for the session was not read", err)
	}
	if at.Value.Data == nil {
		return nil
	}
	look := forms.Look(stored)
	if !look.Former && slices.Equal(look.Sessions(), []string{reader}) {
		return c.settings.Keeper.Delete(ctx, store, own.Session, at)
	}
	record := readMove(ctx, store, own.Session)
	decision := mailrules.JudgeLook(c.lookFacts(ctx, store, at, look, own, record, true))
	if decision.Do != "end" || decision.Reader != reader {
		return nil
	}
	return c.endLook(ctx, store, at, look, own, record, decision)
}

func (c *Calls) endLook(ctx context.Context, store *stores.Store, at stores.Record, look mailrules.Look, own lists.State, record moveRecord, decision mailrules.LookDecision) error {
	for _, gap := range decision.Gaps {
		if err := c.noteWay(ctx, store, look, own, gap); err != nil {
			return err
		}
		if !decision.Back {
			continue
		}
		change := max(record.change, valueOf(own.NewestList.LeftBy))
		if err := c.changeNames(ctx, store, gap.Session, func(names mailrules.Names) (mailrules.Names, bool) {
			return mailrules.NamesWentBack(names, change, []string{own.Session})
		}); err != nil {
			return err
		}
	}
	return c.settings.Keeper.Delete(ctx, store, own.Session, at)
}

func (c *Calls) noteWay(ctx context.Context, store *stores.Store, look mailrules.Look, own lists.State, gap mailrules.WayGap) error {
	at, err := c.settings.Keeper.Settle(ctx, store, gap.Session, lists.Ask{})
	if err != nil {
		return err
	}
	if gap.Kind == native.SessionMailGapKindWentBack {
		_, err = c.settings.Keeper.NoteWentBack(ctx, store, at, own.Session, look.Since)
		return err
	}
	if gap.Kind == native.SessionMailGapKindWentTo && !ofOnePerson(at, own) {
		gap.Kind, gap.To, gap.Since = native.SessionMailGapKindLost, "", look.Since
	}
	numbers, err := forms.Numbers(at.Session, at.Record)
	if err != nil {
		return c.failed(at.Session, "the session's record is not readable", err)
	}
	if mailrules.WayGapNoted(numbers.Gaps, gap, own.Session) {
		return nil
	}
	next := mailrules.Gap{Kind: gap.Kind, Session: own.Session, MailboxID: at.Mailboxes.Name, Since: look.Since, To: gap.To}
	switch gap.Kind {
	case native.SessionMailGapKindLost:
		next.Session, next.Since = at.Session, gap.Since
	case native.SessionMailGapKindWentTo:
		next.Since = own.NewestList.Handover.Since
	}
	_, err = c.settings.Keeper.NoteGap(ctx, store, at, next, nil)
	return err
}
