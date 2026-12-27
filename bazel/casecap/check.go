package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"go/token"
	"io"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"
)

const defaultCap = 60

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }

func run(args []string, out io.Writer) int {
	flags := flag.NewFlagSet("check", flag.ContinueOnError)
	flags.SetOutput(out)
	runner := flags.String("runner", "", "go or bun")
	target := flags.String("target", "", "public test label")
	caps := flags.String("caps", "", "cap fragment path or default")
	directory := flags.String("bun-directory", ".", "Bun command directory relative to the repository")
	bunDefault := flags.Float64("bun-default", defaultCap, "default Bun case cap in seconds, at most 60")
	bunTimings := flags.String("bun-timings", "", "Bun per-file timings JSON")
	bunCharges := flags.String("bun-charges", "", "Bun charged case intervals JSONL")
	var files []string
	flags.Func("records", "one or more record paths; may repeat the flag", func(file string) error {
		if file == "" {
			return errors.New("empty record path")
		}
		files = append(files, file)
		return nil
	})
	// Permit --records path path ... as well as repeated --records flags.
	var rewritten []string
	for i := 0; i < len(args); i++ {
		rewritten = append(rewritten, args[i])
		if args[i] == "--records" && i+1 < len(args) {
			i++
			rewritten = append(rewritten, args[i])
			for i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				rewritten = append(rewritten, "--records", args[i])
			}
		}
	}
	if err := flags.Parse(rewritten); err != nil {
		return 2
	}
	fault := func(err error) int {
		fmt.Fprintf(out, "%s: case cap instrumentation: %v\n", *target, err)
		return 2
	}
	if flags.NArg() != 0 || (*runner != "go" && *runner != "bun") || *target == "" || *caps == "" || len(files) == 0 {
		return fault(errors.New("require --runner go|bun --target label --caps path|default --records path..."))
	}
	if *runner == "bun" && *directory != "." && !repoPath(*directory) {
		return fault(fmt.Errorf("Bun command directory %q is not repository-relative", *directory))
	}
	if *runner == "bun" && (!durationOK(*bunDefault) || *bunDefault <= 0 || *bunDefault > defaultCap) {
		return fault(fmt.Errorf("invalid Bun default cap %v s", *bunDefault))
	}
	exceptions, err := readCaps(*runner, *caps)
	if err != nil {
		return fault(err)
	}
	seen := make(map[string]bool, len(exceptions))
	failed := false
	observe := func(id string, seconds, wait float64, executed bool) error {
		listedCap, listed := exceptions[id]
		cap, source := float64(defaultCap), "default"
		if *runner == "bun" && !strings.HasPrefix(id, `[""`) && *bunDefault < cap {
			cap, source = *bunDefault, "Bun command default"
		}
		if listed {
			if *runner == "bun" && seen[id] {
				return fmt.Errorf("ambiguous exception %s (duplicate Bun registration)", id)
			}
			seen[id] = true
			cap, source = float64(listedCap), *caps
		}
		if own := seconds - wait; executed && own > cap {
			took := strconv.FormatFloat(seconds, 'f', -1, 64) + " s"
			if wait > 0 {
				took += ", " + strconv.FormatFloat(wait, 'f', -1, 64) + " s of it waiting for a slot other tests share, " +
					strconv.FormatFloat(own, 'f', -1, 64) + " s of its own"
			}
			fmt.Fprintf(out, "%s: %s took %s; cap %s s (%s)\n", *target, id, took, strconv.FormatFloat(cap, 'f', -1, 64), source)
			failed = true
		}
		return nil
	}
	var bunFiles map[string]bunFileClock
	if *runner == "bun" {
		bunFiles, err = loadBunFileClocks(*directory, *bunTimings, *bunCharges)
		if err != nil {
			return fault(err)
		}
	}
	for _, file := range files {
		f, err := os.Open(file)
		if err != nil {
			return fault(fmt.Errorf("cannot read records: %w", err))
		}
		if *runner == "go" {
			err = readGo(f, observe)
		} else {
			err = readBun(f, *directory, bunFiles, observe)
		}
		closeErr := f.Close()
		if err != nil {
			return fault(fmt.Errorf("%s: %w", file, err))
		}
		if closeErr != nil {
			return fault(closeErr)
		}
	}
	if failed {
		return 1
	}
	return 0
}

