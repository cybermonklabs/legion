//go:build cgo

package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

var queryPrefix = regexp.MustCompile(`(?is)^(?:[\s(]+|--[^\n]*\n|/\*.*?\*/)*(?:select|with|update|insert|delete|merge|copy|table)\b`)

func previousReads(sources map[string]string, targets []columnChange) (map[column]string, error) {
	reads, _, err := previousUses(sources, targets)
	return reads, err
}

// previousUses returns previousReads' reads, and for each relation that a change of targets drops, the
// first string constant of the previous release's Go files other than tests that holds its name
// (dropPatterns): a literal, or a constant that Go folds from several, such as "probe_" + "split". It
// reads neither an import path nor a struct tag, for SQL or for names, nor a Go comment.
func previousUses(sources map[string]string, targets []columnChange) (map[column]string, map[column]string, error) {
	fileset := token.NewFileSet()
	packages := map[string][]*ast.File{}
	for _, filename := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fileset, filename, sources[filename], parser.SkipObjectResolution)
		if err != nil {
			return nil, nil, fmt.Errorf("parse previous daemon source: %w", err)
		}
		key := path.Join(path.Dir(filename), file.Name.Name)
		packages[key] = append(packages[key], file)
	}
	reads := map[column]string{}
	patterns := dropPatterns(targets)
	named := map[column]string{}
	tags := map[ast.Expr]bool{}
	seen := map[string]bool{}
	parsedStatements := 0
	for _, key := range slices.Sorted(maps.Keys(packages)) {
		files := packages[key]
		info := types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
		config := types.Config{Error: func(error) {}}
		_, _ = config.Check(key, fileset, files, &info)
		for _, file := range files {
			ast.Inspect(file, func(node ast.Node) bool {
				switch item := node.(type) {
				case *ast.ImportSpec:
					return false
				case *ast.Field:
					if item.Tag != nil {
						tags[item.Tag] = true
					}
				}
				expr, ok := node.(ast.Expr)
				if !ok || tags[expr] {
					return true
				}
				sql := staticString(expr, &info)
				if sql != "" {
					markNamed(named, patterns, sql, fileset.Position(expr.Pos()).String())
				}
				if seen[sql] || !queryPrefix.MatchString(sql) {
					return true
				}
				seen[sql] = true
				parsed, err := pgquery.Parse(sql)
				if err != nil {
					return true
				}
				parsedStatements += len(parsed.GetStmts())
				for _, statement := range parsed.GetStmts() {
					for _, c := range queryReads(statement.GetStmt(), targets) {
						if reads[c] == "" {
							reads[c] = fileset.Position(expr.Pos()).String()
						}
					}
				}
				return true
			})
		}
	}
	if parsedStatements == 0 {
		return nil, nil, fmt.Errorf("found no SQL in the previous daemon's Go source")
	}
	return reads, named, nil
}

func staticString(expr ast.Expr, info *types.Info) string {
	if value := info.Types[expr].Value; value != nil && value.Kind() == constant.String {
		return constant.StringVal(value)
	}
	if literal, ok := expr.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		text, _ := strconv.Unquote(literal.Value)
		return text
	}
	return ""
}

// dropPatterns returns, for each relation that a change of targets drops, a pattern that matches its
// name as a word, in any case, with or without a schema, or as a quoted identifier, whose double
// quotes SQL doubles. Matching the name alone counts a use that a search path can resolve to the
// dropped relation, since the check cannot know a deployment's search path, and also a use of another
// relation of the name, which refuses where it need not.
func dropPatterns(targets []columnChange) map[column]*regexp.Regexp {
	patterns := map[column]*regexp.Regexp{}
	for _, change := range targets {
		if change.dropsRelation && patterns[change.column] == nil {
			name := change.column.table
			quoted := `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
			patterns[change.column] = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_$])` + regexp.QuoteMeta(name) + `(?:$|[^a-z0-9_$])|` + regexp.QuoteMeta(quoted))
		}
	}
	return patterns
}

// markNamed records where for each pattern that text matches and that has no place yet.
func markNamed(named map[column]string, patterns map[column]*regexp.Regexp, text, where string) {
	for c, pattern := range patterns {
		if named[c] == "" && pattern.MatchString(text) {
			named[c] = where
		}
	}
}

