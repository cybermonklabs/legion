package join

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// OverProgramPairs is the one --over value: the draw is over the key's program pairs.
const OverProgramPairs = "program-pairs"

// ProgramPair is the lines of a key between one from end and one to end (pairEnd of each end's
// node id): a program, or a thing.
type ProgramPair struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Lines int    `json:"lines"`
	at    []int
}

func firstSegment(id string) string {
	s, _, _ := strings.Cut(id, "|")
	return s
}

func pairEnd(id string) string {
	if !strings.HasPrefix(id, "thing:") {
		return firstSegment(id)
	}
	if db, _, ok := strings.Cut(id, "|table:"); ok && strings.HasPrefix(id, "thing:postgres:") {
		return db
	}
	return id
}

// ProgramPairs groups a population by program pair, sorted by from and then to.
func ProgramPairs(pop []FactLine) []ProgramPair {
	type key struct{ from, to string }
	at := map[key][]int{}
	for i, l := range pop {
		k := key{pairEnd(l.From), pairEnd(l.To)}
		at[k] = append(at[k], i)
	}
	var pairs []ProgramPair
	for k, is := range at {
		pairs = append(pairs, ProgramPair{From: k.from, To: k.to, Lines: len(is), at: is})
	}
	slices.SortFunc(pairs, func(a, b ProgramPair) int {
		if c := strings.Compare(a.From, b.From); c != 0 {
			return c
		}
		return strings.Compare(a.To, b.To)
	})
	return pairs
}

