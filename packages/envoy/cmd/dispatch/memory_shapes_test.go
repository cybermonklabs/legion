//go:build memory && testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func bodyAtTheCap(t *testing.T, unit string, build func(quote string) map[string]any) []byte {
	t.Helper()
	encode := func(units int) []byte {
		body, err := json.Marshal(build(strings.Repeat(unit, units)))
		if err != nil {
			t.Fatalf("encode the request: %v", err)
		}
		return body
	}
	unitBytes := len(encode(1)) - len(encode(0))
	units := (documentCap - len(encode(0))) / unitBytes
	body := encode(units)
	if len(body) > documentCap || documentCap-len(body) >= unitBytes {
		t.Fatalf("the body of %d units is %d bytes, want the most that fit %d", units, len(body), documentCap)
	}
	return body
}

type memoryShape struct {
	name     string
	markdown func() string
}

var capShapeAnswersWithin = map[string]time.Duration{"link reference definitions": 10 * time.Second}

func capShapes() []memoryShape {
	repeated := func(unit string) func() string { return func() string { return fill(unit) } }
	return []memoryShape{
		{")_", repeated(")_")},
		{"a_", repeated("a_")},
		{"a_b*", repeated("a_b*")},
		{"a~b_", repeated("a~b_")},
		{"a_b&", repeated("a_b&")},
		{"<a", repeated("<a")},
		{"[a", repeated("[a")},
		{"[^a then ]", func() string { return fill("[^a")[:documentCap-1] + "]" }},
		{"a line feed per character", repeated("a\n")},
		{"one run of *", func() string { return "a" + fill("*")[1:] }},
		{"one run of _", func() string { return "a" + fill("_")[1:] }},
		{"one run of ~", func() string { return "a" + fill("~")[1:] }},
		{"262,140 nested marks", func() string {
			run := strings.Repeat("*", 2*262_140)
			return run + strings.Repeat("x", documentCap-2*len(run)) + run
		}},
		{"100-deep quotes repeated", func() string {
			line := strings.Repeat("> ", 100) + "a\n"
			text := strings.Repeat(line, documentCap/len(line))
			return text + strings.Repeat("a", documentCap-len(text))
		}},
		{"a table of 1 MiB of cells", func() string {
			head := "| a | b |\n| - | - |\n"
			text := head + strings.Repeat("| x | y |\n", (documentCap-len(head))/10)
			return text + strings.Repeat("z", documentCap-len(text))
		}},
		{"an escaped-pipe table", func() string {
			head := "| a |\n| --- |\n"
			text := head + strings.Repeat("| `x\\|y` |\n", (documentCap-len(head))/12)
			return text + strings.Repeat("z", documentCap-len(text))
		}},
		{"an image-in-link chain", repeated("[![a](b)](c)")},
		{"lists nested a level a line", func() string {
			var text strings.Builder
			for depth := 0; text.Len()+2*depth+4 <= documentCap; depth++ {
				text.WriteString(strings.Repeat("  ", depth) + "- a\n")
			}
			return text.String() + strings.Repeat("a", documentCap-text.Len())
		}},
		{"list items", repeated("- a\n")},
		{"empty list items", repeated("-\n")},
		{"hard breaks of two spaces", repeated("a  \n")},
		{"hard breaks of a backslash", repeated("a\\\n")},
		{"1 MiB of bare >", repeated(">")},
		{"link reference definitions", repeated("[a]: b\n")},
		{`\~a`, repeated(`\~a`)},
		{`)\_`, repeated(`)\_`)},
		{`\)\_`, repeated(`\)\_`)},
		{`\[a`, repeated(`\[a`)},
	}
}

func fill(unit string) string {
	return strings.Repeat(unit, documentCap/len(unit)+1)[:documentCap]
}

type admittedShape struct {
	name     string
	markdown string
}

type admittedBuild struct {
	name  string
	units int
	build func(units int) string
}

func (b admittedBuild) staleCount(found int) string {
	return fmt.Sprintf("the heaviest %s the limit admits: its count %d is stale, the search found %d; update the count in memory_shapes_test.go", b.name, b.units, found)
}

