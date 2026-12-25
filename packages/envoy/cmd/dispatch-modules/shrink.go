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
	stateFile   string
	mode        string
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
	mode, err := registryMode()
	if err != nil {
		return nil, err
	}
	b := &crossingBase{name: base, manifests: map[string]bool{}, mode: mode}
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
	return b, b.validateLists()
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
		{"selection-validated", "validated\n"},
	} {
		data, err := os.ReadFile(filepath.Join(dir, input.name))
		if err != nil {
			return nil, fmt.Errorf("read crossing change_base %s: %w", input.name, err)
		}
		if string(data) != input.want {
			return nil, fmt.Errorf("crossing change_base %s mismatch: got %q, want %q from MODULE.bazel's dispatch_crossing_base", input.name, data, input.want)
		}
	}
	b := &crossingBase{name: "staged dispatch_crossing_base", manifests: map[string]bool{}, stateFile: stateFile}
	mode, err := os.ReadFile(filepath.Join(dir, "registry-mode"))
	if err != nil {
		return nil, fmt.Errorf("read crossing change_base registry mode: %w", err)
	}
	b.mode = strings.TrimSuffix(string(mode), "\n")
	if b.mode != "head" && b.mode != "merged-range" {
		return nil, fmt.Errorf("invalid crossing change_base registry mode %q", b.mode)
	}
	if _, exists := os.LookupEnv("REGISTRY_MODE"); exists {
		selected, err := registryMode()
		if err != nil {
			return nil, err
		}
		if selected != b.mode {
			return nil, fmt.Errorf("crossing change_base registry mode %q does not match selected mode %q", b.mode, selected)
		}
	}
	present, err := os.ReadFile(filepath.Join(dir, "lists-present"))
	if err != nil {
		return nil, fmt.Errorf("read crossing change_base list presence: %w", err)
	}
	var actual []byte
	for i, file := range crossingBasePaths {
		data, err := os.ReadFile(filepath.Join(dir, "files", filepath.FromSlash(file)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read crossing change_base %s: %w", file, err)
		}
		actual = append(actual, file...)
		actual = append(actual, '\n')
		if i == 0 {
			b.crossing, b.hasCrossing = data, true
		} else {
			b.kits, b.hasKits = data, true
		}
	}
	if string(actual) != string(present) {
		return nil, errors.New("crossing change_base base list presence differs from the validated snapshot")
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
	return b, b.validateLists()
}

func (b *crossingBase) validateLists() error {
	if b.hasCrossing != b.hasKits {
		return fmt.Errorf("crossing base %s is partial: supply both %s and %s, or neither list", b.name, crossingListFile, kitsFile)
	}
	return nil
}

func (c *checker) shrinkOnly(lines []baselineLine, kits []string, base *crossingBase) {
	if !base.hasCrossing && !base.hasKits {
		return
	}
	maps, err := c.addedMaps(base)
	if err != nil {
		c.fail("read the move maps that the head adds to the base %s: %v", base.name, err)
		return
	}
	origins, err := c.crossingOrigins(base, maps)
	if err != nil {
		c.fail("read carried-map provenance at %s: %v", base.name, err)
		return
	}
	beforeKits, err := parseKits(kitsFile+" at "+base.name, base.kits)
	if err != nil {
		c.fail("%v", err)
		return
	}
	before, err := parseCrossing(crossingListFile+" at "+base.name, base.crossing)
	if err != nil {
		c.fail("%v", err)
		return
	}
	heldKits := map[string]bool{}
	for _, kit := range beforeKits {
		heldKits[tables.EnvoyTree+"/"+kit] = true
	}
	held := map[crossingIdentity]bool{}
	for _, line := range before {
		key := crossingIdentity{originImport{tables.EnvoyTree + "/" + line.Importer, tables.EnvoyTree + "/" + line.Imported}, line.Rule}
		held[key] = true
	}
	for _, origin := range origins.Maps {
		if err := applyContinuity(held, heldKits, origin.Gap); err != nil {
			c.fail("read ordinary-commit continuity at %s: %v", base.name, err)
			return
		}
		heldKits = carryKits(heldKits, origin, slices.Contains(origin.NonGoTargets, tables.EnvoyTree+"/"+kitsFile))
		held = carryCrossings(held, origin, slices.Contains(origin.NonGoTargets, tables.EnvoyTree+"/"+crossingListFile))
		if origin.LayerEnd != nil && *origin.LayerEnd {
			if err := intersectCompletedLists(held, heldKits, origin.CompletedLists); err != nil {
				c.fail("read completed map lists at %s: %v", base.name, err)
				return
			}
		}
	}
	if err := applyContinuity(held, heldKits, origins.Tail); err != nil {
		c.fail("read ordinary-commit continuity at %s: %v", base.name, err)
		return
	}
	for _, kit := range kits {
		if !heldKits[tables.EnvoyTree+"/"+kit] {
			c.fail("%s: the base %s does not name the kit %s, and the list only shrinks: %s allows Dispatch no kit that the base does not name", kitsFile, base.name, kit, reachesRule)
		}
	}
	for _, line := range lines {
		key := crossingIdentity{originImport{tables.EnvoyTree + "/" + line.Importer, tables.EnvoyTree + "/" + line.Imported}, line.Rule}
		if !held[key] {
			c.fail("%s: the base %s holds no line %s, and the list only shrinks: %s may let no import stand that the base's list does not", crossingListFile, base.name, line, line.Rule)
		}
	}
}

type moveMap struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Sources      []string `json:"sources"`
	Destinations []string `json:"destinations"`
	NonGoTargets []string `json:"non_go_targets"`
}

func (c *checker) addedMaps(base *crossingBase) (map[string]moveMap, error) {
	manifests, err := fs.Glob(c.fsys, movesRegistry+"/*/manifest.json")
	if err != nil {
		return nil, err
	}
	maps := map[string]moveMap{}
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
		maps[mm.ID] = mm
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
