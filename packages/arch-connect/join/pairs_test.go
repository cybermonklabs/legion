package join

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func pairLine(n int, key, from, to string) FactLine {
	l := FactLine{ID: fmt.Sprintf("sha256:%04d", n), Kind: key, Gates: []string{key}, From: from, To: to}
	l.Programs.From, l.Programs.To = firstSegment(from), firstSegment(to)
	l.Ends.From = []FactCite{{File: "a.go", Line: n + 1, Col: 1, Symbol: "f"}}
	l.Ends.To = []FactCite{{File: "b.go", Line: n + 1, Col: 1, Symbol: "g"}}
	return l
}

func pairsCovered(pop []FactLine, picks []int) map[string]bool {
	got := map[string]bool{}
	for _, i := range picks {
		got[firstSegment(pop[i].From)+" -> "+firstSegment(pop[i].To)] = true
	}
	return got
}

// Over program pairs, a pair that holds 90% of the lines does not crowd the others out: with n
// pairs or more, every pair is drawn, one line each.
func TestSampleDrawsEveryProgramPair(t *testing.T) {
	seed, _ := hex.DecodeString("66a79e824470cc3c743e281651d9d030")
	var lines []FactLine
	held := map[string]int{}
	add := func(from string, n int) {
		held[from] += n
		for range n {
			lines = append(lines, pairLine(len(lines), "http", from+"|pkg:p|fn:f", "prog:z|pkg:q|fn:g"))
		}
	}
	add("prog:big", 450)
	for i := range 9 {
		add(fmt.Sprintf("prog:p%d", i), 11+i/8)
	}
	add("prog:big", 450)
	pop, lineDigest := Population(lines, "http")
	if len(pop) != 1000 {
		t.Fatalf("population %d", len(pop))
	}
	plain, err := DrawSample(seed, pop, SampleSpec{N: 20})
	if err != nil {
		t.Fatal(err)
	}
	if got := pairsCovered(pop, plain.Picks); len(got) == 10 {
		t.Fatalf("control: the draw over lines already covers all 10 pairs, so this population does not test the mode")
	}
	d, err := DrawSample(seed, pop, SampleSpec{N: 20, Over: OverProgramPairs})
	if err != nil {
		t.Fatal(err)
	}
	if got := pairsCovered(pop, d.Picks); len(d.Pairs) != 10 || len(d.Picks) != 10 || len(got) != 10 {
		t.Fatalf("over program pairs: %d pairs, picks %v cover %v; want every one of the 10 pairs once", len(d.Pairs), d.Picks, got)
	}
	for _, p := range d.Pairs {
		if p.Lines != held[p.From] || p.To != "prog:z" {
			t.Errorf("pair %s -> %s holds %d lines, want %d", p.From, p.To, p.Lines, held[p.From])
		}
	}
	d4, err := DrawSample(seed, pop, SampleSpec{N: 4, Over: OverProgramPairs})
	if err != nil {
		t.Fatal(err)
	}
	if got := pairsCovered(pop, d4.Picks); len(d4.Picks) != 4 || len(got) != 4 {
		t.Errorf("n 4: picks %v cover %v, want 4 pairs", d4.Picks, got)
	}
	for _, i := range d4.Picks {
		if p := d4.Pairs[d4.PairOf[i]]; firstSegment(pop[i].From) != p.From || firstSegment(pop[i].To) != p.To {
			t.Errorf("pick %d is not a line of its pair %s -> %s", i, p.From, p.To)
		}
	}
	if again, _ := DrawSample(seed, pop, SampleSpec{N: 4, Over: OverProgramPairs}); !slices.Equal(again.Picks, d4.Picks) {
		t.Errorf("the draw is not repeatable: %v then %v", d4.Picks, again.Picks)
	}
	digest := PairsDigest(pop, d.Pairs)
	renamed := slices.Clone(pop)
	for i := range renamed {
		if firstSegment(renamed[i].From) == "prog:p0" {
			renamed[i].From = "prog:p0b|pkg:p|fn:f"
		}
	}
	if _, ld := Population(renamed, "http"); ld != lineDigest {
		t.Fatal("control: renaming a program changed the line ids")
	}
	if PairsDigest(renamed, ProgramPairs(renamed)) == digest {
		t.Error("the pairs digest does not change when a pair's program changes")
	}
	if _, err := DrawSample(seed, pop, SampleSpec{N: 4, Over: OverProgramPairs, EachProgram: "from"}); err == nil {
		t.Error("each_program and over program pairs were drawn together")
	}
}

