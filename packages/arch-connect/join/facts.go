package join

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// NodeCode is where a node is defined.
type NodeCode struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Symbol string `json:"symbol,omitempty"`
}

// FactSource is where a node or line comes from: generated rows, or a recorded run.
type FactSource struct {
	Kind     string `json:"kind"`
	Module   string `json:"module,omitempty"`
	Row      string `json:"row,omitempty"`
	Gate     string `json:"gate,omitempty"`
	Run      string `json:"run,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	At       string `json:"at,omitempty"`
}

// FactNode is a program, a package, a function or a thing.
type FactNode struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Kind       string     `json:"kind"`
	Layer      *string    `json:"layer"`
	Parent     *string    `json:"parent"`
	Code       *NodeCode  `json:"code"`
	Unresolved int        `json:"unresolved"`
	Source     FactSource `json:"source"`
}

// FactCite is one code end of a line.
type FactCite struct {
	File       string `json:"file,omitempty"`
	Line       int    `json:"line,omitempty"`
	Col        int    `json:"col,omitempty"`
	Symbol     string `json:"symbol,omitempty"`
	Expr       string `json:"expr,omitempty"`
	Role       string `json:"role,omitempty"`
	Program    string `json:"program,omitempty"`
	Node       string `json:"node,omitempty"`
	PlacedBy   string `json:"placed_by,omitempty"`
	Via        *Via   `json:"via,omitempty"`
	Row        string `json:"row,omitempty"`
	Name       string `json:"name,omitempty"`
	Artifact   string `json:"artifact,omitempty"`
	Pointer    string `json:"pointer,omitempty"`
	Open       string `json:"open,omitempty"`
	Candidates int    `json:"candidates,omitempty"`
}

// Group is a set of lines a panel lists together.
type Group struct {
	Key   string `json:"key"`
	Words string `json:"words"`
}

// FactLine is one crossing as the explorer reads it.
type FactLine struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Gates    []string `json:"gates"`
	From     string   `json:"from"`
	To       string   `json:"to"`
	Name     string   `json:"name"`
	Words    *string  `json:"words"`
	Coupling *string  `json:"coupling"`
	Group    *Group   `json:"group"`
	Ends     struct {
		From []FactCite `json:"from"`
		To   []FactCite `json:"to"`
	} `json:"ends"`
	Direction  *string      `json:"direction"`
	Crosses    any          `json:"crosses"`
	ResolvedBy *string      `json:"resolvedBy"`
	Sources    []FactSource `json:"sources"`
	StandIn    *string      `json:"standIn"`
	Via        any          `json:"via,omitempty"`
	Programs   struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"programs"`
	Also        []string `json:"also,omitempty"`
	Rows        []string `json:"rows,omitempty"`
	Provisional bool     `json:"provisional,omitempty"`
}

// GateReview is the review a gate entry rests on.
type GateReview struct {
	Round    int    `json:"round"`
	By       string `json:"by"`
	At       string `json:"at"`
	Reviewed int    `json:"reviewed"`
	Right    int    `json:"right"`
	File     string `json:"file"`
}

// GateEntry is one gate key's state.
type GateEntry struct {
	Key              string      `json:"key"`
	Kind             string      `json:"kind"`
	Group            *string     `json:"group"`
	Passed           bool        `json:"passed"`
	Rows             int         `json:"rows"`
	RowsShown        int         `json:"rowsShown"`
	Need             *int        `json:"need"`
	Why              string      `json:"why"`
	Review           *GateReview `json:"review"`
	Words            *string     `json:"words"`
	Coupling         *string     `json:"coupling"`
	PopulationDigest string      `json:"population_digest"`
	Fields           []FieldGate `json:"fields,omitempty"`
}

// FieldGate is one field's result under a key: it passes when every reviewed line that claims
// it is right for it. A field no reviewed line claims does not pass.
type FieldGate struct {
	Field   string `json:"field"`
	Passed  bool   `json:"passed"`
	Claimed int    `json:"claimed"`
	Right   int    `json:"right"`
}

// HeldBack counts the rows of one kind held for one reason.
type HeldBack struct {
	Kind string `json:"kind"`
	Rows int    `json:"rows"`
	Why  string `json:"why"`
}

// HeldConnection is one row that is in no line, with its reason: one per production program that
// runs the row's end (or one with no program). ID is HeldID(row, program); Row is the row's id,
// so every copy of one row traces back to it.
type HeldConnection struct {
	ID    string   `json:"id"`
	Row   string   `json:"row"`
	Kind  string   `json:"kind"`
	From  *string  `json:"from"`
	To    *string  `json:"to"`
	Gates []string `json:"gates"`
	Why   string   `json:"why"`
}

// HeldID is a held connection's id: the hash of its row's id and its program's id ("" when it
// shows on no program), so the copies of one row on several programs have their own ids.
func HeldID(row, program string) string {
	return HashJSON(map[string]any{"row": row, "program": program})
}

func repeatedIDs(f *FactsFile) []string {
	seen := map[string]string{}
	var out []string
	note := func(id, what string) {
		if first, ok := seen[id]; ok {
			if len(out) < 5 {
				out = append(out, fmt.Sprintf("%s (%s and %s)", id, first, what))
			}
			return
		}
		seen[id] = what
	}
	for _, l := range f.Lines {
		note(l.ID, "line "+l.Name)
	}
	for _, h := range f.HeldConnections {
		note(h.ID, "held row "+h.Row)
	}
	return out
}

// Note is a note on the page.
type Note struct {
	About  string `json:"about"`
	Text   string `json:"text"`
	By     string `json:"by"`
	Source string `json:"source"`
}

