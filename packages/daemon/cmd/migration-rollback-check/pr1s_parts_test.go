//go:build cgo

package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"strings"
	"testing"
)

var partKinds = map[originKind]string{textOrigin: "text", unknownOrigin: "unknown", baseOrigin: "base", programOrigin: "program", outsideOrigin: "outside", listOrigin: "list", functionOrigin: "function", numberOrigin: "number"}

// partFunc names the innermost function declaration that holds pos, and says how many function
// literals inside it hold pos too.
func partFunc(flow *goFlow, pos token.Pos) string {
	for _, pkg := range flow.program.packages {
		for _, file := range pkg.files {
			if pos < file.Pos() || pos >= file.End() {
				continue
			}
			name, literals := "(package level)", 0
			ast.Inspect(file, func(n ast.Node) bool {
				if n == nil || pos < n.Pos() || pos >= n.End() {
					return n == nil
				}
				switch n := n.(type) {
				case *ast.FuncDecl:
					name = n.Name.Name
					if n.Recv != nil && len(n.Recv.List) > 0 {
						name = types.ExprString(n.Recv.List[0].Type) + "." + name
					}
				case *ast.FuncLit:
					literals++
				}
				return true
			})
			if literals > 0 {
				return fmt.Sprintf("%s (in %d function literal(s))", name, literals)
			}
			return name
		}
	}
	return "?"
}

// partLine is the trimmed source line at pos.
func partLine(flow *goFlow, sources map[string]string, pos token.Pos) string {
	at := flow.program.fileset.Position(pos)
	lines := strings.Split(sources[at.Filename], "\n")
	if at.Line < 1 || at.Line > len(lines) {
		return "?"
	}
	return strings.TrimSpace(lines[at.Line-1])
}

// TestPR1sPartsAndMains is a scratch run for INFRA-10310 PR 1s (not for merge). It prints the shipped
// summary of PR 1s's base and head with one checker, then scans the head and then the base and
// prints, for each os/exec call in internal/capabilities and internal/leakguard, every program part
// with the place its value is made, that place's function and its source line.
func TestPR1sPartsAndMains(t *testing.T) {
	t.Chdir("../../../..")
	refs := []string{"5e5f78677851c70c80f0eccbc45b2efb1aaf26f2", "811cbb0b48b061d1e84f0eea5eb0be3add5546aa"}
	codes := map[string]shippedCode{}
	for _, ref := range refs {
		sources, err := releaseSources(ref)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		code, err := shippedSources(sources)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		codes[ref] = code
		s := code.summary
		fmt.Printf("SHIPPED %s mains=%d packages=%d files=%d embedded=%d images=%q unknown=%q mainlist=%v\n", ref[:8], len(s.Mains), s.Packages, s.Files, s.Embedded, s.Images, s.Unknown, s.Mains)
	}
	os.Stdout.Sync()
	for _, ref := range refs {
		code := codes[ref]
		data := map[string]string{}
		for _, file := range code.embedded {
			data[file.path] = file.text
		}
		flow, err := scanGoSQL(code.files, code.modules, goScope{data: data, conforming: conformingScope(code.conforming)})
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		fmt.Printf("BOUND %s sinks=%d bounded=%q\n", ref[:8], len(flow.sinks), flow.bounded)
		for _, sink := range flow.sinks {
			at := flow.program.position(sink.pos)
			if !sink.exec || !(strings.Contains(at, "internal/capabilities/") || strings.Contains(at, "internal/leakguard/")) {
				continue
			}
			program := "?"
			if len(sink.items) > 0 {
				program = types.ExprString(sink.items[0].expr)
			}
			fmt.Printf("SINK %s %s psql=%v program=%s func=%s\n", ref[:8], at, sink.psql, program, partFunc(flow, sink.pos))
			if len(sink.items) > 0 {
				for _, o := range flow.eval(sink.items[0].expr, nil).sorted() {
					kind := partKinds[o.kind]
					if kind == "" {
						kind = fmt.Sprint(o.kind)
					}
					where, fn, line := "nopos", "-", "-"
					if o.pos.IsValid() {
						where, fn, line = flow.program.position(o.pos), partFunc(flow, o.pos), partLine(flow, code.files, o.pos)
					}
					fmt.Printf("PART %s sink=%s kind=%s text=%q at=%s func=%s line=%q\n", ref[:8], at, kind, o.text, where, fn, line)
				}
			}
			for _, o := range sink.values.sorted() {
				if o.kind == unknownOrigin {
					fmt.Printf("PART %s sink=%s refusal=%q at=%s\n", ref[:8], at, o.text, flow.program.position(o.pos))
				}
			}
		}
		os.Stdout.Sync()
	}
}
