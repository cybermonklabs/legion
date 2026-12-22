package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// The library of the Lake project: every file below Cores/ is one of its modules (lakefile.lean).
const library = "Cores"

// project is what the Bazel targets of the Lake project are made from: each module of the library
// and the modules of the library it imports, and the entries.
type project struct {
	modules map[string][]string
	entries map[string]entry
	models  map[string][]string
	harness entry
}

// entry is a step entry (entries/<id>.json), or the harness (entries/harness/harness.json), as
// far as the targets read it.
type entry struct {
	ID    string `json:"id"`
	Limit string `json:"limit"`
	Lean  struct {
		Modules []string `json:"modules"`
		Archive string   `json:"archive"`
	} `json:"lean"`
	Go struct {
		Packages []string `json:"packages"`
		Fuzz     struct {
			Package string `json:"package"`
			Target  string `json:"target"`
		} `json:"fuzz"`
	} `json:"go"`
	Theorems []struct {
		Name   string `json:"name"`
		Module string `json:"module"`
		Test   string `json:"test"`
	} `json:"theorems"`
	Faults []struct {
		Kind      string `json:"kind"`
		Module    string `json:"module"`
		Test      string `json:"test"`
		ValidTest string `json:"valid_test"`
	} `json:"faults"`
}

// tests is each test the entry names: each theorem's test, and each planted fault's (a Go fault's
// test, and a Lean fault's witness test and its unchanged-copy control, valid_test), sorted, once.
func (e entry) tests() []string {
	var names []string
	for _, theorem := range e.Theorems {
		names = append(names, theorem.Test)
	}
	for _, fault := range e.Faults {
		names = append(names, fault.Test, fault.ValidTest)
	}
	names = slices.DeleteFunc(names, func(name string) bool { return name == "" })
	slices.Sort(names)
	return slices.Compact(names)
}

// readEntry reads an entry file and holds it to its file's id.
func readEntry(file string) (entry, error) {
	var e entry
	data, err := os.ReadFile(file)
	if err != nil {
		return e, err
	}
	if err := json.Unmarshal(data, &e); err != nil {
		return e, fmt.Errorf("%s: %w", file, err)
	}
	if id := strings.TrimSuffix(filepath.Base(file), ".json"); e.ID != id {
		return e, fmt.Errorf("%s: an entry names its own file's id, %q, and this one names %q", file, id, e.ID)
	}
	return e, nil
}

// checkStep holds a step entry to the shape its targets read.
func (e entry) checkStep(file string) error {
	var missing []string
	if e.Limit == "" {
		missing = append(missing, "limit")
	}
	if len(e.Lean.Modules) == 0 {
		missing = append(missing, "lean.modules")
	}
	if e.Lean.Archive == "" {
		missing = append(missing, "lean.archive")
	}
	if len(e.Go.Packages) == 0 {
		missing = append(missing, "go.packages")
	}
	if e.Go.Fuzz.Package == "" {
		missing = append(missing, "go.fuzz.package")
	}
	if e.Go.Fuzz.Target == "" {
		missing = append(missing, "go.fuzz.target")
	}
	if len(e.Theorems) == 0 {
		missing = append(missing, "at least one theorem")
	}
	for i, theorem := range e.Theorems {
		if theorem.Test == "" {
			missing = append(missing, fmt.Sprintf("theorems[%d].test", i))
		}
	}
	for i, fault := range e.Faults {
		if fault.Kind == "go" && fault.Test == "" {
			missing = append(missing, fmt.Sprintf("faults[%d].test (a go fault)", i))
		}
	}
	if _, err := limitSeconds(e.Limit); e.Limit != "" && err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s: a step entry has limit, lean.modules, lean.archive, go.packages, go.fuzz.package, go.fuzz.target, at least one theorem, and a test for each theorem and each go fault; it lacks %s", file, strings.Join(missing, ", "))
	}
	return nil
}

// limitSeconds reads a limit of hours, minutes and seconds, such as 5m or 1h30m, as seconds.
func limitSeconds(limit string) (int, error) {
	total, rest := 0, limit
	for rest != "" {
		i := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
		if i <= 0 {
			return 0, fmt.Errorf("the limit %q is no duration of h, m and s", limit)
		}
		var n int
		fmt.Sscanf(rest[:i], "%d", &n)
		switch rest[i] {
		case 'h':
			total += n * 3600
		case 'm':
			total += n * 60
		case 's':
			total += n
		default:
			return 0, fmt.Errorf("the limit %q is no duration of h, m and s", limit)
		}
		rest = rest[i+1:]
	}
	if total == 0 {
		return 0, fmt.Errorf("the limit %q is no duration of h, m and s", limit)
	}
	return total, nil
}

