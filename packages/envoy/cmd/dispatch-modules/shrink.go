package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/crossingscan"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const (
	movesRegistry    = "tools/moves/registry"
	crossingListPath = tables.EnvoyTree + "/" + crossingListFile
	kitsListPath     = tables.EnvoyTree + "/" + kitsFile
)

var crossingBasePaths = []string{crossingListPath, kitsListPath}

type crossingBase struct {
	name      string
	crossing  []byte
	kits      []byte
	present   bool
	manifests map[string]bool
	mode      string
	origins   []byte
}

func (c *checker) loadCrossingBase(options checkOptions) (*crossingBase, error) {
	if options.baseObj != nil {
		return options.baseObj, options.baseObj.validateLists()
	}
	if options.base == "" {
		return nil, nil
	}
	mode, err := registryMode()
	if err != nil {
		return nil, err
	}
	base, err := c.comparisonBase(options.base, mode)
	if err != nil {
		return nil, err
	}
	b := &crossingBase{name: base, manifests: map[string]bool{}, mode: mode}
	for _, file := range crossingBasePaths {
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
		if data == nil {
			data = []byte{}
		}
		if file == crossingListPath {
			b.crossing = data
		} else {
			b.kits = data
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
	if err := c.refuseHeadTree(b); err != nil {
		return nil, err
	}
	return b, b.validateLists()
}

func (c *checker) comparisonBase(base, mode string) (string, error) {
	resolved, err := c.git("rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("--base %s names no commit of the checkout: %w", base, err)
	}
	commit := strings.TrimSpace(string(resolved))
	if mode == "merged-range" {
		head, err := c.git("rev-parse", "--verify", "HEAD^{commit}")
		if err != nil {
			return "", err
		}
		if commit == strings.TrimSpace(string(head)) {
			return commit, nil
		}
		history, err := c.git("rev-list", "--first-parent", "--parents", "--reverse", commit+"..HEAD")
		if err != nil {
			return "", err
		}
		first, _, _ := strings.Cut(string(history), "\n")
		if words := strings.Fields(first); len(words) < 2 || words[1] != commit {
			return "", fmt.Errorf("--base %s is not on the first-parent history of HEAD, where a merged-range comparison starts", base)
		}
		return commit, nil
	}
	merged, err := c.git("merge-base", "--all", "HEAD", commit)
	if err != nil {
		return "", err
	}
	bases := strings.Fields(string(merged))
	if len(bases) != 1 {
		return "", fmt.Errorf("--base %s requires exactly one merge base with HEAD; found %d", base, len(bases))
	}
	return bases[0], nil
}

func (c *checker) refuseHeadTree(base *crossingBase) error {
	listed, err := c.git("ls-tree", "-r", "-z", "--full-tree", "HEAD")
	if err != nil {
		return err
	}
	type entry struct{ mode, kind, file string }
	var entries []entry
	added := map[string]bool{}
	for record := range strings.SplitSeq(strings.TrimSuffix(string(listed), "\x00"), "\x00") {
		if record == "" {
			continue
		}
		metadata, file, _ := strings.Cut(record, "\t")
		fields := strings.Fields(metadata)
		if len(fields) != 3 {
			return fmt.Errorf("HEAD's tree lists %q, which is no <mode> <type> <object> <path> entry", record)
		}
		entries = append(entries, entry{fields[0], fields[1], file})
		if path.Base(file) == "manifest.json" && path.Dir(path.Dir(file)) == movesRegistry && !base.manifests[file] {
			added[path.Base(path.Dir(file))] = true
		}
	}
	var links, nonRegular []string
	for _, e := range entries {
		if e.mode == "120000" && strings.HasSuffix(e.file, ".go") {
			links = append(links, e.file)
		}
		rest, registry := strings.CutPrefix(e.file, movesRegistry+"/")
		id, _, inMap := strings.Cut(rest, "/")
		if registry && inMap && added[id] && (e.kind != "blob" || e.mode == "120000") {
			nonRegular = append(nonRegular, e.file)
		}
	}
	return refuseHeadEntries(links, nonRegular)
}

func refuseHeadEntries(goSymlinks, addedNonRegular []string) error {
	eligible := crossingscan.ImporterEligibility(tables.EnvoyTree)
	var problems []error
	for _, link := range goSymlinks {
		if eligible(link) {
			problems = append(problems, fmt.Errorf("HEAD tracks %q as a Go symbolic link, which the crossing scan reads as an importer: replace it with the file it names or delete it", link))
		}
	}
	for _, file := range addedNonRegular {
		problems = append(problems, fmt.Errorf("HEAD tracks %q in a newly added move map as no regular file: commit each map input as a regular file", file))
	}
	return errors.Join(problems...)
}

func (b *crossingBase) validateLists() error {
	if (b.crossing == nil) != (b.kits == nil) {
		return fmt.Errorf("crossing base %s is partial: supply both %s and %s, or neither list", b.name, crossingListFile, kitsFile)
	}
	b.present = b.crossing != nil
	return nil
}

func (c *checker) shrinkOnly(lines []baselineLine, kits []string, base *crossingBase) {
	if !base.present {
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
		held[identityOf(line)] = true
	}
	for _, origin := range origins.Maps {
		if err := applyContinuity(held, heldKits, origin.Gap); err != nil {
			c.fail("read ordinary-commit continuity at %s: %v", base.name, err)
			return
		}
		heldKits = carryKits(heldKits, origin, slices.Contains(origin.NonGoTargets, kitsListPath))
		held = carryCrossings(held, origin, slices.Contains(origin.NonGoTargets, crossingListPath))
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
		if !held[identityOf(line)] {
			c.fail("%s: the base %s holds no line %s, and the list only shrinks: %s may let no import stand that the base's list does not", crossingListFile, base.name, line, line.Rule)
		}
	}
}

type moveMap struct {
	ID           string   `json:"id"`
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
			return nil, fmt.Errorf("%q: %w", manifest, err)
		}
		if mm.ID != path.Base(path.Dir(manifest)) {
			return nil, fmt.Errorf("%q: mismatched map id", manifest)
		}
		for _, name := range mm.NonGoTargets {
			if !fs.ValidPath(name) || strings.ContainsAny(name, "\\\n\r") {
				return nil, fmt.Errorf("%q: invalid repository path %q", manifest, name)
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
