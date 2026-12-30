// Command gosplit is the moves tests' splitter of a Go file, in the protocol of split.go. It parses
// its input with go/parser, so it splits a whole Go file and refuses anything else: a fragment, or
// a file a merge left conflict markers in. Each top-level function or method is an entry, from the
// first line of its doc comment to its last line; its path is the entry directory, its name (a
// method's receiver type, a dot and its name) and ".go.txt". The skeleton keeps every other line of
// the file and puts in place of each entry one line, "// entry <path>", so it is a Go file too and
// splitting it again gives it alone. Input that does not parse, a NUL byte and two entries of one
// name are refused, each named, and the splitter exits 1.
//
// Usage: go run gosplit.go <entry directory> <shared path>
//
// The shared path comes last because go run takes each argument ending in .go before the first
// other one for a source file to build.
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"strings"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: gosplit <entry directory> <shared path>")
		os.Exit(2)
	}
	dir, shared := os.Args[1], os.Args[2]
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gosplit:", err)
		os.Exit(2)
	}
	if bytes.IndexByte(input, 0) >= 0 {
		fail("a NUL byte, which the protocol cannot carry")
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, shared, input, parser.ParseComments)
	if err != nil {
		fail(fmt.Sprintf("%s is no whole Go file: %v", shared, err))
	}
	lines := strings.SplitAfter(string(input), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	var problems []string
	var out bytes.Buffer
	var skeleton strings.Builder
	seen := map[string]int{}
	done := 0 // the lines before it are in an entry or in the skeleton
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		first, last := fset.Position(fn.Pos()).Line, fset.Position(fn.End()).Line
		if fn.Doc != nil {
			first = fset.Position(fn.Doc.Pos()).Line
		}
		name := fn.Name.Name
		if fn.Recv != nil && len(fn.Recv.List) > 0 {
			name = receiver(fn.Recv.List[0].Type) + "." + name
		}
		if earlier, dup := seen[name]; dup {
			problems = append(problems, fmt.Sprintf("line %d: entry %s again, first at line %d", first, name, earlier))
		}
		seen[name] = first
		for _, line := range lines[done : first-1] {
			skeleton.WriteString(line)
		}
		path := dir + "/" + name + ".go.txt"
		fmt.Fprintf(&out, "%s\x00%s\x00", path, strings.Join(lines[first-1:last], ""))
		fmt.Fprintf(&skeleton, "// entry %s\n", path)
		done = last
	}
	for _, line := range lines[done:] {
		skeleton.WriteString(line)
	}
	if len(problems) > 0 {
		fail(problems...)
	}
	fmt.Fprintf(&out, "%s\x00%s\x00", shared, skeleton.String())
	if _, err := os.Stdout.Write(out.Bytes()); err != nil {
		fmt.Fprintln(os.Stderr, "gosplit:", err)
		os.Exit(2)
	}
}

// receiver is the name of a method's receiver type.
func receiver(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return receiver(t.X)
	case *ast.IndexExpr:
		return receiver(t.X)
	case *ast.IndexListExpr:
		return receiver(t.X)
	case *ast.Ident:
		return t.Name
	}
	return "receiver"
}

// fail names each problem on standard error and exits 1.
func fail(problems ...string) {
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, "gosplit:", p)
	}
	os.Exit(1)
}
