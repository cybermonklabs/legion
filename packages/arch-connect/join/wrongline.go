package join

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// JudgedVerdict is one reviewer's verdict on one line, found by the line's judged hash (or, for a
// gate key's round whose bundle was not kept, by the line's id, which hashes its ends too).
type JudgedVerdict struct {
	Hash    string
	ID      string
	At      time.Time
	Source  string
	File    string
	By      string
	Verdict Verdict
	Kind    string
	Name    string
	Item    *SampleItem
}

type verdictIndex struct {
	byHash        map[string][]JudgedVerdict
	byID          map[string][]JudgedVerdict
	read, notRead []string
}

// JudgedRecord is a record of verdicts that names each line's judged hash, made once by the
// judged-record command from a record keyed by line ids and the lines those ids named.
type JudgedRecord struct {
	Format   string              `json:"format"`
	Name     string              `json:"name"`
	MadeBy   string              `json:"made_by"`
	Source   FileRef             `json:"source"`
	Lines    FileRef             `json:"lines"`
	Batches  []FileRef           `json:"batches,omitempty"`
	By       string              `json:"by"`
	At       string              `json:"at"`
	Command  string              `json:"command"`
	Verdicts []JudgedRecordEntry `json:"verdicts"`
}

// FileRef names a file by its path and sha256 (and, for a facts file, its commit; for a batch, its
// reviewer).
type FileRef struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Commit string `json:"commit,omitempty"`
	By     string `json:"by,omitempty"`
}

// JudgedRecordEntry is one verdict with the line it judged.
type JudgedRecordEntry struct {
	ID         string  `json:"id"`
	SourceID   string  `json:"source_id"`
	Kind       string  `json:"kind"`
	Name       string  `json:"name"`
	JudgedHash string  `json:"judged_hash"`
	By         string  `json:"by"`
	At         string  `json:"at"`
	Verdict    Verdict `json:"verdict"`
}

const judgedFormat = "legion-judged-verdicts/1"

func verdictSays(v Verdict, l FactLine) (wrong, right bool) {
	j := Judge(v, l)
	wrong = j.Real == "FALSE" || j.EndsFrom == "WRONG" || j.EndsTo == "WRONG"
	return wrong, !wrong && j.Real == "REAL"
}

func (ix *verdictIndex) hold(l FactLine, text func(string) string) (*JudgedVerdict, []JudgedVerdict) {
	if ix == nil {
		return nil, nil
	}
	vs := slices.Concat(ix.byHash[LineJudgedHash(textLine(l, text))], ix.byID[l.ID])
	return decide(vs, l), vs
}

func decide(vs []JudgedVerdict, l FactLine) *JudgedVerdict {
	var newest time.Time
	var holding *JudgedVerdict
	decided := false
	for i := range vs {
		wrong, right := verdictSays(vs[i].Verdict, l)
		switch {
		case !wrong && !right:
		case !decided || vs[i].At.After(newest):
			newest, decided, holding = vs[i].At, true, nil
			if wrong {
				holding = &vs[i]
			}
		case vs[i].At.Equal(newest) && wrong && holding == nil:
			holding = &vs[i]
		}
	}
	return holding
}

func (v JudgedVerdict) says(l FactLine) string {
	j := Judge(v.Verdict, l)
	what := "false"
	switch {
	case j.Real == "FALSE":
	case j.EndsFrom == "WRONG" && j.EndsTo == "WRONG":
		what = "wrong at both ends"
	case j.EndsFrom == "WRONG":
		what = "wrong at its from end"
	default:
		what = "wrong at its to end"
	}
	return fmt.Sprintf("%s (%s) found it %s; the hold lifts when the line or its code changes, or when a newer check finds it right", v.Source, v.At.UTC().Format(time.RFC3339), what)
}

func sha256File(p string) (string, error) {
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func parseAt(at, file string) (time.Time, error) {
	if at == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return t, fmt.Errorf("%s: its time %q is not an RFC 3339 time, so its verdicts cannot be ordered", file, at)
	}
	return t, nil
}

func recordVerdicts(r *Review) []Verdict {
	if len(r.Verdicts) > 0 {
		return r.Verdicts
	}
	return r.Items
}

