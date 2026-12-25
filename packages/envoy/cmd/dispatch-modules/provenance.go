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
	ID       string            `json:"id"`
	Inputs   map[string]string `json:"inputs"`
	Imports  []originChange    `json:"imports"`
	Packages []packageOrigin   `json:"packages"`
	Dropped  []originImport    `json:"dropped"`
}

type originDocument struct {
	Version int               `json:"version"`
	Lists   map[string][]byte `json:"lists"`
	Maps    []mapOrigins      `json:"maps"`
}

type crossingIdentity struct {
	originImport
	rule string
}

func (c *checker) crossingOrigins(base *crossingBase, added map[string]moveMap) ([]mapOrigins, error) {
	if len(added) == 0 && base.stateFile == "" {
		return nil, nil
	}
	var data []byte
	var err error
	if base.stateFile != "" {
		data, err = os.ReadFile(filepath.Join(filepath.Dir(base.stateFile), "origins.json"))
		if errors.Is(err, fs.ErrNotExist) && len(added) == 0 {
			return nil, nil
		}
	} else {
		data, err = produceCrossingOrigins(c.repo.root, base.name)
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
	if len(added) == 0 && len(document.Maps) != 0 {
		return nil, errors.New("unexpected origin document: no newly added maps are present in the comparison inputs; stage the comparison again")
	}
	if document.Version != 1 || len(document.Maps) != len(added) || len(document.Lists) != len(crossingBasePaths) {
		return nil, errors.New("origin document version, lists or newly added maps do not match the comparison inputs; stage the comparison again")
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
		if _, ok := added[origin.ID]; !ok || seen[origin.ID] {
			return nil, fmt.Errorf("origin document holds unknown or duplicate map %q", origin.ID)
		}
		seen[origin.ID] = true
		directory := movesRegistry + "/" + origin.ID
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
		valid := func(value originImport) bool {
			return fs.ValidPath(value.File) && strings.HasSuffix(value.File, ".go") && fs.ValidPath(value.Package)
		}
		froms := map[originImport]bool{}
		for _, change := range origin.Imports {
			if !valid(change.From) || froms[change.From] || slices.ContainsFunc(change.To, func(to originImport) bool { return !valid(to) }) {
				return nil, fmt.Errorf("origin document map %s holds an invalid or duplicate import origin", origin.ID)
			}
			froms[change.From] = true
		}
		if slices.ContainsFunc(origin.Dropped, func(value originImport) bool { return !valid(value) }) {
			return nil, fmt.Errorf("origin document map %s holds an invalid removed import", origin.ID)
		}
		packages := map[string]bool{}
		for _, change := range origin.Packages {
			if !fs.ValidPath(change.From) || !fs.ValidPath(change.To) || packages[change.From] {
				return nil, fmt.Errorf("origin document map %s holds an invalid or duplicate package origin", origin.ID)
			}
			packages[change.From] = true
		}
	}
	return document.Maps, nil
}

func produceCrossingOrigins(root, base string) ([]byte, error) {
	program := os.Getenv(provenanceProgramEnv)
	args := slices.Concat([]string{root, base}, crossingBasePaths)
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

func carryCrossings(before map[crossingIdentity]bool, origin mapOrigins, authorized bool) map[crossingIdentity]bool {
	if len(before) == 0 || len(origin.Imports) == 0 && len(origin.Dropped) == 0 {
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
			if !dropped[target] && (authorized || target == value.originImport) {
				after[crossingIdentity{target, value.rule}] = true
			}
		}
	}
	return after
}

func carryKits(before map[string]bool, origin mapOrigins, authorized bool) map[string]bool {
	if len(before) == 0 || len(origin.Packages) == 0 {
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
		after[path.Clean(kit)] = true
	}
	return after
}
