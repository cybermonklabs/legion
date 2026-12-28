// Package packagetags checks the lists of build tags that each Go package is built with.
//
// bazel/go/package_tags.py reads the lists off the BUILD files, so that Bazel has them while it loads the packages. A
// list that lacks a tag would leave a file out of a vet or a test without a word. So this package reads the build
// constraints and the imports again, off the Go files, with Go's own parsers.
package packagetags

import (
	"bufio"
	"fmt"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Lists are the tags that package_tags.py printed: Own is every tag that a package declares, and Library and Test hold
// a package's tags by its directory. A package without an entry is built with every tag.
type Lists struct {
	Library map[string][]string
	Test    map[string][]string
	Own     []string
}

type goPackage struct {
	library, test tagUse
}

// tagUse is what one set of files names: tags, each with a file that names it, and packages of this repository.
type tagUse struct {
	tags    map[string]string
	imports map[string]bool
}

// Missing returns one line for each tag that a list lacks, for the Go files of modules below root.
func Missing(root string, modules []string, lists Lists) ([]string, error) {
	paths := map[string]string{}
	for _, module := range modules {
		name, err := modulePath(filepath.Join(root, module, "go.mod"))
		if err != nil {
			return nil, err
		}
		paths[name] = module
	}
	packages := map[string]*goPackage{}
	for _, module := range modules {
		if err := readModule(root, module, modules, paths, packages); err != nil {
			return nil, err
		}
	}

	own := map[string]bool{}
	for _, tag := range lists.Own {
		own[tag] = true
	}
	var missing []string
	for _, directory := range slices.Sorted(maps.Keys(packages)) {
		library, test := packages[directory].library, packages[directory].test
		if listed, ok := lists.Library[directory]; ok {
			missing = append(missing, lacks(directory, "library", listed, library, own, lists.Library)...)
		}
		if listed, ok := lists.Test[directory]; ok {
			missing = append(missing, lacks(directory, "test", listed, library, own, lists.Library)...)
			missing = append(missing, lacks(directory, "test", listed, test, own, lists.Library)...)
		}
	}
	return missing, nil
}

func lacks(directory, kind string, listed []string, use tagUse, own map[string]bool, libraries map[string][]string) []string {
	var out []string
	for _, tag := range slices.Sorted(maps.Keys(use.tags)) {
		if own[tag] && !slices.Contains(listed, tag) {
			out = append(out, fmt.Sprintf("%s: the %s list lacks %s, which %s names", directory, kind, tag, use.tags[tag]))
		}
	}
	for _, imported := range slices.Sorted(maps.Keys(use.imports)) {
		tags, ok := libraries[imported]
		if !ok {
			out = append(out, fmt.Sprintf("%s: it has a %s list, and its import %s has none", directory, kind, imported))
			continue
		}
		for _, tag := range tags {
			if !slices.Contains(listed, tag) {
				out = append(out, fmt.Sprintf("%s: the %s list lacks %s, which its import %s has", directory, kind, tag, imported))
			}
		}
	}
	return out
}

func readModule(root, module string, modules []string, paths map[string]string, packages map[string]*goPackage) error {
	return filepath.WalkDir(filepath.Join(root, module), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := entry.Name()
		if info, err := os.Stat(path); err != nil {
			return err
		} else if info.IsDir() {
			if relative != module && (slices.Contains(modules, relative) || name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return nil
		}
		directory := filepath.Dir(relative)
		if packages[directory] == nil {
			packages[directory] = &goPackage{library: newTagUse(), test: newTagUse()}
		}
		use := packages[directory].library
		if strings.HasSuffix(name, "_test.go") {
			use = packages[directory].test
		}
		return use.add(path, relative, directory, paths)
	})
}

func newTagUse() tagUse {
	return tagUse{tags: map[string]string{}, imports: map[string]bool{}}
}

func (u tagUse) add(path, relative, directory string, modules map[string]string) error {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly|parser.ParseComments)
	if err != nil {
		return err
	}
	for _, group := range file.Comments {
		if group.Pos() > file.Package {
			break
		}
		for _, comment := range group.List {
			if !constraint.IsGoBuild(comment.Text) && !constraint.IsPlusBuild(comment.Text) {
				continue
			}
			expression, err := constraint.Parse(comment.Text)
			if err != nil {
				return fmt.Errorf("%s: %w", relative, err)
			}
			eachTag(expression, func(tag string) { u.tags[tag] = relative })
		}
	}
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return fmt.Errorf("%s: %w", relative, err)
		}
		if found := packageDirectory(imported, modules); found != "" && found != directory {
			u.imports[found] = true
		}
	}
	return nil
}

func eachTag(expression constraint.Expr, visit func(string)) {
	switch e := expression.(type) {
	case *constraint.TagExpr:
		visit(e.Tag)
	case *constraint.NotExpr:
		eachTag(e.X, visit)
	case *constraint.AndExpr:
		eachTag(e.X, visit)
		eachTag(e.Y, visit)
	case *constraint.OrExpr:
		eachTag(e.X, visit)
		eachTag(e.Y, visit)
	}
}

// packageDirectory is the directory of an import path of one of modules, or "" for any other. The longest module path
// that matches holds the package, as in packages/envoy/infra, a module within a module.
func packageDirectory(imported string, modules map[string]string) string {
	best := ""
	for name := range modules {
		if (imported == name || strings.HasPrefix(imported, name+"/")) && len(name) > len(best) {
			best = name
		}
	}
	if best == "" {
		return ""
	}
	return filepath.Join(modules[best], strings.TrimPrefix(imported, best))
}

func modulePath(goMod string) (string, error) {
	file, err := os.Open(goMod)
	if err != nil {
		return "", err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		if name, ok := strings.CutPrefix(lines.Text(), "module "); ok {
			return strings.TrimSpace(name), nil
		}
	}
	return "", fmt.Errorf("%s names no module", goMod)
}
