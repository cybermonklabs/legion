package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const provenanceProgramEnv = "DISPATCH_CROSSING_PROVENANCE"

type originImport struct {
	File    string `json:"file"`
	Package string `json:"package"`
}

type originChange struct {
	From originImport   `json:"from"`
	To   []originImport `json:"to"`
}

type packageOrigin struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type mapOrigins struct {
	ID              string            `json:"id"`
	Inputs          map[string]string `json:"inputs"`
	Imports         []originChange    `json:"imports"`
	Packages        []packageOrigin   `json:"packages"`
	Dropped         []originImport    `json:"dropped"`
	DroppedPackages []string          `json:"dropped_packages,omitempty"`
	NonGoTargets    []string          `json:"non_go_targets"`
	Retired         bool              `json:"retired,omitempty"`
	LayerEnd        *bool             `json:"layer_end,omitempty"`
	CompletedLists  map[string][]byte `json:"completed_lists,omitempty"`
	Gap             *originContinuity `json:"gap,omitempty"`
}

type originContinuity struct {
	Imports  []originImport   `json:"imports"`
	Packages []string         `json:"packages"`
	Lists    []originListEdit `json:"lists"`
}

type originListEdit struct {
	Path    string   `json:"path"`
	Removed []string `json:"removed"`
	Added   []string `json:"added"`
}

type originDocument struct {
	Version int               `json:"version"`
	Lists   map[string][]byte `json:"lists"`
	Maps    []mapOrigins      `json:"maps"`
	Mode    string            `json:"mode"`
	Tail    *originContinuity `json:"tail,omitempty"`
}

type crossingIdentity struct {
	originImport
	rule string
}

func registryMode() (string, error) {
	mode, exists := os.LookupEnv("REGISTRY_MODE")
	if !exists {
		mode = "head"
	}
	if mode != "head" && mode != "merged-range" {
		return "", fmt.Errorf("REGISTRY_MODE is %q; want head or merged-range", mode)
	}
	return mode, nil
}

func validOriginImport(value originImport) bool {
	return fs.ValidPath(value.File) && strings.HasSuffix(value.File, ".go") && fs.ValidPath(value.Package)
}

func validateContinuity(facts *originContinuity) error {
	if facts == nil || facts.Imports == nil || facts.Packages == nil || facts.Lists == nil {
		return errors.New("missing ordinary-commit continuity evidence")
	}
	if slices.ContainsFunc(facts.Imports, func(value originImport) bool { return !validOriginImport(value) }) ||
		slices.ContainsFunc(facts.Packages, func(value string) bool { return !fs.ValidPath(value) }) {
		return errors.New("invalid ordinary-commit removal identity")
	}
	for _, edit := range facts.Lists {
		if !slices.Contains(crossingBasePaths, edit.Path) || edit.Removed == nil || edit.Added == nil ||
			slices.ContainsFunc(edit.Removed, func(line string) bool { return strings.Contains(line, "\n") }) ||
			slices.ContainsFunc(edit.Added, func(line string) bool { return strings.Contains(line, "\n") }) {
			return errors.New("invalid ordinary-commit list edit")
		}
	}
	return nil
}