func heaviestAdmittedBuilds() []admittedBuild {
	repeated := func(unit string) func(int) string {
		return func(units int) string { return strings.Repeat(unit, units) }
	}
	table := func(header, delimiter, row string) func(int) string {
		return func(rows int) string { return header + delimiter + strings.Repeat(row, rows) }
	}
	return []admittedBuild{
		{")_", 43685, repeated(")_")},
		{"a_b*", 26210, repeated("a_b*")},
		{"a two-column table", 5039, table("| a | b |\n", "| - | - |\n", "| x | y |\n")},
		{"a four-column table", 2848, table("| a | b | c | d |\n", "| - | - | - | - |\n", "| w | x | y | z |\n")},
		{"headings", 16382, repeated("# a\n")},
		{"list items", 9361, repeated("- a\n")},
		{"hard breaks of two spaces", 16382, repeated("a  \n")},
		{"hard breaks of a backslash", 16382, repeated("a\\\n")},
		{"HTML spans", 13105, repeated("<b>a</b>")},
		{"autolinks", 21843, repeated("<https://a.example> ")},
		{"images", 21842, repeated("![](u)")},
		{"linked images", 16382, repeated("[![](u)](v)")},
		{"footnote references", 32760, func(units int) string { return strings.Repeat("[^a]", units) + "\n\n[^a]: note" }},
		{"empty list items", 10921, repeated("-\n")},
		{"empty quotes", 10921, repeated(">\n\n")},
		{"empty footnote definitions", 10921, func(units int) string {
			var definitions strings.Builder
			for index := range units {
				fmt.Fprintf(&definitions, "[^%d]:\n", index)
			}
			return definitions.String()
		}},
	}
}

func heaviestBuildsOf[Part ~string](t *testing.T, tests string, partOf func(name string) Part, part Part, want int) []admittedBuild {
	t.Helper()
	return buildsOfPart(t, heaviestAdmittedBuilds(), tests, partOf, part, want)
}

func buildsOfPart[Part ~string](t *testing.T, builds []admittedBuild, tests string, partOf func(name string) Part, part Part, want int) []admittedBuild {
	t.Helper()
	selected := make([]admittedBuild, 0, want)
	for _, build := range builds {
		of := partOf(build.name)
		if of == "" {
			t.Fatalf("no %s test for %q", tests, build.name)
		}
		if of == part {
			selected = append(selected, build)
		}
	}
	if len(selected) != want {
		t.Fatalf("%s part %q has %d of %d shapes, want %d", tests, part, len(selected), len(builds), want)
	}
	return selected
}

func escapedAdmittedBuilds() []admittedBuild {
	var builds []admittedBuild
	for _, escape := range []struct {
		unit  string
		units int
	}{
		{`\~a`, 65527},
		{`)\_`, 65527},
		{`\)\_`, 32763},
		{`\[a`, 32764},
		{"&#95;a", 65526},
	} {
		builds = append(builds, admittedBuild{escape.unit, escape.units, func(units int) string { return strings.Repeat(escape.unit, units) }})
	}
	return builds
}

var widestTableBuild = admittedBuild{"the widest table", 6552, func(cells int) string {
	return strings.Repeat("| a ", cells) + "|\n" + strings.Repeat("| - ", cells) + "|\n" + strings.Repeat("| b ", cells) + "|\n"
}}

type admittedFound struct {
	documents map[string]string
	stale     []string
}

var admittedDocuments = sync.OnceValues(func() (admittedFound, error) {
	builds := slices.Concat(heaviestAdmittedBuilds(), escapedAdmittedBuilds(), []admittedBuild{widestTableBuild})
	documents := make([]string, len(builds))
	counts := make([]int, len(builds))
	failures := make([]error, len(builds))
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	var group sync.WaitGroup
	for index, build := range builds {
		group.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			documents[index], counts[index], failures[index] = heaviestAdmitted(build)
		})
	}
	group.Wait()
	if err := errors.Join(failures...); err != nil {
		return admittedFound{}, err
	}
	found := admittedFound{documents: make(map[string]string, len(builds))}
	for index, build := range builds {
		if _, taken := found.documents[build.name]; taken {
			return admittedFound{}, fmt.Errorf("two admitted shapes are named %q", build.name)
		}
		found.documents[build.name] = documents[index]
		if counts[index] != build.units {
			found.stale = append(found.stale, build.staleCount(counts[index]))
		}
	}
	return found, nil
})