// readProject reads the Lake project at dir: each module's imports, and every entry.
func readProject(dir string) (project, error) {
	p := project{modules: map[string][]string{}, entries: map[string]entry{}, models: map[string][]string{}}
	err := filepath.WalkDir(filepath.Join(dir, library), func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(file) != ".lean" {
			return err
		}
		rel, err := filepath.Rel(dir, file)
		if err != nil {
			return err
		}
		module := strings.ReplaceAll(strings.TrimSuffix(filepath.ToSlash(rel), ".lean"), "/", ".")
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		imports, err := headerImports(string(src))
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		var own []string
		for _, imported := range imports {
			if strings.HasPrefix(imported, library+".") {
				own = append(own, imported)
			}
		}
		slices.Sort(own)
		p.modules[module] = slices.Compact(own)
		return nil
	})
	if err != nil {
		return p, err
	}
	var problems []string
	for module, imports := range p.modules {
		for _, imported := range imports {
			if _, ok := p.modules[imported]; !ok {
				problems = append(problems, fmt.Sprintf("%s imports %s, and %s holds no file of it", module, imported, library))
			}
		}
	}

	known := func(where, module string) {
		if _, ok := p.modules[module]; !ok {
			problems = append(problems, fmt.Sprintf("%s names the module %s, and %s holds no file of it", where, module, library))
		}
	}
	steps, err := filepath.Glob(filepath.Join(dir, "entries", "*.json"))
	if err != nil {
		return p, err
	}
	type theoremPlace struct {
		file  string
		index int
	}
	registered := make(map[string]theoremPlace)
	for _, file := range steps {
		e, err := readEntry(file)
		if err == nil {
			err = e.checkStep(file)
		}
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		for i, theorem := range e.Theorems {
			if theorem.Name == "" {
				continue
			}
			if first, ok := registered[theorem.Name]; ok {
				problems = append(problems, fmt.Sprintf("duplicate theorem name %q: %s:theorems[%d] and %s:theorems[%d]",
					theorem.Name, first.file, first.index, file, i))
			} else {
				registered[theorem.Name] = theoremPlace{file: file, index: i}
			}
		}
		for _, module := range append(slices.Clone(e.Lean.Modules), e.Lean.Archive) {
			known(filepath.Base(file), module)
		}
		problems = append(problems, p.unbuilt(filepath.Base(file), e)...)
		p.entries[e.ID] = e
	}
	models, err := filepath.Glob(filepath.Join(dir, "entries", "models", "*.json"))
	if err != nil {
		return p, err
	}
	for _, file := range models {
		e, err := readEntry(file)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		if len(e.Lean.Modules) == 0 {
			problems = append(problems, fmt.Sprintf("%s: a model entry has lean.modules, at least one module", file))
			continue
		}
		for _, module := range e.Lean.Modules {
			known("models/"+filepath.Base(file), module)
		}
		p.models[e.ID] = e.Lean.Modules
	}
	harness := filepath.Join(dir, "entries", "harness", "harness.json")
	if p.harness, err = readEntry(harness); err != nil {
		problems = append(problems, err.Error())
	} else if len(p.harness.Lean.Modules) == 0 || p.harness.Lean.Archive == "" || len(p.harness.Go.Packages) == 0 {
		problems = append(problems, harness+": the harness has lean.modules, lean.archive and go.packages")
	} else {
		for _, module := range append(slices.Clone(p.harness.Lean.Modules), p.harness.Lean.Archive) {
			known("harness/harness.json", module)
		}
	}
	// Only over a project read whole: the modules of an entry that could not be read would read as
	// reached by nothing.
	if len(problems) == 0 {
		problems = p.unreached()
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return p, errors.New(strings.Join(problems, "\n"))
	}
	return p, nil
}

// reach is the modules roots name and every module they import.
func (p project) reach(roots []string) map[string]bool {
	reached := map[string]bool{}
	var visit func(string)
	visit = func(module string) {
		if reached[module] {
			return
		}
		reached[module] = true
		for _, imported := range p.modules[module] {
			visit(imported)
		}
	}
	for _, module := range roots {
		visit(module)
	}
	return reached
}

