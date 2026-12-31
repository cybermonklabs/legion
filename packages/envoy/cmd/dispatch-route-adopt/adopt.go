package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const routesFixture = "testdata/routes.txt"

var oldNames = regexp.MustCompile(`\b(writeClasses|idRoutes|routeScopes|readScopeRoutes|approveScopeRoutes|readClasses|routeShapes|withIDRoute|scopedRoutesNotMounted|shapedRoutesNotMounted|readRoutesNotMountedAsGET|routesNotMounted|routeIndexGolden|routeAuth|authPublic|authAny|authBearer|gateRouteScopes|OAuthScopes|OAuthAlternative)\b`)

type adoptReport struct {
	newSide, oldSide, base string
	oldName, newName       string

	written, updated, merged, removed []string
	fixtureRemoved                    bool
	taken                             []string
	removedShared                     []string

	conflicted []string
	decide     []string
	carry      []string
	unmerged   []string
	stale      []string
}

func (r *adoptReport) left() bool {
	return len(r.conflicted)+len(r.decide)+len(r.carry)+len(r.unmerged)+len(r.stale) > 0
}

func (r *adoptReport) print(w io.Writer) {
	fmt.Fprintf(w, "dispatch-route-adopt: the old layout is %s's, the new one %s's, the merge base %s\n", r.oldSide, r.newSide, r.base)
	for _, list := range []struct {
		what  string
		names []string
	}{
		{"wrote the route " + r.oldName + " added", r.written},
		{"wrote " + r.oldName + "'s change to a route " + r.newName + " left as the merge base had it", r.updated},
		{"merged " + r.oldName + "'s change into " + r.newName + "'s changed route", r.merged},
		{"removed the route " + r.oldName + " removed", r.removed},
	} {
		for _, name := range list.names {
			fmt.Fprintf(w, "  %s: %s\n", list.what, path.Join(apiDir, name))
		}
	}
	fmt.Fprintf(w, "  took %s from %s\n", spokenList(prefixed(r.taken)), r.newSide)
	for _, name := range prefixed(r.removedShared) {
		fmt.Fprintf(w, "  removed %s, which %s does not hold\n", name, r.newSide)
	}
	if r.fixtureRemoved {
		fmt.Fprintf(w, "  removed %s, which the new layout does not commit\n", path.Join(apiDir, routesFixture))
	}
	if !r.left() {
		fmt.Fprintln(w, "dispatch-route-adopt: nothing is left")
		return
	}
	fmt.Fprintln(w, "dispatch-route-adopt: left for you:")
	for _, name := range r.conflicted {
		fmt.Fprintf(w, "  resolve the conflict markers in %s\n", path.Join(apiDir, name))
	}
	for _, line := range r.decide {
		fmt.Fprintf(w, "  %s\n", line)
	}
	for _, diff := range r.carry {
		fmt.Fprintf(w, "  %s\n", strings.ReplaceAll(strings.TrimRight(diff, "\n"), "\n", "\n    "))
	}
	for _, name := range r.unmerged {
		fmt.Fprintf(w, "  still in conflict: %s\n", name)
	}
	for _, line := range r.stale {
		fmt.Fprintf(w, "  names a declaration the old layout had: %s\n", line)
	}
}

func spokenList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

type routeWrite struct {
	name    string
	content []byte
	sides   *conflictSides
}

type mergeSide struct{ name, rev string }

func (s mergeSide) described() string { return s.name + " " + s.rev[:12] }

