package daemon

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// DIAG only: not for merge.

var newsModelDiag = map[*newsModel][]string{}

func (m *newsModel) diagf(format string, args ...any) {
	newsModelDiag[m] = append(newsModelDiag[m], fmt.Sprintf(format, args...))
}

func (m *newsModel) diagFlush() {
	if lines := newsModelDiag[m]; len(lines) > 0 && len(m.trace) > 0 {
		m.trace[len(m.trace)-1] += "\n      DIAG " + strings.Join(lines, "\n      DIAG ")
	}
	delete(newsModelDiag, m)
}

func diagDelivery(d *supervise.Delivery) string {
	if d == nil {
		return "nil"
	}
	return fmt.Sprintf("{%s entry %d newsOnly %t confirmed %t ran %t launch %t prompted %t retries %d news %s carried %s}",
		d.ID, d.Entry, d.NewsOnly, !d.ConfirmedAt.IsZero(), d.Ran, d.TaskLaunch != nil, d.Prompted, d.ProviderErrorRetries,
		string(d.News), string(d.Carried))
}

func diagExcerpt(text string) string {
	if i := strings.Index(text, "opened:"); i >= 0 {
		end := min(len(text), i+160)
		return text[max(0, i-60):end]
	}
	return text[:min(len(text), 120)]
}

func (m *newsModel) diagDump() string {
	var b strings.Builder
	b.WriteString("\nDIAG DUMP\n")
	for _, line := range newsModelDiag[m] {
		b.WriteString("  pending diag: " + line + "\n")
	}
	_, stored := m.storedClaims()
	told := m.toldRows()
	for _, row := range m.rows() {
		fmt.Fprintf(&b, "  row %s run %d\n", row.name, row.run)
		for _, rec := range row.records {
			t := told[record.ToldKey{Issue: row.issue, Audience: row.audience, Agent: rec.agent}]
			fmt.Fprintf(&b, "    record %q written %t base %d final %v openSeq %d told %v cleared %v inherited %+v; stored opening %d owed %t\n",
				rec.agent, rec.written, rec.base, rec.final, rec.openSeq, rec.told, rec.cleared, rec.inherited, t.Opening, t.OpeningOwed)
		}
		for _, a := range row.agents {
			fmt.Fprintf(&b, "    agent %s took %v turn %q next %q superseded %v lost %v errored %v ranAt %v finalized %v\n",
				a.name, a.took, a.turn, a.next, a.superseded, a.lost, a.errored, a.ranAt, a.finalized)
			if a.machine != nil {
				c := a.machine.Claim()
				fmt.Fprintf(&b, "      machine state %s given %d pending %s\n", c.State, c.GivenEntry, diagDelivery(c.Pending))
			}
			fmt.Fprintf(&b, "      stored pending %s\n", diagDelivery(stored[a.token]))
		}
		for _, id := range slices.Sorted(maps.Keys(row.prompts)) {
			p := row.prompts[id]
			fmt.Fprintf(&b, "    prompt %s run %d record %q opening %d pairs %v entry %d\n", id, p.run, p.record, p.opening, p.pairs, p.entry)
		}
	}
	return b.String()
}