// createsRoutine reports whether sql, the text of a DO block, holds CREATE [OR REPLACE] FUNCTION or
// PROCEDURE with or without comments between the words, or holds a string constant that does, as
// the SQL that the block runs with EXECUTE can. A CREATE TRIGGER that executes a function creates no
// routine. It reports true where the scanner cannot read the text, so that the caller reads it all.
func createsRoutine(sql string) bool {
	if mutant := true; mutant { // MUTANT: words split by a comment, or in an EXECUTE string with one, are missed
		return regexp.MustCompile(`(?i)\bcreate\s+(?:or\s+replace\s+)?(?:function|procedure)\b`).MatchString(sql)
	}
	scanned, err := pgquery.Scan(sql)
	if err != nil {
		return true
	}
	var words []pgquery.Token
	for _, token := range scanned.GetTokens() {
		switch token.GetToken() {
		case pgquery.Token_SQL_COMMENT, pgquery.Token_C_COMMENT:
			continue
		case pgquery.Token_SCONST, pgquery.Token_USCONST:
			text := sql[token.GetStart():token.GetEnd()]
			if inner := stringBody(text); inner != text && createsRoutine(inner) {
				return true
			}
		}
		words = append(words, token.GetToken())
	}
	for i, word := range words {
		rest := words[i+1:]
		if word != pgquery.Token_CREATE {
			continue
		}
		if len(rest) > 1 && rest[0] == pgquery.Token_OR && rest[1] == pgquery.Token_REPLACE {
			rest = rest[2:]
		}
		if len(rest) > 0 && (rest[0] == pgquery.Token_FUNCTION || rest[0] == pgquery.Token_PROCEDURE) {
			return true
		}
	}
	return false
}

// stringBody returns the text inside the quotes of a string constant that the scanner read, with
// each doubled single quote made one, or text itself where it finds no quotes.
func stringBody(text string) string {
	if strings.HasPrefix(text, "$") {
		if end := strings.Index(text[1:], "$"); end >= 0 {
			tag := text[:end+2]
			if len(text) >= 2*len(tag) && strings.HasSuffix(text, tag) {
				return text[len(tag) : len(text)-len(tag)]
			}
		}
		return text
	}
	start, end := strings.Index(text, "'"), strings.LastIndex(text, "'")
	if start < 0 || end <= start {
		return text
	}
	return strings.ReplaceAll(text[start+1:end], "''", "'")
}

// routineNames returns, for each relation that a change of targets drops, a routine of the previous
// release's schema whose body names it (dropPatterns): the AS clause of a function or procedure that
// its migrations leave in the schema, which PostgreSQL reads only when the routine runs, a string
// constant of such a routine's SQL-standard body, or the body of a DO block of its migrations that
// creates a function or procedure (createsRoutine), whose routines the catalog does not read.
func routineNames(previous string, targets []columnChange) (map[column]string, error) {
	patterns := dropPatterns(targets)
	named := map[column]string{}
	if len(patterns) == 0 {
		return named, nil
	}
	files, err := previousMigrations(previous)
	if err != nil {
		return nil, fmt.Errorf("read the previous release's migrations at %s: %w", previous, err)
	}
	functions := &catalog{functions: map[string]*schemaFunction{}}
	for _, name := range migrationOrder(slices.Collect(maps.Keys(files))) {
		tree, err := pgquery.Parse(files[name])
		if err != nil {
			return nil, fmt.Errorf("parse the previous release's migration %s: %w", name, err)
		}
		functions.read(tree, files[name])
		for _, statement := range tree.GetStmts() {
			for _, arg := range statement.GetStmt().GetDoStmt().GetArgs() {
				if def := arg.GetDefElem(); def.GetDefname() == "as" && createsRoutine(def.GetArg().GetString_().GetSval()) {
					markNamed(named, patterns, def.GetArg().GetString_().GetSval(), "the DO block of "+path.Base(name))
				}
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(functions.functions)) {
		f := functions.functions[key]
		markNamed(named, patterns, strings.Join(f.source, "\n"), "the function "+f.name)
	}
	return named, nil
}