var staleCountsLogged sync.Once

func heaviestAdmittedNamed(t *testing.T, name string) string {
	t.Helper()
	found, err := admittedDocuments()
	if err != nil {
		t.Fatal(err)
	}
	staleCountsLogged.Do(func() {
		for _, line := range found.stale {
			t.Log(line)
		}
	})
	document, named := found.documents[name]
	if !named {
		t.Fatalf("no admitted shape is named %q", name)
	}
	return document
}

func admittedShapesOf(t *testing.T, builds []admittedBuild) []admittedShape {
	t.Helper()
	shapes := make([]admittedShape, 0, len(builds))
	for _, build := range builds {
		shapes = append(shapes, admittedShape{name: build.name, markdown: heaviestAdmittedNamed(t, build.name)})
	}
	return shapes
}

func requireAdmittedShape(t *testing.T, build admittedBuild) admittedShape {
	t.Helper()
	markdown, units, err := heaviestAdmitted(build)
	if err != nil {
		t.Fatal(err)
	}
	if units != build.units {
		t.Log(build.staleCount(units))
	}
	return admittedShape{name: build.name, markdown: markdown}
}

func heaviestAdmittedShapes(t *testing.T) []admittedShape {
	t.Helper()
	return admittedShapesOf(t, heaviestAdmittedBuilds())
}

func escapedAdmittedShapes(t *testing.T) []admittedShape {
	t.Helper()
	return admittedShapesOf(t, escapedAdmittedBuilds())
}

func heaviestAdmitted(build admittedBuild) (_ string, _ int, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("the heaviest %s the limit admits: %w", build.name, err)
		}
	}()
	if build.units < 1 {
		return "", 0, fmt.Errorf("its count %d is not a count of units", build.units)
	}
	document := func(units int) string {
		text := build.build(units) + "\n\n"
		return text + strings.Repeat("word ", documentCap/5+1)[:documentCap-len(text)]
	}
	admitted := func(units int) (bool, error) {
		tree, err := pmdoc.Parse(document(units))
		if err != nil && !errors.Is(err, pmdoc.ErrTooManyElements) {
			return false, fmt.Errorf("parse %d units: %w", units, err)
		}
		if err != nil {
			return false, nil
		}
		rendered, err := pmdoc.Render(tree)
		if err != nil {
			return false, fmt.Errorf("render %d units: %w", units, err)
		}
		return !pmdoc.MeasureDocument(rendered).TooHeavy(), nil
	}
	endsTheSearch := func(units int) (bool, error) {
		if ok, err := admitted(units); err != nil || !ok {
			return false, err
		}
		more, err := admitted(units + 1)
		return !more, err
	}
	low := build.units
	holds, err := endsTheSearch(low)
	if err != nil {
		return "", 0, err
	}
	if !holds {
		high := 1
		low = 1
		for {
			ok, err := admitted(high)
			if err != nil {
				return "", 0, err
			}
			if !ok {
				break
			}
			low, high = high, high*2
		}
		for high-low > 1 {
			middle := (low + high) / 2
			ok, err := admitted(middle)
			if err != nil {
				return "", 0, err
			}
			if ok {
				low = middle
			} else {
				high = middle
			}
		}
	}
	text := document(low)
	for {
		tree, err := pmdoc.Parse(text)
		if err != nil {
			return "", 0, fmt.Errorf("parse the heaviest document: %w", err)
		}
		rendered, err := pmdoc.Render(tree)
		if err != nil {
			return "", 0, fmt.Errorf("render the heaviest document: %w", err)
		}
		over := len(rendered) - documentCap
		if over <= 0 {
			return text, low, nil
		}
		text = text[:len(text)-over]
	}
}
