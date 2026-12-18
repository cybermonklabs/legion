package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// databaseURLReaders are the subcommands that read DATABASE_URL.
var databaseURLReaders = []string{
	"backfill-block-ids",
	"backfill-anchor-blocks",
	"backfill-graph-store",
	"restore-answered-asks", // kept for one release: decisions-step
	"convert-decisions",     // kept for one release: decisions-step
	"rebuild-refs",
	"redeliver-webhooks",
	"census",
	"versions",
	"backfill-files",
	"lens-kind-add",
	"premortem-convert",
	"keyword-versions-restore",
	"stored-order",
	"delivery-audit",
	"project-owner",
	"issue-records",
	"merge-window-tail",
}

// commandName is a backquoted word of the DATABASE_URL description that names a command, as every
// subcommand's name is spelled.
var commandName = regexp.MustCompile("`([a-z]+(?:-[a-z]+)*)`")

// The DATABASE_URL setting names each subcommand that reads it and no other, so the settings table
// tells an operator every command that needs the database. databaseURLReaders is held to the
// package's source, so a subcommand that comes to read the setting, or one that stops or is gone,
// fails here until the list and the description follow it.
func TestTheDatabaseURLSettingNamesEachSubcommandThatReadsIt(t *testing.T) {
	var description string
	for _, each := range settings() {
		if each.Name == "DATABASE_URL" {
			description = each.Description
		}
	}
	if description == "" {
		t.Fatal("no setting is DATABASE_URL")
	}
	reading := subcommandsReadingDatabaseURL(t)
	for _, name := range databaseURLReaders {
		if !slices.ContainsFunc(subcommands, func(command subcommand) bool { return command.name == name }) {
			t.Errorf("%s is listed as a reader of DATABASE_URL, and is no subcommand", name)
		} else if !slices.Contains(reading, name) {
			t.Errorf("%s is listed as a reader of DATABASE_URL, and its source reads no DATABASE_URL", name)
		}
		if !strings.Contains(description, "`"+name+"`") {
			t.Errorf("%s reads DATABASE_URL, and the setting's description does not name it", name)
		}
	}
	for _, name := range reading {
		if !slices.Contains(databaseURLReaders, name) {
			t.Errorf("the source of %s reads DATABASE_URL, and databaseURLReaders does not list it", name)
		}
	}
	for _, match := range commandName.FindAllStringSubmatch(description, -1) {
		if !slices.Contains(databaseURLReaders, match[1]) {
			t.Errorf("the setting's description names %s, which is no subcommand that reads DATABASE_URL", match[1])
		}
	}
}

// subcommandsReadingDatabaseURL are the names of the subcommands whose source reads DATABASE_URL:
// the entries of the subcommands table, in this package's non-test source, whose run function
// holds the literal "DATABASE_URL", or calls a function of the package that holds it or calls one
// that does.
func subcommandsReadingDatabaseURL(t *testing.T) []string {
	t.Helper()
	packages, err := parser.ParseDir(token.NewFileSet(), ".", func(info os.FileInfo) bool {
		return !strings.HasSuffix(info.Name(), "_test.go")
	}, parser.SkipObjectResolution)
	if err != nil || packages["main"] == nil {
		t.Fatalf("parse this package's source: %v; packages %v", err, slices.Collect(maps.Keys(packages)))
	}
	functions := map[string]*ast.BlockStmt{}
	var table *ast.CompositeLit
	for _, file := range packages["main"].Files {
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Recv == nil && declaration.Body != nil {
					functions[declaration.Name.Name] = declaration.Body
				}
			case *ast.GenDecl:
				for _, spec := range declaration.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for index, name := range value.Names {
						if name.Name == "subcommands" && index < len(value.Values) {
							table, _ = value.Values[index].(*ast.CompositeLit)
						}
					}
				}
			}
		}
	}
	if table == nil || len(table.Elts) != len(subcommands) {
		t.Fatalf("the subcommands table read from the source is not the table of %d subcommands", len(subcommands))
	}
	// reaches is whether node holds the literal, or names a function of the package not yet in
	// walked whose body holds it or reaches one that does.
	var reaches func(node ast.Node, walked map[string]bool) bool
	reaches = func(node ast.Node, walked map[string]bool) bool {
		found := false
		ast.Inspect(node, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.BasicLit:
				found = found || node.Kind == token.STRING && node.Value == `"DATABASE_URL"`
			case *ast.SelectorExpr:
				// A field, a method or another package's name: only its receiver is this
				// package's code.
				found = found || reaches(node.X, walked)
				return false
			case *ast.Ident:
				if body, isFunction := functions[node.Name]; isFunction && !walked[node.Name] {
					walked[node.Name] = true
					found = found || reaches(body, walked)
				}
			}
			return !found
		})
		return found
	}
	var reading []string
	for _, element := range table.Elts {
		entry, ok := element.(*ast.CompositeLit)
		if !ok || len(entry.Elts) != 2 {
			t.Fatalf("an entry of the subcommands table is not {name, run}: %T", element)
		}
		literal, ok := entry.Elts[0].(*ast.BasicLit)
		if !ok {
			t.Fatalf("an entry of the subcommands table names no literal: %T", entry.Elts[0])
		}
		name, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatal(err)
		}
		if reaches(entry.Elts[1], map[string]bool{}) {
			reading = append(reading, name)
		}
	}
	return reading
}
