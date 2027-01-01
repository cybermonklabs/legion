package join

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// IsCommand says whether the word is one of this package's subcommands.
func IsCommand(word string) bool {
	return word == "join" || word == "facts" || word == "sample" || word == "judged-record"
}

// Main runs a subcommand and returns the process exit code.
func Main(cmd string, args []string) int {
	var err error
	switch cmd {
	case "join":
		err = mainJoin(args)
	case "facts":
		err = mainFacts(args)
	case "sample":
		err = mainSample(args)
	case "judged-record":
		err = mainJudgedRecord(args)
	default:
		err = fmt.Errorf("unknown command %s", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "arch-connect "+cmd+": "+err.Error())
		var fail *failed
		if errors.As(err, &fail) {
			return 1
		}
		return 2
	}
	return 0
}

type failed struct{ msg string }

func (f *failed) Error() string { return f.msg }

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(s string) error { *m = append(*m, s); return nil }

func mainJoin(args []string) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	out := fs.String("out", "", "joined lines and every row's status (legion-join/1)")
	var placements multi
	fs.Var(&placements, "placement", "a placement file (legion-placement/1); repeat for the TypeScript placement")
	reach := fs.String("reach", "", "until a placement file exists: a legion-connections/2 file with entries and reach_by_function, for a provisional placement")
	seedsFrom := fs.String("seeds-from", "", "with --reach: a JSON file whose programs object lists the seed programs (Go import paths)")
	seeds := fs.String("seeds", "", "with --reach: seed programs as repository folders, comma separated")
	check := fs.String("check", "", "write the whole-file checks report here and fail when a check finds a fault")
	uncalled := fs.String("uncalled", "", "write the served HTTP routes that no call in the rows reaches here (legion-routes-without-caller/1)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || fs.NArg() == 0 || (len(placements) == 0) == (*reach == "") {
		return errors.New("usage: arch-connect join --out joined.json (--placement placement.json [--placement placement.ts.json] | --reach rows.json [--seeds-from file | --seeds dirs]) [--check report.json] [--uncalled routes.json] ROWS[#kind,kind]...")
	}
	var files []*RowFile
	paths := map[string]string{}
	for _, spec := range fs.Args() {
		f, err := ReadRowFile(spec)
		if err != nil {
			return err
		}
		if p, ok := paths[f.Label]; ok && p != f.Path {
			return fmt.Errorf("row files %s and %s have one name, %s: give each rows file its own name", p, f.Path, f.Label)
		}
		paths[f.Label] = f.Path
		files = append(files, f)
		fmt.Printf("read %s: %d rows\n", f.Label, len(f.Rows))
	}
	var pl *Placement
	if len(placements) > 0 {
		var err error
		if pl, err = ReadPlacement(placements...); err != nil {
			return err
		}
		applied := 0
		for _, m := range pl.Pruned {
			applied += len(m)
		}
		fmt.Printf("placement pruned marks: %d applied; skipped: %d function-level records of programs by_function no longer lists, %d site marks in programs not in production\n", applied, pl.PrunedRecords, pl.PrunedNotProduction)
	} else {
		var doc *RowFile
		for _, f := range files {
			if sameFile(f.Path, *reach) && f.Took == nil {
				doc = f
			}
		}
		if doc == nil {
			var err error
			if doc, err = ReadRowFile(*reach); err != nil {
				return err
			}
		}
		list, err := seedList(doc, *seedsFrom, *seeds)
		if err != nil {
			return err
		}
		why := fmt.Sprintf("the placement lane has not delivered rows/placement/placement.json; programs and the functions they run come from the entry reach in %s; production programs are the seeds (%s), every legion command, and what their code starts", doc.Label, strings.Join(list, ", "))
		pl = ProvisionalPlacement(doc, list, why)
		fmt.Printf("provisional placement from %s: %d programs, %d production\n", doc.Label, len(pl.Programs), countProduction(pl))
	}
	joined := Join(pl, files)
	if len(joined.Refused) > 0 {
		return fmt.Errorf("the join refuses %d tables whose rows disagree on the owner:\n  %s", len(joined.Refused), strings.Join(joined.Refused, "\n  "))
	}
	if err := writeJSON(*out, joined); err != nil {
		return err
	}
	printCounts(joined)
	if *uncalled != "" {
		if err := writeJSON(*uncalled, joined.Uncalled); err != nil {
			return err
		}
		joined.Uncalled.Print(os.Stdout)
	}
	if *check != "" {
		report := Check(pl, files, joined)
		if err := writeJSON(*check, report); err != nil {
			return err
		}
		report.Print(os.Stdout)
		if report.FaultCount() > 0 {
			return &failed{fmt.Sprintf("the whole-file checks found %d faults (see %s)", report.FaultCount(), *check)}
		}
	}
	return nil
}

func countProduction(pl *Placement) int {
	n := 0
	for _, p := range pl.Programs {
		if p.Production != nil {
			n++
		}
	}
	return n
}

func sameFile(a, b string) bool {
	x, err1 := filepath.Abs(a)
	y, err2 := filepath.Abs(b)
	return err1 == nil && err2 == nil && x == y
}

func seedList(doc *RowFile, from, dirs string) ([]string, error) {
	var out []string
	for _, d := range strings.Split(dirs, ",") {
		if d = strings.TrimSpace(d); d != "" {
			out = append(out, d)
		}
	}
	if from != "" {
		data, err := os.ReadFile(from)
		if err != nil {
			return nil, err
		}
		var f struct {
			Programs map[string][]string `json:"programs"`
		}
		if err := json.Unmarshal(data, &f); err != nil {
			return nil, err
		}
		for _, list := range f.Programs {
			for _, imp := range list {
				for _, e := range doc.Entries {
					if e.Name == imp {
						out = append(out, filepath.ToSlash(filepath.Dir(e.File)))
					}
				}
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out), nil
}

func printCounts(j *Joined) {
	fmt.Printf("lines: %d\n", len(j.Lines))
	byKind := map[string]int{}
	for _, l := range j.Lines {
		byKind[l.Kind]++
	}
	for _, k := range sortedMapKeys(byKind) {
		fmt.Printf("  %-12s %d\n", k, byKind[k])
	}
	fmt.Printf("rows read %d = in a line %d", j.Counts["rows read"], j.Counts["in a line"])
	for _, k := range sortedMapKeys(j.Counts) {
		if strings.HasPrefix(k, "held: ") {
			fmt.Printf(" + %s %d", k, j.Counts[k])
		}
	}
	fmt.Println()
	fmt.Printf("TypeScript rows %d, placed by file only (no by_function key) %d\n", j.TSRows, j.TSByFile)
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".arch-connect-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	enc := json.NewEncoder(tmp)
	enc.SetIndent("", " ")
	enc.SetEscapeHTML(false)
	if err := errors.Join(enc.Encode(v), tmp.Chmod(0o644), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}
