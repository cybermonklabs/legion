package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (m *newsModel) credits(row *newsModelRow, rec *newsModelRecord, carried []byte) ([]newsModelLink, map[int]bool) {
	m.t.Helper()
	var news record.DeliveryNews
	if err := json.Unmarshal(carried, &news); err != nil {
		m.fail("decode the copy %s a delivery of the %s holds: %v", carried, row.name, err)
	}
	gen, treeGen := m.gens(row)
	var links []newsModelLink
	for _, item := range news.Items {
		if item.Issue == row.issue && item.Audience == row.audience && item.Agent == rec.agent && item.Step == record.DesignStepSpec &&
			item.Generation == gen && item.TreeGeneration == treeGen {
			links = append(links, newsModelLinkOf(item))
		}
	}
	opens := map[int]bool{}
	for _, opening := range news.Openings {
		if opening.Issue == row.issue && opening.Audience == row.audience && opening.Agent == rec.agent && !opening.Closed &&
			opening.Generation == gen && opening.TreeGeneration == treeGen {
			opens[opening.Seq] = true
		}
	}
	return links, opens
}

func (m *newsModel) standing(row *newsModelRow, rec *newsModelRecord, stored map[claim.Token]*supervise.Delivery) ([]newsModelLink, map[int]bool) {
	m.t.Helper()
	var links []newsModelLink
	opens := map[int]bool{}
	for _, a := range row.agents {
		if a.machine == nil {
			continue
		}
		d := stored[a.token]
		if d == nil || d.ConfirmedAt.IsZero() || d.Ran || len(d.Carried) == 0 {
			continue
		}
		credited, opened := m.credits(row, rec, d.Carried)
		links = append(links, credited...)
		maps.Copy(opens, opened)
	}
	return links, opens
}

func (m *newsModel) owesOpening(rec *newsModelRecord, opens map[int]bool) bool {
	return !rec.told[rec.openSeq] && !rec.cleared[rec.openSeq] && !opens[rec.openSeq]
}

func (m *newsModel) drain() {
	m.t.Helper()
	for _, w := range m.claims.drain() {
		m.endInherited(w)
		a := m.agentOf(w.token)
		if a == nil {
			continue
		}
		if w.delivery == nil {
			a.carried = nil
			continue
		}
		d, row := *w.delivery, a.row
		// A confirmed copy is what the claim store credits, so each write of one is checked; an unconfirmed copy is
		// checked when it changes.
		if len(d.Carried) > 0 && (!bytes.Equal(d.Carried, a.carried) || !d.ConfirmedAt.IsZero()) {
			if p := row.prompts[d.ID]; p != nil {
				if why := m.namesExactly(row, p, d.Carried); why != "" && (!d.ConfirmedAt.IsZero() || !m.acknowledgedEarlierSend(a, d)) {
					m.fail("invariant 1: the copy the claim store holds of the %s's prompt %s (confirmed %t) is not the news that prompt carried, nor an earlier send's copy that no confirmation can credit: %s",
						a.name, d.ID, !d.ConfirmedAt.IsZero(), why)
				}
			}
		}
		a.carried = d.Carried
		if d.ConfirmedAt.IsZero() || !d.Ran || len(d.Carried) == 0 {
			continue
		}
		a.finalized[d.ID] = true
		for _, rec := range row.records {
			links, opens := m.credits(row, rec, d.Carried)
			rec.final = append(rec.final, links...)
			if opens[rec.openSeq] {
				rec.cleared[rec.openSeq] = true
			}
		}
	}
}

// acknowledgedEarlierSend says whether an unconfirmed delivery's copy is that of an earlier send of it, with other news,
// to the process that got its newest send. Supervise keeps the copy of the prompt the shim acknowledged until a
// confirmation credits what the shim holds, and a shim that got two sends with other news holds no copy a confirmation
// credits (shimCopy, ShimRecord), so that copy is never credited.
func (m *newsModel) acknowledgedEarlierSend(a *newsModelAgent, d supervise.Delivery) bool {
	sends := a.row.sends[d.ID]
	if !a.lost[d.ID] || len(sends) < 2 || (d.ShimRecord.Known && sameNewsModelNews(d.ShimRecord.News, d.Carried)) {
		return false
	}
	newest := sends[len(sends)-1]
	for _, p := range sends[:len(sends)-1] {
		if p.process == newest.process && m.namesExactly(a.row, p, d.Carried) == "" {
			return true
		}
	}
	return false
}