func (ix *verdictIndex) addBundled(p, source string, r *Review, b *SampleBundle) error {
	at, err := parseAt(r.At, p)
	if err != nil {
		return err
	}
	items := map[string]SampleItem{}
	for _, it := range b.Items {
		items[it.ID] = it
	}
	vs := recordVerdicts(r)
	for _, v := range vs {
		it, ok := items[v.ID]
		if !ok {
			return fmt.Errorf("%s: a verdict on %s, which its bundle does not show, so no judged hash names the line it read", p, v.ID)
		}
		h := judgedHash(it.Kind, it.From, it.To)
		name := it.Thing
		if it.Seen != nil && it.Seen.Name != "" {
			name = it.Seen.Name
		}
		ix.byHash[h] = append(ix.byHash[h], JudgedVerdict{Hash: h, ID: v.ID, At: at, Source: source, File: p, By: r.By, Verdict: v, Kind: it.Kind, Name: name, Item: &it})
	}
	ix.read = append(ix.read, fmt.Sprintf("%s: %d verdicts", source, len(vs)))
	return nil
}

func readVerdicts(reviews string, judged []string) (*verdictIndex, error) {
	ix := &verdictIndex{byHash: map[string][]JudgedVerdict{}, byID: map[string][]JudgedVerdict{}}
	covered := map[string]string{}
	for _, dir := range judged {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
				continue
			}
			p := filepath.Join(dir, e.Name())
			var jr JudgedRecord
			if err := readJSON(p, &jr); err != nil {
				return nil, fmt.Errorf("judged record %s: %w", p, err)
			}
			if jr.Format != judgedFormat || jr.Name == "" || len(jr.Verdicts) == 0 {
				return nil, fmt.Errorf("judged record %s: format %q, name %q, %d verdicts; want %s with a name and verdicts", p, jr.Format, jr.Name, len(jr.Verdicts), judgedFormat)
			}
			covered[filepath.Base(jr.Source.File)] = jr.Source.SHA256
			for _, v := range jr.Verdicts {
				at, err := parseAt(v.At, p)
				if err != nil {
					return nil, err
				}
				if v.JudgedHash == "" {
					return nil, fmt.Errorf("judged record %s: the verdict on %s names no judged hash", p, v.ID)
				}
				ix.byHash[v.JudgedHash] = append(ix.byHash[v.JudgedHash], JudgedVerdict{Hash: v.JudgedHash, ID: v.ID, At: at, Source: "judged record " + jr.Name, File: p, By: v.By, Verdict: v.Verdict, Kind: v.Kind, Name: v.Name})
			}
			ix.read = append(ix.read, fmt.Sprintf("judged record %s: %d verdicts", jr.Name, len(jr.Verdicts)))
		}
	}
	if reviews == "" {
		return ix, nil
	}
	entries, err := os.ReadDir(reviews)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ix, nil
		}
		return nil, err
	}
	for _, e := range entries {
		m := reviewFile.FindStringSubmatch(e.Name())
		if e.IsDir() || m == nil {
			continue
		}
		p := filepath.Join(reviews, e.Name())
		key := m[1]
		round := 0
		fmt.Sscan(m[2], &round)
		b, err := reviewBundle(reviews, key, round)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(GateKeys, key) {
			ix.notRead = append(ix.notRead, fmt.Sprintf("%s: %s is not a gate key, so its verdicts judge rows, not lines", e.Name(), key))
			continue
		}
		var r Review
		if err := readJSON(p, &r); err != nil {
			return nil, fmt.Errorf("review record %s: %w", p, err)
		}
		source := fmt.Sprintf("review round %s r%d", key, round)
		if b != nil {
			if err := ix.addBundled(p, source, &r, b); err != nil {
				return nil, err
			}
			continue
		}
		at, err := parseAt(r.At, p)
		if err != nil {
			return nil, err
		}
		vs := recordVerdicts(&r)
		for _, v := range vs {
			if !strings.HasPrefix(v.ID, "sha256:") {
				return nil, fmt.Errorf("review record %s has no bundle, and its verdict on %s names a line by an id that does not hash the line's ends: keep the round's bundle in %s", p, v.ID, filepath.Join(reviews, "bundles"))
			}
			ix.byID[v.ID] = append(ix.byID[v.ID], JudgedVerdict{ID: v.ID, At: at, Source: source, File: p, By: r.By, Verdict: v, Kind: key})
		}
		ix.read = append(ix.read, fmt.Sprintf("%s: %d verdicts (no bundle: found by line id)", source, len(vs)))
	}
	sup := filepath.Join(reviews, "supplemental")
	bundles, err := filepath.Glob(filepath.Join(sup, "bundles", "*", "sample-*.json"))
	if err != nil {
		return nil, err
	}
	byFile := map[string]*SampleBundle{}
	for _, p := range bundles {
		var b SampleBundle
		if err := readJSON(p, &b); err != nil {
			return nil, fmt.Errorf("supplement bundle %s: %w", p, err)
		}
		byFile[filepath.Base(b.VerdictFile)] = &b
	}
	recs, err := filepath.Glob(filepath.Join(sup, "*.json"))
	if err != nil {
		return nil, err
	}
	for _, p := range recs {
		name := filepath.Base(p)
		if b := byFile[name]; b != nil {
			var r Review
			if err := readJSON(p, &r); err != nil {
				return nil, fmt.Errorf("line supplement %s: %w", p, err)
			}
			if err := ix.addBundled(p, "line supplement "+name, &r, b); err != nil {
				return nil, err
			}
			continue
		}
		want, ok := covered[name]
		if !ok {
			return nil, fmt.Errorf("line supplement %s has no bundle and no judged record: make one with arch-connect judged-record, and give its folder with --judged", p)
		}
		got, err := sha256File(p)
		if err != nil {
			return nil, err
		}
		if got != want {
			return nil, fmt.Errorf("line supplement %s changed since its judged record was made (sha256 %s, the record converted %s): make the judged record again", p, got, want)
		}
	}
	return ix, nil
}

