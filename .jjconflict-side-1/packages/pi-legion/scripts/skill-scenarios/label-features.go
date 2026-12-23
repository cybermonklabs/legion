// label-features reads declarations, with -roles-calls the calls of DeploymentRolesFragment, and
// with -step-roles the step roles the label's plan package declares. It imports none of the
// label's packages and compiles no tests.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type declaration struct {
	Name string `json:"name"`
	File string `json:"file"`
	Line int    `json:"line"`
}

// call is one call of a function in a package's non-test Go: its file from the checkout's root,
// the line of the call, and the first and last line of the innermost statement that holds it.
type call struct {
	File  string `json:"file"`
	Line  int    `json:"line"`
	First int    `json:"first"`
	Last  int    `json:"last"`
}

// roleNames is the step roles a label's daemon declares: the Name of each element of its plan
// package's builtinRoles, in their order, with the file and line of the declaration.
type roleNames struct {
	File  string   `json:"file"`
	Line  int      `json:"line"`
	Names []string `json:"names"`
}

// parsedFile is one non-test Go file of a package: its path from the checkout's root, and its tree.
type parsedFile struct {
	rel  string
	tree *ast.File
}

// packageFiles parses each non-test Go file of packages/daemon/internal/<pkg> of the checkout root,
// in the order of their names, and refuses a file of another package.
func packageFiles(root, pkg string, positions *token.FileSet) ([]parsedFile, error) {
	dir := filepath.Join(root, "packages", "daemon", "internal", pkg)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	files := []parsedFile{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file := filepath.Join(dir, name)
		tree, err := parser.ParseFile(positions, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		if tree.Name.Name != pkg {
			return nil, fmt.Errorf("%s declares package %s, not %s", file, tree.Name.Name, pkg)
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return nil, err
		}
		files = append(files, parsedFile{filepath.ToSlash(rel), tree})
	}
	return files, nil
}

func declarations(root, pkg, wanted string) ([]declaration, error) {
	positions := token.NewFileSet()
	files, err := packageFiles(root, pkg, positions)
	if err != nil {
		return nil, err
	}
	found := []declaration{}
	for _, file := range files {
		for _, node := range file.tree.Decls {
			fn, ok := node.(*ast.FuncDecl)
			if !ok || fn.Name.Name != wanted {
				continue
			}
			if pkg == "prompts" {
				if fn.Recv == nil || len(fn.Recv.List) != 1 {
					continue
				}
				receiver := fn.Recv.List[0].Type
				if pointer, ok := receiver.(*ast.StarExpr); ok {
					receiver = pointer.X
				}
				composer, ok := receiver.(*ast.Ident)
				if !ok || composer.Name != "Composer" {
					continue
				}
			} else if fn.Recv != nil {
				continue
			}
			found = append(found, declaration{fn.Name.Name, file.rel, positions.Position(fn.Name.Pos()).Line})
		}
	}
	return found, nil
}

// calls lists each call of the function wanted, by its name or as a selector's, in the non-test Go
// of packages/daemon/internal/<pkg>, in the order of the files' names and the calls' places, each
// with the lines of the innermost statement that holds it (the call's own where none does). A
// declaration, a comment or a string that names the function is no call.
func calls(root, pkg, wanted string) ([]call, error) {
	positions := token.NewFileSet()
	files, err := packageFiles(root, pkg, positions)
	if err != nil {
		return nil, err
	}
	found := []call{}
	for _, file := range files {
		ast.PreorderStack(file.tree, nil, func(node ast.Node, stack []ast.Node) bool {
			expression, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			var name string
			switch fun := expression.Fun.(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				name = fun.Sel.Name
			}
			if name != wanted {
				return true
			}
			line := positions.Position(expression.Pos()).Line
			first, last := line, positions.Position(expression.End()).Line
			for at := len(stack) - 1; at >= 0; at-- {
				if statement, ok := stack[at].(ast.Stmt); ok {
					first = positions.Position(statement.Pos()).Line
					last = positions.Position(statement.End()).Line
					break
				}
			}
			found = append(found, call{file.rel, line, first, last})
			return true
		})
	}
	return found, nil
}

// stepRoles reads the one declaration `var builtinRoles = []RoleDef{...}` of the non-test Go of
// packages/daemon/internal/plan, and the Name of each RoleDef it lists, a string literal. A
// package that holds no such declaration, more than one, or one of another shape is refused,
// naming what it found: no list of roles stands in for the label's own.
func stepRoles(root string) (roleNames, error) {
	positions := token.NewFileSet()
	files, err := packageFiles(root, "plan", positions)
	if err != nil {
		return roleNames{}, fmt.Errorf("the label's step roles (builtinRoles of packages/daemon/internal/plan): %w", err)
	}
	found := []roleNames{}
	for _, file := range files {
		for _, node := range file.tree.Decls {
			decl, ok := node.(*ast.GenDecl)
			if !ok || decl.Tok != token.VAR {
				continue
			}
			for _, spec := range decl.Specs {
				value := spec.(*ast.ValueSpec)
				for at, name := range value.Names {
					if name.Name != "builtinRoles" {
						continue
					}
					line := positions.Position(name.Pos()).Line
					if at >= len(value.Values) {
						return roleNames{}, fmt.Errorf("%s:%d declares builtinRoles with no value", file.rel, line)
					}
					names, err := roleDefNames(value.Values[at])
					if err != nil {
						return roleNames{}, fmt.Errorf("%s:%d: builtinRoles %w", file.rel, line, err)
					}
					found = append(found, roleNames{file.rel, line, names})
				}
			}
		}
	}
	switch len(found) {
	case 0:
		return roleNames{}, errors.New("the non-test Go of packages/daemon/internal/plan declares no var builtinRoles, the label's step roles")
	case 1:
		return found[0], nil
	}
	return roleNames{}, fmt.Errorf("the non-test Go of packages/daemon/internal/plan declares builtinRoles %d times", len(found))
}

// roleDefNames reads a []RoleDef composite literal: the Name of each element, a string literal.
func roleDefNames(value ast.Expr) ([]string, error) {
	list, ok := value.(*ast.CompositeLit)
	if !ok {
		return nil, errors.New("is no composite literal")
	}
	slice, ok := list.Type.(*ast.ArrayType)
	if !ok || slice.Len != nil {
		return nil, errors.New("is no []RoleDef literal")
	}
	if element, named := slice.Elt.(*ast.Ident); !named || element.Name != "RoleDef" {
		return nil, errors.New("is no []RoleDef literal")
	}
	names := []string{}
	for at, item := range list.Elts {
		def, ok := item.(*ast.CompositeLit)
		if !ok {
			return nil, fmt.Errorf("element %d is no RoleDef literal", at+1)
		}
		name := ""
		for _, field := range def.Elts {
			pair, ok := field.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := pair.Key.(*ast.Ident)
			literal, isString := pair.Value.(*ast.BasicLit)
			if !ok || key.Name != "Name" || !isString || literal.Kind != token.STRING {
				continue
			}
			unquoted, err := strconv.Unquote(literal.Value)
			if err != nil {
				return nil, fmt.Errorf("element %d: %w", at+1, err)
			}
			name = unquoted
		}
		if name == "" {
			return nil, fmt.Errorf("element %d names no Name as a string literal", at+1)
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, errors.New("lists no role")
	}
	return names, nil
}

func main() {
	var answer any
	switch {
	case len(os.Args) == 3 && os.Args[1] == "-roles-calls":
		found, err := calls(os.Args[2], "daemon", "DeploymentRolesFragment")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		answer = found
	case len(os.Args) == 3 && os.Args[1] == "-step-roles":
		found, err := stepRoles(os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		answer = found
	case len(os.Args) == 2:
		declared := map[string][]declaration{}
		for _, query := range [2][2]string{{"daemon", "DeploymentRolesFragment"}, {"prompts", "ComposeSubOwner"}} {
			found, err := declarations(os.Args[1], query[0], query[1])
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			declared[query[0]] = found
		}
		answer = declared
	default:
		fmt.Fprintln(os.Stderr, "usage: label-features <label checkout> | label-features -roles-calls <label checkout> | label-features -step-roles <label checkout>")
		os.Exit(2)
	}
	if err := json.NewEncoder(os.Stdout).Encode(answer); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
