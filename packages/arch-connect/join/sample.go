package join

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"math/bits"
	"path/filepath"
	"slices"
	"strings"
)

// Draw is the seeded draw. One SHA-256 counter stream: each value hashes the seed bytes
// followed by an unsigned 64-bit big-endian counter (from counter), and reads the first eight digest
// bytes as an unsigned big-endian number. For a range of size m, values at or above
// floor(2^64 / m) * m are discarded before taking the remainder by m. The draws perform the first n
// swaps of a forward Fisher-Yates shuffle of 0..size-1. A pool of n or fewer is taken whole, in
// order, without consuming a draw. It returns the picked positions and the next counter.
func Draw(seed []byte, size, n int, counter uint64) ([]int, uint64) {
	all := make([]int, size)
	for i := range all {
		all[i] = i
	}
	if size <= n {
		return all, counter
	}
	for i := range n {
		var v uint64
		v, counter = uniform(seed, counter, uint64(size-i))
		j := i + int(v)
		all[i], all[j] = all[j], all[i]
	}
	return all[:n], counter
}

func uniform(seed []byte, counter, m uint64) (uint64, uint64) {
	quo, rem := bits.Div64(1, 0, m)
	for {
		buf := make([]byte, 0, len(seed)+8)
		buf = append(buf, seed...)
		buf = binary.BigEndian.AppendUint64(buf, counter)
		counter++
		sum := sha256.Sum256(buf)
		v := binary.BigEndian.Uint64(sum[:8])
		if rem != 0 && v >= quo*m {
			continue
		}
		return v % m, counter
	}
}

// SamplePicks is a review's draw over a population: the first n swaps of the seeded shuffle
// (Draw) and then, when eachProgram is "from", one extra line for each from-program that those n
// lines do not cover, in program id order: the program's only line, or one drawn from the same
// stream (uniform over its other lines in file order). It returns the picked positions, the
// extras last, and how many extras there are. The sample command and the gate both use it.
func SamplePicks(seed []byte, pop []FactLine, n int, eachProgram string) ([]int, int) {
	picks, counter := Draw(seed, len(pop), n, 0)
	if eachProgram != "from" {
		return picks, 0
	}
	covered := map[string]bool{}
	taken := map[int]bool{}
	for _, i := range picks {
		covered[pop[i].Programs.From], taken[i] = true, true
	}
	rest := map[string][]int{}
	for i, l := range pop {
		if !taken[i] && !covered[l.Programs.From] {
			rest[l.Programs.From] = append(rest[l.Programs.From], i)
		}
	}
	extras := 0
	for _, p := range sortedMapKeys(rest) {
		k := 0
		if len(rest[p]) > 1 {
			var v uint64
			v, counter = uniform(seed, counter, uint64(len(rest[p])))
			k = int(v)
		}
		picks = append(picks, rest[p][k])
		extras++
	}
	return picks, extras
}

// Population is a gate key's population: the facts lines that name the key, in file order, and
// the digest of their ids (sha256 of the sorted ids, one per line).
func Population(lines []FactLine, key string) ([]FactLine, string) {
	var pop []FactLine
	var ids []string
	for _, l := range lines {
		if slices.Contains(l.Gates, key) {
			pop = append(pop, l)
			ids = append(ids, l.ID)
		}
	}
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, "\n")))
	return pop, "sha256:" + hex.EncodeToString(sum[:])
}

// HeldByRule counts a key's held connections by the rule that holds them, the words before the
// first ": " of each one's why ("program not settled", "open end", "test-only"): a held line counts
// once, a held row once for each program box it shows on. None of them is in the key's population
// (Population reads only the facts' lines), so the gate never draws them from a passed sample.
func HeldByRule(hcs []HeldConnection, key string) map[string]int {
	out := map[string]int{}
	for _, h := range hcs {
		if !slices.Contains(h.Gates, key) && !(len(h.Gates) == 0 && h.Kind == key) {
			continue
		}
		rule, _, _ := strings.Cut(h.Why, ": ")
		out[rule]++
	}
	return out
}

// SampleItem is one sampled line as a reviewer reads it.
type SampleItem struct {
	Draw  int          `json:"draw"`
	Index int          `json:"index_in_population"`
	Extra bool         `json:"extra,omitempty"`
	Parts string       `json:"parts,omitempty"`
	Pair  *ProgramPair `json:"pair,omitempty"`
	ID    string       `json:"id"`
	Kind  string       `json:"kind"`
	Thing string       `json:"thing"`
	Roles struct {
		From []string `json:"from"`
		To   []string `json:"to"`
	} `json:"roles"`
	Waits    bool        `json:"waits"`
	Coupling string      `json:"coupling,omitempty"`
	Through  any         `json:"through,omitempty"`
	From     SampleSide  `json:"from"`
	To       SampleSide  `json:"to"`
	Gates    []string    `json:"gates"`
	Also     []string    `json:"also_when_the_value_is_literal,omitempty"`
	Seen     *SampleSeen `json:"seen,omitempty"`
}