// Links are the repository and commit a page links code to.
type Links struct {
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	CommitDate string `json:"commit_date"`
}

// Count is one line of the row accounting.
type Count struct {
	What string `json:"what"`
	Rows int    `json:"rows"`
}

// FactsFile is stack-facts/1 as this command writes it.
type FactsFile struct {
	Format  string `json:"format"`
	System  string `json:"system"`
	Commit  string `json:"commit"`
	BuiltAt string `json:"built_at"`
	BuiltBy string `json:"built_by"`
	Source  struct {
		Repository  string   `json:"repository"`
		Commit      string   `json:"commit"`
		Generator   string   `json:"generator"`
		Inputs      []string `json:"inputs"`
		Provisional bool     `json:"provisional_placement"`
	} `json:"source"`
	Links           Links            `json:"links"`
	Nodes           []FactNode       `json:"nodes"`
	Lines           []FactLine       `json:"lines"`
	Gate            []GateEntry      `json:"gate"`
	HeldBack        []HeldBack       `json:"held_back"`
	HeldConnections []HeldConnection `json:"held_connections"`
	Dropped         int              `json:"dropped"`
	Notes           []Note           `json:"notes"`
	Counts          []Count          `json:"counts"`
}

// Candidates is the full piece set a division is checked over. It is stack-facts/1 too (the
// explorer's export reads it with readFacts), with parts listing every node and its parent.
type Candidates struct {
	Format string      `json:"format"`
	System string      `json:"system"`
	Commit string      `json:"commit"`
	Nodes  []FactNode  `json:"nodes"`
	Lines  []FactLine  `json:"lines"`
	Gate   []GateEntry `json:"gate"`
	Parts  []struct {
		ID string  `json:"id"`
		In *string `json:"in"`
	} `json:"parts"`
}

// GateKeys are the contract's gate keys, in the contract's order.
var GateKeys = []string{"http", "websocket", "nats", "nats-kv", "stream", "process", KeyOutsideStarter, "kubernetes", "postgres", "plugin", "placement", "recorded:nats-stop"}

var keyWords = map[string]string{
	"http":               "calls",
	"websocket":          "opens a WebSocket to",
	"nats":               "sends NATS messages to",
	"nats-kv":            "uses the key-value bucket",
	"stream":             "sends stream frames to",
	"process":            "starts",
	KeyOutsideStarter:    "starts",
	"kubernetes":         "uses the Kubernetes API for",
	"postgres":           "uses the table",
	"plugin":             "calls a plugin hook in",
	"placement":          "runs the code at this end (from the placement)",
	"recorded:nats-stop": "stopped when NATS stopped (recorded run)",
}

const generatorModule = "packages/arch-connect"

// Review is a review record (reviews/<key>-r<round>.json); the sample command writes it as a
// template.
type Review struct {
	Format           string         `json:"format,omitempty"`
	Key              string         `json:"key"`
	Round            int            `json:"round,omitempty"`
	By               string         `json:"by"`
	At               string         `json:"at"`
	Commit           string         `json:"commit,omitempty"`
	Seed             string         `json:"seed"`
	N                int            `json:"n,omitempty"`
	Population       int            `json:"population,omitempty"`
	PopulationDigest string         `json:"population_digest"`
	Reviewed         int            `json:"reviewed"`
	Right            int            `json:"right"`
	Sampled          []string       `json:"sampled,omitempty"`
	Verdicts         []Verdict      `json:"verdicts"`
	Items            []Verdict      `json:"items,omitempty"`
	EachProgram      string         `json:"each_program,omitempty"`
	Over             string         `json:"over,omitempty"`
	MainParts        string         `json:"main_parts_sha256,omitempty"`
	MainPartPairs    []string       `json:"main_part_pairs,omitempty"`
	Extras           []SampleExtra  `json:"extras,omitempty"`
	HeldByRule       map[string]int `json:"held_by_rule,omitempty"`
}

// Verdict is a reviewer's verdict on one sampled line, in one of two forms. Format v1: verdict
// (right, wrong or unclear) and the claims that failed. The per-field form: real,
// the verdict on each end, and on each field the line claims.
type Verdict struct {
	ID       string             `json:"id"`
	Verdict  string             `json:"verdict,omitempty"`
	Failed   []string           `json:"failed,omitempty"`
	Real     string             `json:"real,omitempty"`
	EndsFrom string             `json:"ends_from,omitempty"`
	EndsTo   string             `json:"ends_to,omitempty"`
	Fields   map[string]*string `json:"fields,omitempty"`
	Why      string             `json:"why"`
	Evidence any                `json:"evidence"`
}

var reviewFile = regexp.MustCompile(`^(.+)-r([0-9]+)\.json$`)

func newestReview(dir, key string) (*Review, string, int, error) {
	if dir == "" {
		return nil, "", 0, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", 0, nil
		}
		return nil, "", 0, err
	}
	best, file := 0, ""
	for _, e := range entries {
		m := reviewFile.FindStringSubmatch(e.Name())
		if m == nil || m[1] != key {
			continue
		}
		if n, _ := strconv.Atoi(m[2]); n > best {
			best, file = n, e.Name()
		}
	}
	if file == "" {
		return nil, "", 0, nil
	}
	var r Review
	if err := readJSON(filepath.Join(dir, file), &r); err != nil {
		return nil, file, best, fmt.Errorf("review record %s: %w", file, err)
	}
	return &r, file, best, nil
}

func knownReviewFields(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r Review
	if err := dec.Decode(&r); err != nil {
		return err
	}
	for _, v := range append(slices.Clone(r.Verdicts), r.Items...) {
		for f := range v.Fields {
			if !slices.Contains(FieldNames, f) {
				return fmt.Errorf("verdict %s has a verdict on field %q; the fields are %s", v.ID, f, strings.Join(FieldNames, ", "))
			}
		}
	}
	return nil
}