func (m *newsModel) endInherited(w newsModelWrite) {
	for _, row := range m.rows() {
		for _, rec := range row.records {
			in := rec.inherited
			if in == nil {
				continue
			}
			given := false
			in.credits = slices.DeleteFunc(in.credits, func(credit newsModelInheritedCredit) bool {
				d := w.delivery
				if credit.token != w.token {
					return false
				}
				confirmed := d != nil && !d.ConfirmedAt.IsZero() && d.ConfirmedAt.Sub(credit.confirmedAt).Abs() < time.Microsecond
				switch {
				case confirmed && !d.Ran:
					return false
				case confirmed && len(d.Carried) > 0:
					in.base, _ = newsModelClosure(in.base, credit.links)
					in.told = in.told || credit.opens[in.seq]
				default:
					given = true
				}
				return true
			})
			if given {
				rec.start()
			}
			if len(in.credits) == 0 {
				rec.inherited = nil
			}
		}
	}
}

func (m *newsModel) truth(rec *newsModelRecord, prompts []*newsModelPrompt, closed bool) int {
	var links []newsModelLink
	for _, p := range prompts {
		links = append(links, p.pairs...)
	}
	took := rec.base
	for moved := true; moved; {
		moved = false
		if reached, _ := newsModelClosure(took, links); reached != took {
			took, moved = reached, true
		}
		for closed && took < m.latest && m.decisionOnly[took+1] {
			took, moved = took+1, true
		}
	}
	return took
}

func (m *newsModel) owes(rec *newsModelRecord, prompts []*newsModelPrompt) bool {
	if rec.told[rec.openSeq] {
		return false
	}
	for _, p := range prompts {
		if p.opening == rec.openSeq {
			return false
		}
	}
	return true
}

func (m *newsModel) lagging(a *newsModelAgent, stored map[claim.Token]*supervise.Delivery) bool {
	m.t.Helper()
	if a.machine == nil {
		return false
	}
	held := storedFrom(stored[a.token])
	behind := a.behind != nil
	if behind {
		if held == *a.behind {
			return true
		}
		a.behind = nil
	}
	machine := storedFrom(a.machine.Claim().Pending)
	if held == machine {
		return false
	}
	if a.token != m.claims.refusing {
		m.fail("the claim store lags the %s's claim, whose writes it never refuses: the store holds %+v, and the claim's machine holds %+v",
			a.name, held, machine)
	}
	if !a.lagged && !behind && m.claims.spentCount() == m.spent {
		m.fail("the claim store lags the %s's claim, and none of its writes was refused since the last check, at which it did not lag: the store holds %+v, and the claim's machine holds %+v",
			a.name, held, machine)
	}
	return true
}

func (m *newsModel) check() {
	m.t.Helper()
	m.drain()
	for _, a := range m.agents() {
		if a.turn == "" || a.machine == nil || a.superseded[a.turn] {
			continue
		}
		p := a.machine.Claim().Pending
		if p != nil && p.ID == a.turn {
			continue
		}
		if !m.replaced(a, p) {
			held := "nothing"
			if p != nil {
				held = fmt.Sprintf("task %s of entry %d (news alone %t)", p.ID, p.Entry, p.NewsOnly)
			}
			m.fail("the %s's claim holds %s while the turn of %s runs, and no step since the last check makes that replacement",
				a.name, held, a.turn)
		}
		a.superseded[a.turn] = true
	}
	m.superseding, m.entryStarts = "", false
	_, stored := m.storedClaims()
	told := m.toldRows()
	ambiguous := false
	for _, row := range m.rows() {
		lagging := false
		for _, a := range row.agents {
			a.lagged = m.lagging(a, stored)
			lagging = a.lagged || lagging
		}
		m.settleFinals(row, lagging)
		for _, rec := range row.records {
			m.checkRecord(row, rec, stored, told[record.ToldKey{Issue: row.issue, Audience: row.audience, Agent: rec.agent}], lagging)
		}
		ambiguous = lagging || ambiguous
	}
	m.ambiguity.step(ambiguous)
	m.spent = m.claims.spentCount()
	m.ran["checks"]++
}