// SampleSeen is the value of each gated field of a sampled line as the bundle shows it.
type SampleSeen struct {
	Name     string  `json:"name"`
	Coupling *string `json:"coupling"`
	Words    *string `json:"words"`
	Roles    struct {
		From []string `json:"from"`
		To   []string `json:"to"`
	} `json:"roles"`
}

// SampleSide is one side of a sampled line.
type SampleSide struct {
	Program string      `json:"program"`
	Node    string      `json:"node"`
	Ends    []SampleEnd `json:"ends"`
}

// SampleEnd is one code end with the code around it, read from the commit.
type SampleEnd struct {
	At       string `json:"at"`
	Symbol   string `json:"symbol"`
	Expr     string `json:"expr,omitempty"`
	Role     string `json:"role"`
	Via      any    `json:"via"`
	PlacedBy string `json:"placed_by,omitempty"`
	Code     struct {
		FromLine int      `json:"from_line"`
		Lines    []string `json:"lines"`
	} `json:"code"`
}

func mainSample(args []string) error {
	fs := flag.NewFlagSet("sample", flag.ContinueOnError)
	factsPath := fs.String("facts", "", "stack-facts/1 file")
	key := fs.String("key", "", "gate key")
	seedHex := fs.String("seed", "", "seed, hex (the caller draws it)")
	n := fs.Int("n", 20, "sample size")
	out := fs.String("out", "", "bundle folder")
	repo := fs.String("repo", "", "Git repository holding the facts' commit")
	reviews := fs.String("reviews", "", "folder of review records: the bundle names the next round's record there as the verdict file")
	eachProgram := fs.String("each-program", "", `"from": after the n lines, one line for each from-program they miss`)
	over := fs.String("over", "", `"program-pairs": draw one line from each program pair, then n pairs`)
	mainParts := fs.String("main-parts", "", "main-parts file: over program pairs, add one line for each pair of main parts the drawn lines miss")
	if err := fs.Parse(args); err != nil {
		return err
	}
	seed, err := hex.DecodeString(*seedHex)
	if *factsPath == "" || *key == "" || *out == "" || *repo == "" || *reviews == "" || err != nil || len(seed) == 0 || *n < 1 || fs.NArg() != 0 ||
		(*eachProgram != "" && *eachProgram != "from") || (*over != "" && *over != OverProgramPairs) || (*over != "" && *eachProgram != "") ||
		(*mainParts != "" && *over == "") {
		return errors.New("usage: arch-connect sample --facts facts.json --key KEY --seed HEX --n 20 [--each-program from | --over program-pairs [--main-parts FILE]] --repo GIT --reviews DIR --out DIR")
	}
	spec := SampleSpec{N: *n, EachProgram: *eachProgram, Over: *over}
	if *mainParts != "" {
		if spec.Parts, err = ReadMainParts(*mainParts); err != nil {
			return err
		}
	}
	var f FactsFile
	if err := readJSON(*factsPath, &f); err != nil {
		return err
	}
	src, err := openSource(*repo, f.Commit)
	if err != nil {
		return err
	}
	pop, digest := Population(f.Lines, *key)
	if len(pop) == 0 {
		return &failed{"UNKNOWN: no line names key " + *key + ", so there is nothing to sample"}
	}
	_, _, last, err := newestReview(*reviews, *key)
	if err != nil {
		return err
	}
	reviewsAbs, err := filepath.Abs(*reviews)
	if err != nil {
		return err
	}
	verdictFile := filepath.Join(reviewsAbs, fmt.Sprintf("%s-r%d.json", *key, last+1))
	d, err := DrawSample(seed, pop, spec)
	if err != nil {
		return err
	}
	if *over == OverProgramPairs {
		digest = PairsDigest(pop, d.Pairs)
	}
	held := HeldByRule(f.HeldConnections, *key)
	bundle := SampleBundle{Format: "legion-sample/1", Key: *key, Commit: f.Commit, Seed: *seedHex, N: *n, Population: len(pop), PopulationDigest: digest, VerdictFile: verdictFile,
		EachProgram: *eachProgram, Over: *over, Extras: d.Extras, MainPartPairs: d.PartPairs, Method: sampleMethod(spec), HeldByRule: held}
	for _, h := range f.HeldConnections {
		if rule, _, _ := strings.Cut(h.Why, ": "); rule == heldFoundWrong && slices.Contains(h.Gates, *key) {
			bundle.HeldWrong = append(bundle.HeldWrong, h.ID)
		}
	}
	slices.Sort(bundle.HeldWrong)
	for _, p := range d.Pairs {
		p.at = nil
		bundle.Pairs = append(bundle.Pairs, p)
	}
	template := Review{Format: "legion-review/1", Key: *key, Round: last + 1, Commit: f.Commit, Seed: *seedHex, N: *n, EachProgram: *eachProgram, Over: *over,
		Population: len(pop), PopulationDigest: digest, Extras: d.Extras, MainPartPairs: d.PartPairs, HeldByRule: held}
	if spec.Parts != nil {
		bundle.MainParts, template.MainParts = spec.Parts.SHA256, spec.Parts.SHA256
	}
	firstExtra := len(d.Picks) - len(d.Extras)
	for at, i := range d.Picks {
		l := pop[i]
		item := SampleItem{Draw: at, Index: i, Extra: at >= firstExtra, ID: l.ID, Kind: l.Kind, Thing: l.Name, Through: l.Via, Gates: l.Gates, Also: l.Also}
		if item.Extra {
			item.Parts = d.Extras[at-firstExtra].Parts
		}
		if p, ok := d.PairOf[i]; ok {
			pair := d.Pairs[p]
			pair.at = nil
			item.Pair = &pair
		}
		if l.Coupling != nil {
			item.Coupling = *l.Coupling
		}
		item.From, item.Roles.From, err = sampleSide(src, l.Programs.From, l.From, l.Ends.From)
		if err != nil {
			return err
		}
		item.To, item.Roles.To, err = sampleSide(src, l.Programs.To, l.To, l.Ends.To)
		if err != nil {
			return err
		}
		for _, c := range append(slices.Clone(l.Ends.From), l.Ends.To...) {
			if c.Via != nil && c.Via.Waits {
				item.Waits = true
			}
		}
		item.Seen = &SampleSeen{Name: l.Name, Coupling: l.Coupling, Words: l.Words}
		item.Seen.Roles.From, item.Seen.Roles.To = item.Roles.From, item.Roles.To
		bundle.Items = append(bundle.Items, item)
		template.Sampled = append(template.Sampled, l.ID)
		template.Verdicts = append(template.Verdicts, Verdict{ID: l.ID, Failed: []string{}, Evidence: []string{}})
	}
	safe := strings.NewReplacer(":", "-", "/", "-").Replace(*key)
	if err := writeJSON(filepath.Join(*out, "sample-"+safe+".json"), bundle); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(*out, "review-"+safe+".template.json"), template); err != nil {
		return err
	}
	inPairs := ""
	if *over == OverProgramPairs {
		inPairs = fmt.Sprintf(" in %d program pairs", len(d.Pairs))
	}
	fmt.Printf("key %s: population %d lines%s (digest %s); sampled %d, %d of them extras -> %s; verdict file %s; held by rule, not in the population: %v\n", *key, len(pop), inPairs, digest, len(d.Picks), len(d.Extras), *out, verdictFile, held)
	for _, e := range d.Extras {
		fmt.Printf("  extra for %s: %s\n", cmp.Or(e.Parts, e.Program), e.Line)
	}
	return nil
}

