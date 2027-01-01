package join

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// SampleBundle is a review round's bundle (sample-<key>.json): the sample command writes it, and
// the gate reads it.
type SampleBundle struct {
	Format           string         `json:"format"`
	Key              string         `json:"key"`
	Commit           string         `json:"commit"`
	Seed             string         `json:"seed"`
	N                int            `json:"n"`
	Population       int            `json:"population"`
	PopulationDigest string         `json:"population_digest"`
	VerdictFile      string         `json:"verdict_file"`
	EachProgram      string         `json:"each_program,omitempty"`
	Over             string         `json:"over,omitempty"`
	Pairs            []ProgramPair  `json:"pairs,omitempty"`
	MainParts        string         `json:"main_parts_sha256,omitempty"`
	MainPartPairs    []string       `json:"main_part_pairs,omitempty"`
	Extras           []SampleExtra  `json:"extras,omitempty"`
	HeldByRule       map[string]int `json:"held_by_rule"`
	HeldWrong        []string       `json:"held_wrong,omitempty"`
	Method           string         `json:"method"`
	Items            []SampleItem   `json:"items"`
}

type judgedEnd struct {
	At     string `json:"at"`
	Symbol string `json:"symbol"`
}

func endAt(c FactCite) string {
	if c.File == "" {
		return cmp.Or(c.Name, c.Artifact, c.Node)
	}
	return fmt.Sprintf("%s:%d:%d", c.File, c.Line, c.Col)
}

func judgedHash(kind string, from, to SampleSide) string {
	side := func(s SampleSide) map[string]any {
		var ends []judgedEnd
		for _, e := range s.Ends {
			ends = append(ends, judgedEnd{e.At, e.Symbol})
		}
		return map[string]any{"program": s.Program, "node": s.Node, "ends": ends}
	}
	return HashJSON(map[string]any{"kind": kind, "from": side(from), "to": side(to)})
}

func lineSide(program, node string, cs []FactCite) (SampleSide, []string) {
	s := SampleSide{Program: program, Node: node}
	var roles []string
	for _, c := range cs {
		e := SampleEnd{At: endAt(c), Symbol: c.Symbol, Role: c.Role}
		if c.Via != nil {
			e.Via = c.Via
		}
		s.Ends = append(s.Ends, e)
		if c.Role != "" && !slices.Contains(roles, c.Role) {
			roles = append(roles, c.Role)
		}
	}
	return s, roles
}

// LineJudgedHash is the judged hash of today's line.
func LineJudgedHash(l FactLine) string {
	from, _ := lineSide(l.Programs.From, l.From, l.Ends.From)
	to, _ := lineSide(l.Programs.To, l.To, l.Ends.To)
	return judgedHash(l.Kind, from, to)
}

func howOf(v any) string {
	switch v := v.(type) {
	case *Via:
		if v != nil {
			return v.How
		}
	case map[string]any:
		s, _ := v["how"].(string)
		return s
	}
	return ""
}

func hows(s SampleSide) []string {
	var out []string
	for _, e := range s.Ends {
		out = append(out, howOf(e.Via))
	}
	return out
}

func samePtr(a, b *string) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

func openFree(cs []FactCite) []FactCite {
	return slices.DeleteFunc(slices.Clone(cs), func(c FactCite) bool { return c.Open != "" })
}

func sameEnd(e SampleEnd, c FactCite) bool { return e.At == endAt(c) && e.Symbol == c.Symbol }

func sameHows(seen SampleSide, today []FactCite) bool {
	for _, c := range today {
		i := slices.IndexFunc(seen.Ends, func(e SampleEnd) bool { return sameEnd(e, c) })
		var how string
		if c.Via != nil {
			how = c.Via.How
		}
		if i < 0 || howOf(seen.Ends[i].Via) != how {
			return false
		}
	}
	return true
}

func subset(a, b []string) bool {
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}