func (m *newsModel) replaced(a *newsModelAgent, pending *supervise.Delivery) bool {
	if a == m.reviewer && m.superseding != "" && (pending == nil || pending.ID == m.superseding) {
		return true
	}
	if !m.entryStarts {
		return false
	}
	var entry int64
	if turn := a.row.prompts[a.turn]; turn != nil {
		entry = turn.entry
	}
	return pending == nil || pending.Entry > entry
}

func (m *newsModel) checkRecord(row *newsModelRow, rec *newsModelRecord, stored map[claim.Token]*supervise.Delivery, told record.DesignTold,
	lagging bool) {
	m.t.Helper()
	name := row.recordName(rec)
	took, known := told.Took(record.DesignStepSpec)
	links, opens := m.standing(row, rec, stored)
	credited := append(slices.Clone(rec.final), links...)
	if rec.base != newsModelUnknown && !known {
		m.fail("exactly: the %s knows no version of the spec, but its run started from version %d: %+v", name, rec.base, told)
	}
	if upper := m.truth(rec, row.toldPrompts(rec, lagging), true); known && rec.base != newsModelUnknown && took > upper {
		m.fail("never ahead of what it was told: the record says the %s took version %d, but it was told no further than %d", name, took, upper)
	}
	if want, wantKnown := newsModelClosure(rec.base, credited); known != wantKnown || (known && took != want) {
		m.fail("exactly: the record says the %s took %s, but what the claim store credits gives %s: from %s through the credits %v (final %v, standing %v)",
			name, versionWords(took, known), versionWords(want, wantKnown), versionWords(rec.base, rec.base != newsModelUnknown), credited, rec.final, links)
	}
	if !lagging && rec.base != newsModelUnknown {
		if lower := m.truth(rec, row.creditedPrompts(rec), false); took < lower {
			m.fail("level with what it read: the record says the %s took version %d, but it read the news up to %d", name, took, lower)
		}
	}
	if !told.OpeningOwed && m.owes(rec, row.toldPrompts(rec, lagging)) {
		m.fail("never ahead of what it was told: the record owes the %s no opening, but no message or read prompt told it opening %d", name, rec.openSeq)
	}
	if want := m.owesOpening(rec, opens); told.OpeningOwed != want {
		m.fail("exactly: the record owes the %s the opening %d: %t, but the role messages and what the claim store credits say %t (told by a message or never reaching it %t, settled by a final credit %t, carried by a standing credit %t)",
			name, rec.openSeq, told.OpeningOwed, want, rec.told[rec.openSeq], rec.cleared[rec.openSeq], opens[rec.openSeq])
	}
	if !lagging {
		if owed := m.owes(rec, row.creditedPrompts(rec)); told.OpeningOwed != owed {
			m.fail("level with what it read: the record owes the %s the opening %d: %t, but by the messages and the prompts whose credit stands it is %t",
				name, rec.openSeq, told.OpeningOwed, owed)
		}
	}
}

func (m *newsModel) settleFinals(row *newsModelRow, lagging bool) {
	m.t.Helper()
	for _, a := range row.agents {
		for _, id := range slices.Sorted(maps.Keys(a.ranAt)) {
			spent := a.ranAt[id]
			switch p := row.prompts[id]; {
			case a.finalized[id] || a.lost[id] || p == nil || p.run != row.run:
				delete(a.ranAt, id)
			case lagging:
			case a.token == m.claims.refusing && m.claims.spentCount() > spent:
				a.lost[id] = true
				delete(a.ranAt, id)
			default:
				m.fail("level with what it read: the %s's turn on %s ran and its result came, but the claim store never made its credit final, and none of its writes was refused since",
					a.name, id)
			}
		}
	}
}
