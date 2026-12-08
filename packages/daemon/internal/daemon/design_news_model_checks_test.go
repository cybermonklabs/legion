package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// The checks of TestTheNewsRecordHoldsToWhatTheHolderWasReallyTold (design_news_model_test.go):
// what the model says the claim store credits each record with, read from the writes the store let
// through, and the rules each record is held to after every step.

// credits is what the copy carried credits rec, a record of row, with, by the model's rule: each
// item to that record (record.DeliveryNewsItem.Agent) as a link, and each opening it says opened on
// that record, by its number, counting only what was rendered for the run the issue stands in now
// (design_news_current).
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

// standing is the credit row's claims hold on rec in the claim store as stored reads it
// (storedClaims): the copy each confirmed delivery whose turn's result has not said it ran holds
// (credits).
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

// owesOpening says whether rec owes the opening that stands, by the model's rule: no role message
// told it, it never reached the record, no final credit's fold settled it, and no standing credit
// (opens) carried it.
func (m *newsModel) owesOpening(rec *newsModelRecord, opens map[int]bool) bool {
	return !rec.told[rec.openSeq] && !rec.cleared[rec.openSeq] && !opens[rec.openSeq]
}

// drain reads every write of a delivery the claim store took since the last drain, in order. A
// write whose copy is new is the acknowledgement of a prompt, and the copy is held to that prompt's
// text (invariant 1). A write of a confirmed delivery whose turn's result said it ran folds its copy
// into each record of the row its claim credits that the copy names (the claim store's
// settleDesignNews): each credit of the run the issue stands in is final, and an opening it says
// opened is settled where the record still holds that number (design_news_opening_told).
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
		if len(d.Carried) > 0 && !bytes.Equal(d.Carried, a.carried) {
			if p := row.prompts[d.ID]; p != nil {
				if why := m.namesExactly(row, p, d.Carried); why != "" {
					m.fail("invariant 1: the copy the claim store holds of the %s's prompt %s, which its confirmation credits, is not the news that prompt carried: %s",
						a.name, d.ID, why)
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

// endInherited ends each credit a record inherited that w, a write of the claim store, ends: the
// write of its delivery whose turn ran, with the copy it confirmed, makes it final with the
// delivery's own credit (the claim store's settleDesignNews), so it stays a part of the record's
// start; and any other write of that claim that holds another confirmation or none, or the
// delivery's retirement, gives it back with the delivery's credit, so the record's start falls back
// to what is left (newsModelRecord.start). A write that keeps the confirmation and whose turn has not
// run leaves it standing.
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
				// The claim store holds an instant to the microsecond, and the machine's to the nanosecond.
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

// truth is the version of the spec the model says rec's agent took of prompts in the run its issue
// stands in: from the version the record started that run from (base), through every pair they
// told, and, where closed says so, through every version since that changed only ask blocks,
// which a holder knows without being told. It is what the record is held never to pass with the
// prompts its agent was told (closed), and to reach with the prompts whose credit stands (not
// closed).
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

// owes says whether rec's agent has not been told the opening that stands, by the role messages,
// by its never reaching the record, or by any of prompts.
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

// lagging says whether the claim store, as stored reads it (storedClaims), holds a's delivery
// otherwise than its machine does: a failed write the machine still owes (claimWriteFailed), which
// its next decision makes (repair). A restart does not end that. The booted machine reads the
// stored delivery, so the two agree, yet what the stopped machine had decided of it in memory — a
// provider error's take-back, say — was never written, and the booted machine's own first write of
// it can fail too. So a store that lagged at a restart lags until the stored delivery is another
// than it was then (behind). Only the reviewer's writes ever fail (newsModelStore.refusing), so a
// store that holds another claim's delivery otherwise than its machine lost a write it answered as
// made, and that fails the run. So does a lag of the reviewer's that starts with no refusal spent
// since the last check (newsModel.spent): one that did not lag at that check (lagged) and stood
// behind no restart. No write of its failed, so the store lost one it answered as made too.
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

// check reads every write the claim store took since the last check and holds each record, as
// every reader reads it, to the model (checkRecord), counting the step ambiguous where a claim store
// lags its machine. It reads the claim store and the told rows once, after the writes: nothing moves
// them while it checks. A prompt whose turn runs while its claim holds another task, or none, was
// given back: a newer task took its place, which ends its credit, and its turn's result, when it
// comes, is another delivery's. Only the steps since the last check that make such a replacement
// can have made it (replaced), and any other fails the run: a rule that keeps a running turn's task
// in place (supervise's Machine.queue) is broken.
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

// replaced says whether the steps since the last check can have put pending, the task a's claim
// holds (nil for none), in the place of the task whose turn a's agent runs. Two things do. The
// supersede step's newer task leaves the reviewer's claim holding that task, or none where the
// retirement landed and the write of the task was refused. The start of a newer entry, which a
// re-entry, a re-admission, a hand-over, the sweep or the starts step can run (entryStarts), leaves
// the claim holding a task of an entry above the one whose turn runs, or none on the same refusal.
// A task of news alone carries no entry, so it never takes that place.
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

// checkRecord holds rec, a record of row, as the record reads it (told), to the model, with the
// claim store as stored reads it; lagging says the claim store lags the machine of a claim that
// credits row.
//
// After a re-admission of the tree nothing says what the child's reviewer stood on, and the record
// of its own that its promotion's entry wrote knows no version (readmit), until the reconcile reads
// the review history: the version approved before the one that stands, which is the one below it
// (newNewsModel). The model takes that as the run's start of the record at the reconcile that reads
// it (settled), and holds the record to it from that step on. A record no entry wrote in the run,
// and no write for an agent with no record of its own made, is not there, and is held to know no
// version and owe no opening.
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

// settleFinals settles each prompt of row's claims whose turn's result came and whose final credit
// the claim store has not landed (ranAt): once the store has landed it, or the prompt is of a run
// that ended, there is nothing to wait for; while the store lags a machine, the write that makes it
// final may still come; and once the store has caught up without it, a failed write of that claim
// that the machine owed since that result lost it (lost). Only the reviewer's writes ever fail
// (newsModelStore.refusing), so a credit of any other claim the store never made final, and one of
// the reviewer's with no write failed since its result, fails the run.
func (m *newsModel) settleFinals(row *newsModelRow, lagging bool) {
	m.t.Helper()
	for _, a := range row.agents {
		for _, id := range slices.Sorted(maps.Keys(a.ranAt)) {
			spent := a.ranAt[id]
			switch p := row.prompts[id]; {
			case a.finalized[id] || p == nil || p.run != row.run:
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