func sampleMethod(s SampleSpec) string {
	m := "SHA-256 counter stream over the seed bytes and a big-endian uint64 counter from 0; first 8 digest bytes big-endian; rejection at floor(2^64/m)*m"
	switch {
	case s.Over == OverProgramPairs:
		m += "; the population is grouped by program pair (the first \"|\" segment of each end's node id), pairs sorted by from and then to" +
			"; first one line from each pair, in pair order: its only line, or one drawn uniformly over its lines in facts file order" +
			"; then the first n swaps of a forward Fisher-Yates shuffle of the pairs, a list of n pairs or fewer taken whole in order; the sample is the drawn pairs' lines"
		if s.Parts != nil {
			m += "; then one line for each pair of main parts the key's lines join (ends in two different main parts, either direction) that the sample misses, in part-pair order: its only line, or one drawn uniformly over its lines in facts file order"
		}
	default:
		m += "; the first n swaps of a forward Fisher-Yates shuffle of the population in facts file order; a population of n or fewer is taken whole in file order"
		if s.EachProgram == "from" {
			m += "; with each_program from, then one line for each from-program the n lines miss, in program id order: its only line, or one drawn from the same stream (rejection over its lines in file order)"
		}
	}
	return m
}

func sampleSide(src *source, program, node string, cs []FactCite) (SampleSide, []string, error) {
	side := SampleSide{Program: program, Node: node}
	var roles []string
	for _, c := range cs {
		e := SampleEnd{At: fmt.Sprintf("%s:%d:%d", c.File, c.Line, c.Col), Symbol: c.Symbol, Expr: c.Expr, Role: c.Role, PlacedBy: c.PlacedBy}
		if c.Via != nil {
			e.Via = c.Via
		}
		if c.Role != "" && !slices.Contains(roles, c.Role) {
			roles = append(roles, c.Role)
		}
		if c.File == "" {
			e.At = cmp.Or(c.Name, c.Artifact, c.Node)
			side.Ends = append(side.Ends, e)
			continue
		}
		files, err := src.read(c.File)
		if err != nil {
			return side, nil, err
		}
		text, ok := files[c.File]
		if !ok {
			return side, nil, fmt.Errorf("%s is not in commit %s", c.File, src.commit)
		}
		lines := strings.Split(string(text), "\n")
		from := min(max(1, c.Line-6), len(lines))
		to := min(len(lines), from+11)
		e.Code.FromLine = from
		e.Code.Lines = lines[from-1 : to]
		side.Ends = append(side.Ends, e)
	}
	return side, roles, nil
}