func changedFields(it SampleItem, l FactLine) (changed, removed map[string]bool) {
	from, to := openFree(l.Ends.From), openFree(l.Ends.To)
	_, rf := lineSide(l.Programs.From, l.From, from)
	_, rt := lineSide(l.Programs.To, l.To, to)
	howChanged := !sameHows(it.From, from) || !sameHows(it.To, to)
	seenFrom, seenTo, coupling, name := it.Roles.From, it.Roles.To, "", it.Thing
	if s := it.Seen; s != nil {
		seenFrom, seenTo, name = s.Roles.From, s.Roles.To, s.Name
	}
	removed = map[string]bool{
		"name": name != "" && l.Name == "",
		"role": len(seenFrom)+len(seenTo) > 0 && len(rf)+len(rt) == 0,
	}
	changed = map[string]bool{
		"name": !removed["name"] && name != l.Name,
		"role": !removed["role"] && (!subset(rf, seenFrom) || !subset(rt, seenTo)),
	}
	if s := it.Seen; s != nil {
		hasHow := slices.ContainsFunc(append(slices.Clone(from), to...), func(c FactCite) bool { return c.Via != nil && c.Via.How != "" })
		removed["waits"] = s.Coupling != nil && l.Coupling == nil
		changed["waits"] = !removed["waits"] && !samePtr(s.Coupling, l.Coupling)
		removed["words"] = s.Words != nil && l.Words == nil && !hasHow
		changed["words"] = !removed["words"] && (howChanged || l.Words != nil && !samePtr(s.Words, l.Words))
		return changed, removed
	}
	if l.Coupling != nil {
		coupling = *l.Coupling
	}
	removed["waits"] = it.Coupling != "" && l.Coupling == nil
	changed["waits"] = !removed["waits"] && it.Coupling != coupling
	changed["words"] = howChanged || l.Words != nil
	return changed, removed
}

