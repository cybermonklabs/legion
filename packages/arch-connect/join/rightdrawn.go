package join

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// RightNotDrawn is one line found right that the page does not draw today.
type RightNotDrawn struct {
	JudgedHash string   `json:"judged_hash,omitempty"`
	ID         string   `json:"id"`
	Kind       string   `json:"kind"`
	Name       string   `json:"name,omitempty"`
	From       string   `json:"from,omitempty"`
	To         string   `json:"to,omitempty"`
	Gates      []string `json:"gates,omitempty"`
	RightBy    []string `json:"right_by"`
	State      string   `json:"state"`
	Today      []string `json:"today,omitempty"`
	Why        string   `json:"why"`
}

const (
	rightVerdictChange = "a newer verdict finds it wrong"
	rightKeyNotPassed  = "its key does not pass"
	rightChangedDrawn  = "changed since, drawn in its new form"
	rightEndsChanged   = "changed since, not drawn"
	rightNoLine        = "no line today"
)

var rightStates = []string{rightVerdictChange, rightChangedDrawn, rightKeyNotPassed, rightEndsChanged, rightNoLine}

type rightCheck struct {
	judged, drawn, changedDrawn int
	notDrawn                    []RightNotDrawn
}

func atWords(t time.Time) string {
	if t.IsZero() {
		return "no time"
	}
	return t.UTC().Format(time.RFC3339)
}

func (b *factsBuilder) checkRight(all []FactLine, heldLine map[string]string, drawable map[string]bool, gate []GateEntry) rightCheck {
	var out rightCheck
	ix := b.verdicts
	if ix == nil {
		return out
	}
	gateOf := map[string]GateEntry{}
	for _, g := range gate {
		gateOf[g.Key] = g
	}
	tall := make([]FactLine, len(all))
	byHash, byID := map[string][]int{}, map[string][]int{}
	for i, l := range all {
		tall[i] = textLine(l, b.scrub.text)
		h := LineJudgedHash(tall[i])
		byHash[h] = append(byHash[h], i)
		byID[l.ID] = append(byID[l.ID], i)
	}
	rowsAt := map[string][]*RowStatus{}
	for _, s := range b.j.Rows {
		if s.End != nil {
			at := fmt.Sprintf("%s:%d:%d", b.scrub.text(s.End.File), s.End.Line, s.End.Col)
			rowsAt[at] = append(rowsAt[at], s)
		}
	}
	type group struct {
		hash, id string
		vs       []JudgedVerdict
	}
	var groups []group
	for _, h := range sortedMapKeys(ix.byHash) {
		groups = append(groups, group{hash: h, vs: ix.byHash[h]})
	}
	for _, id := range sortedMapKeys(ix.byID) {
		groups = append(groups, group{id: id, vs: ix.byID[id]})
	}
	for _, g := range groups {
		var item *SampleItem
		for _, v := range g.vs {
			if v.Item != nil {
				item = v.Item
				break
			}
		}
		idx := byHash[g.hash]
		if g.hash == "" {
			idx = byID[g.id]
		}
		if len(idx) == 0 && item != nil {
			if i := narrowing(*item, tall); i >= 0 {
				idx = []int{i}
			}
		}
		shown := FactLine{Kind: g.vs[0].Kind, Name: g.vs[0].Name}
		if item != nil {
			shown.Kind, shown.Name, shown.From, shown.To, shown.Gates = item.Kind, cmp.Or(g.vs[0].Name, item.Thing), item.From.Node, item.To.Node, item.Gates
			shown.Programs.From, shown.Programs.To = item.From.Program, item.To.Program
		}
		if len(idx) > 0 {
			shown = all[idx[0]]
		}
		e := RightNotDrawn{JudgedHash: g.hash, Kind: shown.Kind, Name: b.scrub.text(shown.Name), From: b.scrub.text(shown.From), To: b.scrub.text(shown.To),
			Gates: slices.DeleteFunc(slices.Clone(shown.Gates), func(k string) bool { return k == "placement" })}
		for _, v := range g.vs {
			if Judge(v.Verdict, shown).Passes() {
				e.RightBy = append(e.RightBy, fmt.Sprintf("%s (%s)", v.Source, atWords(v.At)))
				e.ID = cmp.Or(e.ID, v.ID)
			}
		}
		if len(e.RightBy) == 0 {
			continue
		}
		e.ID = cmp.Or(e.ID, g.id)
		out.judged++
		var held *FactLine
		var notPassed []string
		drawn := false
		for _, i := range idx {
			l := all[i]
			e.Today = append(e.Today, l.ID)
			switch {
			case drawable[l.ID]:
				drawn = true
			case heldLine[l.ID] != "":
				held = &all[i]
			default:
				for _, k := range l.Gates {
					if k != "placement" && !gateOf[k].Passed && !slices.Contains(notPassed, k) {
						notPassed = append(notPassed, k)
					}
				}
			}
		}
		switch {
		case drawn:
			out.drawn++
			continue
		case held != nil:
			e.State = rightVerdictChange
			if hv, _ := ix.hold(*held, b.scrub.text); hv != nil {
				e.Why = hv.says(*held)
			}
		case len(idx) > 0:
			e.State = rightKeyNotPassed
			var why []string
			for _, k := range notPassed {
				why = append(why, fmt.Sprintf("gate key %s does not pass: %s", k, gateOf[k].Why))
			}
			e.Why = cmp.Or(strings.Join(why, "; "), "UNKNOWN: the line is in the facts, not held, and every gate key it names passes, yet it is not drawn")
		default:
			if wv := decide(g.vs, shown); wv != nil {
				e.State, e.Why = rightVerdictChange, "no line today has what was judged; "+wv.says(shown)
				break
			}
			e.State, e.Why = rightNoLine, "no line today has what was judged"
			related := map[string]bool{}
			if item != nil {
				e.Why += "; " + endsToday(*item, rowsAt)
				for _, ends := range [][]SampleEnd{item.From.Ends, item.To.Ends} {
					for _, en := range ends {
						for _, r := range rowsAt[en.At] {
							for _, id := range r.Lines {
								related[id] = true
							}
						}
					}
				}
			}
			var same []string
			newDrawn := false
			for i, l := range tall {
				sameName := shown.Name != "" && l.Name == b.scrub.text(shown.Name)
				sameNodes := item != nil && l.From == item.From.Node && l.To == item.To.Node
				samePair := item == nil || l.Programs.From == item.From.Program && l.Programs.To == item.To.Program
				if l.Kind != shown.Kind || !related[l.ID] && !((sameName || sameNodes) && samePair) {
					continue
				}
				state := "drawn"
				switch {
				case heldLine[l.ID] != "":
					state = "held: " + heldFoundWrong
				case !drawable[l.ID]:
					state = "not drawn: a gate key it names does not pass"
				default:
					newDrawn = true
				}
				e.Today = append(e.Today, all[i].ID)
				same = append(same, fmt.Sprintf("%s (%s)", short12(all[i].ID), state))
			}
			if len(same) > 0 {
				e.State = rightEndsChanged
				if newDrawn {
					e.State = rightChangedDrawn
				}
				e.Why += fmt.Sprintf("; today's lines of the same kind with its rows, or with its program pair and name: %s", strings.Join(same, ", "))
			}
		}
		if e.State == rightChangedDrawn {
			out.changedDrawn++
		}
		out.notDrawn = append(out.notDrawn, e)
	}
	slices.SortFunc(out.notDrawn, func(a, c RightNotDrawn) int {
		return cmp.Or(cmp.Compare(slices.Index(rightStates, a.State), slices.Index(rightStates, c.State)), cmp.Compare(a.Kind, c.Kind), cmp.Compare(a.Name, c.Name), cmp.Compare(a.ID, c.ID))
	})
	return out
}