// PairsDigest is a program-pair population's digest: sha256 of one text line per pair, in pair
// order, holding the from program, the to program or thing, and the pair's line ids sorted and
// joined by spaces, tab-separated.
func PairsDigest(pop []FactLine, pairs []ProgramPair) string {
	var rows []string
	for _, p := range pairs {
		var ids []string
		for _, i := range p.at {
			ids = append(ids, pop[i].ID)
		}
		slices.Sort(ids)
		rows = append(rows, p.From+"\t"+p.To+"\t"+strings.Join(ids, " "))
	}
	sum := sha256.Sum256([]byte(strings.Join(rows, "\n")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// MainParts is a main-parts file: the main parts of the page, each with the node-id patterns that
// belong to it. A pattern that ends in * matches a prefix of a node id; any other pattern matches
// the whole id or its first "|" segment.
type MainParts struct {
	SHA256 string     `json:"-"`
	Parts  []MainPart `json:"parts"`
}

// MainPart is one main part and its node-id patterns.
type MainPart struct {
	ID     string   `json:"id"`
	Pieces []string `json:"pieces"`
}

// ReadMainParts reads a main-parts file and the sha256 of its bytes.
func ReadMainParts(path string) (*MainParts, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m MainParts
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("main parts %s: %w", path, err)
	}
	if len(m.Parts) < 2 {
		return nil, fmt.Errorf("main parts %s: %d parts, and a pair needs two", path, len(m.Parts))
	}
	seen := map[string]bool{}
	for _, p := range m.Parts {
		if p.ID == "" || strings.Contains(p.ID, "|") || seen[p.ID] || len(p.Pieces) == 0 {
			return nil, fmt.Errorf("main parts %s: part %q needs an id that is unique and has no \"|\", and at least one piece", path, p.ID)
		}
		seen[p.ID] = true
	}
	sum := sha256.Sum256(data)
	m.SHA256 = "sha256:" + hex.EncodeToString(sum[:])
	return &m, nil
}

// PartOf is the index of the main part a node id is in, or -1. A node that two parts match is an
// error: the file does not say which part it is in.
func (m *MainParts) PartOf(node string) (int, error) {
	in := -1
	for i, p := range m.Parts {
		if !slices.ContainsFunc(p.Pieces, func(pat string) bool {
			if prefix, ok := strings.CutSuffix(pat, "*"); ok {
				return strings.HasPrefix(node, prefix)
			}
			return node == pat || firstSegment(node) == pat
		}) {
			continue
		}
		if in >= 0 && in != i {
			return -1, fmt.Errorf("node %s is in two main parts, %s and %s", node, m.Parts[in].ID, p.ID)
		}
		in = i
	}
	return in, nil
}

// PartPairs is the pairs of main parts the population's lines join, in either direction, with the
// two ends in two different parts. Each is named "<part>|<part>", the part listed first in the file
// first; the names come in that order. at gives each pair's lines, in file order.
func (m *MainParts) PartPairs(pop []FactLine) (names []string, at map[string][]int, err error) {
	type pair struct{ lo, hi int }
	lines := map[pair][]int{}
	for i, l := range pop {
		a, err := m.PartOf(l.From)
		if err != nil {
			return nil, nil, err
		}
		b, err := m.PartOf(l.To)
		if err != nil {
			return nil, nil, err
		}
		if a < 0 || b < 0 || a == b {
			continue
		}
		k := pair{min(a, b), max(a, b)}
		lines[k] = append(lines[k], i)
	}
	keys := make([]pair, 0, len(lines))
	for k := range lines {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(x, y pair) int {
		if x.lo != y.lo {
			return x.lo - y.lo
		}
		return x.hi - y.hi
	})
	at = map[string][]int{}
	for _, k := range keys {
		name := m.Parts[k.lo].ID + "|" + m.Parts[k.hi].ID
		names = append(names, name)
		at[name] = lines[k]
	}
	return names, at, nil
}

// SampleExtra is one line drawn after the n: for a pair of main parts the drawn lines miss
// (Parts), or for a from-program they miss (Program, with each_program from).
type SampleExtra struct {
	Parts   string `json:"parts,omitempty"`
	Program string `json:"program,omitempty"`
	Line    string `json:"line"`
}

// SampleSpec is how a review draws its sample.
type SampleSpec struct {
	N           int
	EachProgram string
	Over        string
	Parts       *MainParts
}

// SampleDraw is a review's draw: the picked positions in the population, the drawn lines first
// and then the extras, and each extra's record.
type SampleDraw struct {
	Picks     []int
	Extras    []SampleExtra
	Pairs     []ProgramPair
	PairOf    map[int]int
	PartPairs []string
}

// DrawSample draws a review's sample from one SHA-256 counter stream (see Draw). Over lines: the
// first n swaps of the shuffle of the population, then the each-program extras (SamplePicks).
// Over program pairs: one line from each pair, in pair order (the pair's only line, or one drawn
// uniformly over its lines in file order); then the first n swaps of the shuffle of the pairs, a
// list of n pairs or fewer taken whole in order; the sample is the drawn pairs' lines. Then, with
// main parts, one line for each pair of main parts the drawn lines miss, in part-pair order: its
// only line, or one drawn uniformly over its lines in file order. The sample command and the gate
// both use it.
func DrawSample(seed []byte, pop []FactLine, s SampleSpec) (SampleDraw, error) {
	var d SampleDraw
	switch s.Over {
	case "":
		if s.Parts != nil {
			return d, errors.New("main-part extras are drawn only over program pairs")
		}
		picks, extras := SamplePicks(seed, pop, s.N, s.EachProgram)
		d.Picks = picks
		for _, i := range picks[len(picks)-extras:] {
			d.Extras = append(d.Extras, SampleExtra{Program: pop[i].Programs.From, Line: pop[i].ID})
		}
		return d, nil
	case OverProgramPairs:
		if s.EachProgram != "" {
			return d, errors.New("each_program and over program pairs do not go together")
		}
	default:
		return d, fmt.Errorf("over %q: the draw is over lines or over %q", s.Over, OverProgramPairs)
	}
	d.Pairs = ProgramPairs(pop)
	d.PairOf = map[int]int{}
	counter := uint64(0)
	chosen := make([]int, len(d.Pairs))
	for p, pr := range d.Pairs {
		for _, i := range pr.at {
			d.PairOf[i] = p
		}
		k := 0
		if len(pr.at) > 1 {
			var v uint64
			v, counter = uniform(seed, counter, uint64(len(pr.at)))
			k = int(v)
		}
		chosen[p] = pr.at[k]
	}
	var drawn []int
	drawn, counter = Draw(seed, len(d.Pairs), s.N, counter)
	for _, p := range drawn {
		d.Picks = append(d.Picks, chosen[p])
	}
	if s.Parts == nil {
		return d, nil
	}
	names, at, err := s.Parts.PartPairs(pop)
	if err != nil {
		return d, err
	}
	d.PartPairs = names
	partOf := map[int]string{}
	for name, is := range at {
		for _, i := range is {
			partOf[i] = name
		}
	}
	covered := map[string]bool{}
	for _, i := range d.Picks {
		if name, ok := partOf[i]; ok {
			covered[name] = true
		}
	}
	for _, name := range names {
		if covered[name] {
			continue
		}
		is, k := at[name], 0
		if len(is) > 1 {
			var v uint64
			v, counter = uniform(seed, counter, uint64(len(is)))
			k = int(v)
		}
		d.Picks = append(d.Picks, is[k])
		d.Extras = append(d.Extras, SampleExtra{Parts: name, Line: pop[is[k]].ID})
	}
	return d, nil
}

func sampleFrame(rec *Review, pop []FactLine, parts *MainParts, round int) (SampleSpec, string, error) {
	spec := SampleSpec{N: cmp.Or(rec.N, 20), EachProgram: rec.EachProgram, Over: rec.Over}
	switch {
	case rec.Over != "" && rec.Over != OverProgramPairs:
		return spec, fmt.Sprintf("not checked yet: review round %d drew over %q, which no rule reads", round, rec.Over), nil
	case rec.MainParts == "" && rec.Over == OverProgramPairs && parts != nil:
		return spec, fmt.Sprintf("not checked yet: review round %d drew over program pairs without the main-parts file, so it added no line for a pair of main parts it missed", round), nil
	case rec.MainParts == "":
		return spec, "", nil
	case rec.Over != OverProgramPairs:
		return spec, fmt.Sprintf("not checked yet: review round %d names a main-parts file, and main-part extras are drawn only over program pairs", round), nil
	case parts == nil:
		return spec, fmt.Sprintf("not checked yet: review round %d drew with the main-parts file %s, and the facts command was given none", round, rec.MainParts), nil
	case parts.SHA256 != rec.MainParts:
		return spec, fmt.Sprintf("changed: review round %d drew with the main-parts file %s, and today's is %s", round, rec.MainParts, parts.SHA256), nil
	}
	names, _, err := parts.PartPairs(pop)
	if err != nil {
		return spec, "", err
	}
	if !slices.Equal(names, rec.MainPartPairs) {
		return spec, fmt.Sprintf("changed: the key's lines join the pairs of main parts [%s] today, and review round %d drew over [%s]", strings.Join(names, " "), round, strings.Join(rec.MainPartPairs, " ")), nil
	}
	spec.Parts = parts
	return spec, "", nil
}

func unlistedExtras(extras []SampleExtra, rec *Review, round int) string {
	for _, e := range extras {
		if e.Parts != "" && !slices.Contains(rec.Extras, e) {
			return fmt.Sprintf("not checked yet: review round %d does not list the extra line %s, drawn for the main parts %s", round, e.Line, e.Parts)
		}
	}
	return ""
}
