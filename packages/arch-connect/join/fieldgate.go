package join

import (
	"fmt"
	"slices"
	"strings"
)

// FieldNames are the gated fields of a line.
var FieldNames = []string{"waits", "role", "name", "words"}

// Judged is one reviewed line under the per-field gate.
type Judged struct {
	ID       string
	Real     string
	EndsFrom string
	EndsTo   string
	Fields   map[string]string
	Why      string
}

// Passes: the line is real, and right at both ends or right at one and rightly open at the other.
func (j Judged) Passes() bool {
	if j.Real != "REAL" {
		return false
	}
	return j.EndsFrom == "RIGHT" && (j.EndsTo == "RIGHT" || j.EndsTo == "OPEN_RIGHT") ||
		j.EndsFrom == "OPEN_RIGHT" && j.EndsTo == "RIGHT"
}

func lineClaims(l FactLine) map[string]bool {
	role := false
	for _, c := range append(slices.Clone(l.Ends.From), l.Ends.To...) {
		role = role || c.Role != "" || c.Via != nil && c.Via.Role != ""
	}
	return map[string]bool{"waits": l.Coupling != nil, "role": role, "name": l.Name != "", "words": l.Words != nil}
}

var v1EndClaims = []string{"program", "code end", "bucket", "operation", "kind"}

// Judge reads one verdict against the line it judges.
func Judge(v Verdict, l FactLine) Judged {
	j := Judged{ID: l.ID, Fields: map[string]string{}}
	claimed := lineClaims(l)
	if v.Real != "" {
		j.Real, j.EndsFrom, j.EndsTo = v.Real, v.EndsFrom, v.EndsTo
		for _, f := range FieldNames {
			switch s := v.Fields[f]; {
			case s != nil:
				j.Fields[f] = *s
			case claimed[f]:
				j.Fields[f] = "NOT READ"
			}
		}
		return j
	}
	j.Real, j.EndsFrom, j.EndsTo = "REAL", "RIGHT", "RIGHT"
	for _, f := range FieldNames {
		if claimed[f] {
			j.Fields[f] = "RIGHT"
		}
	}
	if v.Verdict == "right" {
		return j
	}
	if len(v.Failed) == 0 {
		j.Real, j.Why = "", fmt.Sprintf("the verdict %q names no failed claim", v.Verdict)
		return j
	}
	thingFrom, thingTo := strings.HasPrefix(l.From, "thing:"), strings.HasPrefix(l.To, "thing:")
	for _, c := range v.Failed {
		switch {
		case strings.HasPrefix(c, "from."):
			j.EndsFrom = "WRONG"
		case strings.HasPrefix(c, "to."):
			j.EndsTo = "WRONG"
		case c == "roles" || strings.HasPrefix(c, "roles."):
			j.Fields["role"] = "WRONG"
		case c == "waits":
			j.Fields["waits"] = "WRONG"
		case c == "words" || c == "via.how":
			j.Fields["words"] = "WRONG"
		case c == "thing" && (thingFrom || thingTo):
			if thingFrom {
				j.EndsFrom = "WRONG"
			}
			if thingTo {
				j.EndsTo = "WRONG"
			}
		case c == "thing":
			j.Fields["name"] = "WRONG"
		case slices.Contains(v1EndClaims, c):
			if !thingFrom {
				j.EndsFrom = "WRONG"
			}
			if !thingTo {
				j.EndsTo = "WRONG"
			}
		default:
			j.Real, j.Why = "", fmt.Sprintf("the failed claim %q names no end or field", c)
		}
	}
	return j
}

func fieldGates(judged []Judged) []FieldGate {
	var out []FieldGate
	for _, f := range FieldNames {
		fg := FieldGate{Field: f}
		for _, j := range judged {
			if s, ok := j.Fields[f]; ok {
				fg.Claimed++
				if s == "RIGHT" {
					fg.Right++
				}
			}
		}
		fg.Passed = fg.Claimed > 0 && fg.Right == fg.Claimed
		out = append(out, fg)
	}
	return out
}

func applyFields(lines []FactLine, gates []GateEntry, drawable map[string]bool) {
	passed := map[string]map[string]bool{}
	for _, g := range gates {
		passed[g.Key] = map[string]bool{}
		for _, fg := range g.Fields {
			passed[g.Key][fg.Field] = fg.Passed
		}
	}
	for i := range lines {
		l := &lines[i]
		l.Gates = slices.DeleteFunc(slices.Clone(l.Gates), func(k string) bool { return k == "placement" })
		if !drawable[l.ID] {
			continue
		}
		keep := map[string]bool{}
		for _, f := range FieldNames {
			keep[f] = true
			for _, k := range l.Gates {
				if k != "placement" && !passed[k][f] {
					keep[f] = false
				}
			}
		}
		if !keep["waits"] {
			l.Coupling = nil
		}
		if !keep["name"] {
			l.Name = ""
		}
		if !keep["words"] {
			l.Words = nil
		}
		if !keep["role"] {
			for _, ends := range [][]FactCite{l.Ends.From, l.Ends.To} {
				for c := range ends {
					ends[c].Role = ""
					if ends[c].Via != nil {
						v := *ends[c].Via
						v.Role = ""
						ends[c].Via = &v
					}
				}
			}
		}
	}
}
