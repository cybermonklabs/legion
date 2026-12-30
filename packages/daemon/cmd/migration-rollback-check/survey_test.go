//go:build cgo

package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	pgparser "github.com/pganalyze/pg_query_go/v6/parser"
)

// TestSurveyShippedClosure is a scratch survey for INFRA-10310 PR 1 round 4 (not for merge). For
// each real previous release it prints what shippedSources reaches and every place the scan
// refuses, with the string, its first word and where PostgreSQL's parse of each piece fails.
func TestSurveyShippedClosure(t *testing.T) {
	// check() runs at the repository root, where daemonSources names packages/daemon.
	t.Chdir("../../../..")
	for _, tag := range []string{"refs/tags/legion-v41.29.0", "refs/tags/legion-v41.30.0"} {
		sources, err := releaseSources(tag)
		if err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
		code, err := shippedSources(sources)
		if err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
		s := code.summary
		fmt.Printf("SURVEY %s sources=%d mains=%d packages=%d files=%d embedded=%d unknown=%q\n", tag, len(sources), len(s.Mains), s.Packages, s.Files, s.Embedded, s.Unknown)
		fmt.Printf("SURVEY %s modules %v\n", tag, code.modules.dirs)
		for _, m := range s.Mains {
			fmt.Printf("SURVEY %s main %s\n", tag, m)
		}
		reachedDirs := map[string]bool{}
		perTree := map[string]int{}
		for name := range code.files {
			reachedDirs[path.Dir(name)] = true
		}
		for dir := range reachedDirs {
			tree := "other"
			for _, prefix := range []string{"packages/daemon/stockgit", "packages/daemon", "packages/envoy"} {
				if strings.HasPrefix(dir+"/", prefix+"/") {
					tree = prefix
					break
				}
			}
			perTree[tree]++
		}
		fmt.Printf("SURVEY %s reached package dirs by tree %v\n", tag, perTree)
		for _, dir := range []string{"internal/testpg/claimseed", "internal/testpg/pgplan", "internal/testpg/testdb", "internal/testpg",
			"internal/store", "internal/store/migrations", "internal/daemon", "internal/record", "internal/agentsession/sessionlog", "stockgit"} {
			full := "packages/daemon/" + dir
			exists := false
			for name := range sources {
				if path.Dir(name) == full && strings.HasSuffix(name, ".go") {
					exists = true
				}
			}
			fmt.Printf("SURVEY %s reached %s=%v (exists=%v)\n", tag, dir, reachedDirs[full], exists)
		}
		var envoyReached []string
		for dir := range reachedDirs {
			if strings.HasPrefix(dir, "packages/envoy/") || dir == "packages/envoy" {
				envoyReached = append(envoyReached, strings.TrimPrefix(dir, "packages/envoy/"))
			}
		}
		slices.Sort(envoyReached)
		fmt.Printf("SURVEY %s envoy package dirs reached %d: %s\n", tag, len(envoyReached), strings.Join(envoyReached, " "))
		perDB := map[string]int{}
		for _, m := range code.migrations() {
			perDB[m.Database]++
		}
		fmt.Printf("SURVEY %s embedded migrations %v\n", tag, perDB)
		for _, file := range code.embedded {
			if file.migration.Database != "" {
				continue
			}
			statements := sqlStatements(file.text)
			unknown := 0
			for _, statement := range statements {
				if statement == nil {
					unknown++
				}
			}
			meta := 0
			for _, part := range psqlParts(file.text) {
				if part.meta {
					meta++
				}
			}
			fmt.Printf("SURVEY %s embedded other %s statements=%d unknown=%d meta=%d\n", tag, file.path, len(statements), unknown, meta)
		}

		// Every string the scan reads in the closure, and each one it refuses.
		var unknownAt []string
		var unresolved []string
		statements := 0
		if err := previousSQL(code.files, code.modules, func(statement *pgquery.Node, at string) {
			statements++
			if statement == nil {
				unknownAt = append(unknownAt, at)
			}
		}, func(what, at string) {
			unresolved = append(unresolved, at)
		}); err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
		literals := 0
		fileset := token.NewFileSet()
		literalAt := map[string]string{}
		for _, name := range slices.Sorted(maps.Keys(code.files)) {
			if !strings.HasSuffix(name, ".go") {
				continue
			}
			file, err := parser.ParseFile(fileset, name, code.files[name], parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("%s: %v", tag, err)
			}
			ast.Inspect(file, func(node ast.Node) bool {
				if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					literals++
					text, _ := strconv.Unquote(literal.Value)
					literalAt[fileset.Position(literal.Pos()).String()] = text
				}
				return true
			})
		}
		fmt.Printf("SURVEY %s strings read: %d string literals in %d Go files; %d statements visited; %d unknown statements; %d unresolved joins\n",
			tag, literals, len(code.files), statements, len(unknownAt), len(unresolved))
		slices.Sort(unknownAt)
		unknownAt = slices.Compact(unknownAt)
		for _, at := range unknownAt {
			text, literal := literalAt[at]
			if !literal {
				fmt.Printf("SURVEY %s refuses %s (a folded constant, not a literal)\n", tag, at)
				continue
			}
			for _, piece := range classify(text) {
				fmt.Printf("SURVEY %s refuses %s %s\n", tag, at, piece)
			}
		}
		for _, at := range unresolved {
			fmt.Printf("SURVEY %s refuses-unresolved %s\n", tag, at)
		}
		use, err := code.use()
		if err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
		fmt.Printf("SURVEY %s shipped writes=%d names=%d\n", tag, len(use.Writes), len(use.Names))
		for _, w := range use.Writes {
			if w.Unknown != "" {
				fmt.Printf("SURVEY %s unknown %s at %s migration=%+v\n", tag, w.Unknown, w.At, w.Migration)
			}
		}
		for _, w := range use.Writes {
			if (w.Table == "claims" || strings.HasPrefix(w.Table, "taskway")) && w.Migration.Database == "" {
				fmt.Printf("SURVEY %s claims-write %s at %s\n", tag, w.description(), w.At)
			}
		}
	}
}

// classify gives each piece of text the check refuses, with its first word and where the parse
// fails.
func classify(text string) []string {
	var found []string
	for _, part := range psqlParts(text) {
		if part.meta {
			if part.runsSQL() {
				found = append(found, fmt.Sprintf("meta=%q", strings.TrimSpace(part.text)))
			}
			continue
		}
		for _, piece := range splitStatements(part.text) {
			_, err := pgquery.Parse(piece)
			if err == nil || failsAtFirstToken(piece, err) {
				continue
			}
			where := "end-of-input"
			var failure *pgparser.Error
			if errors.As(err, &failure) && failure.Cursorpos > 0 {
				where = fmt.Sprintf("at=%d first=%d", failure.Cursorpos, firstTokenPosition(piece))
			}
			word := strings.Fields(piece)
			first := ""
			if len(word) > 0 {
				first = strings.ToLower(word[0])
			}
			shown := piece
			if len(shown) > 140 {
				shown = shown[:140] + "..."
			}
			found = append(found, fmt.Sprintf("first-word=%q fails=%s error=%q piece=%q", first, where, err.Error(), shown))
		}
	}
	return found
}