func writeMainParts(t *testing.T, dir, name string, parts ...MainPart) (*MainParts, string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := writeJSON(p, map[string]any{"about": "fixture", "parts": parts}); err != nil {
		t.Fatal(err)
	}
	m, err := ReadMainParts(p)
	if err != nil {
		t.Fatal(err)
	}
	return m, p
}

var fixtureParts = []MainPart{
	{ID: "agent", Pieces: []string{"prog:agent/*"}},
	{ID: "daemon", Pieces: []string{"prog:daemon"}},
	{ID: "dispatch", Pieces: []string{"prog:dispatch"}},
	{ID: "postgres", Pieces: []string{"thing:postgres:*"}},
}

func lonePairLines() ([]FactLine, int) {
	var lines []FactLine
	lone := -1
	for len(lines) < 500 {
		n := len(lines)
		switch n {
		case 250:
			lone = n
			lines = append(lines, pairLine(n, "http", "prog:dispatch|pkg:s|fn:w", "thing:postgres:store|table:issues"))
		case 100:
			lines = append(lines, pairLine(n, "http", "prog:agent/p00|pkg:a|fn:f", "prog:agent/p01|pkg:a|fn:g"))
		case 300:
			lines = append(lines, pairLine(n, "http", "prog:other|pkg:o|fn:f", "prog:daemon|pkg:d|fn:h"))
		default:
			lines = append(lines, pairLine(n, "http", fmt.Sprintf("prog:agent/p%02d|pkg:a|fn:f", n%40), "prog:daemon|pkg:d|fn:h"))
		}
	}
	return lines, lone
}

func seedFor(t *testing.T, pop []FactLine, lone int, miss bool) []byte {
	t.Helper()
	for k := range 200 {
		s := sha256.Sum256([]byte(fmt.Sprint("seed", k)))
		d, err := DrawSample(s[:16], pop, SampleSpec{N: 20, Over: OverProgramPairs})
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(d.Picks, lone) != miss {
			return s[:16]
		}
	}
	t.Fatalf("no fixture seed with miss %v", miss)
	return nil
}

// A thing node is a pair end by its whole id, so two outside services that one program calls
// are two pairs, as are two Kubernetes kinds; a table's end is its database, so two tables of one
// store are one pair and two stores are two. A program node's pair end is its first "|" segment,
// so lines from two functions of one program to one thing are one pair. Cut to its first segment,
// a thing was thing:outside or thing:kubernetes, one end for every service or kind.
func TestEachThingIsItsOwnPairEnd(t *testing.T) {
	pop := []FactLine{
		pairLine(0, "http", "prog:a|pkg:x|fn:f", "thing:outside|github"),
		pairLine(1, "http", "prog:a|pkg:y|fn:g", "thing:outside|s3"),
		pairLine(2, "http", "prog:a|pkg:x|fn:h", "thing:outside|s3"),
		pairLine(3, "kubernetes", "prog:a|pkg:x|fn:f", "thing:kubernetes|v1|kind:Pod"),
		pairLine(4, "kubernetes", "prog:a|pkg:x|fn:g", "thing:kubernetes|v1|kind:Secret"),
		pairLine(5, "postgres", "prog:a|pkg:x|fn:f", "thing:postgres:packages/s1|table:issues"),
		pairLine(6, "postgres", "prog:a|pkg:x|fn:g", "thing:postgres:packages/s1|table:comments"),
		pairLine(7, "postgres", "prog:a|pkg:x|fn:h", "thing:postgres:packages/s2|table:issues"),
	}
	var got []string
	for _, p := range ProgramPairs(pop) {
		got = append(got, fmt.Sprintf("%s -> %s (%d)", p.From, p.To, p.Lines))
	}
	want := []string{"prog:a -> thing:kubernetes|v1|kind:Pod (1)", "prog:a -> thing:kubernetes|v1|kind:Secret (1)",
		"prog:a -> thing:outside|github (1)", "prog:a -> thing:outside|s3 (2)",
		"prog:a -> thing:postgres:packages/s1 (2)", "prog:a -> thing:postgres:packages/s2 (1)"}
	if !slices.Equal(got, want) {
		t.Errorf("pairs %q, want %q", got, want)
	}
}