type heldWrongLine struct {
	line     FactLine
	heldBy   JudgedVerdict
	verdicts []JudgedVerdict
}

// HeldWrongVerdict is one verdict on a held line, as the held-wrong file lists it.
type HeldWrongVerdict struct {
	Source   string   `json:"source"`
	File     string   `json:"file"`
	By       string   `json:"by"`
	At       string   `json:"at"`
	Wrong    bool     `json:"wrong"`
	Real     string   `json:"real"`
	EndsFrom string   `json:"ends_from"`
	EndsTo   string   `json:"ends_to"`
	Verdict  string   `json:"verdict"`
	Failed   []string `json:"failed"`
	Why      string   `json:"why"`
}

// HeldWrongEntry is one held line in the held-wrong file: wrong_verdicts counts the verdicts on
// its judged hash that find it false or wrong at an end.
type HeldWrongEntry struct {
	ID           string             `json:"id"`
	Kind         string             `json:"kind"`
	Name         string             `json:"name"`
	From         string             `json:"from"`
	To           string             `json:"to"`
	JudgedHash   string             `json:"judged_hash"`
	HeldBy       string             `json:"held_by"`
	HeldByFile   string             `json:"held_by_file"`
	WrongVerdict int                `json:"wrong_verdicts"`
	Verdicts     []HeldWrongVerdict `json:"verdicts"`
}

func (b *factsBuilder) heldWrongFile(f *FactsFile) any {
	var out []HeldWrongEntry
	for _, h := range b.heldWrong {
		e := HeldWrongEntry{ID: h.line.ID, Kind: h.line.Kind, Name: b.scrub.text(h.line.Name), From: b.scrub.text(h.line.From), To: b.scrub.text(h.line.To),
			JudgedHash: LineJudgedHash(textLine(h.line, b.scrub.text)), HeldBy: h.heldBy.Source, HeldByFile: h.heldBy.File}
		for _, v := range h.verdicts {
			wrong, _ := verdictSays(v.Verdict, h.line)
			if wrong {
				e.WrongVerdict++
			}
			j := Judge(v.Verdict, h.line)
			at := ""
			if !v.At.IsZero() {
				at = v.At.UTC().Format(time.RFC3339)
			}
			e.Verdicts = append(e.Verdicts, HeldWrongVerdict{Source: v.Source, File: v.File, By: v.By, At: at, Wrong: wrong, Real: j.Real, EndsFrom: j.EndsFrom, EndsTo: j.EndsTo,
				Verdict: v.Verdict.Verdict, Failed: v.Verdict.Failed, Why: v.Verdict.Why})
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, c HeldWrongEntry) int { return strings.Compare(a.Kind+a.ID, c.Kind+c.ID) })
	return map[string]any{"format": "legion-held-wrong/1", "commit": f.Commit, "rule": heldFoundWrong, "lines": out}
}