func adopt(repo gitRepo, into string) (*adoptReport, error) {
	if err := repo.refuseATreeThisDidNotStart(); err != nil {
		return nil, err
	}
	here, there, err := repo.sidesOf(into)
	if err != nil {
		return nil, err
	}
	hereOld, err := hasOldLayout(gitTree{repo, here})
	if err != nil {
		return nil, fmt.Errorf("read the branch's %s: %w", tableFile, err)
	}
	thereOld, err := hasOldLayout(gitTree{repo, there})
	if err != nil {
		return nil, fmt.Errorf("read %s's %s: %w", into, tableFile, err)
	}
	sides := [2]mergeSide{{"the branch", here}, {into, there}}
	var oldAt int
	switch {
	case hereOld && thereOld:
		return nil, fmt.Errorf("the branch and %s both hold the old route table: neither side has the layout to adopt, and nothing is merged", into)
	case !hereOld && !thereOld:
		return nil, fmt.Errorf("the branch and %s both hold the route files already: there is nothing to adopt, and nothing is merged", into)
	case hereOld:
		oldAt = 0
	default:
		oldAt = 1
	}
	report := &adoptReport{
		oldName: sides[oldAt].name, newName: sides[1-oldAt].name,
		oldSide: sides[oldAt].described(), newSide: sides[1-oldAt].described(),
	}
	oldRev, newRev := sides[oldAt].rev, sides[1-oldAt].rev
	base, err := repo.line("merge-base", here, there)
	if err != nil {
		return nil, fmt.Errorf("the branch and %s share no merge base, so there is no old layout to split their routes from, and nothing is merged (%w)", into, err)
	}
	report.base = base
	if baseOld, err := hasOldLayout(gitTree{repo, base}); err != nil {
		return nil, fmt.Errorf("read the merge base's %s: %w", tableFile, err)
	} else if !baseOld {
		return nil, fmt.Errorf("the merge base %s holds the route files already, so %s's table is no old layout this can split, and nothing is merged", base, report.oldName)
	}
	baseFiles, err := splitOldLayout(gitTree{repo, base})
	if err != nil {
		return nil, fmt.Errorf("split the merge base's routes: %w", err)
	}
	oldFiles, err := splitOldLayout(gitTree{repo, oldRev})
	if err != nil {
		return nil, fmt.Errorf("split %s's routes: %w", report.oldSide, err)
	}

	newSide := gitTree{repo, newRev}
	var writes []routeWrite
	var remove []string
	labels := [3]string{"HEAD (" + sides[0].described() + ")", "merge base", into + " (" + sides[1].described() + ")"}
	merge := func(name string, newContent, baseContent, oldContent []byte) (routeWrite, error) {
		var contents [2][]byte
		contents[oldAt], contents[1-oldAt] = oldContent, newContent
		ours, theirs := contents[0], contents[1]
		merged, conflict, err := repo.mergeFile(ours, baseContent, theirs, labels)
		if err != nil {
			return routeWrite{}, err
		}
		write := routeWrite{name: name, content: merged}
		if conflict {
			report.conflicted = append(report.conflicted, name)
			write.sides = &conflictSides{base: baseContent, ours: ours, theirs: theirs}
		} else {
			report.merged = append(report.merged, name)
		}
		return write, nil
	}
	names := slices.Sorted(maps.Keys(baseFiles))
	for name := range oldFiles {
		if _, inBase := baseFiles[name]; !inBase {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		baseContent, inBase := baseFiles[name]
		oldContent, inOld := oldFiles[name]
		if inBase && inOld && bytes.Equal(baseContent, oldContent) {
			continue
		}
		current, inTree, err := readIfPresent(newSide, name)
		if err != nil {
			return nil, err
		}
		write := routeWrite{name: name, content: oldContent}
		switch {
		case !inBase:
			switch {
			case !inTree:
				report.written = append(report.written, name)
			case bytes.Equal(current, oldContent):
				continue
			default:
				if write, err = merge(name, current, nil, oldContent); err != nil {
					return nil, err
				}
			}
		case !inOld:
			switch {
			case !inTree:
			case bytes.Equal(current, baseContent):
				report.removed = append(report.removed, name)
				remove = append(remove, name)
			default:
				report.decide = append(report.decide, fmt.Sprintf("%s removes the route of %s, which %s has changed since the merge base: delete it or keep %s's", report.oldName, path.Join(apiDir, name), report.newName, report.newName))
			}
			continue
		default:
			switch {
			case !inTree:
				report.decide = append(report.decide, fmt.Sprintf("%s removed the route of %s, which %s changes: %s's version is not written", report.newName, path.Join(apiDir, name), report.oldName, report.oldName))
				continue
			case bytes.Equal(current, baseContent):
				report.updated = append(report.updated, name)
			default:
				if write, err = merge(name, current, baseContent, oldContent); err != nil {
					return nil, err
				}
			}
		}
		writes = append(writes, write)
	}
	baseTree, oldTree := gitTree{repo, base}, gitTree{repo, oldRev}
	for _, name := range oldLayoutFiles {
		baseContent, inBase, err := readIfPresent(baseTree, name)
		if err != nil {
			return nil, err
		}
		content, err := newSide.read(name)
		switch {
		case err == nil:
			writes = append(writes, routeWrite{name: name, content: content})
			report.taken = append(report.taken, name)
		case mayBeMissing(name) && errors.Is(err, os.ErrNotExist):
			if !inBase {
				continue
			}
			remove = append(remove, name)
			report.removedShared = append(report.removedShared, name)
		default:
			return nil, err
		}
		carried, err := sharedCodeChange(repo, name, baseContent, inBase, oldTree, report.oldName)
		if err != nil {
			return nil, err
		}
		if carried != "" {
			report.carry = append(report.carry, carried)
		}
	}
	if _, err := oldTree.read(routesFixture); err == nil {
		if _, err := newSide.read(routesFixture); err != nil {
			remove = append(remove, routesFixture)
			report.fixtureRemoved = true
		}
	}
	var newToHere []string
	for _, write := range writes {
		if _, held, err := readIfPresent(gitTree{repo, here}, write.name); err != nil {
			return nil, err
		} else if !held {
			newToHere = append(newToHere, write.name)
		}
	}

	if err := repo.startMerge(into, here, there); err != nil {
		return nil, err
	}
	if err := writeTheMerge(repo, writes, remove); err != nil {
		return nil, fmt.Errorf("%w\nthe merge is made and its route layer only partly written: return the tree to the branch with %s, and run this again", err, repo.leaveTheMerge(here, newToHere))
	}
	if report.unmerged, err = repo.unmerged(); err != nil {
		return nil, err
	}
	if report.stale, err = staleLines(filepath.Join(repo.root, apiDir), report.taken); err != nil {
		return nil, err
	}
	return report, nil
}

func writeTheMerge(repo gitRepo, writes []routeWrite, remove []string) error {
	dir := filepath.Join(repo.root, apiDir)
	var stage []string
	for _, write := range writes {
		if err := os.WriteFile(filepath.Join(dir, write.name), write.content, 0o644); err != nil {
			return err
		}
		if write.sides == nil {
			stage = append(stage, write.name)
			continue
		}
		if err := repo.recordConflict(write.name, *write.sides); err != nil {
			return err
		}
	}
	return repo.stage(stage, remove)
}

func sharedCodeChange(repo gitRepo, name string, base []byte, inBase bool, old tree, side string) (string, error) {
	oldContent, inOld, err := readIfPresent(old, name)
	if err != nil {
		return "", err
	}
	if !inOld || inBase && bytes.Equal(base, oldContent) {
		return "", nil
	}
	var baseShared string
	if inBase {
		if baseShared, err = sharedCode(name, base); err != nil {
			return "", fmt.Errorf("read the merge base's %s: %w", name, err)
		}
	}
	oldShared, err := sharedCode(name, oldContent)
	if err != nil {
		return "", fmt.Errorf("read %s's %s: %w", side, name, err)
	}
	if baseShared == oldShared {
		return "", nil
	}
	diff, err := repo.diffText(baseShared, oldShared)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("carry by hand %s's edit to %s outside the moved entries (the moved entries are cut out, as …):\n%s",
		side, path.Join(apiDir, name), diff), nil
}

func sharedCode(name string, content []byte) (string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, content, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	type cut struct{ from, to int }
	var cuts []cut
	offset := func(pos token.Pos) int { return fset.Position(pos).Offset }
	for _, mapName := range []string{writeClassesName, idRoutesName, routeScopesName, readScopeRoutesName, approveRoutesName, routeShapesName, readClassesName} {
		if literal := packageLiteral(file, mapName); literal != nil {
			cuts = append(cuts, cut{offset(literal.Lbrace) + 1, offset(literal.Rbrace)})
		}
	}
	if body := routesBody(file); body != nil {
		ast.Inspect(body, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CompositeLit:
				if isRowSlice(n.Type) {
					cuts = append(cuts, cut{offset(n.Lbrace) + 1, offset(n.Rbrace)})
					return false
				}
			case *ast.IfStmt:
				if string(content[offset(n.Cond.Pos()):offset(n.Cond.End())]) != hooksCondition {
					return true
				}
				ast.Inspect(n.Body, func(inner ast.Node) bool {
					call, ok := inner.(*ast.CallExpr)
					if !ok {
						return true
					}
					first := -1
					for index, arg := range call.Args {
						if literal, isLiteral := arg.(*ast.CompositeLit); isLiteral {
							if ident, isIdent := literal.Type.(*ast.Ident); isIdent && ident.Name == "routeRow" {
								if first < 0 {
									first = index
								}
								if index == len(call.Args)-1 {
									cuts = append(cuts, cut{offset(call.Args[first].Pos()), offset(arg.End())})
								}
								continue
							}
						}
						if first >= 0 {
							cuts = append(cuts, cut{offset(call.Args[first].Pos()), offset(call.Args[index-1].End())})
							first = -1
						}
					}
					return true
				})
				return false
			}
			return true
		})
	}
	slices.SortFunc(cuts, func(a, b cut) int { return a.from - b.from })
	var out strings.Builder
	at := 0
	for _, c := range cuts {
		if c.from < at {
			continue
		}
		out.Write(content[at:c.from])
		out.WriteString("…")
		at = c.to
	}
	out.Write(content[at:])
	return out.String(), nil
}

func (g gitRepo) diffText(from, to string) (string, error) {
	dir, err := os.MkdirTemp("", "dispatch-route-adopt-diff-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	fromPath, toPath := filepath.Join(dir, "merge-base"), filepath.Join(dir, "branch")
	if err := os.WriteFile(fromPath, []byte(from), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(toPath, []byte(to), 0o644); err != nil {
		return "", err
	}
	command := g.command("diff", "--no-index", "--no-color", "--exit-code", "-U3", fromPath, toPath)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return "", nil
	case !errors.As(err, &exit) || exit.ExitCode() != 1:
		return "", fmt.Errorf("git diff --no-index: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	text := stdout.String()
	if at := strings.Index(text, "\n@@"); at >= 0 {
		text = text[at+1:]
	}
	return text, nil
}

func staleLines(dir string, taken []string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || isRouteFile(name) || slices.Contains(taken, name) {
			continue
		}
		content, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		number := 0
		for line := range strings.Lines(string(content)) {
			number++
			if oldNames.MatchString(line) {
				lines = append(lines, fmt.Sprintf("%s:%d: %s", path.Join(apiDir, name), number, strings.TrimSpace(line)))
			}
		}
	}
	return lines, nil
}