// A pair of main parts that holds one line among 500 is still sampled: when the drawn pairs miss
// it, the draw adds its line, and records it as an extra.
func TestMainPartExtraFindsTheLonePair(t *testing.T) {
	mp, _ := writeMainParts(t, t.TempDir(), "parts.json", fixtureParts...)
	lines, lone := lonePairLines()
	pop, _ := Population(lines, "http")
	names, at, err := mp.PartPairs(pop)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"agent|daemon", "dispatch|postgres"}) || len(at["agent|daemon"]) != 497 || !slices.Equal(at["dispatch|postgres"], []int{lone}) {
		t.Fatalf("pairs of main parts %v (agent|daemon %d lines, dispatch|postgres %v)", names, len(at["agent|daemon"]), at["dispatch|postgres"])
	}
	seed := seedFor(t, pop, lone, true)
	bare, _ := DrawSample(seed, pop, SampleSpec{N: 20, Over: OverProgramPairs})
	d, err := DrawSample(seed, pop, SampleSpec{N: 20, Over: OverProgramPairs, Parts: mp})
	if err != nil {
		t.Fatal(err)
	}
	want := []SampleExtra{{Parts: "dispatch|postgres", Line: pop[lone].ID}}
	if !slices.Equal(d.Extras, want) || !slices.Equal(d.Picks[:len(bare.Picks)], bare.Picks) || len(d.Picks) != len(bare.Picks)+1 || d.Picks[len(d.Picks)-1] != lone {
		t.Errorf("extras %v, picks %v (without main parts %v); want the lone line %d added last", d.Extras, d.Picks, bare.Picks, lone)
	}
	if !slices.Equal(d.PartPairs, names) {
		t.Errorf("draw's pairs of main parts %v, want %v", d.PartPairs, names)
	}
	seed = seedFor(t, pop, lone, false)
	if d, _ := DrawSample(seed, pop, SampleSpec{N: 20, Over: OverProgramPairs, Parts: mp}); len(d.Extras) != 0 {
		t.Errorf("the drawn lines join every pair of main parts, and the draw added %v", d.Extras)
	}
	if _, err := DrawSample(seed, pop, SampleSpec{N: 20, Parts: mp}); err == nil {
		t.Error("main-part extras were drawn over lines")
	}
}

