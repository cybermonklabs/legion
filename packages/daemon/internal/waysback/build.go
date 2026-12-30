package waysback

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const (
	daemonModule   = "github.com/sjawhar/legion/daemon/"
	daemonDir      = "packages/daemon/"
	migrationsDir  = daemonDir + "internal/store/migrations/"
	recordDir      = daemonDir + "internal/record/"
	stateEventFile = daemonDir + "internal/stateevent/stateevent.go"
)

// BuildManifest reads target's manifest from the git repository at repository.
func BuildManifest(ctx context.Context, repository, target string) (Manifest, error) {
	return buildManifest(ctx, repository, target, Features)
}

type gitRepository struct {
	ctx context.Context
	dir string
}

func (g gitRepository) run(args ...string) (string, error) {
	cmd := exec.CommandContext(g.ctx, "git", append([]string{"-C", g.dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

func buildManifest(ctx context.Context, repository, target string, features []Feature) (Manifest, error) {
	g := gitRepository{ctx: ctx, dir: repository}
	shallow, err := g.run("rev-parse", "--is-shallow-repository")
	if err != nil {
		return Manifest{}, fmt.Errorf("read the repository at %s: %w", repository, err)
	}
	if strings.TrimSpace(shallow) == "true" {
		return Manifest{}, fmt.Errorf("the repository at %s is a shallow clone, whose cut history cannot say which feature commits the target holds: fetch its whole history (git fetch --unshallow)", repository)
	}
	revision, err := g.run("rev-parse", "--verify", "--end-of-options", target+"^{commit}")
	if err != nil {
		return Manifest{}, fmt.Errorf("the repository at %s holds no commit %s: %w", repository, target, err)
	}
	m := Manifest{Format: ManifestFormat, Revision: strings.TrimSpace(revision)}
	listed, err := g.run("ls-tree", "-z", "--name-only", m.Revision, migrationsDir)
	if err != nil {
		return Manifest{}, err
	}
	for name := range strings.SplitSeq(strings.TrimSuffix(listed, "\x00"), "\x00") {
		if !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		version, err := migrations.VersionOf(path.Base(name))
		if err != nil {
			return Manifest{}, fmt.Errorf("target %s: %w", target, err)
		}
		m.Migrations = append(m.Migrations, version)
	}
	if len(m.Migrations) == 0 {
		return Manifest{}, fmt.Errorf("target %s (%s) holds no store migration under %s", target, m.Revision, migrationsDir)
	}
	slices.Sort(m.Migrations)
	if m.OutboxKinds, err = outboxKinds(g, m.Revision); err != nil {
		return Manifest{}, fmt.Errorf("target %s: %w", target, err)
	}
	for _, feature := range features {
		if _, err := g.run("cat-file", "-e", feature.Commit+"^{commit}"); err != nil {
			return Manifest{}, fmt.Errorf("the feature commit %s of %s is not in the repository at %s: fetch the history of main", feature.Commit, feature.File, repository)
		}
		answer := ProcedureAnswer{File: feature.File, Feature: feature.Commit}
		cmd := exec.CommandContext(ctx, "git", "-C", repository, "merge-base", "--is-ancestor", feature.Commit, m.Revision)
		var exit *exec.ExitError
		switch err := cmd.Run(); {
		case err == nil:
		case errors.As(err, &exit) && exit.ExitCode() == 1:
			answer.Applies = true
		default:
			return Manifest{}, fmt.Errorf("read whether %s holds the feature commit %s of %s: %w", m.Revision, feature.Commit, feature.File, err)
		}
		m.Procedures = append(m.Procedures, answer)
	}
	slices.SortFunc(m.Procedures, func(a, b ProcedureAnswer) int { return cmp.Compare(a.File, b.File) })
	return m, m.check()
}

// goFiles returns the parsed non-test Go files of dir at revision.
func goFiles(g gitRepository, revision, dir string) ([]*ast.File, error) {
	listed, err := g.run("ls-tree", "-z", "--name-only", revision, dir)
	if err != nil {
		return nil, err
	}
	var files []*ast.File
	for name := range strings.SplitSeq(strings.TrimSuffix(listed, "\x00"), "\x00") {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := goFile(g, revision, name)
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, nil
}

func goFile(g gitRepository, revision, name string) (*ast.File, error) {
	text, err := g.run("show", revision+":"+name)
	if err != nil {
		return nil, err
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, text, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s at %s: %w", name, revision, err)
	}
	return file, nil
}

// outboxKinds reads the outbox kinds the daemon of revision decodes: each constant of record whose
// type is OutboxKind or that converts to it, and each Kind constant of stateevent.go. A constant
// named OutboxKind... or Kind... whose value the builder cannot read is an error, never a kind left
// out.
func outboxKinds(g gitRepository, revision string) ([]string, error) {
	files, err := goFiles(g, revision, recordDir)
	if err != nil {
		return nil, err
	}
	kinds := map[string]bool{}
	for _, file := range files {
		for _, spec := range constSpecs(file) {
			for i, name := range spec.Names {
				value, typed := kindExpr(spec, i)
				if !typed && !strings.HasPrefix(name.Name, "OutboxKind") {
					continue
				}
				if value == nil {
					return nil, fmt.Errorf("the constant %s of %s at %s is no OutboxKind whose value the builder can read", name.Name, recordDir, revision)
				}
				kind, err := kindValue(g, revision, file, value)
				if err != nil {
					return nil, fmt.Errorf("the constant %s: %w", name.Name, err)
				}
				kinds[kind] = true
			}
		}
	}
	present, err := isFile(g, revision, stateEventFile)
	if err != nil {
		return nil, err
	}
	if present {
		file, err := goFile(g, revision, stateEventFile)
		if err != nil {
			return nil, err
		}
		for _, spec := range constSpecs(file) {
			for i, name := range spec.Names {
				if !strings.HasPrefix(name.Name, "Kind") {
					continue
				}
				kind, ok := "", false
				if i < len(spec.Values) {
					kind, ok = stringLiteral(spec.Values[i])
				}
				if !ok {
					return nil, fmt.Errorf("the constant %s of %s at %s has a value the builder cannot read", name.Name, stateEventFile, revision)
				}
				kinds[kind] = true
			}
		}
	}
	if len(kinds) == 0 {
		return nil, fmt.Errorf("%s holds no outbox kind in %s or %s", revision, recordDir, stateEventFile)
	}
	return slices.Sorted(maps.Keys(kinds)), nil
}

// kindExpr returns the expression of the value of the i-th name of spec where it is an outbox kind:
// typed says whether its type is OutboxKind or its value converts to OutboxKind. value is nil where
// the spec gives the name no value of its own.
func kindExpr(spec *ast.ValueSpec, i int) (value ast.Expr, typed bool) {
	if i < len(spec.Values) {
		value = spec.Values[i]
	}
	if isOutboxKind(spec.Type) {
		return value, true
	}
	if call, ok := value.(*ast.CallExpr); ok && spec.Type == nil && isOutboxKind(call.Fun) && len(call.Args) == 1 {
		return call.Args[0], true
	}
	return nil, false
}

// isFile says whether revision holds path as a file: an absent path is false, and a path that is
// some other entry, such as a submodule, is an error.
func isFile(g gitRepository, revision, path string) (bool, error) {
	listed, err := g.run("ls-tree", "-z", revision, "--", path)
	if err != nil {
		return false, err
	}
	entry := strings.TrimSuffix(listed, "\x00")
	if entry == "" {
		return false, nil
	}
	if fields := strings.Fields(entry); len(fields) < 2 || fields[1] != "blob" {
		return false, fmt.Errorf("%s at %s is no file git can show (%q)", path, revision, entry)
	}
	return true, nil
}

func constSpecs(file *ast.File) []*ast.ValueSpec {
	var specs []*ast.ValueSpec
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			if value, ok := spec.(*ast.ValueSpec); ok {
				specs = append(specs, value)
			}
		}
	}
	return specs
}

func isOutboxKind(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && ident.Name == "OutboxKind"
}

func stringLiteral(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	return value, err == nil
}

// kindValue reads the value of an OutboxKind constant: a string, or a string constant of another
// package of the daemon, such as stateevent.KindChange.
func kindValue(g gitRepository, revision string, file *ast.File, value ast.Expr) (string, error) {
	if kind, ok := stringLiteral(value); ok {
		return kind, nil
	}
	selector, ok := value.(*ast.SelectorExpr)
	if !ok {
		return "", fmt.Errorf("an OutboxKind constant of %s at %s has a value the runner cannot read", recordDir, revision)
	}
	pkg, ok := selector.X.(*ast.Ident)
	if !ok {
		return "", fmt.Errorf("an OutboxKind constant of %s at %s has a value the runner cannot read", recordDir, revision)
	}
	for _, imported := range file.Imports {
		importPath, err := strconv.Unquote(imported.Path.Value)
		if err != nil || !strings.HasPrefix(importPath, daemonModule) {
			continue
		}
		name := path.Base(importPath)
		if imported.Name != nil {
			name = imported.Name.Name
		}
		if name != pkg.Name {
			continue
		}
		files, err := goFiles(g, revision, daemonDir+strings.TrimPrefix(importPath, daemonModule)+"/")
		if err != nil {
			return "", err
		}
		for _, other := range files {
			for _, spec := range constSpecs(other) {
				for i, constant := range spec.Names {
					if constant.Name != selector.Sel.Name || i >= len(spec.Values) {
						continue
					}
					if kind, ok := stringLiteral(spec.Values[i]); ok {
						return kind, nil
					}
				}
			}
		}
	}
	return "", fmt.Errorf("%s.%s, the value of an OutboxKind constant of %s at %s, is no string constant the runner can find", pkg.Name, selector.Sel.Name, recordDir, revision)
}