func short12(id string) string {
	s := strings.TrimPrefix(id, "sha256:")
	if len(s) > 12 {
		s = s[:12]
	}
	return s
}

func endsToday(it SampleItem, rowsAt map[string][]*RowStatus) string {
	var out []string
	for _, s := range []struct {
		side string
		ends []SampleEnd
	}{{"from", it.From.Ends}, {"to", it.To.Ends}} {
		for _, e := range s.ends {
			rows := rowsAt[e.At]
			if len(rows) == 0 {
				out = append(out, fmt.Sprintf("%s end %s: no row ends there today", s.side, e.At))
				continue
			}
			for _, r := range rows {
				switch {
				case len(r.Lines) > 0:
					var ids []string
					for _, id := range r.Lines {
						ids = append(ids, short12(id))
					}
					out = append(out, fmt.Sprintf("%s end %s: row %s is in line %s today", s.side, e.At, short12(r.ID), strings.Join(ids, ", ")))
				default:
					out = append(out, fmt.Sprintf("%s end %s: row %s is held: %s: %s", s.side, e.At, short12(r.ID), r.Category, r.Why))
				}
			}
		}
	}
	return strings.Join(out, "; ")
}

func (b *factsBuilder) rightFile(f *FactsFile) any {
	lines := b.right.notDrawn
	if lines == nil {
		lines = []RightNotDrawn{}
	}
	return map[string]any{"format": "legion-right-not-drawn/1", "commit": f.Commit, "found_right": b.right.judged, "drawn": b.right.drawn,
		"changed_drawn": b.right.changedDrawn, "lines": lines}
}

func (b *factsBuilder) reportRight() {
	if b.verdicts == nil {
		return
	}
	r := b.right
	by := map[string][]RightNotDrawn{}
	for _, e := range r.notDrawn {
		by[e.State] = append(by[e.State], e)
	}
	fmt.Printf("lines a review found right: %d; drawn today as judged: %d; not drawn as judged: %d\n", r.judged, r.drawn, len(r.notDrawn))
	for _, s := range rightStates {
		es := by[s]
		fmt.Printf("  %-40s %d\n", s+":", len(es))
		switch s {
		case rightKeyNotPassed:
			keys := map[string]int{}
			for _, e := range es {
				for _, k := range e.Gates {
					keys[k]++
				}
			}
			for _, k := range sortedMapKeys(keys) {
				fmt.Printf("    gate key %s: %d\n", k, keys[k])
			}
		case rightChangedDrawn, rightEndsChanged, rightNoLine:
			for _, e := range es {
				fmt.Printf("    %s %s %q: %s\n", short12(e.ID), e.Kind, e.Name, e.Why)
			}
		}
	}
	fmt.Printf("not drawn, and explained neither by a verdict change nor by a drawn new form: %d\n", len(r.notDrawn)-len(by[rightVerdictChange])-len(by[rightChangedDrawn]))
}