// A piece pattern ending in * matches a prefix; any other matches the whole id or its first "|"
// segment. A node two parts match is an error, as is a file whose parts cannot make a pair.
func TestMainPartsMatchPieces(t *testing.T) {
	dir := t.TempDir()
	mp, _ := writeMainParts(t, dir, "parts.json", fixtureParts...)
	for node, want := range map[string]int{
		"prog:daemon":                      1,
		"prog:daemon|pkg:d|fn:h":           1,
		"prog:daemonx":                     -1,
		"prog:agent/p07|pkg:a|fn:f":        0,
		"thing:postgres:store|table:x":     3,
		"thing:outside|git":                -1,
		"prog:dispatch|pkg:x":              2,
		"prog:packages/envoy/cmd/dispatch": -1,
	} {
		if got, err := mp.PartOf(node); err != nil || got != want {
			t.Errorf("PartOf(%s) = %d, %v; want %d", node, got, err, want)
		}
	}
	two, _ := writeMainParts(t, dir, "two.json", MainPart{ID: "a", Pieces: []string{"prog:x*"}}, MainPart{ID: "b", Pieces: []string{"prog:x"}})
	if _, err := two.PartOf("prog:x|pkg:y"); err == nil {
		t.Error("a node in two main parts was placed in one")
	}
	for name, parts := range map[string][]MainPart{
		"one.json":  {{ID: "a", Pieces: []string{"prog:x"}}},
		"same.json": {{ID: "a", Pieces: []string{"prog:x"}}, {ID: "a", Pieces: []string{"prog:y"}}},
		"bar.json":  {{ID: "a|b", Pieces: []string{"prog:x"}}, {ID: "c", Pieces: []string{"prog:y"}}},
		"none.json": {{ID: "a", Pieces: []string{"prog:x"}}, {ID: "b"}},
	} {
		p := filepath.Join(dir, name)
		if err := writeJSON(p, map[string]any{"parts": parts}); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadMainParts(p); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}

// A piece with a "|" in it (main-parts v2: thing:outside|Google Cloud Storage) matches that whole
// id only: not another thing outside, not a longer name that starts with it, and not the bare
// thing:outside.
func TestMainPartPieceWithABarMatchesTheWholeId(t *testing.T) {
	mp, _ := writeMainParts(t, t.TempDir(), "v2.json",
		MainPart{ID: "gcs", Pieces: []string{"thing:outside|Google Cloud Storage"}},
		MainPart{ID: "clickhouse", Pieces: []string{"thing:outside|ClickHouse"}},
		MainPart{ID: "github", Pieces: []string{"thing:github"}},
		MainPart{ID: "nats", Pieces: []string{"thing:nats", "thing:nats|*"}})
	for node, want := range map[string]int{
		"thing:outside|Google Cloud Storage":          0,
		"thing:outside|ClickHouse":                    1,
		"thing:outside|Google Cloud KMS":              -1,
		"thing:outside|Google Cloud Storage Transfer": -1,
		"thing:outside":                               -1,
		"thing:outside|git":                           -1,
		"thing:github":                                2,
		"thing:nats|stream:EVENTS":                    3,
	} {
		if got, err := mp.PartOf(node); err != nil || got != want {
			t.Errorf("PartOf(%s) = %d, %v; want %d", node, got, err, want)
		}
	}
}

func pairsReview(seed []byte, pop []FactLine, d SampleDraw, mp *MainParts) Review {
	rec := Review{Key: "http", Seed: hex.EncodeToString(seed), N: 20, Over: OverProgramPairs, PopulationDigest: PairsDigest(pop, d.Pairs),
		MainPartPairs: d.PartPairs, Extras: d.Extras}
	if mp != nil {
		rec.MainParts = mp.SHA256
	}
	for _, i := range d.Picks {
		rec.Sampled = append(rec.Sampled, pop[i].ID)
		rec.Verdicts = append(rec.Verdicts, Verdict{ID: pop[i].ID, Verdict: "right"})
	}
	return rec
}

// The gate reads a round drawn over program pairs with main parts: it re-draws the same sample,
// needs the same main-parts file and pairs of main parts, and needs each extra listed in the
// record and judged right. With the round's bundle kept, the key's program pairs must be the
// bundle's.
func TestGateReadsProgramPairRounds(t *testing.T) {
	dir := t.TempDir()
	mp, _ := writeMainParts(t, dir, "parts.json", fixtureParts...)
	other, _ := writeMainParts(t, dir, "other.json", append(slices.Clone(fixtureParts), MainPart{ID: "web", Pieces: []string{"prog:web"}})...)
	lines, lone := lonePairLines()
	pop, _ := Population(lines, "http")
	seed := seedFor(t, pop, lone, true)
	d, err := DrawSample(seed, pop, SampleSpec{N: 20, Over: OverProgramPairs, Parts: mp})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Extras) != 1 {
		t.Fatalf("fixture: extras %v, want the lone line", d.Extras)
	}
	extra := len(d.Picks) - 1
	reviews := filepath.Join(dir, "reviews")
	if err := os.MkdirAll(reviews, 0o755); err != nil {
		t.Fatal(err)
	}
	gate := func(rec Review, lines []FactLine, parts *MainParts) GateEntry {
		t.Helper()
		if err := writeJSON(filepath.Join(reviews, "http-r1.json"), rec); err != nil {
			t.Fatal(err)
		}
		g, err := GateWith("http", lines, reviews, func(s string) string { return s }, parts)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	good := pairsReview(seed, pop, d, mp)
	edit := func(f func(*Review)) Review {
		r := good
		r.Verdicts, r.Extras, r.MainPartPairs = slices.Clone(good.Verdicts), slices.Clone(good.Extras), slices.Clone(good.MainPartPairs)
		f(&r)
		return r
	}
	bare, _ := DrawSample(seed, pop, SampleSpec{N: 20, Over: OverProgramPairs})
	for _, tc := range []struct {
		name   string
		rec    Review
		parts  *MainParts
		passed bool
		why    string
	}{
		{"every line right", good, mp, true, "checked: 21 of the 500"},
		{"no main-parts file", good, nil, false, "was given none"},
		{"another main-parts file", good, other, false, "changed: review round 1 drew with the main-parts file"},
		{"other pairs of main parts", edit(func(r *Review) { r.MainPartPairs = r.MainPartPairs[:1] }), mp, false, "pairs of main parts [agent|daemon dispatch|postgres] today"},
		{"extra not listed", edit(func(r *Review) { r.Extras = nil }), mp, false, "does not list the extra line " + pop[lone].ID},
		{"no verdict on the extra", edit(func(r *Review) { r.Verdicts = r.Verdicts[:extra] }), mp, false, "no verdict on 1"},
		{"extra wrong", edit(func(r *Review) { r.Verdicts[extra].Verdict = "wrong" }), mp, false, "1 of the 21 sampled lines are not real"},
		{"drawn without main parts, read without them", pairsReview(seed, pop, bare, nil), nil, true, "checked: 20 of the 500"},
		{"drawn without main parts, read with them", pairsReview(seed, pop, bare, nil), mp, false, "without the main-parts file"},
	} {
		if g := gate(tc.rec, lines, tc.parts); g.Passed != tc.passed || !strings.Contains(g.Why, tc.why) {
			t.Errorf("%s: passed %v (%s), want %v (%s)", tc.name, g.Passed, g.Why, tc.passed, tc.why)
		}
	}

	b := SampleBundle{Format: "legion-sample/1", Key: "http", Seed: good.Seed, N: 20, Population: len(pop), PopulationDigest: good.PopulationDigest,
		Over: OverProgramPairs, MainParts: mp.SHA256, MainPartPairs: d.PartPairs, Extras: d.Extras}
	for _, p := range d.Pairs {
		p.at = nil
		b.Pairs = append(b.Pairs, p)
	}
	for _, i := range d.Picks {
		l := pop[i]
		it := SampleItem{ID: l.ID, Kind: l.Kind, Thing: l.Name, Seen: &SampleSeen{Name: l.Name}}
		it.From, it.Roles.From = lineSide(l.Programs.From, l.From, l.Ends.From)
		it.To, it.Roles.To = lineSide(l.Programs.To, l.To, l.Ends.To)
		b.Items = append(b.Items, it)
	}
	if err := writeJSON(filepath.Join(reviews, "bundles", "http-r1", "sample-http.json"), b); err != nil {
		t.Fatal(err)
	}
	moved := slices.Clone(lines)
	for i := range moved {
		if !slices.Contains(d.Picks, i) && strings.HasPrefix(moved[i].From, "prog:agent/p05|") && moved[i].To == "prog:daemon|pkg:d|fn:h" {
			moved[i].From = "prog:agent/new|pkg:a|fn:f"
			moved[i].Programs.From = "prog:agent/new"
			break
		}
	}
	for _, tc := range []struct {
		name   string
		rec    Review
		lines  []FactLine
		passed bool
		why    string
	}{
		{"bundle, every line right", good, lines, true, "checked: 21 of the 500"},
		{"bundle, a line moved to a new pair", good, moved, false, "program pairs or their line counts are not the ones review round 1 drew over (44 pairs today, 43 then)"},
		{"bundle, extra not listed", edit(func(r *Review) { r.Extras = nil }), lines, false, "does not list the extra line"},
		{"bundle, extra wrong", edit(func(r *Review) { r.Verdicts[extra].Verdict = "wrong" }), lines, false, "not real or not right"},
	} {
		if g := gate(tc.rec, tc.lines, mp); g.Passed != tc.passed || !strings.Contains(g.Why, tc.why) {
			t.Errorf("%s: passed %v (%s), want %v (%s)", tc.name, g.Passed, g.Why, tc.passed, tc.why)
		}
	}
}

// The sample command draws over program pairs with main parts, writes the pairs, the main parts
// and each item's pair to the bundle and the template, and the facts command passes the key only
// when it is given the same main-parts file.
func TestSampleCommandOverProgramPairs(t *testing.T) {
	e := newE2E(t, "client.Get(ctx, key)")
	e.mustRun()
	mp, mpPath := writeMainParts(t, e.work, "parts.json",
		MainPart{ID: "daemon", Pieces: []string{legiondP}}, MainPart{ID: "dispatch", Pieces: []string{dispatchP}},
		MainPart{ID: "postgres", Pieces: []string{"thing:postgres:*"}})
	seed := "66a79e824470cc3c743e281651d9d030"
	out := filepath.Join(e.work, "bundle-pairs")
	args := []string{"--facts", e.facts, "--key", "http", "--seed", seed, "--n", "20", "--repo", e.repo, "--reviews", e.reviews, "--out", out}
	for _, bad := range [][]string{{"--main-parts", mpPath}, {"--over", "program-pairs", "--each-program", "from"}, {"--over", "programs"}} {
		if err := mainSample(append(slices.Clone(args), bad...)); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("sample %v: %v, want the usage", bad, err)
		}
	}
	if err := mainSample(append(slices.Clone(args), "--over", "program-pairs", "--main-parts", mpPath)); err != nil {
		t.Fatal(err)
	}
	var b SampleBundle
	if err := readJSON(filepath.Join(out, "sample-http.json"), &b); err != nil {
		t.Fatal(err)
	}
	same := func(a, b ProgramPair) bool { return a.From == b.From && a.To == b.To && a.Lines == b.Lines }
	pair := ProgramPair{From: legiondP, To: dispatchP, Lines: 1}
	if b.Over != OverProgramPairs || !slices.EqualFunc(b.Pairs, []ProgramPair{pair}, same) || b.MainParts != mp.SHA256 || !slices.Equal(b.MainPartPairs, []string{"daemon|dispatch"}) ||
		len(b.Items) != 1 || b.Items[0].Pair == nil || !same(*b.Items[0].Pair, pair) || len(b.Extras) != 0 || !strings.Contains(b.Method, "program pair") {
		t.Fatalf("bundle: over %q pairs %+v main parts %s %v extras %v items %+v", b.Over, b.Pairs, b.MainParts, b.MainPartPairs, b.Extras, b.Items)
	}
	var rec Review
	if err := readJSON(filepath.Join(out, "review-http.template.json"), &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Over != b.Over || rec.MainParts != b.MainParts || !slices.Equal(rec.MainPartPairs, b.MainPartPairs) || rec.PopulationDigest != b.PopulationDigest {
		t.Fatalf("template: %+v", rec)
	}
	rec.By, rec.At = "fixture", "2026-12-31T00:00:00Z"
	for i := range rec.Verdicts {
		rec.Verdicts[i].Verdict = "right"
	}
	if err := writeJSON(filepath.Join(e.reviews, "http-r1.json"), rec); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(e.mustRun(), "http"); g.Passed || !strings.Contains(g.Why, "was given none") {
		t.Errorf("http gate without the main-parts file: %+v", g)
	}
	if err := mainFacts([]string{"--banned", testBanned, "--join", e.joined, "--repo", e.repo, "--reviews", e.reviews, "--out", e.facts, "--candidates", e.cand, "--main-parts", mpPath}); err != nil {
		t.Fatal(err)
	}
	var f FactsFile
	if err := readJSON(e.facts, &f); err != nil {
		t.Fatal(err)
	}
	if g := gateOf(&f, "http"); !g.Passed {
		t.Errorf("http gate with the main-parts file: %+v", g)
	}
}
