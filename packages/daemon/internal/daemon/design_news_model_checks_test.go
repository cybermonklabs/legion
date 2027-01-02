package daemon

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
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
	}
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
				if credit.token != w.token {
					return false
				}
				switch {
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

func (m *newsModel) check() {
	m.t.Helper()
	m.drain()
	for _, a := range m.agents() {
		if a.turn == "" || a.machine == nil || a.superseded[a.turn] {
			continue
		}
		a.superseded[a.turn] = true
	}
	m.superseding, m.entryStarts = "", false
	_ = m.toldRows()
	ambiguous := false
	for _, row := range m.rows() {
		lagging := false
		for _, a := range row.agents {
			lagging = a.lagged || lagging
		}
		m.settleFinals(row, lagging)
		for _, rec := range row.records {
		}
		ambiguous = lagging || ambiguous
	}
	m.ambiguity.step(ambiguous)
	m.spent = m.claims.spentCount()
	m.ran["checks"]++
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