type observation func(id string, seconds, wait float64, executed bool) error

func repoPath(file string) bool {
	return file != "" && file != "." && file != ".." && !strings.HasPrefix(file, "../") && !path.IsAbs(file) && !strings.ContainsAny(file, "\\\x00") && path.Clean(file) == file
}

func validGoName(name string) bool {
	return token.IsIdentifier(name) && (strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Fuzz") || strings.HasPrefix(name, "Example"))
}

func caseID(parts []string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(parts)
	return string(b.Bytes()[:b.Len()-1])
}

func scanLines(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), 1<<20)
	return s
}

func readCaps(runner, file string) (map[string]int, error) {
	if file == "default" {
		return nil, nil
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("cannot read caps: %w", err)
	}
	defer f.Close()
	caps := map[string]int{}
	s := scanLines(f)
	previous := ""
	for n := 1; s.Scan(); n++ {
		id, limit, ok := strings.Cut(s.Text(), "\t")
		var parts []string
		cap, capErr := strconv.Atoi(limit)
		if !ok || !utf8.ValidString(id) || json.Unmarshal([]byte(id), &parts) != nil || caseID(parts) != id || capErr != nil || cap < 1 || strconv.Itoa(cap) != limit || previous >= id {
			return nil, fmt.Errorf("%s:%d: malformed, out-of-order or duplicate cap row", file, n)
		}
		switch {
		case len(parts) == 1 && validGoName(parts[0]):
			if runner == "go" {
				caps[id] = cap
			}
		case len(parts) >= 2 && repoPath(parts[0]):
			if runner == "bun" {
				caps[id] = cap
			}
		default:
			return nil, fmt.Errorf("%s:%d: invalid case identity %s", file, n, id)
		}
		previous = id
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if previous == "" {
		return nil, fmt.Errorf("%s: empty fragment; declare default instead", file)
	}
	return caps, nil
}

func durationOK(seconds float64) bool {
	return !math.IsNaN(seconds) && !math.IsInf(seconds, 0) && seconds >= 0
}

func readGo(r io.Reader, observe observation) error {
	s := scanLines(r)
	complete := false
	for n := 1; s.Scan(); n++ {
		if complete {
			return fmt.Errorf("line %d: record after completion footer", n)
		}
		var row struct {
			Case           *string  `json:"case"`
			Status         *string  `json:"status"`
			Seconds        *float64 `json:"seconds"`
			Wait           *float64 `json:"wait"`
			Complete       *bool    `json:"complete"`
			OutsideSeconds *float64 `json:"outside_seconds"`
		}
		d := json.NewDecoder(bytes.NewReader(s.Bytes()))
		d.DisallowUnknownFields()
		malformed := fmt.Errorf("line %d: malformed Go record", n)
		if !utf8.Valid(s.Bytes()) || d.Decode(&row) != nil || d.Decode(new(json.RawMessage)) != io.EOF {
			return malformed
		}
		if row.Complete != nil {
			if !*row.Complete || row.Case != nil || row.Status != nil || row.Seconds != nil || row.Wait != nil ||
				row.OutsideSeconds == nil || !durationOK(*row.OutsideSeconds) {
				return malformed
			}
			complete = true
			if err := observe(`[""]`, *row.OutsideSeconds, 0, true); err != nil {
				return err
			}
			continue
		}
		if row.Case == nil || !validGoName(*row.Case) || row.Status == nil || row.Seconds == nil ||
			!durationOK(*row.Seconds) || row.OutsideSeconds != nil {
			return malformed
		}
		switch *row.Status {
		case "pass", "fail", "skip":
		default:
			return malformed
		}
		wait := 0.0
		if row.Wait != nil {
			wait = *row.Wait
			if !durationOK(wait) || wait > *row.Seconds {
				return fmt.Errorf("line %d: %s waited %s s for a slot in %s s", n, *row.Case, strconv.FormatFloat(wait, 'f', -1, 64), strconv.FormatFloat(*row.Seconds, 'f', -1, 64))
			}
		}
		if err := observe(`["`+*row.Case+`"]`, *row.Seconds, wait, true); err != nil {
			return err
		}
	}
	if err := s.Err(); err != nil {
		return err
	}
	if !complete {
		return errors.New("missing completion footer")
	}
	return nil
}

type bunFileClock struct {
	milliseconds int64
	charged      int64
	hasCharge    bool
	reportWrite  int64
}

func loadBunFileClocks(directory, timings, charges string) (map[string]bunFileClock, error) {
	data, err := os.ReadFile(timings)
	if err != nil {
		return nil, fmt.Errorf("cannot read Bun timings: %w", err)
	}
	var report struct {
		Version int              `json:"version"`
		Files   map[string]int64 `json:"files"`
	}
	if err := json.Unmarshal(data, &report); err != nil || report.Version != 1 || len(report.Files) == 0 {
		return nil, errors.New("invalid or empty Bun timings")
	}
	clocks := make(map[string]bunFileClock, len(report.Files))
	for source, milliseconds := range report.Files {
		file := path.Join(directory, source)
		_, duplicate := clocks[file]
		if source == "" || path.IsAbs(source) || !repoPath(file) || milliseconds < 0 || duplicate {
			return nil, fmt.Errorf("invalid Bun timing for %q", source)
		}
		clocks[file] = bunFileClock{milliseconds: milliseconds}
	}
	f, err := os.Open(charges)
	if err != nil {
		return nil, fmt.Errorf("cannot read Bun charges: %w", err)
	}
	defer f.Close()
	lines := scanLines(f)
	for n := 1; lines.Scan(); n++ {
		var fields []json.RawMessage
		var file string
		var ns int64
		if json.Unmarshal(lines.Bytes(), &fields) != nil {
			return nil, fmt.Errorf("invalid Bun charge at line %d", n)
		}
		isWrite := len(fields) == 3 && string(fields[0]) == `""`
		if isWrite {
			fields = fields[1:]
		}
		if len(fields) != 2 || json.Unmarshal(fields[0], &file) != nil || string(fields[1]) == "null" || json.Unmarshal(fields[1], &ns) != nil {
			return nil, fmt.Errorf("invalid Bun charge at line %d", n)
		}
		clock, ok := clocks[file]
		if !ok || ns < 0 || (!isWrite && clock.hasCharge) || (isWrite && (ns == 0 || clock.reportWrite != 0)) {
			return nil, fmt.Errorf("invalid Bun charge for %q at line %d", file, n)
		}
		if isWrite {
			clock.reportWrite = ns
		} else {
			clock.hasCharge, clock.charged = true, ns
		}
		clocks[file] = clock
	}
	return clocks, lines.Err()
}

type bunSuite struct {
	Name   *string    `xml:"name,attr"`
	File   string     `xml:"file,attr"`
	Time   string     `xml:"time,attr"`
	Suites []bunSuite `xml:"testsuite"`
	Cases  []bunCase  `xml:"testcase"`
}

type bunCase struct {
	Name    *string   `xml:"name,attr"`
	File    string    `xml:"file,attr"`
	Line    string    `xml:"line,attr"`
	Time    string    `xml:"time,attr"`
	Skipped *struct{} `xml:"skipped"`
	Failure *struct{} `xml:"failure"`
	Error   *struct{} `xml:"error"`
}

func readBun(r io.Reader, directory string, clocks map[string]bunFileClock, observe observation) error {
	d := xml.NewDecoder(r)
	var report struct {
		XMLName xml.Name
		Name    string     `xml:"name,attr"`
		Tests   *int       `xml:"tests,attr"`
		Suites  []bunSuite `xml:"testsuite"`
	}
	if err := d.Decode(&report); err != nil {
		return fmt.Errorf("invalid Bun JUnit XML: %w", err)
	}
	if report.XMLName != (xml.Name{Local: "testsuites"}) || report.Name != "bun test" {
		return errors.New("JUnit XML is not from bun test")
	}
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid Bun JUnit XML: %w", err)
		}
		if text, ok := tok.(xml.CharData); !ok || len(bytes.TrimSpace(text)) != 0 {
			return errors.New("unexpected content after Bun JUnit report")
		}
	}
	entries, cases := 0, 0
	var visit func(bunSuite, []string, int, *bool) error
	visit = func(suite bunSuite, parents []string, depth int, ran *bool) error {
		if depth > 100 || suite.Name == nil {
			return errors.New("invalid Bun suite name or nesting")
		}
		for _, row := range suite.Cases {
			entries++
			if row.Name == nil {
				return errors.New("Bun case missing its name")
			}
			if row.Line == "" && *row.Name == "(unnamed)" && row.Skipped != nil && row.Failure == nil && row.Error == nil {
				continue // Bun reports independent skipped suite hooks with no source line.
			}
			seconds, err := strconv.ParseFloat(row.Time, 64)
			line, lineErr := strconv.Atoi(row.Line)
			if err != nil || !durationOK(seconds) || (row.Line != "" && (lineErr != nil || line < 1)) || row.File == "" || path.IsAbs(row.File) {
				return fmt.Errorf("invalid Bun case %q (file, line or duration)", *row.Name)
			}
			file := path.Join(directory, row.File)
			if !repoPath(file) {
				return fmt.Errorf("Bun case path %q escapes the repository", row.File)
			}
			parts := make([]string, 0, len(parents)+2)
			parts = append(parts, file)
			parts = append(parts, parents...)
			parts = append(parts, *row.Name)
			cases++
			*ran = *ran || row.Skipped == nil
			if err := observe(caseID(parts), seconds, 0, row.Skipped == nil || seconds != 0); err != nil {
				return err
			}
		}
		for _, child := range suite.Suites {
			if child.Name == nil {
				return errors.New("Bun describe missing its name")
			}
			if err := visit(child, append(parents, *child.Name), depth+1, ran); err != nil {
				return err
			}
		}
		return nil
	}
	suiteFiles := make(map[string]bool, len(report.Suites))
	for _, suite := range report.Suites {
		file := path.Join(directory, suite.File)
		if suite.File == "" || path.IsAbs(suite.File) || !repoPath(file) {
			return fmt.Errorf("invalid Bun file path %q", suite.File)
		}
		wall, err := strconv.ParseFloat(suite.Time, 64)
		if err != nil || !durationOK(wall) {
			return fmt.Errorf("invalid Bun file duration for %q", file)
		}
		clock, ok := clocks[file]
		if !ok || suiteFiles[file] {
			return fmt.Errorf("missing Bun timing or duplicate suite for %q", file)
		}
		suiteFiles[file] = true
		ran := false
		if err := visit(suite, nil, 1, &ran); err != nil {
			return err
		}
		if ran && !clock.hasCharge {
			return fmt.Errorf("missing Bun charge record for %q", file)
		}
		accounted := float64(clock.charged)/1e9 + float64(clock.reportWrite)/1e9
		if accounted > wall {
			return fmt.Errorf("Bun charges %g s exceed the file time %s s for %q", accounted, suite.Time, file)
		}
		outside := wall - accounted
		if err := observe(caseID([]string{"", file}), outside, 0, true); err != nil {
			return err
		}
	}
	if report.Tests == nil {
		return errors.New("Bun JUnit report missing its test count")
	}
	if *report.Tests != entries {
		return fmt.Errorf("Bun JUnit report says %d tests but holds %d entries", *report.Tests, entries)
	}
	if cases == 0 {
		return errors.New("Bun JUnit report has no cases")
	}
	for file, clock := range clocks {
		if suiteFiles[file] {
			continue
		}
		if clock.charged != 0 {
			return fmt.Errorf("Bun charges without a suite for %q", file)
		}
		outside := max(0, float64(clock.milliseconds)/1000-float64(clock.reportWrite)/1e9)
		if err := observe(caseID([]string{"", file}), outside, 0, true); err != nil {
			return err
		}
	}
	return nil
}