// unbuilt is a problem for each module a theorem or a fault of the entry names that the entry's
// lean.modules do not reach (those modules and every module they import). The entry's test runs
// with the .olean of each of them and no other: its lean.archive and the modules only the archive
// imports reach the test as objects linked into the binaries, so a TestLean_ test of such a module
// would find no build to read; the entry names it in lean.modules instead.
func (p project) unbuilt(where string, e entry) []string {
	built := p.reach(e.Lean.Modules)
	var named []string
	for _, theorem := range e.Theorems {
		named = append(named, theorem.Module)
	}
	for _, fault := range e.Faults {
		named = append(named, fault.Module)
	}
	slices.Sort(named)
	var problems []string
	for _, module := range slices.Compact(named) {
		if module != "" && !built[module] {
			problems = append(problems, fmt.Sprintf("%s: a theorem or fault names the module %s, which none of the entry's lean.modules imports: add it to lean.modules, so its test finds its build (the lean.archive brings the test no .olean)", where, module))
		}
	}
	return problems
}

// unreached is a problem for each module of the library that no step entry, model entry or the
// harness reaches through its lean.modules, its lean.archive and every module they import. A
// module's target is built only as a dependency of the test of what reaches it, and CI builds the
// tests it selects and nothing else, so CI would never build such a module, nor check its proofs.
func (p project) unreached() []string {
	var roots []string
	for _, e := range p.entries {
		roots = append(append(roots, e.Lean.Modules...), e.Lean.Archive)
	}
	for _, modules := range p.models {
		roots = append(roots, modules...)
	}
	reached := p.reach(append(append(roots, p.harness.Lean.Modules...), p.harness.Lean.Archive))
	var problems []string
	for _, module := range sortedKeys(p.modules) {
		if !reached[module] {
			problems = append(problems, fmt.Sprintf("no step entry, model entry or the harness reaches the module %s, so no test builds it and CI never checks it: add it to the lean.modules of the entry, model entry or harness whose proofs it holds", module))
		}
	}
	return problems
}

// render is modules.bzl: the project as Starlark, every list and key sorted.
func (p project) render() string {
	var b strings.Builder
	b.WriteString(`"""The daemon cores' Lake project as its Bazel targets read it (cores.bzl): each module of Cores
and the modules of Cores it imports, and each entry's modules.

Generated from the Lean files' imports and the entry files by
` + "`go run ./internal/core/lean/leancores generate`" + `, run in packages/daemon; leancores_test fails while
this file is not what that writes. Do not edit it.
"""

# Each module of Cores, and the modules of Cores it imports.
`)
	b.WriteString("MODULES = ")
	writeDict(&b, p.modules)
	b.WriteString("\n# Each step entry's lean.modules and lean.archive, and the package of its go.fuzz target.\nENTRIES = {\n")
	for _, id := range sortedKeys(p.entries) {
		e := p.entries[id]
		fmt.Fprintf(&b, "    %q: {\n        \"archive\": %q,\n        \"fuzz_package\": %q,\n        \"modules\": ", id, e.Lean.Archive,
			"packages/daemon/"+strings.TrimPrefix(e.Go.Fuzz.Package, "./"))
		writeList(&b, e.Lean.Modules, "        ")
		b.WriteString(",\n    },\n")
	}
	b.WriteString("}\n\n# Each model entry's lean.modules.\nMODELS = ")
	writeDict(&b, p.models)
	fmt.Fprintf(&b, "\n# The harness every copy links: its lean.modules and lean.archive.\nHARNESS = {\n    \"archive\": %q,\n    \"modules\": ", p.harness.Lean.Archive)
	writeList(&b, p.harness.Lean.Modules, "    ")
	b.WriteString(",\n}\n")
	return b.String()
}

func writeDict(b *strings.Builder, dict map[string][]string) {
	if len(dict) == 0 {
		b.WriteString("{}\n")
		return
	}
	b.WriteString("{\n")
	for _, key := range sortedKeys(dict) {
		fmt.Fprintf(b, "    %q: ", key)
		writeList(b, dict[key], "    ")
		b.WriteString(",\n")
	}
	b.WriteString("}\n")
}

func writeList(b *strings.Builder, items []string, indent string) {
	if len(items) == 0 {
		b.WriteString("[]")
		return
	}
	sorted := slices.Clone(items)
	slices.Sort(sorted)
	b.WriteString("[\n")
	for _, item := range slices.Compact(sorted) {
		fmt.Fprintf(b, "%s    %q,\n", indent, item)
	}
	b.WriteString(indent + "]")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