func (b *factsBuilder) reportHeld() {
	if b.verdicts == nil {
		return
	}
	fmt.Println("verdicts read:")
	for _, s := range b.verdicts.read {
		fmt.Println("  " + s)
	}
	for _, s := range b.verdicts.notRead {
		fmt.Println("  not read: " + s)
	}
	byKind, bySource := map[string]int{}, map[string]int{}
	for _, h := range b.heldWrong {
		byKind[h.line.Kind]++
		bySource[h.heldBy.Source]++
	}
	fmt.Printf("held, %s: %d lines\n", heldFoundWrong, len(b.heldWrong))
	for _, k := range sortedMapKeys(byKind) {
		fmt.Printf("  kind %-24s %4d\n", k, byKind[k])
	}
	for _, s := range sortedMapKeys(bySource) {
		fmt.Printf("  by %-40s %4d\n", s, bySource[s])
	}
}

func mainJudgedRecord(args []string) error {
	fs := flag.NewFlagSet("judged-record", flag.ContinueOnError)
	linesPath := fs.String("lines", "", "the stack-facts/1 file whose lines the verdicts' ids name")
	verdictsPath := fs.String("verdicts", "", "the verdict record to convert")
	name := fs.String("name", "", "the judged record's name, which the held reason quotes")
	by := fs.String("by", "", "a sweep: who ran it")
	at := fs.String("at", "", "a sweep: when its verdicts were written (RFC 3339)")
	var batches multi
	fs.Var(&batches, "batch", "a sweep: REVIEWER=FILE, a batch the reviewer checked; repeat for each batch")
	out := fs.String("out", "", "the judged record (legion-judged-verdicts/1)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *linesPath == "" || *verdictsPath == "" || *name == "" || *out == "" || fs.NArg() != 0 {
		return errors.New("usage: arch-connect judged-record --lines facts.json --verdicts FILE --name NAME --out FILE [--by WHO --at TIME --batch REVIEWER=FILE...]")
	}
	var f FactsFile
	if err := readJSON(*linesPath, &f); err != nil {
		return err
	}
	factsSHA, err := sha256File(*linesPath)
	if err != nil {
		return err
	}
	srcSHA, err := sha256File(*verdictsPath)
	if err != nil {
		return err
	}
	abs := func(p string) string { a, _ := filepath.Abs(p); return a }
	var cmd []string
	for _, a := range args {
		cmd = append(cmd, fmt.Sprintf("%q", a))
	}
	rec := JudgedRecord{Format: judgedFormat, Name: *name, MadeBy: "arch-connect judged-record (" + generatorModule + ")",
		Source: FileRef{File: abs(*verdictsPath), SHA256: srcSHA}, Lines: FileRef{File: abs(*linesPath), SHA256: factsSHA, Commit: f.Commit},
		Command: "arch-connect judged-record " + strings.Join(cmd, " ")}
	find := func(id string) (FactLine, error) {
		var hits []FactLine
		for _, l := range f.Lines {
			if l.ID == id || len(id) >= 12 && strings.HasPrefix(strings.TrimPrefix(l.ID, "sha256:"), id) {
				hits = append(hits, l)
			}
		}
		if len(hits) != 1 {
			return FactLine{}, &failed{fmt.Sprintf("id %s names %d lines of %s; it must name one", id, len(hits), *linesPath)}
		}
		return hits[0], nil
	}
	add := func(id string, v Verdict, who, when string) error {
		l, err := find(id)
		if err != nil {
			return err
		}
		if _, err := parseAt(when, *verdictsPath); err != nil || when == "" {
			return fmt.Errorf("the verdict on %s has no RFC 3339 time (%q)", id, when)
		}
		v.ID = l.ID
		rec.Verdicts = append(rec.Verdicts, JudgedRecordEntry{ID: l.ID, SourceID: id, Kind: l.Kind, Name: l.Name, JudgedHash: LineJudgedHash(l), By: who, At: when, Verdict: v})
		return nil
	}
	var form struct {
		By          string            `json:"by"`
		At          string            `json:"at"`
		FactsSHA256 string            `json:"facts_sha256"`
		Verdicts    []Verdict         `json:"verdicts"`
		Wrong       map[string]string `json:"wrong"`
		WrongEnd    map[string]string `json:"wrong_end"`
	}
	if err := readJSON(*verdictsPath, &form); err != nil {
		return err
	}
	switch {
	case len(form.Verdicts) > 0:
		if *by != "" || *at != "" || len(batches) > 0 || len(form.Wrong)+len(form.WrongEnd) > 0 {
			return errors.New("a verdict list names its own reviewer and time: give no --by, --at or --batch")
		}
		if strings.TrimPrefix(form.FactsSHA256, "sha256:") != factsSHA {
			return &failed{fmt.Sprintf("%s names facts sha256 %q, and %s has sha256 %s: give the facts file its ids name", *verdictsPath, form.FactsSHA256, *linesPath, factsSHA)}
		}
		rec.By, rec.At = form.By, form.At
		for _, v := range form.Verdicts {
			if err := add(v.ID, v, form.By, form.At); err != nil {
				return err
			}
		}
	case len(form.Wrong)+len(form.WrongEnd) > 0:
		if *by == "" || *at == "" || len(batches) == 0 {
			return errors.New("a sweep names no reviewer or time: give --by, --at and each --batch REVIEWER=FILE")
		}
		rec.By, rec.At = *by, *at
		type batchLine struct {
			Line   string `json:"line"`
			Sender string `json:"sender_program"`
		}
		reviewer, sender := map[string]string{}, map[string]string{}
		for _, spec := range batches {
			who, p, ok := strings.Cut(spec, "=")
			if !ok || who == "" || p == "" {
				return fmt.Errorf("--batch %q: want REVIEWER=FILE", spec)
			}
			var lines []batchLine
			if err := readJSON(p, &lines); err != nil {
				return err
			}
			sum, err := sha256File(p)
			if err != nil {
				return err
			}
			rec.Batches = append(rec.Batches, FileRef{File: abs(p), SHA256: sum, By: who})
			for _, bl := range lines {
				if r, ok := reviewer[bl.Line]; ok && r != who {
					return fmt.Errorf("line %s is in the batches of %s and %s", bl.Line, r, who)
				}
				reviewer[bl.Line], sender[bl.Line] = who, bl.Sender
			}
		}
		for _, id := range sortedMapKeys(form.Wrong) {
			if _, ok := form.WrongEnd[id]; ok {
				return fmt.Errorf("line %s is both wrong and wrong at an end in %s", id, *verdictsPath)
			}
			if form.Wrong[id] != "reach" {
				return &failed{fmt.Sprintf("line %s: failing check %q; this command reads only reach (the sending program does not run the code that sends)", id, form.Wrong[id])}
			}
			if reviewer[id] == "" {
				return &failed{fmt.Sprintf("line %s is in no batch, so no reviewer is known for it", id)}
			}
			v := Verdict{Verdict: "wrong", Real: "FALSE", Failed: []string{"reach"}, Why: "the sweep found that the sending program does not run the code that sends (failing check: reach)"}
			if err := add(id, v, reviewer[id], *at); err != nil {
				return err
			}
		}
		for _, id := range sortedMapKeys(form.WrongEnd) {
			l, err := find(id)
			if err != nil {
				return err
			}
			if reviewer[id] == "" {
				return &failed{fmt.Sprintf("line %s is in no batch, so no reviewer is known for it", id)}
			}
			v := Verdict{Verdict: "wrong", Real: "REAL", Why: form.WrongEnd[id]}
			switch sender[id] {
			case l.Programs.From:
				v.EndsFrom, v.Failed = "WRONG", []string{"ends_from"}
			case l.Programs.To:
				v.EndsTo, v.Failed = "WRONG", []string{"ends_to"}
			default:
				return &failed{fmt.Sprintf("line %s: its batch's sender program %s is neither end's program (%s, %s)", id, sender[id], l.Programs.From, l.Programs.To)}
			}
			if err := add(id, v, reviewer[id], *at); err != nil {
				return err
			}
		}
	default:
		return &failed{"UNKNOWN: " + *verdictsPath + " holds no verdicts in a form this command reads"}
	}
	slices.SortFunc(rec.Verdicts, func(a, c JudgedRecordEntry) int { return strings.Compare(a.ID, c.ID) })
	if err := writeJSON(*out, rec); err != nil {
		return err
	}
	fmt.Printf("judged record %s: %d verdicts on lines of %s (sha256 %s) -> %s\n", *name, len(rec.Verdicts), *linesPath, factsSHA, *out)
	return nil
}
