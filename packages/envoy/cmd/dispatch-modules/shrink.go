package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const movesRegistry = "tools/moves/registry"

var crossingBasePaths = []string{tables.EnvoyTree + "/" + crossingListFile, tables.EnvoyTree + "/" + kitsFile}

type crossingBase struct {
	name        string
	crossing    []byte
	kits        []byte
	hasCrossing bool
	hasKits     bool
	manifests   map[string]bool
}

func (c *checker) loadCrossingBase(options checkOptions) (*crossingBase, error) {
	if options.baseState != "" {
		return readCrossingBase(options.baseState)
	}
	if options.base == "" {
		return nil, nil
	}
	base := options.base
	if _, err := c.git("rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}"); err != nil {
		return nil, fmt.Errorf("--base %s names no commit of the checkout: %w", base, err)
	}
	b := &crossingBase{name: base, manifests: map[string]bool{}}
	for i, file := range crossingBasePaths {
		listed, err := c.git("ls-tree", "--name-only", "--end-of-options", base, "--", file)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(listed)) != file {
			continue
		}
		data, err := c.git("show", "--end-of-options", base+":"+file)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			b.crossing, b.hasCrossing = data, true
		} else {
			b.kits, b.hasKits = data, true
		}
	}
	listed, err := c.git("ls-tree", "-rz", "--name-only", "--end-of-options", base, "--", movesRegistry)
	if err != nil {
		return nil, err
	}
	for _, file := range strings.Split(strings.TrimSuffix(string(listed), "\x00"), "\x00") {
		if path.Base(file) == "manifest.json" {
			b.manifests[file] = true
		}
	}
	return b, nil
}

func readCrossingBase(stateFile string) (*crossingBase, error) {
	data, err := os.ReadFile(stateFile)
	if err != nil {
		return nil, fmt.Errorf("read crossing change_base state: %w", err)
	}
	if string(data) != "base\n" {
		return nil, fmt.Errorf("crossing change_base state is %q, not base: supply LEGION_BASE_SHA and its staged dispatch_crossing_base snapshot; no shrink comparison was made", strings.TrimSpace(string(data)))
	}
	dir := filepath.Dir(stateFile)
	for _, input := range []struct{ name, want string }{
		{"paths", strings.Join(crossingBasePaths, "\n") + "\n"},
		{"names", "manifest.json\n"},
	} {
		data, err := os.ReadFile(filepath.Join(dir, input.name))
		if err != nil {
			return nil, fmt.Errorf("read crossing change_base %s: %w", input.name, err)
		}
		if string(data) != input.want {
			return nil, fmt.Errorf("crossing change_base %s mismatch: got %q, want %q from MODULE.bazel's dispatch_crossing_base", input.name, data, input.want)
		}
	}
	b := &crossingBase{name: "staged dispatch_crossing_base", manifests: map[string]bool{}}
	for i, file := range crossingBasePaths {
		data, err := os.ReadFile(filepath.Join(dir, "files", filepath.FromSlash(file)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read crossing change_base %s: %w", file, err)
		}
		if i == 0 {
			b.crossing, b.hasCrossing = data, true
		} else {
			b.kits, b.hasKits = data, true
		}
	}
	named, err := os.ReadFile(filepath.Join(dir, "named"))
	if err != nil {
		return nil, fmt.Errorf("read crossing change_base named manifests: %w", err)
	}
	if len(named) > 0 && named[len(named)-1] != 0 {
		return nil, errors.New("crossing change_base named must be NUL-terminated")
	}
	previous := ""
	for _, file := range strings.Split(strings.TrimSuffix(string(named), "\x00"), "\x00") {
		if file == "" && len(named) == 0 {
			break
		}
		if !fs.ValidPath(file) || path.Base(file) != "manifest.json" || file <= previous {
			return nil, fmt.Errorf("crossing change_base named holds invalid, duplicate or unsorted manifest path %q", file)
		}
		previous = file
		b.manifests[file] = true
	}
	return b, nil
}

func (c *checker) shrinkOnly(lines []baselineLine, kits []string, base *crossingBase) {
	maps, err := c.addedMaps(base)
	if err != nil {
		c.fail("read the move maps that the head adds to the base %s: %v", base.name, err)
		return
	}
	carried := func(list string) []moveMap {
		return slices.DeleteFunc(slices.Clone(maps), func(mm moveMap) bool {
			return !slices.Contains(mm.NonGoTargets, tables.EnvoyTree+"/"+list)
		})
	}
	kitMaps, crossingMaps := carried(kitsFile), carried(crossingListFile)
	if base.hasKits {
		before, err := parseKits(kitsFile+" at "+base.name, base.kits)
		if err != nil {
			c.fail("%v", err)
			return
		}
		for _, kit := range kits {
			if slices.Contains(before, kit) || slices.ContainsFunc(before, func(from string) bool {
				return slices.ContainsFunc(kitMaps, func(mm moveMap) bool {
					return mm.Kind == "file_rename" && mm.renames(tables.EnvoyTree+"/"+from, tables.EnvoyTree+"/"+kit)
				})
			}) {
				continue
			}
			c.fail("%s: the base %s does not name the kit %s, and the list only shrinks: %s allows Dispatch no kit that the base does not name", kitsFile, base.name, kit, reachesRule)
		}
	}
	if base.hasCrossing {
		before, err := parseCrossing(crossingListFile+" at "+base.name, base.crossing)
		if err != nil {
			c.fail("%v", err)
			return
		}
		held := make(map[refusedPair]bool, len(before))
		for _, line := range before {
			held[refusedPair{line.Importer, line.Imported, line.Rule}] = true
		}
		for _, line := range lines {
			if held[refusedPair{line.Importer, line.Imported, line.Rule}] || slices.ContainsFunc(before, func(from baselineLine) bool {
				return rewrites(crossingMaps, from, line)
			}) {
				continue
			}
			c.fail("%s: the base %s holds no line %s, and the list only shrinks: %s may let no import stand that the base's list does not", crossingListFile, base.name, line, line.Rule)
		}
	}
}

func rewrites(maps []moveMap, from, to baselineLine) bool {
	if from.Rule != to.Rule || from.Key != to.Key || from.Importer == to.Importer && from.Imported == to.Imported {
		return false
	}
	file := func(rel string) string { return tables.EnvoyTree + "/" + rel }
	return (from.Importer == to.Importer || slices.ContainsFunc(maps, func(mm moveMap) bool {
		return mm.movesFile(file(from.Importer), file(to.Importer))
	})) && (from.Imported == to.Imported || slices.ContainsFunc(maps, func(mm moveMap) bool {
		return mm.movesPackage(file(from.Imported), file(to.Imported))
	}))
}

type moveMap struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Sources      []string `json:"sources"`
	Destinations []string `json:"destinations"`
	NonGoTargets []string `json:"non_go_targets"`
}