// GateFor decides one key: it passes only when the newest review record's population digest is
// today's and every line the record's seed draws from today's population is right.
func GateFor(key string, lines []FactLine, reviews string) (GateEntry, error) {
	return GateForText(key, lines, reviews, func(s string) string { return s })
}

// GateForText is GateFor for lines whose text the facts file writes through text (the scrubber
// that puts repository folders in place of module paths): a bundle is read from the written
// file, so today's lines are compared with it through the same text.
func GateForText(key string, lines []FactLine, reviews string, text func(string) string) (GateEntry, error) {
	return GateWith(key, lines, reviews, text, nil)
}

// GateWith is GateForText with the main-parts file the facts command was given, or nil. A round
// drawn over program pairs is judged over today's pairs; a round drawn with main parts needs the
// same file, the same pairs of main parts, and a listed, passing verdict on each extra line.
func GateWith(key string, lines []FactLine, reviews string, text func(string) string, parts *MainParts) (GateEntry, error) {
	return gateKey(key, lines, nil, reviews, text, parts)
}

func gateKey(key string, lines []FactLine, held map[string]string, reviews string, text func(string) string, parts *MainParts) (GateEntry, error) {
	all, _ := Population(lines, key)
	var drawn []FactLine
	for _, l := range all {
		if held[l.ID] == "" {
			drawn = append(drawn, l)
		}
	}
	_, digest := Population(drawn, key)
	g := GateEntry{Key: key, Kind: key, Rows: len(drawn), PopulationDigest: digest}
	if w, ok := keyWords[key]; ok {
		g.Words = &w
	}
	need := min(20, len(drawn))
	g.Need = &need
	rec, file, round, err := newestReview(reviews, key)
	if err != nil {
		return g, err
	}
	switch {
	case len(all) == 0:
		g.Why = "not checked yet: no line names this key"
		return g, nil
	case rec == nil:
		g.Why = "not checked yet: no review record"
		return g, nil
	}
	if err := knownReviewFields(filepath.Join(reviews, file)); err != nil {
		g.Why = fmt.Sprintf("not checked yet: review round %d has a field no rule reads (%v)", round, err)
		return g, nil
	}
	b, err := reviewBundle(reviews, key, round)
	if err != nil {
		return g, err
	}
	frameOf := func(b *SampleBundle) []FactLine {
		if b == nil || len(b.HeldWrong) == 0 {
			return all
		}
		var out []FactLine
		for _, l := range all {
			if held[l.ID] == "" || !slices.Contains(b.HeldWrong, held[l.ID]) {
				out = append(out, l)
			}
		}
		return out
	}
	pop := frameOf(b)
	_, digest = Population(pop, key)
	tpop := make([]FactLine, len(pop))
	for i, l := range pop {
		tpop[i] = textLine(l, text)
	}
	spec, why, err := sampleFrame(rec, tpop, parts, round)
	if err != nil || why != "" {
		g.Why = why
		return g, err
	}
	if spec.Over == OverProgramPairs {
		digest = PairsDigest(tpop, ProgramPairs(tpop))
	}
	verdicts := rec.Verdicts
	if len(verdicts) == 0 {
		verdicts = rec.Items
	}
	g.Review = &GateReview{Round: round, By: publicReviewer(rec.By), At: rec.At, Reviewed: len(verdicts), File: file}
	byID := map[string]Verdict{}
	for _, v := range verdicts {
		byID[v.ID] = v
	}
	if b != nil {
		rounds := []roundRead{{rec: rec, b: b, round: round, what: fmt.Sprintf("review round %d", round)}}
		srec, sb, sfile, err := lineSupplement(reviews, key, round)
		if err != nil {
			return g, err
		}
		switch {
		case sb != nil && srec == nil:
			g.Why = fmt.Sprintf("not checked yet: the line supplement of review round %d has no record (supplemental/%s)", round, filepath.Base(sfile))
			return g, nil
		case sb != nil:
			what := fmt.Sprintf("the line supplement of review round %d", round)
			tsup := make([]FactLine, 0, len(all))
			for _, l := range frameOf(sb) {
				tsup = append(tsup, textLine(l, text))
			}
			if _, why, err := sampleFrame(srec, tsup, parts, round); err != nil || why != "" {
				g.Why = why
				return g, err
			}
			rounds = append(rounds, roundRead{rec: srec, b: sb, round: round, what: what})
			g.Review.Reviewed += len(recordVerdicts(srec))
		}
		return gateByBundle(g, rounds, frameOf, text, len(drawn), len(all)-len(drawn)), nil
	}
	if rec.PopulationDigest != digest {
		g.Why = fmt.Sprintf("changed: these lines changed after review round %d (its population digest is not today's)", round)
		return g, nil
	}
	seed, err := hex.DecodeString(rec.Seed)
	if err != nil || len(seed) == 0 {
		g.Why = fmt.Sprintf("not checked yet: review round %d has no usable seed", round)
		return g, nil
	}
	d, err := DrawSample(seed, tpop, spec)
	if err != nil {
		return g, err
	}
	picks := d.Picks
	if len(rec.Sampled) > 0 {
		var want []string
		for _, i := range picks {
			want = append(want, pop[i].ID)
		}
		if !slices.Equal(want, rec.Sampled) {
			g.Why = fmt.Sprintf("not checked yet: review round %d sampled other lines than its seed draws", round)
			return g, nil
		}
	}
	if why := unlistedExtras(d.Extras, rec, round); why != "" {
		g.Why = why
		return g, nil
	}
	var failed, missing []string
	var judged []Judged
	for _, i := range picks {
		v, ok := byID[pop[i].ID]
		if !ok {
			missing = append(missing, pop[i].ID)
			continue
		}
		jr := Judge(v, pop[i])
		judged = append(judged, jr)
		if jr.Passes() {
			g.Review.Right++
		} else {
			failed = append(failed, pop[i].ID)
		}
	}
	if len(judged) > 0 {
		g.Fields = fieldGates(judged)
	}
	switch {
	case len(failed) > 0:
		g.Why = fmt.Sprintf("checked in round %d: %d of the %d sampled lines are not real or not right at an end", round, len(failed), len(picks))
	case len(missing) > 0:
		g.Why = fmt.Sprintf("not checked yet: review round %d has no verdict on %d sampled lines", round, len(missing))
	default:
		g.Passed = true
		g.RowsShown = len(drawn)
		var off []string
		for _, fg := range g.Fields {
			if !fg.Passed {
				off = append(off, fg.Field)
			}
		}
		g.Why = fmt.Sprintf("checked: %d of the %d lines were read against the code in round %d; each is real, and right at both ends or rightly open at one", len(picks), len(pop), round)
		if len(off) > 0 {
			g.Why += "; not shown, as not passed: " + strings.Join(off, ", ")
		}
	}
	return g, nil
}