func (c *checker) crossingOrigins(base *crossingBase, added map[string]moveMap) (*originDocument, error) {
	if len(added) == 0 && base.mode == "head" && base.stateFile == "" {
		return &originDocument{}, nil
	}
	var data []byte
	var err error
	if base.stateFile != "" {
		data, err = os.ReadFile(filepath.Join(filepath.Dir(base.stateFile), "origins.json"))
		if errors.Is(err, fs.ErrNotExist) && len(added) == 0 && base.mode == "head" {
			return &originDocument{}, nil
		}
	} else {
		data, err = produceCrossingOriginsMode(c.repo.root, base.name, base.mode, os.Getenv("REGISTRY_HEAD_SHA"))
	}
	if err != nil {
		return nil, err
	}
	var document originDocument
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("origin document holds more than one JSON value")
	}
	if document.Version != 2 || document.Maps == nil || len(document.Lists) != len(crossingBasePaths) {
		return nil, errors.New("origin document version, lists or newly added maps do not match the comparison inputs; stage the comparison again")
	}
	if document.Mode != base.mode {
		return nil, fmt.Errorf("origin document mode %q does not match selected registry mode %q", document.Mode, base.mode)
	}
	if base.mode == "merged-range" {
		if err := validateContinuity(document.Tail); err != nil {
			return nil, fmt.Errorf("origin document tail: %w", err)
		}
	} else if document.Tail != nil {
		return nil, errors.New("head-mode origin document holds merged-range tail evidence")
	}
	for i, file := range crossingBasePaths {
		want := base.crossing
		if i == 1 {
			want = base.kits
		}
		got, exists := document.Lists[file]
		if !exists || !bytes.Equal(got, want) {
			return nil, fmt.Errorf("origin document base list %s does not match the comparison input", file)
		}
	}
	seen := map[string]bool{}
	for _, origin := range document.Maps {
		current, exists := added[origin.ID]
		if seen[origin.ID] || (!exists && (base.mode != "merged-range" || !origin.Retired)) || (exists && origin.Retired) {
			return nil, fmt.Errorf("unexpected origin document: unknown, duplicate or inconsistently retired map %q", origin.ID)
		}
		seen[origin.ID] = true
		if origin.Imports == nil || origin.Packages == nil || origin.Dropped == nil || origin.DroppedPackages == nil || origin.NonGoTargets == nil {
			return nil, fmt.Errorf("origin document map %s: missing map origin evidence", origin.ID)
		}
		if slices.ContainsFunc(origin.NonGoTargets, func(file string) bool { return !fs.ValidPath(file) }) {
			return nil, fmt.Errorf("origin document map %s holds invalid list authority", origin.ID)
		}
		if base.mode == "merged-range" {
			if origin.LayerEnd == nil || (*origin.LayerEnd && len(origin.CompletedLists) != len(crossingBasePaths)) ||
				(!*origin.LayerEnd && origin.CompletedLists != nil) {
				return nil, fmt.Errorf("origin document map %s: missing map origin evidence for its completed layer", origin.ID)
			}
			if *origin.LayerEnd {
				for _, file := range crossingBasePaths {
					if data, ok := origin.CompletedLists[file]; !ok || data == nil {
						return nil, fmt.Errorf("origin document map %s: missing map origin evidence for %s", origin.ID, file)
					}
				}
			}
		} else if origin.LayerEnd != nil || origin.CompletedLists != nil || origin.Retired {
			return nil, fmt.Errorf("head-mode origin document map %s holds merged-range layer evidence", origin.ID)
		}
		if exists && !slices.Equal(current.NonGoTargets, origin.NonGoTargets) {
			return nil, fmt.Errorf("origin document map %s list authority differs from the checkout", origin.ID)
		}
		if base.mode == "merged-range" {
			if err := validateContinuity(origin.Gap); err != nil {
				return nil, fmt.Errorf("origin document map %s gap: %w", origin.ID, err)
			}
		} else if origin.Gap != nil {
			return nil, fmt.Errorf("head-mode origin document map %s holds merged-range gap evidence", origin.ID)
		}
		directory := movesRegistry + "/" + origin.ID
		if origin.Retired {
			if _, statErr := fs.Stat(c.fsys, directory); !errors.Is(statErr, fs.ErrNotExist) {
				return nil, fmt.Errorf("origin document map %s is retired but its directory remains", origin.ID)
			}
			if len(origin.Inputs) == 0 {
				return nil, fmt.Errorf("origin document map %s has no historical registry inputs", origin.ID)
			}
		} else {
			inputs := map[string]string{}
			err := fs.WalkDir(c.fsys, directory, func(file string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				data, err := fs.ReadFile(c.fsys, file)
				if err != nil {
					return err
				}
				sum := sha256.Sum256(data)
				inputs[strings.TrimPrefix(file, directory+"/")] = hex.EncodeToString(sum[:])
				return nil
			})
			if err != nil {
				return nil, err
			}
			if !maps.Equal(inputs, origin.Inputs) {
				return nil, fmt.Errorf("origin document map %s registry inputs differ; stage the comparison again", origin.ID)
			}
		}
		froms := map[originImport]bool{}
		for _, change := range origin.Imports {
			if !validOriginImport(change.From) || froms[change.From] || slices.ContainsFunc(change.To, func(to originImport) bool { return !validOriginImport(to) }) {
				return nil, fmt.Errorf("origin document map %s holds an invalid or duplicate import origin", origin.ID)
			}
			froms[change.From] = true
		}
		if slices.ContainsFunc(origin.Dropped, func(value originImport) bool { return !validOriginImport(value) }) {
			return nil, fmt.Errorf("origin document map %s holds an invalid removed import", origin.ID)
		}
		if slices.ContainsFunc(origin.DroppedPackages, func(value string) bool { return !fs.ValidPath(value) }) {
			return nil, fmt.Errorf("origin document map %s holds an invalid removed package", origin.ID)
		}
		packages := map[string]bool{}
		for _, change := range origin.Packages {
			if !fs.ValidPath(change.From) || !fs.ValidPath(change.To) || packages[change.From] {
				return nil, fmt.Errorf("origin document map %s holds an invalid or duplicate package origin", origin.ID)
			}
			packages[change.From] = true
		}
	}
	for id := range added {
		if !seen[id] {
			return nil, fmt.Errorf("origin document lacks newly added map %s", id)
		}
	}
	if base.mode == "merged-range" && len(document.Maps) > 0 {
		last := document.Maps[len(document.Maps)-1]
		if last.LayerEnd == nil || !*last.LayerEnd {
			return nil, errors.New("origin document: missing map origin evidence for final layer")
		}
	}
	return &document, nil
}

