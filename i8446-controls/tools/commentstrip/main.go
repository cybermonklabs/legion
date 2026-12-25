// Command commentstrip removes or lists the comments of one Go file, or compares two files'
// code with their comments left out.
//
//	commentstrip list FILE          prints "line<TAB>text" for each comment
//	commentstrip strip FILE LINES   removes each comment that starts on one of LINES
//	                                (comma-separated, 1-based), keeping //go: and
//	                                //nolint: directives, and writes FILE gofmt'd
//	commentstrip same A B           exits 0 when A and B hold the same tokens, comments
//	                                left out, and 1 naming the first difference
package main

import (
	"bytes"
	"fmt"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"sort"
	"strconv"
	"strings"
)

func directive(text string) bool {
	return strings.HasPrefix(text, "//go:") || strings.HasPrefix(text, "//nolint:") || strings.HasPrefix(text, "//nolint ")
}

type tokenAt struct {
	tok  token.Token
	lit  string
	line int
}

func tokens(path string) ([]tokenAt, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	file := fset.AddFile(path, fset.Base(), len(src))
	var s scanner.Scanner
	var failed error
	s.Init(file, src, func(pos token.Position, msg string) { failed = fmt.Errorf("%s: %s", pos, msg) }, 0)
	var out []tokenAt
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.SEMICOLON {
			lit = ""
		}
		out = append(out, tokenAt{tok, lit, fset.Position(pos).Line})
	}
	return out, failed
}

func same(a, b string) error {
	ta, err := tokens(a)
	if err != nil {
		return err
	}
	tb, err := tokens(b)
	if err != nil {
		return err
	}
	for i := 0; i < len(ta) || i < len(tb); i++ {
		if i >= len(ta) || i >= len(tb) || ta[i].tok != tb[i].tok || ta[i].lit != tb[i].lit {
			at := func(t []tokenAt) string {
				if i >= len(t) {
					return "end of file"
				}
				return fmt.Sprintf("line %d %s %q", t[i].line, t[i].tok, t[i].lit)
			}
			return fmt.Errorf("first difference: %s has %s, %s has %s", a, at(ta), b, at(tb))
		}
	}
	return nil
}

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: commentstrip list FILE | commentstrip strip FILE LINES")
		os.Exit(2)
	}
	mode, path := os.Args[1], os.Args[2]
	if mode == "same" {
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "same needs A and B")
			os.Exit(2)
		}
		if err := same(path, os.Args[3]); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		return
	}
	src, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	switch mode {
	case "list":
		for _, group := range f.Comments {
			for _, c := range group.List {
				fmt.Printf("%d\t%s\n", fset.Position(c.Pos()).Line, strings.SplitN(c.Text, "\n", 2)[0])
			}
		}
	case "strip":
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "strip needs LINES")
			os.Exit(2)
		}
		lines := map[int]bool{}
		for _, field := range strings.Split(os.Args[3], ",") {
			if field == "" {
				continue
			}
			n, err := strconv.Atoi(field)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(2)
			}
			lines[n] = true
		}
		type span struct{ start, end int }
		var spans []span
		for _, group := range f.Comments {
			for _, c := range group.List {
				pos := fset.Position(c.Pos())
				if !lines[pos.Line] || directive(c.Text) {
					continue
				}
				start, end := pos.Offset, fset.Position(c.End()).Offset
				lineStart := bytes.LastIndexByte(src[:start], '\n') + 1
				lineEnd := len(src)
				if i := bytes.IndexByte(src[end:], '\n'); i >= 0 {
					lineEnd = end + i
				}
				if len(bytes.TrimSpace(src[lineStart:start])) == 0 && len(bytes.TrimSpace(src[end:lineEnd])) == 0 {
					if lineEnd < len(src) {
						lineEnd++
					}
					spans = append(spans, span{lineStart, lineEnd})
				} else {
					for start > lineStart && (src[start-1] == ' ' || src[start-1] == '\t') {
						start--
					}
					spans = append(spans, span{start, end})
				}
			}
		}
		sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
		out := append([]byte(nil), src...)
		for _, s := range spans {
			out = append(out[:s.start], out[s.end:]...)
		}
		formatted, err := format.Source(out)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		info, err := os.Stat(path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		if err := os.WriteFile(path, formatted, info.Mode().Perm()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown mode", mode)
		os.Exit(2)
	}
}