func mainFacts(args []string) error {
	fs := flag.NewFlagSet("facts", flag.ContinueOnError)
	joinPath := fs.String("join", "", "the join's output (legion-join/1)")
	repo := fs.String("repo", "", "Git repository holding the commit (files are read from the commit, never a working tree)")
	reviews := fs.String("reviews", "", "folder of review records <key>-r<round>.json")
	recorded := fs.String("recorded", "", "recorded lines (legion-recorded/1), when the recorded lane has delivered them")
	out := fs.String("out", "", "stack-facts/1 output")
	candidates := fs.String("candidates", "", "the full piece set output")
	division := fs.String("division", "", "write a trivial division here (one part holding every program; things not placed)")
	mainParts := fs.String("main-parts", "", "main-parts file: the gate reads review rounds drawn with it (sample --main-parts)")
	var judged multi
	fs.Var(&judged, "judged", "a folder of judged records (legion-judged-verdicts/1, made by judged-record); repeat for more")
	heldOut := fs.String("held-out", "", "write every line the verdict hold keeps off the page here, with every verdict on it (legion-held-wrong/1)")
	rightOut := fs.String("right-out", "", "write every line a review found right that the page does not draw here, with the reason (legion-right-not-drawn/1)")
	banned := fs.String("banned", "", "file of the texts the output must not hold: one Go regular expression per line; lines that are empty or start with # are skipped (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *joinPath == "" || *repo == "" || *out == "" || *candidates == "" || *banned == "" || fs.NArg() != 0 {
		return errors.New("usage: arch-connect facts --join joined.json --repo GIT --out facts.json --candidates candidates.json --banned FILE [--reviews DIR] [--judged DIR]... [--held-out held.json] [--right-out right.json] [--recorded recorded.lines.json] [--division trivial.json] [--main-parts FILE]")
	}
	list, err := readBanned(*banned)
	if err != nil {
		return err
	}
	bannedPatterns = list
	var parts *MainParts
	if *mainParts != "" {
		var err error
		if parts, err = ReadMainParts(*mainParts); err != nil {
			return err
		}
	}
	var j Joined
	if err := readJSON(*joinPath, &j); err != nil {
		return err
	}
	src, err := openSource(*repo, j.Commit)
	if err != nil {
		return err
	}
	date, err := gitOut(*repo, "show", "-s", "--format=%cI", src.commit)
	if err != nil {
		return err
	}
	mods, err := src.modules()
	if err != nil {
		return err
	}
	b := &factsBuilder{src: src, j: &j, nodes: map[string]*FactNode{}, scrub: newScrubber(mods), mainParts: parts, judged: judged}
	f, err := b.build(*reviews, *recorded)
	if err != nil {
		return err
	}
	if rep := repeatedIDs(f); len(rep) > 0 {
		return &failed{"ids repeat across lines and held connections (nothing written): " + strings.Join(rep, "; ")}
	}
	f.Links = Links{Repository: "cybermonklabs/legion", Commit: src.commit, CommitDate: strings.TrimSpace(date)}
	f.BuiltAt = time.Now().UTC().Format(time.RFC3339)
	cand := Candidates{Format: "stack-facts/1", System: f.System, Commit: f.Commit, Nodes: f.Nodes, Lines: []FactLine{}, Gate: []GateEntry{}}
	for _, n := range f.Nodes {
		cand.Parts = append(cand.Parts, struct {
			ID string  `json:"id"`
			In *string `json:"in"`
		}{n.ID, n.Parent})
	}
	factsData, err := b.encode(f)
	if err != nil {
		return err
	}
	candData, err := b.encode(cand)
	if err != nil {
		return err
	}
	var bad []string
	for name, data := range map[string][]byte{*out: factsData, *candidates: candData} {
		bad = append(bad, bannedText(name, data)...)
	}
	if len(bad) > 0 {
		return &failed{"banned text in the output (nothing written):\n  " + strings.Join(bad, "\n  ")}
	}
	named, missing, err := missingFiles(factsData, src.tree)
	if err != nil {
		return err
	}
	if named == 0 {
		return &failed{"UNKNOWN: the facts name no code file, so the file check read nothing (nothing written)"}
	}
	if len(missing) > 0 {
		return &failed{fmt.Sprintf("%d of the %d files the facts name are not at commit %s (nothing written):\n  %s", len(missing), named, src.commit, strings.Join(missing, "\n  "))}
	}
	fmt.Printf("files named: %d, each at commit %s\n", named, src.commit[:12])
	if *heldOut != "" {
		if err := writeJSON(*heldOut, b.heldWrongFile(f)); err != nil {
			return err
		}
	}
	if *rightOut != "" {
		if err := writeJSON(*rightOut, b.rightFile(f)); err != nil {
			return err
		}
	}
	if n := len(b.wordsLeftOut); n > 0 {
		fmt.Printf("route descriptions left out (they hold a text the explorer's export bans): %d, e.g. %s\n", n, b.wordsLeftOut[0])
	}
	if err := writeFile(*out, factsData); err != nil {
		return err
	}
	if err := writeFile(*candidates, candData); err != nil {
		return err
	}
	if *division != "" {
		div := map[string]any{"format": "stack-division/1", "division": "Legion, every program in one part", "system": "legion", "levels": []string{"program"},
			"parts":      []map[string]any{{"id": "legion", "name": "Legion", "in": nil, "pieces": []string{"prog:*"}}},
			"not_placed": []map[string]any{{"pieces": []string{"thing:*"}, "why": "things outside the programs: this trivial division places no thing"}}}
		if err := writeJSON(*division, div); err != nil {
			return err
		}
	}
	return b.report(f)
}