func produceCrossingOriginsMode(root, base, mode, head string) ([]byte, error) {
	program := os.Getenv(provenanceProgramEnv)
	args := []string{"--mode", mode, "--scan-root", tables.EnvoyTree}
	if head != "" {
		args = append(args, "--head", head)
	}
	args = slices.Concat(args, []string{root, base}, crossingBasePaths)
	if program == "" {
		program = "go"
		args = slices.Concat([]string{"-C", filepath.Join(root, "tools"), "run", "./moves/cmd/crossing-provenance"}, args)
	} else if !filepath.IsAbs(program) {
		program = filepath.Join(os.Getenv("TEST_SRCDIR"), program)
	}
	stdout, stderr, exit, err := command(root, nil, program, args...)
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, fmt.Errorf("crossing-provenance exited %d: %s", exit, strings.TrimSpace(string(stderr)))
	}
	return stdout, nil
}

func applyContinuity(held map[crossingIdentity]bool, kits map[string]bool, facts *originContinuity) error {
	if facts == nil {
		return nil
	}
	for value := range held {
		if slices.Contains(facts.Imports, value.originImport) || slices.Contains(facts.Packages, value.Package) {
			delete(held, value)
		}
	}
	for _, dir := range facts.Packages {
		delete(kits, dir)
	}
	for _, edit := range facts.Lists {
		removed := []byte(strings.Join(edit.Removed, "\n"))
		added := []byte(strings.Join(edit.Added, "\n"))
		if edit.Path == crossingBasePaths[0] {
			was, err := parseCrossing(edit.Path, removed)
			if err != nil {
				return err
			}
			now, err := parseCrossing(edit.Path, added)
			if err != nil {
				return err
			}
			for _, line := range was {
				if !slices.ContainsFunc(now, func(other baselineLine) bool {
					return line.Importer == other.Importer && line.Imported == other.Imported && line.Rule == other.Rule
				}) {
					delete(held, crossingIdentity{originImport{tables.EnvoyTree + "/" + line.Importer, tables.EnvoyTree + "/" + line.Imported}, line.Rule})
				}
			}
		} else {
			was, err := parseKits(edit.Path, removed)
			if err != nil {
				return err
			}
			now, err := parseKits(edit.Path, added)
			if err != nil {
				return err
			}
			for _, kit := range was {
				if !slices.Contains(now, kit) {
					delete(kits, tables.EnvoyTree+"/"+kit)
				}
			}
		}
	}
	return nil
}

func intersectCompletedLists(held map[crossingIdentity]bool, kits map[string]bool, lists map[string][]byte) error {
	lines, err := parseCrossing(crossingListFile, lists[crossingBasePaths[0]])
	if err != nil {
		return err
	}
	namedKits, err := parseKits(kitsFile, lists[crossingBasePaths[1]])
	if err != nil {
		return err
	}
	present := make(map[crossingIdentity]bool, len(lines))
	for _, line := range lines {
		present[crossingIdentity{originImport{tables.EnvoyTree + "/" + line.Importer, tables.EnvoyTree + "/" + line.Imported}, line.Rule}] = true
	}
	for value := range held {
		if !present[value] {
			delete(held, value)
		}
	}
	for kit := range kits {
		if !slices.Contains(namedKits, strings.TrimPrefix(kit, tables.EnvoyTree+"/")) {
			delete(kits, kit)
		}
	}
	return nil
}

func carryCrossings(before map[crossingIdentity]bool, origin mapOrigins, authorized bool) map[crossingIdentity]bool {
	if len(before) == 0 || len(origin.Imports) == 0 && len(origin.Dropped) == 0 && len(origin.DroppedPackages) == 0 {
		return before
	}
	changes := make(map[originImport][]originImport, len(origin.Imports))
	for _, change := range origin.Imports {
		changes[change.From] = change.To
	}
	dropped := make(map[originImport]bool, len(origin.Dropped))
	for _, value := range origin.Dropped {
		dropped[value] = true
	}
	after := make(map[crossingIdentity]bool, len(before))
	for value := range before {
		targets, changed := changes[value.originImport]
		if !changed {
			targets = []originImport{value.originImport}
		}
		for _, target := range targets {
			if !dropped[target] && !slices.Contains(origin.DroppedPackages, target.Package) && (authorized || target == value.originImport) {
				after[crossingIdentity{target, value.rule}] = true
			}
		}
	}
	return after
}

func carryKits(before map[string]bool, origin mapOrigins, authorized bool) map[string]bool {
	if len(before) == 0 || len(origin.Packages) == 0 && len(origin.DroppedPackages) == 0 {
		return before
	}
	changes := make(map[string]string, len(origin.Packages))
	for _, change := range origin.Packages {
		changes[change.From] = change.To
	}
	after := make(map[string]bool, len(before))
	for kit := range before {
		if to, changed := changes[kit]; changed {
			if !authorized && to != kit {
				continue
			}
			kit = to
		}
		if !slices.Contains(origin.DroppedPackages, kit) {
			after[path.Clean(kit)] = true
		}
	}
	return after
}