func narrowing(it SampleItem, frame []FactLine) int {
	var found []int
	for i, l := range frame {
		if l.Kind != it.Kind {
			continue
		}
		fewer, ok := false, true
		for _, s := range []struct {
			seen          SampleSide
			program, node string
			cites         []FactCite
		}{{it.From, l.Programs.From, l.From, l.Ends.From}, {it.To, l.Programs.To, l.To, l.Ends.To}} {
			ends := openFree(s.cites)
			coarser := len(ends) == 0 && s.program != "" && s.node == s.program && strings.HasPrefix(s.seen.Node, s.program+"|")
			if s.seen.Program != s.program || s.seen.Node != s.node && !coarser || len(ends) > len(s.seen.Ends) {
				ok = false
				break
			}
			for _, c := range ends {
				if !slices.ContainsFunc(s.seen.Ends, func(e SampleEnd) bool { return sameEnd(e, c) }) {
					ok = false
				}
			}
			fewer = fewer || len(ends) < len(s.seen.Ends)
		}
		if ok && fewer {
			found = append(found, i)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	same := slices.DeleteFunc(found, func(i int) bool { return frame[i].ID != it.ID })
	if len(same) == 1 {
		return same[0]
	}
	return -1
}

const openCandidates = "several candidates"

func openedWrongEnd(v Verdict, jr Judged, it SampleItem, l FactLine) bool {
	if jr.Real != "REAL" {
		return false
	}
	for _, s := range jr.Fields {
		if s != "RIGHT" {
			return false
		}
	}
	var side, other string
	var cites []FactCite
	var seen SampleSide
	switch {
	case jr.EndsFrom == "WRONG" && jr.EndsTo != "WRONG":
		side, other, cites, seen = "from", jr.EndsTo, l.Ends.From, it.From
	case jr.EndsTo == "WRONG" && jr.EndsFrom != "WRONG":
		side, other, cites, seen = "to", jr.EndsFrom, l.Ends.To, it.To
	default:
		return false
	}
	if other != "RIGHT" && other != "OPEN_RIGHT" {
		return false
	}
	for _, c := range v.Failed {
		if c != "ends_"+side && !strings.HasPrefix(c, side+".") {
			return false
		}
	}
	if len(seen.Ends) == 0 || len(cites) == 0 || len(openFree(cites)) > 0 {
		return false
	}
	for _, c := range cites {
		if c.Open != openCandidates || c.Candidates < 2 {
			return false
		}
	}
	return true
}

func bundlePath(dir, key string, round int, suffix string) string {
	safe := strings.NewReplacer(":", "-", "/", "-").Replace(key)
	words := strings.Join(strings.FieldsFunc(key, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}), "-")
	for _, folder := range []string{safe, words} {
		p := filepath.Join(dir, fmt.Sprintf("%s-r%d%s", folder, round, suffix), "sample-"+safe+".json")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func readBundle(p, key, what string) (*SampleBundle, error) {
	var b SampleBundle
	if err := readJSON(p, &b); err != nil {
		return nil, fmt.Errorf("%s %s: %w", what, p, err)
	}
	if b.Key != key {
		return nil, fmt.Errorf("%s %s is the bundle of key %q, not %q", what, p, b.Key, key)
	}
	return &b, nil
}

func reviewBundle(dir, key string, round int) (*SampleBundle, error) {
	p := bundlePath(filepath.Join(dir, "bundles"), key, round, "")
	if p == "" {
		return nil, nil
	}
	return readBundle(p, key, "review bundle")
}

func lineSupplement(dir, key string, round int) (*Review, *SampleBundle, string, error) {
	p := bundlePath(filepath.Join(dir, "supplemental", "bundles"), key, round, "-lines")
	if p == "" {
		return nil, nil, "", nil
	}
	b, err := readBundle(p, key, "line supplement bundle")
	if err != nil {
		return nil, nil, "", err
	}
	file := filepath.Join(dir, "supplemental", filepath.Base(b.VerdictFile))
	if _, err := os.Stat(file); err != nil {
		return nil, b, file, nil
	}
	if err := knownReviewFields(file); err != nil {
		return nil, nil, file, fmt.Errorf("line supplement %s has a field no rule reads: %w", file, err)
	}
	var r Review
	if err := readJSON(file, &r); err != nil {
		return nil, nil, file, fmt.Errorf("line supplement %s: %w", file, err)
	}
	return &r, b, file, nil
}

func textLine(l FactLine, text func(string) string) FactLine {
	t := l
	t.Name, t.From, t.To = text(l.Name), text(l.From), text(l.To)
	t.Programs.From, t.Programs.To = text(l.Programs.From), text(l.Programs.To)
	sp := func(s *string) *string {
		if s == nil {
			return nil
		}
		v := text(*s)
		return &v
	}
	t.Coupling, t.Words = sp(l.Coupling), sp(l.Words)
	cites := func(cs []FactCite) []FactCite {
		out := slices.Clone(cs)
		for i := range out {
			c := &out[i]
			c.File, c.Symbol, c.Name, c.Artifact, c.Node = text(c.File), text(c.Symbol), text(c.Name), text(c.Artifact), text(c.Node)
			if c.Via != nil {
				v := *c.Via
				v.How = text(v.How)
				c.Via = &v
			}
		}
		return out
	}
	t.Ends.From, t.Ends.To = cites(l.Ends.From), cites(l.Ends.To)
	return t
}

type roundRead struct {
	rec   *Review
	b     *SampleBundle
	round int
	what  string
}

type bundleJudgement struct {
	why                    string
	hashes                 []string
	judged                 []Judged
	right, carried, opened int
	failed, missing, stale []string
	moved                  bool
}

func judgeBundle(r roundRead, frame []FactLine, text func(string) string) bundleJudgement {
	rec, b := r.rec, r.b
	var out bundleJudgement
	if rec.PopulationDigest != b.PopulationDigest || rec.Over != b.Over || rec.MainParts != b.MainParts {
		out.why = fmt.Sprintf("not checked yet: %s names another population or draw than its bundle", r.what)
		return out
	}
	if len(frame) != b.Population {
		out.why = fmt.Sprintf("changed: the key has %d lines, and %s read a population of %d", len(frame), r.what, b.Population)
		return out
	}
	tframe := make([]FactLine, len(frame))
	for i, l := range frame {
		tframe[i] = textLine(l, text)
	}
	_, digest := Population(frame, b.Key)
	if b.Over == OverProgramPairs {
		pairs := ProgramPairs(tframe)
		if !slices.EqualFunc(pairs, b.Pairs, func(a, c ProgramPair) bool { return a.From == c.From && a.To == c.To && a.Lines == c.Lines }) {
			out.why = fmt.Sprintf("changed: the key's program pairs or their line counts are not the ones %s drew over (%d pairs today, %d then)", r.what, len(pairs), len(b.Pairs))
			return out
		}
		digest = PairsDigest(tframe, pairs)
	}
	if why := unlistedExtras(b.Extras, rec, r.round); why != "" {
		out.why = why
		return out
	}
	out.moved = digest != b.PopulationDigest
	byID := map[string]Verdict{}
	for _, v := range recordVerdicts(rec) {
		byID[v.ID] = v
	}
	today := map[string]int{}
	for i, l := range tframe {
		today[LineJudgedHash(l)] = i
	}
	for _, it := range b.Items {
		h := judgedHash(it.Kind, it.From, it.To)
		out.hashes = append(out.hashes, h)
		i, ok := today[h]
		narrowed := false
		if !ok {
			i = narrowing(it, tframe)
			ok, narrowed = i >= 0, true
		}
		if !ok {
			out.stale = append(out.stale, it.ID)
			continue
		}
		v, ok := byID[it.ID]
		if !ok {
			out.missing = append(out.missing, it.ID)
			continue
		}
		jr := Judge(v, frame[i])
		changed, removed := changedFields(it, tframe[i])
		for f, gone := range removed {
			if gone {
				delete(jr.Fields, f)
			}
		}
		for f, c := range changed {
			if c {
				jr.Fields[f] = "CHANGED"
			}
		}
		switch {
		case jr.Passes():
			out.right++
			if narrowed {
				out.carried++
			}
		case narrowed && openedWrongEnd(v, jr, it, tframe[i]):
			out.right++
			out.opened++
		case narrowed:
			out.stale = append(out.stale, it.ID)
			continue
		default:
			out.failed = append(out.failed, it.ID)
		}
		out.judged = append(out.judged, jr)
	}
	return out
}

func gateByBundle(g GateEntry, rounds []roundRead, frameOf func(*SampleBundle) []FactLine, text func(string) string, drawn, held int) GateEntry {
	var all bundleJudgement
	items := 0
	for _, r := range rounds {
		j := judgeBundle(r, frameOf(r.b), text)
		if j.why != "" {
			g.Why = j.why
			return g
		}
		all.hashes = append(all.hashes, j.hashes...)
		all.judged = append(all.judged, j.judged...)
		all.right, all.carried, all.opened = all.right+j.right, all.carried+j.carried, all.opened+j.opened
		all.failed, all.missing, all.stale = append(all.failed, j.failed...), append(all.missing, j.missing...), append(all.stale, j.stale...)
		all.moved = all.moved || j.moved
		items += len(r.b.Items)
	}
	main := rounds[0]
	what, in := main.what, fmt.Sprintf("round %d", main.round)
	if len(rounds) > 1 {
		what, in = what+" and its line supplement", in+" and its line supplement"
	}
	slices.Sort(all.hashes)
	read := len(slices.Compact(all.hashes))
	need := min(20, main.b.Population)
	g.Review.Right = all.right
	if len(all.judged) > 0 {
		g.Fields = fieldGates(all.judged)
	}
	switch {
	case len(all.stale) > 0:
		g.Why = fmt.Sprintf("changed: %d of the %d lines %s read changed an end since (judged hash)", len(all.stale), items, what)
	case len(all.failed) > 0:
		g.Why = fmt.Sprintf("checked in %s: %d of the %d sampled lines are not real or not right at an end", in, len(all.failed), items)
	case len(all.missing) > 0:
		g.Why = fmt.Sprintf("not checked yet: %s has no verdict on %d sampled lines", what, len(all.missing))
	case read < need:
		g.Why = fmt.Sprintf("not checked yet: %s read %d lines, and the key needs %d (20, or every line when it has fewer)", what, read, need)
	default:
		g.Passed = true
		g.RowsShown = drawn
		var off []string
		for _, fg := range g.Fields {
			if !fg.Passed {
				off = append(off, fg.Field)
			}
		}
		g.Why = fmt.Sprintf("checked: %d of the %d lines were read against the code in %s; each is real, and right at both ends or rightly open at one", read, main.b.Population, in)
		if all.opened > 0 {
			g.Why += fmt.Sprintf("; %d lines read had the end found wrong made open since, as the rule that picks its site had several candidates", all.opened)
		}
		if all.carried > 0 {
			g.Why += fmt.Sprintf("; %d lines read lost a claim since (an end made open or a field removed), and keep their verdict", all.carried)
		}
		if all.moved {
			g.Why += "; line ids moved since, and each line read keeps its judged hash"
		}
		if len(off) > 0 {
			g.Why += "; not shown, as not passed: " + strings.Join(off, ", ")
		}
	}
	if held > 0 {
		g.Why += fmt.Sprintf("; %d of its lines are held, as a check found each wrong", held)
	}
	return g
}