type factsBuilder struct {
	src          *source
	j            *Joined
	nodes        map[string]*FactNode
	order        []string
	scrub        *scrubber
	openapi      map[string][2]string
	wordsLeftOut []string
	mainParts    *MainParts
	judged       []string
	verdicts     *verdictIndex
	heldWrong    []heldWrongLine
	right        rightCheck
}

func (b *factsBuilder) encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", " ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return []byte(b.scrub.text(buf.String())), nil
}

var bannedPatterns []*regexp.Regexp

func readBanned(path string) ([]*regexp.Regexp, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var list []*regexp.Regexp
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		re, err := regexp.Compile(line)
		if err != nil {
			return nil, fmt.Errorf("%s:%d: %w", path, i+1, err)
		}
		list = append(list, re)
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("%s holds no pattern", path)
	}
	return list, nil
}

func bannedText(name string, data []byte) []string {
	if len(bannedPatterns) == 0 {
		return []string{filepath.Base(name) + ": no list of banned texts is loaded (--banned), so the output cannot be checked"}
	}
	var out []string
	for _, re := range bannedPatterns {
		for _, loc := range re.FindAllIndex(data, 3) {
			lo, hi := max(0, loc[0]-60), min(len(data), loc[1]+60)
			out = append(out, fmt.Sprintf("%s: %s in %q", filepath.Base(name), re, data[lo:hi]))
		}
	}
	return out
}

func hasBanned(s string) bool {
	if len(bannedPatterns) == 0 {
		return true
	}
	return slices.ContainsFunc(bannedPatterns, func(re *regexp.Regexp) bool { return re.MatchString(s) })
}

var providerModel = regexp.MustCompile(`\b([a-z][a-z0-9-]*)/[A-Za-z0-9][A-Za-z0-9._-]*`)

func publicReviewer(by string) string {
	if !hasBanned(by) {
		return by
	}
	if m := providerModel.FindStringSubmatch(by); m != nil {
		return "a reviewer on a model from " + m[1]
	}
	return "the reviewer named in the review record"
}