func (mm moveMap) movesFile(from, to string) bool {
	switch mm.Kind {
	case "file_rename":
		return mm.renames(from, to)
	case "go_decl_extract":
		for i := range mm.Sources {
			if i == 0 && path.Dir(from) == mm.Sources[0] && tables.IsNonTestGo(path.Base(from)) && to == mm.Destinations[0] ||
				i > 0 && from == mm.Sources[i] && to == mm.Destinations[i] {
				return true
			}
		}
	case "file_split":
		return from == mm.Sources[0] && slices.ContainsFunc(mm.Destinations, func(dir string) bool { return strings.HasPrefix(to, dir+"/") })
	}
	return false
}

func (mm moveMap) movesPackage(from, to string) bool {
	switch mm.Kind {
	case "file_rename":
		return mm.renames(from, to)
	case "go_decl_extract":
		return from == mm.Sources[0] && to == path.Dir(mm.Destinations[0])
	}
	return false
}

func (mm moveMap) renames(from, to string) bool {
	for i := range mm.Sources {
		rest, ok := strings.CutPrefix(from, mm.Sources[i])
		if ok && (rest == "" || strings.HasPrefix(rest, "/")) && to == mm.Destinations[i]+rest {
			return true
		}
	}
	return false
}

func (c *checker) addedMaps(base *crossingBase) ([]moveMap, error) {
	manifests, err := fs.Glob(c.fsys, movesRegistry+"/*/manifest.json")
	if err != nil {
		return nil, err
	}
	var maps []moveMap
	for _, manifest := range manifests {
		if base.manifests[manifest] {
			continue
		}
		data, err := fs.ReadFile(c.fsys, manifest)
		if err != nil {
			return nil, err
		}
		var mm moveMap
		if err := json.Unmarshal(data, &mm); err != nil {
			return nil, fmt.Errorf("%s: %w", manifest, err)
		}
		if mm.ID != path.Base(path.Dir(manifest)) || len(mm.Sources) == 0 || (mm.Kind != "module_merge" && len(mm.Destinations) == 0) {
			return nil, fmt.Errorf("%s: mismatched map id or empty source/destination list", manifest)
		}
		switch mm.Kind {
		case "file_rename", "go_decl_extract":
			if len(mm.Sources) != len(mm.Destinations) {
				return nil, fmt.Errorf("%s: unequal source/destination counts", manifest)
			}
		case "file_split":
			if len(mm.Sources) != 1 {
				return nil, fmt.Errorf("%s: file_split requires one source", manifest)
			}
		case "module_merge":
			if len(mm.Destinations) != 0 {
				return nil, fmt.Errorf("%s: module_merge keeps source paths and has no destinations", manifest)
			}
		default:
			return nil, fmt.Errorf("%s: unsupported carried map kind %q", manifest, mm.Kind)
		}
		for _, name := range slices.Concat(mm.Sources, mm.Destinations, mm.NonGoTargets) {
			if !fs.ValidPath(name) || strings.ContainsAny(name, "\\\n\r") {
				return nil, fmt.Errorf("%s: invalid repository path %q", manifest, name)
			}
		}
		maps = append(maps, mm)
	}
	return maps, nil
}

func (c *checker) git(args ...string) ([]byte, error) {
	stdout, stderr, exit, err := command(c.repo.root, nil, "git", args...)
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, fmt.Errorf("git %s exited %d: %s", strings.Join(args, " "), exit, strings.TrimSpace(string(stderr)))
	}
	return stdout, nil
}
