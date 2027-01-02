package calls

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	judgeWithin    = 5 * time.Second
	handOverWithin = 7 * time.Second
	writeRounds    = 4

	wordWrite = "write"
)

type asker struct {
	at    lists.State
	scope native.CanonicalScope
	began time.Time
}

type judgedName struct {
	replaced
	word  mailrules.ReplacementDecision
	err   error
	gives *mailrules.TakenNames
}

func (n judgedName) says(status string, err error) judgedName {
	n.word, n.err = mailrules.ReplacementDecision{Status: status}, err
	return n
}

func each[T any](ctx context.Context, items []T, do func(context.Context, T) T) []T {
	out, _ := gather(ctx, items, func(ctx context.Context, item T) (T, error) { return do(ctx, item), nil })
	return out
}

func tooLongForAKey(session string) bool { return len(session) > exchange.MaxSessionBytes }

func (c *Calls) late(by asker, within time.Duration) bool {
	return c.settings.Clock.Now().Sub(by.began) > within
}

func (c *Calls) takeOver(ctx context.Context, store *stores.Store, by asker, stated []string) (map[string]native.SessionReplaced, mailrules.Names) {
	words := make(map[string]native.SessionReplaced, len(stated))
	if held, err := c.openNames(ctx, store, by.at, stated); err != nil {
		for _, name := range stated {
			words[name] = wordOf(mailrules.ReplacementDecision{Status: native.SessionReplacedStatusTryAgain})
		}
		return words, held
	}
	var names []string
	for _, name := range stated {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	judged, kept := c.handOver(ctx, store, by, c.askLooks(ctx, store, by, c.judgeNames(ctx, store, by, names)))
	var anew []string
	for _, name := range judged {
		if name.word.Status == native.SessionReplacedStatusLater && errors.Is(name.err, lists.ErrChanged) {
			anew = append(anew, name.Session)
		}
	}
	if len(anew) != 0 {
		var again []judgedName
		again, kept = c.handOver(ctx, store, by, c.askLooks(ctx, store, by, c.judgeNames(ctx, store, by, anew)))
		judged = append(slices.DeleteFunc(judged, func(name judgedName) bool { return slices.Contains(anew, name.Session) }), again...)
	}
	said := make(map[string]mailrules.ReplacementDecision, len(judged))
	for _, name := range judged {
		said[name.Session] = name.word
	}
	for session, word := range said {
		if other, named := said[word.By]; named && word.Status == native.SessionReplacedStatusHeld {
			word = other
		}
		words[session] = wordOf(word)
	}
	return words, kept
}

func wordOf(word mailrules.ReplacementDecision) native.SessionReplaced {
	out := native.SessionReplaced{Status: word.Status, By: word.By}
	if word.Status == native.SessionReplacedStatusTryAgain {
		out.RetryAfterMs = retryAfterMs()
	}
	return out
}

func (c *Calls) judgeNames(ctx context.Context, store *stores.Store, by asker, names []string) []judgedName {
	unread := make([]judgedName, len(names))
	for i, name := range names {
		unread[i].Session = name
	}
	return each(ctx, unread, func(ctx context.Context, name judgedName) judgedName {
		if name.Session == by.at.Session || tooLongForAKey(name.Session) {
			return name.says(native.SessionReplacedStatusUnknown, nil)
		}
		if c.late(by, judgeWithin) {
			return name.says(native.SessionReplacedStatusTryAgain, nil)
		}
		read, err := c.settleReplaced(ctx, store, by.at, []string{name.Session})
		if err != nil {
			if at, unread := c.settings.Keeper.Copied(ctx, store, name.Session, by.at); unread == nil && at.NewestList.Handover == nil && proof(by.scope, at) == "other" {
				return name.says(native.SessionReplacedStatusUnknown, nil)
			}
			return name.says(native.SessionReplacedStatusTryAgain, err)
		}
		return c.judgeName(ctx, store, by, read[0])
	})
}

func (c *Calls) judgeName(ctx context.Context, store *stores.Store, by asker, read replaced) judgedName {
	name := judgedName{replaced: read}
	facts := mailrules.ReplacementFacts{
		Proof: proof(by.scope, read.At.State), Move: sideOf(readMove(ctx, store, read.Session), read.At.State),
		Asker: by.at.Session, Chain: read.End, HandoverStored: read.At.NewestList.Handover != nil,
	}
	if name.word = mailrules.JudgeReplacement(facts); name.word.Status == wordWrite {
		where, _ := c.whereabouts(ctx, read.Session)
		facts.Live, facts.PresenceUnread = where == "there", where == "unread"
		name.word = mailrules.JudgeReplacement(facts)
	}
	return name
}

func proof(scope native.CanonicalScope, of lists.State) string {
	if of.Newest == nil {
		return "none"
	}
	stated, err := scopeOf(of)
	switch {
	case err != nil:
		return "unread"
	case stated.OnBehalfOf == "" || stated.OnBehalfOf != scope.OnBehalfOf:
		return "other"
	}
	return "same"
}

func sideOf(record moveRecord, at lists.State) string {
	switch {
	case record.state == moveUnread || record.state == moveUnknown:
		return moveUnread
	case record.state == moveOpen:
		return moveOpen
	case record.leadsAway() || at.NewestList.Ended == "move":
		return "old"
	}
	return "new"
}

func (r moveRecord) leadsAway() bool { return r.state == moveClosed && !r.onNewPath }

func (c *Calls) whereabouts(ctx context.Context, session string) (where string, since int64) {
	facts, last := c.settings.Seen(ctx, session)
	if !last.IsZero() {
		since = last.UnixMilli()
	}
	return mailrules.Whereabouts(facts), since
}

func (c *Calls) askLooks(ctx context.Context, store *stores.Store, by asker, names []judgedName) []judgedName {
	return each(ctx, names, func(ctx context.Context, name judgedName) judgedName {
		if name.word.Status != native.SessionReplacedStatusLater && name.word.Status != wordWrite {
			return name
		}
		status, err := c.askLook(ctx, store, name.Session, by.at.Session)
		if err != nil {
			return name.says(native.SessionReplacedStatusTryAgain, err)
		}
		if status != "" {
			return name.says(status, nil)
		}
		return name
	})
}

func (c *Calls) askLook(ctx context.Context, store *stores.Store, session, asks string) (status string, err error) {
	for range writeRounds {
		at, stored, err := store.ReadLook(ctx, session)
		if err != nil {
			return "", c.settings.Keeper.Failed(session, "the look for the session was not read", err)
		}
		var held *mailrules.Look
		if at.Value.Data != nil {
			look := forms.Look(stored)
			held = &look
		}
		ask := mailrules.AskLook(held, asks, c.settings.Clock.Now().UnixMilli())
		if !ask.Write {
			return ask.Status, nil
		}
		if err = c.putLook(ctx, store, session, at, forms.StoredLook(stored, ask.Look)); !errors.Is(err, lists.ErrChanged) {
			return ask.Status, err
		}
	}
	return "", &lists.TryAgain{Why: "the look for the session changes again and again"}
}

func (c *Calls) putLook(ctx context.Context, store *stores.Store, session string, at stores.Record, look stores.Look) error {
	body, err := stores.EncodeLook(look)
	if err == nil {
		_, err = c.settings.Keeper.Put(ctx, store, session, at, body)
	}
	return c.failed(session, "the look for the session was not written", err)
}

func (c *Calls) failed(session, why string, err error) error {
	if err == nil {
		return nil
	}
	return c.settings.Keeper.Failed(session, why, err)
}

func (c *Calls) namesOf(ctx context.Context, store *stores.Store, session string) (mailrules.Names, error) {
	held, err := c.settings.Keeper.Names(ctx, store, session)
	return held.Names, err
}

func (c *Calls) changeNames(ctx context.Context, store *stores.Store, session string, change func(mailrules.Names) (next mailrules.Names, write bool)) error {
	for range writeRounds {
		held, err := c.settings.Keeper.Names(ctx, store, session)
		if err != nil {
			return err
		}
		next, write := change(held.Names)
		if !write {
			return nil
		}
		if _, err = c.settings.Keeper.PutNames(ctx, store, session, held, next); !errors.Is(err, lists.ErrChanged) {
			return err
		}
	}
	return &lists.TryAgain{Why: "the names of the replaced sessions change again and again"}
}

func (c *Calls) openNames(ctx context.Context, store *stores.Store, at lists.State, stated []string) (held mailrules.Names, err error) {
	var next mailrules.Names
	var out []string
	if err := c.changeNames(ctx, store, at.Session, func(names mailrules.Names) (_ mailrules.Names, write bool) {
		held = names
		next, out, write = mailrules.OpenNames(at.Session, names, at.Record.Unfinished, stated, c.settings.Clock.Now().UnixMilli())
		return next, write
	}); err != nil {
		return held, err
	}
	c.endLeftOut(ctx, store, at, at.Session, out)
	return next, nil
}

func (c *Calls) closeNames(ctx context.Context, store *stores.Store, at lists.State) (mailrules.Names, error) {
	held, err := c.settings.Keeper.Names(ctx, store, at.Session)
	if err != nil {
		return mailrules.Names{}, err
	}
	_, err = c.settings.Keeper.PutNames(ctx, store, at.Session, held, mailrules.CloseNames(held.Names, at.Newest.Number))
	return held.Names, err
}

func (c *Calls) opensLeftClosed(ctx context.Context, store *stores.Store, session, takes string) error {
	now := c.settings.Clock.Now().UnixMilli()
	held, err := c.settings.Keeper.Names(ctx, store, session)
	if err != nil || held.ClosedAt == 0 {
		return err
	}
	at, err := c.settings.Keeper.Settle(ctx, store, session, lists.Ask{})
	if err != nil || !mailrules.LeftClosed(held.Names, at.Newest, held.WrittenAt().UnixMilli(), now) {
		return err
	}
	next, out, _ := mailrules.OpenNames(session, held.Names, at.Record.Unfinished, []string{takes}, now)
	if _, err = c.settings.Keeper.PutNames(ctx, store, session, held, next); err != nil {
		return err
	}
	c.endLeftOut(ctx, store, at, session, out)
	return nil
}

func (c *Calls) addNames(ctx context.Context, store *stores.Store, reader string, taken []mailrules.TakenNames) (mailrules.NamesTaken, error) {
	var added mailrules.NamesTaken
	err := c.changeNames(ctx, store, reader, func(names mailrules.Names) (mailrules.Names, bool) {
		added = mailrules.TakeNames(reader, names, taken, nil)
		return added.Names, added.Write
	})
	return added, err
}

func namesIn(names mailrules.Names) []string {
	out := make([]string, len(names.Sessions))
	for i, name := range names.Sessions {
		out[i] = name.Session
	}
	return out
}

func (c *Calls) handOver(ctx context.Context, store *stores.Store, by asker, names []judgedName) ([]judgedName, mailrules.Names) {
	waits := func(err error) []judgedName {
		return each(ctx, names, func(_ context.Context, name judgedName) judgedName {
			if name.word.Status == wordWrite {
				return name.says(native.SessionReplacedStatusLater, err)
			}
			return name
		})
	}
	reader := by.at.Session
	kept, err := c.namesOf(ctx, store, reader)
	if err != nil || kept.ClosedAt != 0 {
		return waits(err), kept
	}

	stands := map[string]bool{reader: true}
	for _, name := range namesIn(kept) {
		stands[name] = true
	}
	given := map[string]bool{}
	for _, name := range names {
		given[name.Session] = name.word.Status == wordWrite
	}
	names = each(ctx, names, func(ctx context.Context, name judgedName) judgedName { return c.gives(ctx, store, name, given, stands) })
	var taken []mailrules.TakenNames
	for _, name := range names {
		if name.gives != nil {
			taken = append(taken, *name.gives)
		}
	}
	if len(taken) == 0 {
		return names, kept
	}
	added, err := c.addNames(ctx, store, reader, taken)
	if err != nil || !added.Open {
		return waits(err), kept
	}

	names = each(ctx, names, func(ctx context.Context, name judgedName) judgedName {
		if name.word.Status != wordWrite {
			return name
		}
		return c.handOne(ctx, store, by, name)
	})
	names = each(ctx, names, func(ctx context.Context, name judgedName) judgedName {
		if name.gives == nil || name.word.Status != native.SessionReplacedStatusHeld {
			return name
		}
		if _, end, err := c.settings.Keeper.Way(ctx, store, name.At.State); err == nil && end.End == reader {
			return name.says(native.SessionReplacedStatusTaken, nil)
		}
		return name
	})
	names = c.reopen(ctx, store, by, names)
	names = each(ctx, names, func(ctx context.Context, name judgedName) judgedName {
		if given[name.Session] && name.word.Status == native.SessionReplacedStatusTaken {
			_ = c.closesLook(ctx, store, name.At.State, reader)
		}
		return name
	})
	c.endLeftOut(ctx, store, by.at, reader, added.Out)
	return names, added.Names
}

func (c *Calls) gives(ctx context.Context, store *stores.Store, name judgedName, given, stands map[string]bool) judgedName {
	now := c.settings.Clock.Now().UnixMilli()
	switch status := name.word.Status; {
	case status == wordWrite:
		behind, err := c.closeNames(ctx, store, name.At.State)
		if err != nil {
			return name.says(native.SessionReplacedStatusLater, err)
		}
		name.gives = &mailrules.TakenNames{Session: name.Session, Since: now, Behind: behind}
	case status == native.SessionReplacedStatusHeld && given[name.word.By]:
		name.gives = &mailrules.TakenNames{Session: name.Session, Since: now}
	case status == native.SessionReplacedStatusTaken:
		behind, err := c.namesOf(ctx, store, name.Session)
		missing := !stands[name.Session] || slices.ContainsFunc(namesIn(behind), func(session string) bool { return !stands[session] })
		if err != nil || !missing {
			return name
		}
		name.gives = &mailrules.TakenNames{Session: name.Session, Since: name.At.NewestList.Handover.Since, Behind: behind, Stands: true}
	}
	return name
}

func (c *Calls) handOne(ctx context.Context, store *stores.Store, by asker, name judgedName) judgedName {
	waits := func(err error) judgedName { return name.says(native.SessionReplacedStatusLater, err) }
	if c.late(by, handOverWithin) {
		return waits(nil)
	}
	at, err := c.settings.Keeper.Settle(ctx, store, name.Session, lists.Ask{})
	if err != nil {
		return waits(err)
	}
	judged := name.At.Newest
	if at.Newest == nil || at.Newest.Number != judged.Number || at.Newest.WriteID != judged.WriteID {
		return waits(lists.ErrChanged)
	}
	if at, err = c.settings.Keeper.HandOver(ctx, store, at, by.at.Session); err != nil {
		return waits(err)
	}
	name.At.State = at
	_, end, err := c.settings.Keeper.Way(ctx, store, at)
	if err != nil || end.End != by.at.Session {
		return waits(err)
	}
	return name.says(native.SessionReplacedStatusTaken, nil)
}

func (c *Calls) reopen(ctx context.Context, store *stores.Store, by asker, names []judgedName) []judgedName {
	opens := func(name judgedName) bool {
		return name.gives != nil && name.word.Status == native.SessionReplacedStatusTaken
	}
	var back []string
	for _, name := range names {
		if opens(name) {
			back = append(append(back, name.Session), namesIn(name.gives.Behind)...)
		}
	}
	if len(back) == 0 {
		return names
	}
	err := c.settings.Keeper.ReopenAt(ctx, store, by.at, by.at.Session, back)
	if err == nil {
		return names
	}
	return each(ctx, names, func(_ context.Context, name judgedName) judgedName {
		if opens(name) {
			return name.says(native.SessionReplacedStatusTryAgain, err)
		}
		return name
	})
}

func (c *Calls) endLeftOut(ctx context.Context, store *stores.Store, beside lists.State, reader string, out []string) {
	type leftOut struct {
		session string
		err     error
	}
	ends := make([]leftOut, len(out))
	for i, session := range out {
		ends[i].session = session
	}
	var ended []string
	for _, one := range each(ctx, ends, func(ctx context.Context, one leftOut) leftOut {
		one.err = c.endHandover(ctx, store, one.session, reader)
		return one
	}) {
		if one.err != nil {
			c.settings.Found(LeftOutStays, one.session)
			continue
		}
		ended = append(ended, one.session)
	}
	if len(ended) == 0 {
		return
	}
	if err := c.settings.Keeper.DropAt(ctx, store, beside, reader, ended); err != nil {
		c.settings.Found(LeftOutStays, ended[0])
	}
}

func (c *Calls) endHandover(ctx context.Context, store *stores.Store, session, reader string) error {
	at, err := c.settings.Keeper.Settle(ctx, store, session, lists.Ask{})
	if err != nil || at.NewestList.Handover == nil {
		return err
	}
	if _, end, err := c.settings.Keeper.Way(ctx, store, at); err != nil || end.End != reader {
		return err
	}
	list, next := at.NewestList, *lastEntry(at, mailrules.ListRights{})
	next.Kind, next.Topics, next.WriteID, next.FirstWrite = kindOwnEnd, nil, "", ""
	_, err = c.settings.Keeper.Write(ctx, store, at, lists.Next{
		List: forms.Body(&list, next, forms.Author{Scope: list.Scope, RestsOn: list.RestsOn}), Kind: kindOwnEnd, Why: lists.Change,
	})
	return err
}