func missingFiles(data []byte, tree []string) (int, []string, error) {
	type file struct {
		File string `json:"file"`
	}
	var f struct {
		Nodes []struct {
			Code *file `json:"code"`
		} `json:"nodes"`
		Lines []struct {
			Ends struct {
				From []file `json:"from"`
				To   []file `json:"to"`
			} `json:"ends"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return 0, nil, err
	}
	named := map[string]bool{}
	for _, n := range f.Nodes {
		if n.Code != nil && n.Code.File != "" {
			named[n.Code.File] = true
		}
	}
	for _, l := range f.Lines {
		for _, c := range append(slices.Clone(l.Ends.From), l.Ends.To...) {
			if c.File != "" {
				named[c.File] = true
			}
		}
	}
	var missing []string
	for _, p := range sortedMapKeys(named) {
		if _, found := slices.BinarySearch(tree, p); !found {
			missing = append(missing, p)
		}
	}
	return len(named), missing, nil
}

func writeFile(p string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".arch-connect-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.Write(data)
	if err := errors.Join(werr, tmp.Chmod(0o644), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func generated() FactSource { return FactSource{Kind: "generated", Module: generatorModule} }

func (b *factsBuilder) add(n FactNode) *FactNode {
	if old := b.nodes[n.ID]; old != nil {
		return old
	}
	n.Source = cmp.Or(n.Source, generated())
	b.nodes[n.ID] = &n
	b.order = append(b.order, n.ID)
	return b.nodes[n.ID]
}

func (b *factsBuilder) program(p *Program) *FactNode {
	n := FactNode{ID: p.ID, Name: cmp.Or(p.Name, ProgramName(p.ID)), Kind: "program"}
	if p.Entry.File != "" {
		n.Code = &NodeCode{File: p.Entry.File, Line: p.Entry.Line, Symbol: ShortSymbol(p.Entry.Symbol)}
	}
	return b.add(n)
}

func (b *factsBuilder) function(program, file, symbol string) (string, error) {
	if strings.HasPrefix(program, "thing:") {
		return program, nil
	}
	if b.nodes[program] == nil {
		p := b.programByID(program)
		if p == nil {
			return "", fmt.Errorf("an end names program %s, which is not a production program of the placement", program)
		}
		b.program(p)
	}
	pkg := PackageNode(program, file)
	if b.nodes[pkg] == nil {
		dir := path.Dir(file)
		n := FactNode{ID: pkg, Name: dir, Kind: "package", Parent: new(program)}
		if first := b.src.firstFile(dir); first != "" {
			n.Code = &NodeCode{File: first, Line: 1}
		}
		b.add(n)
	}
	id := FunctionNode(program, file, symbol)
	if b.nodes[id] == nil {
		n := FactNode{ID: id, Name: ShortSymbol(symbol), Kind: "function", Parent: new(pkg)}
		if d, ok := b.j.Functions[symbol]; ok {
			n.Code = &NodeCode{File: d.File, Line: d.Line, Symbol: ShortSymbol(symbol)}
		}
		b.add(n)
	}
	return id, nil
}

func (b *factsBuilder) programByID(id string) *Program {
	for i := range b.j.Programs {
		if b.j.Programs[i].ID == id {
			return &b.j.Programs[i]
		}
	}
	return nil
}

func (b *factsBuilder) thing(t Thing) {
	n := FactNode{ID: t.ID, Name: t.Name, Kind: "thing"}
	if t.Parent != "" {
		n.Parent = new(t.Parent)
	}
	if t.Code != nil {
		n.Code = &NodeCode{File: t.Code.File, Line: t.Code.Line, Symbol: t.Code.Symbol}
	}
	b.add(n)
}

func (b *factsBuilder) readOpenAPI() error {
	b.openapi = map[string][2]string{}
	var files []string
	for _, f := range b.src.tree {
		if (strings.HasPrefix(f, "packages/contracts/schemas/dispatch-openapi/paths/") || strings.HasPrefix(f, "packages/contracts/schemas/dispatch-openapi-v2/paths/")) && strings.HasSuffix(f, ".json") {
			files = append(files, f)
		}
	}
	data, err := b.src.read(files...)
	if err != nil {
		return err
	}
	for _, f := range files {
		p, err := url.PathUnescape(strings.TrimSuffix(path.Base(f), ".json"))
		if err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		var ops map[string]json.RawMessage
		if err := json.Unmarshal(data[f], &ops); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		for method, raw := range ops {
			var op struct {
				Description string   `json:"description"`
				Summary     string   `json:"summary"`
				Tags        []string `json:"tags"`
			}
			if json.Unmarshal(raw, &op) != nil {
				continue
			}
			tag := ""
			if len(op.Tags) > 0 {
				tag = op.Tags[0]
			}
			k := strings.ToUpper(method) + " " + p
			if _, ok := b.openapi[k]; !ok {
				b.openapi[k] = [2]string{cmp.Or(op.Summary, op.Description), tag}
			}
		}
	}
	return nil
}

var sentenceEnd = regexp.MustCompile(`\.(\s|$)`)

func firstSentence(s string) string {
	if loc := sentenceEnd.FindStringIndex(s); loc != nil {
		return s[:loc[0]+1]
	}
	return s
}

func (b *factsBuilder) build(reviews, recordedPath string) (*FactsFile, error) {
	f := &FactsFile{Format: "stack-facts/1", System: "legion", Commit: b.src.commit, BuiltBy: "arch-connect facts (" + generatorModule + ")"}
	f.Source.Repository, f.Source.Commit, f.Source.Generator = "cybermonklabs/legion", b.src.commit, generatorModule
	f.Source.Provisional = b.j.Placement.Provisional
	for _, in := range b.j.Inputs {
		f.Source.Inputs = append(f.Source.Inputs, fmt.Sprintf("%s (%s, %d rows)", path.Base(in.File), in.SHA256, in.Rows))
	}
	if err := b.readOpenAPI(); err != nil {
		return nil, err
	}
	for i := range b.j.Programs {
		if b.j.Programs[i].Production != nil {
			b.program(&b.j.Programs[i])
		}
	}
	for _, t := range b.j.Things {
		b.thing(t)
	}
	for _, l := range b.j.Lines {
		fl, err := b.line(l)
		if err != nil {
			return nil, err
		}
		f.Lines = append(f.Lines, fl)
	}
	if recordedPath != "" {
		if err := b.mergeRecorded(f, recordedPath); err != nil {
			return nil, err
		}
	}
	for _, l := range f.Lines {
		for _, k := range l.Gates {
			if !slices.Contains(GateKeys, k) {
				return nil, fmt.Errorf("line %s names gate key %s, which is not one of the gate keys (%s), so no review could pass it", l.ID, k, strings.Join(GateKeys, ", "))
			}
		}
		for _, id := range []string{l.From, l.To} {
			if b.nodes[id] == nil {
				return nil, fmt.Errorf("line %s names node %s, which no program, package, function or thing defines", l.ID, id)
			}
		}
	}
	var err error
	if b.verdicts, err = readVerdicts(reviews, b.judged); err != nil {
		return nil, err
	}
	all := f.Lines
	heldLine := map[string]string{}
	f.Lines = nil
	for _, l := range all {
		hv, vs := b.verdicts.hold(l, b.scrub.text)
		if hv == nil {
			f.Lines = append(f.Lines, l)
			continue
		}
		id := HashJSON(map[string]any{"found_wrong": l.ID})
		heldLine[l.ID] = id
		row := l.ID
		if len(l.Rows) > 0 {
			row = l.Rows[0]
		}
		gates := slices.DeleteFunc(slices.Clone(l.Gates), func(k string) bool { return k == "placement" })
		f.HeldConnections = append(f.HeldConnections, HeldConnection{ID: id, Row: row, Kind: l.Kind, Gates: gates, Why: heldFoundWrong + ": " + hv.says(l), From: new(l.From), To: new(l.To)})
		b.heldWrong = append(b.heldWrong, heldWrongLine{line: l, heldBy: *hv, verdicts: vs})
	}
	passed := map[string]bool{}
	for _, k := range GateKeys {
		g, err := gateKey(k, all, heldLine, reviews, b.scrub.text, b.mainParts)
		if err != nil {
			return nil, err
		}
		passed[k] = g.Passed
		f.Gate = append(f.Gate, g)
	}
	drawable := map[string]bool{}
	for _, l := range f.Lines {
		ok := len(l.Gates) > 0
		for _, k := range l.Gates {
			ok = ok && (k == "placement" || passed[k])
		}
		drawable[l.ID] = ok
	}
	applyFields(f.Lines, f.Gate, drawable)
	b.right = b.checkRight(all, heldLine, drawable, f.Gate)
	counts := map[string]int{}
	type hk struct{ key, why string }
	held := map[hk]int{}
	example := map[hk]string{}
	unresolved := map[string]int{}
	for _, s := range b.j.Rows {
		var where string
		switch {
		case len(s.Lines) > 0 && slices.ContainsFunc(s.Lines, func(id string) bool { return drawable[id] }):
			where = "in a drawable line"
		case len(s.Lines) > 0 && slices.ContainsFunc(s.Lines, func(id string) bool { return heldLine[id] != "" }):
			where = "held: " + heldFoundWrong
			held[hk{s.Key, heldFoundWrong}]++
		case len(s.Lines) > 0:
			where = "held: kind not passed"
			k := hk{s.Key, "kind not passed"}
			held[k]++
		default:
			where = "held: " + s.Category
			k := hk{s.Key, s.Category}
			held[k]++
			if example[k] == "" {
				example[k] = s.Why
			}
			programs := s.Programs
			if len(programs) == 0 && s.Program != "" {
				programs = []string{s.Program}
			}
			if s.Node == "" || s.End == nil {
				programs = nil
			}
			if s.Category == heldUnsettled {
				break
			}
			base := HeldConnection{ID: HeldID(s.ID, ""), Row: s.ID, Kind: cmp.Or(s.Key, s.Kind), Gates: []string{cmp.Or(s.Key, s.Kind)}, Why: s.Category + ": " + s.Why}
			hcs := []HeldConnection{base}
			if len(programs) > 0 {
				hcs = nil
			}
			for _, prog := range programs {
				node, err := b.function(prog, s.End.File, s.End.Symbol)
				if err != nil {
					return nil, err
				}
				hc := base
				hc.ID = HeldID(s.ID, prog)
				if s.Side == "consumer" {
					hc.To = new(node)
				} else {
					hc.From = new(node)
				}
				if s.Category == heldOpen {
					unresolved[node]++
				}
				hcs = append(hcs, hc)
			}
			for _, hc := range hcs {
				if s.Thing != "" && b.nodes[s.Thing] != nil {
					hc.To = new(s.Thing)
				}
				f.HeldConnections = append(f.HeldConnections, hc)
			}
		}
		counts[where]++
	}
	for _, l := range b.j.HeldLines {
		if _, err := b.cites(l.Ends.From); err != nil {
			return nil, err
		}
		if _, err := b.cites(l.Ends.To); err != nil {
			return nil, err
		}
		f.HeldConnections = append(f.HeldConnections, HeldConnection{ID: HashJSON(map[string]any{"held_line": l.ID}), Row: l.Rows[0],
			Kind: l.Kind, Gates: l.Gates, Why: l.Held, From: new(l.From), To: new(l.To)})
	}
	f.Counts = append(f.Counts, Count{"rows read", len(b.j.Rows)})
	sum := 0
	for _, k := range sortedMapKeys(counts) {
		f.Counts = append(f.Counts, Count{k, counts[k]})
		sum += counts[k]
	}
	if sum != len(b.j.Rows) || b.j.Counts["rows read"] != len(b.j.Rows) {
		return nil, &failed{fmt.Sprintf("rows do not add up: %d read, %d accounted for, the join counted %d", len(b.j.Rows), sum, b.j.Counts["rows read"])}
	}
	var keys []hk
	for k := range held {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, c hk) int { return cmp.Or(cmp.Compare(a.key, c.key), cmp.Compare(a.why, c.why)) })
	for _, k := range keys {
		why := k.why
		if example[k] != "" {
			why += " (for example: " + example[k] + ")"
		}
		f.HeldBack = append(f.HeldBack, HeldBack{Kind: cmp.Or(k.key, "(no via)"), Rows: held[k], Why: why})
	}
	for id, n := range unresolved {
		b.nodes[id].Unresolved = n
	}
	for _, id := range b.order {
		f.Nodes = append(f.Nodes, *b.nodes[id])
	}
	if b.j.Placement.Provisional {
		f.Notes = append(f.Notes, Note{About: "placement", Text: "Provisional placement: " + b.j.Placement.Why, By: "arch-connect join", Source: "generated"})
	}
	f.Notes = append(f.Notes, Note{About: "held", Text: "Rows that join nothing are listed in held_connections with their reason; held_back counts them by kind and reason.", By: "arch-connect facts", Source: "generated"})
	return f, nil
}

func (b *factsBuilder) cites(cs []Cite) ([]FactCite, error) {
	var out []FactCite
	for _, c := range cs {
		fc := FactCite{File: c.File, Line: c.Line, Col: c.Col, Symbol: c.Symbol, Expr: c.Expr, Role: c.Via.Role, Program: c.Program,
			Node: c.Node, PlacedBy: c.PlacedBy, Row: c.Row}
		v := c.Via
		fc.Via = &v
		if c.Side != "thing" {
			if _, err := b.function(c.Program, c.File, c.Symbol); err != nil {
				return nil, err
			}
		}
		out = append(out, fc)
	}
	return out, nil
}

func (b *factsBuilder) line(l *Line) (FactLine, error) {
	fl := FactLine{ID: l.ID, Kind: l.Kind, Gates: l.Gates, From: l.From, To: l.To, Name: l.Name, Rows: l.Rows, Provisional: l.Provisional}
	fl.Programs.From, fl.Programs.To = l.FromProgram, l.ToProgram
	var err error
	if fl.Ends.From, err = b.cites(l.Ends.From); err != nil {
		return fl, err
	}
	if fl.Ends.To, err = b.cites(l.Ends.To); err != nil {
		return fl, err
	}
	if fl.Ends.From == nil {
		fl.Ends.From = []FactCite{}
	}
	if fl.Ends.To == nil {
		fl.Ends.To = []FactCite{}
	}
	if l.Coupling != "" {
		fl.Coupling = new(l.Coupling)
	}
	switch {
	case strings.HasPrefix(l.FromProgram, "thing:"):
		fl.Direction = new("from " + b.nodes[l.FromProgram].Name + " to the program that receives it")
	case strings.HasPrefix(l.ToProgram, "thing:"):
		fl.Direction = new("from the program to the thing it uses")
	default:
		fl.Direction = new("from the producer to the consumer")
	}
	if len(l.How) > 0 {
		fl.ResolvedBy = new(strings.Join(l.How, "; "))
	}
	var crosses []string
	for _, a := range l.AlsoLiteral {
		crosses = append(crosses, "also reaches "+a+" when the run-time value equals that route's literal segment")
	}
	for _, a := range l.AlsoSlashed {
		crosses = append(crosses, "also reaches "+a+" when the run-time value holds a slash")
	}
	if crosses != nil {
		fl.Crosses = crosses
	}
	fl.Also = append(slices.Clone(l.AlsoLiteral), l.AlsoSlashed...)
	if l.Through != "" {
		if n := b.nodes[l.Through]; n != nil {
			fl.Via = n.Name
		}
	}
	for _, r := range l.Rows {
		fl.Sources = append(fl.Sources, FactSource{Kind: "generated", Module: generatorModule, Row: r, Gate: l.Kind})
	}
	if l.Kind == "http" && l.ToProgram == storeWords["dispatch"] {
		if d, ok := b.openapi[l.Name]; ok {
			if w := firstSentence(d[0]); w != "" && !hasBanned(b.scrub.text(w)) {
				fl.Words = new(apiWords(w))
			} else if w != "" {
				b.wordsLeftOut = append(b.wordsLeftOut, l.Name)
			}
			if d[1] != "" {
				fl.Group = &Group{Key: "dispatch-api:" + d[1], Words: d[1]}
			}
		}
	}
	return fl, nil
}

func apiWords(sentence string) string {
	return "the route's API description says: “" + sentence + "”"
}

func (b *factsBuilder) mergeRecorded(f *FactsFile, p string) error {
	var rec struct {
		Format string     `json:"format"`
		Lines  []FactLine `json:"lines"`
	}
	if err := readJSON(p, &rec); err != nil {
		return err
	}
	if rec.Format != "legion-recorded/1" {
		return fmt.Errorf("%s: format %q, want legion-recorded/1", p, rec.Format)
	}
	merged, added := 0, 0
	var wordsOut []string
	for _, r := range rec.Lines {
		i := slices.IndexFunc(f.Lines, func(l FactLine) bool { return l.From == r.From && l.To == r.To && l.Name == r.Name })
		if i >= 0 {
			f.Lines[i].Sources = append(f.Lines[i].Sources, r.Sources...)
			merged++
			continue
		}
		for _, id := range []string{r.From, r.To} {
			if b.nodes[id] == nil {
				return fmt.Errorf("recorded line %s names node %s, which this file does not define", r.ID, id)
			}
		}
		if r.Words != nil && hasBanned(b.scrub.text(*r.Words)) {
			r.Words = nil
			wordsOut = append(wordsOut, r.Name)
		}
		f.Lines = append(f.Lines, r)
		added++
	}
	fmt.Printf("recorded lines: %d read; %d added their sources to a code line; %d added as their own lines\n", len(rec.Lines), merged, added)
	if len(wordsOut) > 0 {
		fmt.Printf("recorded words left out (they hold a text the explorer's export bans): %d, e.g. %s\n", len(wordsOut), wordsOut[0])
	}
	return nil
}

func (b *factsBuilder) report(f *FactsFile) error {
	kinds := map[string]int{}
	for _, n := range f.Nodes {
		kinds[n.Kind]++
	}
	fmt.Printf("nodes: %d (", len(f.Nodes))
	for i, k := range sortedMapKeys(kinds) {
		if i > 0 {
			fmt.Print(", ")
		}
		fmt.Printf("%s %d", k, kinds[k])
	}
	fmt.Printf(")\nlines: %d\n", len(f.Lines))
	fmt.Println("gate:")
	for _, g := range f.Gate {
		fmt.Printf("  %-19s lines %5d  passed %-5v  %s\n", g.Key, g.Rows, g.Passed, g.Why)
	}
	fmt.Println("rows:")
	sum := 0
	for _, c := range f.Counts {
		fmt.Printf("  %-36s %6d\n", c.What, c.Rows)
		if c.What != "rows read" {
			sum += c.Rows
		}
	}
	fmt.Printf("  %-36s %6d (= rows read)\n", "sum of the places above", sum)
	b.reportHeld()
	b.reportRight()
	return nil
}
