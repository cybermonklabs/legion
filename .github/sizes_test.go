//go:build editorengine

package editorengine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestTimes(t *testing.T) {
	engine, err := New(Config{Instances: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	if err := engine.Warm(t.Context()); err != nil {
		t.Fatal(err)
	}
	each := func(unit string) func(int) string {
		return func(n int) string { return strings.Repeat(unit, n) }
	}
	shapes := []struct {
		name string
		text func(int) string
	}{
		{"list items", each("- some words of an item\n")},
		{"loose items", each("- some words of an item\n\n")},
		{"nested items", func(n int) string {
			var text strings.Builder
			for at := range n {
				text.WriteString(strings.Repeat("  ", at%6) + "- some words of an item\n")
			}
			return text.String()
		}},
		{"task items", each("- [ ] some words of an item\n")},
		{"paragraphs", each("Some words of a paragraph with **bold** in it.\n\n")},
		{"headings", each("## Some words of a heading\n\n")},
		{"quotes", each("> some words of a quote\n\n")},
		{"lines of one quote", each("> some words of a quote\n")},
		{"code blocks", each("```\nsome code\n```\n\n")},
		{"lines of one code block", func(n int) string { return "```\n" + strings.Repeat("some code\n", n) + "```\n" }},
		{"table rows", func(n int) string {
			return "| a | b | c |\n| - | - | - |\n" + strings.Repeat("| some words | b | c |\n", n)
		}},
		{"lines of one block", each("some words of a line\n")},
		{"marks in one block", each("**some** words ")},
		{"links in one block", each("[some](/words) of text ")},
		{"breaks in one block", each("some words\\\n")},
		{"escapes in one block", each("some\\*words ")},
		{"code spans in one block", each("`some` words ")},
		{"images", each("![some words](/a.png)\n\n")},
		{"footnotes", func(n int) string {
			var text strings.Builder
			for at := range n {
				fmt.Fprintf(&text, "words[^%d]\n\n", at)
			}
			for at := range n {
				fmt.Fprintf(&text, "[^%d]: note\n\n", at)
			}
			return text.String()
		}},
		{"mixed", func(n int) string {
			return strings.Repeat("## Words\n\nThe **b** and [c](/d) with `d` or *e*.\n\n- f\n- g **h**\n\n| j | k |\n| - | - |\n| l | *m* |\n\n> p\n\n", (n+9)/10)
		}},
	}
	best := func(act func()) float64 {
		act()
		took := make([]float64, 5)
		for at := range took {
			began := time.Now()
			act()
			took[at] = float64(time.Since(began).Microseconds()) / 1000
		}
		slices.Sort(took)
		return took[len(took)/2]
	}
	call := func(request any) string {
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := engine.Call(t.Context(), body)
		if err != nil {
			fmt.Printf("TIME a call fails: %v\n", err)
		}
		return string(answer)
	}
	for range 200 {
		call(map[string]any{"op": "read", "markdown": shapes[len(shapes)-1].text(100), "ids": ids(200)})
	}
	for _, shape := range shapes {
		if only := os.Getenv("ONLY"); only != "" && !strings.Contains(only, shape.name+";") {
			continue
		}
		for _, n := range []int{100, 1000, 5000} {
			text := shape.text(n)
			read := map[string]any{"op": "read", "markdown": text, "ids": ids(8*n + 64)}
			var answer struct{ Doc json.RawMessage }
			if err := json.Unmarshal([]byte(call(read)), &answer); err != nil || len(answer.Doc) == 0 {
				fmt.Printf("TIME %-24s %5d no document\n", shape.name, n)
				continue
			}
			write := map[string]any{"op": "write", "doc": answer.Doc}
			theirRead, theirWrite := best(func() { call(read) }), best(func() { call(write) })
			ourRead, ourWrite := -1.0, -1.0
			if doc, err := pmdoc.Parse(text); err == nil {
				ourRead = best(func() { _, _ = pmdoc.Parse(text) })
				ourWrite = best(func() { _, _ = pmdoc.Render(doc) })
			} else {
				fmt.Printf("TIME %-24s %5d the Go copy refuses: %.80s\n", shape.name, n, err)
			}
			fmt.Printf("TIME %-24s %5d %5d KB read %8.1f go %7.1f more %8.1f | write %8.1f go %7.1f more %8.1f\n", shape.name, n, len(text)>>10, theirRead, ourRead, theirRead-ourRead, theirWrite, ourWrite, theirWrite-ourWrite)
		}
	}
}

func TestAccepted(t *testing.T) {
	of := func(head, unit, tail string) func(int) string {
		return func(size int) string { return head + strings.Repeat(unit, (size-len(head)-len(tail))/len(unit)) + tail }
	}
	shapes := map[string]func(int) string{}
	for _, digits := range []int{0, 1, 2, 4, 6, 8, 10, 14, 19, 29, 49} {
		shapes[fmt.Sprintf("a code block with lines of %02d characters", digits)] = of("```\n", strings.Repeat("7", digits)+"\n", "```\n")
	}
	for name, make := range map[string]func(int) string{
		"blank lines":              of("a", "\n", "a\n"),
		"blank lines in a list":    of("- a", "\n", "  b\n"),
		"math lines":               of("$$\n", "a\n", "$$\n"),
		"html lines":               of("<div>\n", "a\n", "</div>\n"),
		"comment lines":            of("<!--\n", "a\n", "-->\n"),
		"comment words":            of("<!-- ", "a b ", "-->\n"),
		"frontmatter lines":        of("---\n", "# a\n", "a: b\n---\n"),
		"indented code":            of("    a\n", "    7\n", ""),
		"code span with lines":     of("`", "a\n", "b`\n"),
		"one word":                 of("a", "b", "\n"),
		"words":                    of("a", " b", "\n"),
		"commas":                   of("a", ", b", "\n"),
		"exclamation marks":        of("a", "!", "\n"),
		"colons":                   of("a", " :", "\n"),
		"bars":                     of("a", " |", "\n"),
		"ampersands":               of("a", " &", "\n"),
		"less-than signs":          of("a", " <", "\n"),
		"dollars with spaces":      of("a", " $ ", "\n"),
		"stars with spaces":        of("a", " * ", "\n"),
		"underscores":              of("a", "_b", "\n"),
		"stars":                    of("a", "*", "\n"),
		"backticks":                of("a", "` ", "\n"),
		"opening brackets":         of("a", "[", "\n"),
		"brackets":                 of("a", "[]", "\n"),
		"backslashes":              of("a", "\\b", "\n"),
		"tabs":                     of("a", "\t", "b\n"),
		"spaces":                   of("a", " ", "b\n"),
		"entities":                 of("a", "&amp;", "\n"),
		"emoji":                    of("a", "\U0001f600", "\n"),
		"accents":                  of("a", "\u00e9", "\n"),
		"at signs":                 of("a", " a@", "\n"),
		"addresses without an end": of("a", "www.a", "\n"),
		"one long address":         of("https://e.org/", "a/", "\n"),
		"one long link text":       of("[a", " b", "](/u)\n"),
		"one cell":                 of("| a |\n| - |\n| b", " c", " |\n"),
		"a heading":                of("# a", " b", "\n"),
		"tildes":                   of("a", " ~", "\n"),
		"quotation of blank lines": of("> a\n", ">\n", "> b\n"),
		"directive characters":     of("a", " :b", "\n"),
		"issue keys":               of("a", " AB-1", "\n"),
		"digits with dots":         of("a", " 1.", "\n"),
	} {
		shapes[name] = make
	}
	var names []string
	for name := range shapes {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		for _, size := range []int{1 << 20, 1 << 19, 1 << 18, 1 << 17} {
			text := shapes[name](size - 2)
			weight := pmdoc.MeasureDocument(text)
			began := time.Now()
			_, refused := pmdoc.Parse(text)
			ours := time.Since(began)
			if weight.TooHeavy() || refused != nil {
				fmt.Printf("TIME %-42s %4d KB: Dispatch refuses it: counted %t, %.60v\n", name, size>>10, weight.Counted, refused)
				continue
			}
			result := ""
			over := false
			for _, limit := range []uint64{128, 192, 256, 384, 512} {
				engine, err := New(Config{Instances: 1, HeapLimit: limit << 20})
				if err != nil {
					t.Fatal(err)
				}
				if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
					t.Fatal(err)
				}
				body, _ := json.Marshal(map[string]any{"op": "read", "markdown": text, "ids": ids(70000)})
				inst, err := engine.acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				began := time.Now()
				_, err = inst.limited(t.Context(), 40*time.Second, func() (string, error) { return inst.ask(inst.callHost, string(body)) })
				took := time.Since(began).Seconds()
				engine.put(inst)
				engine.Close()
				switch {
				case err == nil:
					result += fmt.Sprintf(" fits in %d MiB, %.1f s", limit, took)
				case errors.Is(err, ErrMemoryLimit):
					result += fmt.Sprintf(" over %d MiB,", limit)
				default:
					result += fmt.Sprintf(" %.1f s %.60v", took, err)
				}
				over = over || err != nil
				if !errors.Is(err, ErrMemoryLimit) {
					break
				}
			}
			mark := "ok  "
			if over {
				mark = "OVER"
			}
			fmt.Printf("TIME %s %-42s %4d KB %7d lines %5d elements go %.2f s:%s\n", mark, name, size>>10, strings.Count(text, "\n"), weight.Elements, ours.Seconds(), result)
			if !over {
				break
			}
		}
	}
}

func TestBatch(t *testing.T) {
	engine, err := New(Config{Instances: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	if err := engine.Warm(t.Context()); err != nil {
		t.Fatal(err)
	}
	words := strings.Fields("amber river stones carry quiet lanterns through the early market while a patient gardener counts seven copper bells and writes their names beside the gate so that every traveller who arrives after the rain can find a dry bench")
	marks := []string{"`amber_river`", "**seven copper bells and writes**", "`gate_names`", "[the early market](dispatch://ITEM-12/comment/0a1b2c3d-0000-4000-8000-00000a1b2c3d)", "`dry_bench`"}
	var parts []string
	next, mark := 0, 0
	for range 24 {
		var text strings.Builder
		for since := 0; text.Len() < 648; since++ {
			if text.Len() > 0 {
				text.WriteByte(' ')
			}
			if since%18 == 11 {
				text.WriteString(marks[mark%len(marks)])
				mark++
				continue
			}
			text.WriteString(words[next*7%len(words)])
			next++
		}
		parts = append(parts, text.String()+".")
	}
	whole := strings.Join(parts, "\n\n") + "\n"
	var uploaded []map[string]any
	for _, part := range parts {
		uploaded = append(uploaded, map[string]any{"markdown": part, "opens": false})
	}
	requests := []struct {
		name string
		body any
	}{
		{"read, one text of 24 paragraphs", map[string]any{"op": "read", "markdown": whole, "ids": ids(64)}},
		{"upload, 24 parts", map[string]any{"op": "upload", "parts": uploaded, "ids": ids(64)}},
	}
	for _, request := range requests {
		body, err := json.Marshal(request.body)
		if err != nil {
			t.Fatal(err)
		}
		var took []float64
		for at := range 400 {
			began := time.Now()
			answer, err := engine.Call(t.Context(), body)
			if err != nil || strings.HasPrefix(string(answer), `{"error"`) {
				t.Fatalf("%s answers %.200s, %v", request.name, answer, err)
			}
			if at >= 200 {
				took = append(took, float64(time.Since(began).Microseconds())/1000)
			}
		}
		slices.Sort(took)
		began := time.Now()
		for range 100 {
			if _, err := pmdoc.Parse(whole); err != nil {
				t.Fatal(err)
			}
		}
		fmt.Printf("TIME %-34s %d bytes: median %.2f ms, 5th %.2f, 95th %.2f; Go's own reader %.2f ms\n", request.name, len(whole), took[100], took[10], took[190], float64(time.Since(began).Microseconds())/100000)
	}
}

func ids(n int) []string {
	of := make([]string, n)
	for at := range of {
		of[at] = fmt.Sprintf("b-%d", at)
	}
	return of
}

var largeWords = strings.Fields("amber river stones carry quiet lanterns through the early market while a patient gardener counts seven copper bells and writes their names beside the gate so that every traveller who arrives after the rain can find a dry bench")

func largeParagraph(size, markEvery, signEvery int) string {
	marks := []string{"`amber_river`", "**seven copper bells and writes**", "`gate_names`", "[the early market](dispatch://ITEM-12/comment/0a1b2c3d-0000-4000-8000-00000a1b2c3d)", "`dry_bench`"}
	signs := []string{"[a]", "b[0]", "c_d", "_e", "2*3", "* f", "**g h**", "`i_j`"}
	var text strings.Builder
	for at := 0; text.Len() < size; at++ {
		if at > 0 {
			text.WriteByte(' ')
		}
		switch {
		case markEvery > 0 && at%markEvery == markEvery-1:
			text.WriteString(marks[at/markEvery%len(marks)])
		case signEvery > 0 && at%signEvery == signEvery-1:
			text.WriteString(signs[at/signEvery%len(signs)])
		default:
			text.WriteString(largeWords[at*7%len(largeWords)])
		}
	}
	return text.String() + "."
}

func everyWordMarked(size int) string {
	return strings.TrimSuffix(strings.Repeat("**amber** `river` *stones* ~~carry~~ [quiet](https://example.org/a) ", size/67+1), " ")
}

func TestLarge(t *testing.T) {
	filled := func(block string) func(int) string {
		return func(size int) string { return strings.Repeat(block, size/len(block)) }
	}
	around := func(block, rest string) func(int) string {
		return func(size int) string {
			half := strings.Repeat(rest, max(0, size-len(block))/2/len(rest))
			return half + block + half
		}
	}
	withMarks := largeParagraph(600, 18, 0) + "\n\n"
	shapes := []struct {
		name string
		make func(int) string
	}{
		{"ordinary paragraphs", filled(largeParagraph(600, 0, 0) + "\n\n")},
		{"one list with a paragraph of 651 KB, marks and signs", around("- "+largeParagraph(651000, 18, 20)+"\n- amber river\n\n", withMarks)},
		{"paragraphs with marks", filled(withMarks)},
		{"one list with a paragraph of 651 KB, every word marked", around("- "+everyWordMarked(651000)+"\n- amber river\n\n", withMarks)},
		{"paragraphs with marks and signs", filled(largeParagraph(600, 18, 20) + "\n\n")},
		{"one paragraph of the whole size, marks and signs", func(size int) string { return largeParagraph(size, 18, 20) + "\n" }},
		{"paragraphs, every word marked", filled(everyWordMarked(600) + "\n\n")},
		{"rows of one table", func(size int) string {
			row := "| amber | `river` | **stones** | 12 |\n"
			return "| a | b | c | d |\n| - | - | - | - |\n" + strings.Repeat(row, size/len(row))
		}},
		{"list items on two levels", filled("- amber river stones `carry` quiet\n  - lanterns **through** the early market\n")},
		{"code blocks", filled("```\n" + strings.Repeat("amber(river, stones) // carry\n", 40) + "```\n\n")},
		{"paragraphs of one word", filled("amber\n\n")},
		{"list items of one letter", filled("- a\n")},
	}
	var group, groups int
	if _, err := fmt.Sscanf(os.Getenv("GROUP"), "%d/%d", &group, &groups); err != nil {
		t.Fatal(err)
	}
	limits := []uint64{128, 256, 512}
	needs := func(body []byte) (answer, result string, fits bool) {
		for _, limit := range limits {
			engine, err := New(Config{Instances: 1, HeapLimit: limit << 20})
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
				t.Fatal(err)
			}
			inst, err := engine.acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			answer, err = inst.limited(t.Context(), 66*time.Second, func() (string, error) { return inst.ask(inst.callHost, string(body)) })
			took := time.Since(began).Seconds()
			engine.put(inst)
			engine.Close()
			if errors.Is(err, ErrMemoryLimit) {
				result += fmt.Sprintf("over %d MiB after %.1f s, ", limit, took)
				continue
			}
			if err != nil {
				return "", result + fmt.Sprintf("%.1f s in %d MiB: %.50v", took, limit, err), false
			}
			return answer, result + fmt.Sprintf("fits in %d MiB, %.1f s", limit, took), limit == limits[0] && took <= 33 && len(body) <= DefaultRequestLimit
		}
		return "", result, false
	}
	mib := func(n int) float64 { return float64(n) / (1 << 20) }
	for at, shape := range shapes {
		if at%groups != group {
			continue
		}
		for _, tenths := range []int{43, 32, 22, 16, 12, 8} {
			text := shape.make(tenths * (1 << 20) / 10)
			weight := pmdoc.MeasureDocument(text)
			_, refused := pmdoc.Parse(text)
			fate := "Go takes it"
			if weight.TooHeavy() || refused != nil {
				fate = fmt.Sprintf("Go refuses it: %.60v", refused)
			}
			bare, _ := json.Marshal(map[string]any{"op": "read", "markdown": text})
			body, _ := json.Marshal(map[string]any{"op": "read", "markdown": text, "ids": ids(strings.Count(text, "\n") + 64)})
			answer, read, readFits := needs(body)
			written, writeFits := "not tried", false
			var got struct{ Doc json.RawMessage }
			if answer != "" {
				if err := json.Unmarshal([]byte(answer), &got); err != nil || len(got.Doc) == 0 {
					written = fmt.Sprintf("the read answers %.120s", answer)
				} else {
					request, _ := json.Marshal(map[string]any{"op": "write", "doc": got.Doc})
					_, written, writeFits = needs(request)
					written = fmt.Sprintf("request %.1f MiB, %s", mib(len(request)), written)
				}
			}
			mark := "OVER"
			if readFits && writeFits {
				mark = "fits"
			}
			fmt.Printf("TIME %s %-55s %.1f MiB, %d elements, %s | READ request %.1f MiB and %.1f MiB of ids, %s | WRITE %s\n", mark, shape.name, mib(len(text)), weight.Elements, fate, mib(len(bare)), mib(len(body)-len(bare)), read, written)
			if mark == "fits" {
				break
			}
		}
	}
}

func TestOneParagraph(t *testing.T) {
	shapes := []struct {
		name string
		make func(int) string
	}{
		{"ordinary words", func(size int) string { return largeParagraph(size, 0, 0) + "\n" }},
		{"words with marks", func(size int) string { return largeParagraph(size, 18, 0) + "\n" }},
		{"words with marks and signs", func(size int) string { return largeParagraph(size, 18, 20) + "\n" }},
		{"words of one letter", func(size int) string { return "a" + strings.Repeat(" b", size/2) + "\n" }},
		{"ordinary words, a line break after every ten", func(size int) string {
			return strings.Repeat("amber river stones carry quiet lanterns through the early market\n", size/65) + "\n"
		}},
	}
	type outcome struct {
		answer string
		err    error
		took   float64
	}
	run := func(limit uint64, body []byte) outcome {
		engine, err := New(Config{Instances: 1, HeapLimit: limit << 20})
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()
		if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
			t.Fatal(err)
		}
		if err := engine.Warm(t.Context()); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		answer, err := engine.Call(t.Context(), body)
		return outcome{answer, err, time.Since(began).Seconds()}
	}
	least := func(body []byte) (outcome, string) {
		for _, limit := range []uint64{64, 96, 112, 128, 144, 160, 192, 224, 256, 320, 384, 512} {
			if got := run(limit, body); !errors.Is(got.err, ErrMemoryLimit) {
				if got.err != nil {
					return got, fmt.Sprintf("%d MiB: %.60v", limit, got.err)
				}
				return got, fmt.Sprintf("needs %d MiB, %.1f s", limit, got.took)
			}
		}
		return outcome{}, "over 512 MiB"
	}
	for _, shape := range shapes {
		for kib := 512; kib <= 1536; kib += 128 {
			text := shape.make(kib << 10)
			weight := pmdoc.MeasureDocument(text)
			_, refused := pmdoc.Parse(text)
			body, _ := json.Marshal(map[string]any{"op": "read", "markdown": text, "ids": ids(64)})
			read, reads := least(body)
			upload, _ := json.Marshal(map[string]any{"op": "upload", "parts": []map[string]any{{"markdown": strings.TrimSpace(text), "opens": false}}, "ids": ids(64)})
			_, uploads := least(upload)
			writes := "not tried"
			var got struct{ Doc json.RawMessage }
			if read.answer != "" && json.Unmarshal([]byte(read.answer), &got) == nil && len(got.Doc) > 0 {
				request, _ := json.Marshal(map[string]any{"op": "write", "doc": got.Doc})
				_, writes = least(request)
				writes = fmt.Sprintf("request %.1f MiB, %s", float64(len(request))/(1<<20), writes)
			}
			fmt.Printf("TIME %-45s %4d KiB, Go refuses it: %t | READ %s | UPLOAD %s | WRITE %s\n", shape.name, kib, weight.TooHeavy() || refused != nil, reads, uploads, writes)
		}
	}
	engine, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	if err := errors.Join(engine.Install(pmdoc.SchemaJSON()), engine.Warm(t.Context())); err != nil {
		t.Fatal(err)
	}
	over, _ := json.Marshal(map[string]any{"op": "read", "markdown": "a" + strings.Repeat(" b", 512<<10) + "\n", "ids": ids(64)})
	small, _ := json.Marshal(map[string]any{"op": "read", "markdown": "amber river\n", "ids": ids(64)})
	ended := make(chan error, 1)
	go func() { _, err := engine.Call(t.Context(), over); ended <- err }()
	answered, slowest := 0, time.Duration(0)
	for len(ended) == 0 {
		began := time.Now()
		if _, err := engine.Call(t.Context(), small); err != nil {
			fmt.Printf("TIME a small call beside it answers %v\n", err)
		}
		answered, slowest = answered+1, max(slowest, time.Since(began))
	}
	fmt.Printf("TIME the paragraph of 1 MiB past the memory limit answers %q; %d small calls answered beside it, the slowest in %v\n", <-ended, answered, slowest)
	for began := time.Now(); len(engine.idle) < engine.Instances() && time.Since(began) < 20*time.Second; {
		time.Sleep(time.Millisecond)
	}
	_, err = engine.Call(t.Context(), small)
	fmt.Printf("TIME afterwards %d of %d instances are idle; the next call answers with error %v\n", len(engine.idle), engine.Instances(), err)
}

func TestBlocks(t *testing.T) {
	repeat := func(head, unit, tail string) func(int) string {
		return func(size int) string { return head + strings.Repeat(unit, max(1, (size-len(head)-len(tail))/len(unit))) + tail }
	}
	head := "| a | b | c | d |\n| - | - | - | - |\n"
	cell := func(size, mark, sign int) string { return largeParagraph(size, mark, sign) }
	shapes := []struct {
		name string
		kib  []int
		make func(int) string
	}{
		{"a table, rows of 40 bytes", []int{1024, 768, 512}, repeat(head, "| amber | `river` | **stones** | 12 |\n", "")},
		{"a table, rows of 400 bytes with marks", []int{1024, 768, 512}, repeat(head, "| amber | "+cell(180, 9, 0)+" | `river` | "+cell(180, 9, 0)+" |\n", "")},
		{"a table, 8 rows, each cell in ordinary words", []int{1024, 768, 512}, func(size int) string {
			return head + strings.Repeat("| "+strings.Repeat(cell(size/32-3, 0, 0)+" | ", 4)+"\n", 8)
		}},
		{"a table, 8 rows, each cell with marks and signs", []int{1024, 768, 512}, func(size int) string {
			return head + strings.Repeat("| "+strings.Repeat(cell(size/32-3, 18, 20)+" | ", 4)+"\n", 8)
		}},
		{"a code block of many lines", []int{1024, 768, 512}, repeat("```\n", "amber(river, stones) // carry quiet\n", "```\n")},
		{"a code block of one line", []int{1024, 768, 512}, repeat("```\n", "amber(river, stones); ", "\n```\n")},
		{"a list, items of 60 bytes", []int{850, 640, 512}, repeat("", "- amber river stones `carry` quiet lanterns through the early\n", "")},
		{"a list, items of 600 bytes with marks and signs", []int{850, 640, 512}, repeat("", "- "+cell(600, 18, 20)+"\n", "")},
		{"a list on two levels", []int{850, 640, 512}, repeat("", "- amber river stones `carry` quiet\n  - lanterns **through** the early market\n", "")},
		{"a paragraph of ordinary words", []int{960, 768, 640}, func(size int) string { return cell(size, 0, 0) + "\n" }},
		{"a paragraph with marks and signs", []int{960, 768, 640}, func(size int) string { return cell(size, 18, 20) + "\n" }},
		{"a paragraph, every word marked", []int{960, 768, 640}, func(size int) string { return everyWordMarked(size) + "\n" }},
	}
	at := 0
	if _, err := fmt.Sscan(os.Getenv("GROUP"), &at); err != nil {
		t.Fatal(err)
	}
	least := func(body []byte) (string, string) {
		for _, limit := range []uint64{64, 96, 128, 160, 192, 256, 320, 384, 512, 640} {
			engine, err := New(Config{Instances: 1, HeapLimit: limit << 20, CPULimit: 120 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(engine.Install(pmdoc.SchemaJSON()), engine.Warm(t.Context())); err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			answer, err := engine.Call(t.Context(), body)
			took := time.Since(began).Seconds()
			engine.Close()
			if errors.Is(err, ErrMemoryLimit) {
				continue
			}
			if err != nil {
				return "", fmt.Sprintf("%.1f s at %d MiB: %.60v", took, limit, err)
			}
			return answer, fmt.Sprintf("needs %d MiB, %.1f s", limit, took)
		}
		return "", "needs more than 640 MiB"
	}
	shape := shapes[at]
	for _, kib := range shape.kib {
		text := shape.make(kib << 10)
		weight := pmdoc.MeasureDocument(text)
		_, refused := pmdoc.Parse(text)
		body, _ := json.Marshal(map[string]any{"op": "read", "markdown": text, "ids": ids(strings.Count(text, "\n")*5 + 64)})
		answer, read := least(body)
		written := "not tried"
		var got struct{ Doc json.RawMessage }
		if answer != "" && json.Unmarshal([]byte(answer), &got) == nil && len(got.Doc) > 0 {
			request, _ := json.Marshal(map[string]any{"op": "write", "doc": got.Doc})
			_, written = least(request)
			written = fmt.Sprintf("request %.1f MiB, %s", float64(len(request))/(1<<20), written)
		} else if answer != "" {
			written = fmt.Sprintf("the read answers %.100s", answer)
		}
		fmt.Printf("TIME %-48s %4d KiB, %6d lines, %7d elements, Go refuses it: %t | READ request %.1f MiB, %s | WRITE %s\n", shape.name, len(text)>>10, strings.Count(text, "\n"), weight.Elements, weight.TooHeavy() || refused != nil, float64(len(body))/(1<<20), read, written)
	}
}
