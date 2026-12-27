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
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

type crossingInputs struct {
	Version            int               `json:"version"`
	State              string            `json:"state"`
	Mode               string            `json:"mode"`
	Lists              map[string]string `json:"lists"`
	Named              []string          `json:"named"`
	Added              []string          `json:"added"`
	HeadGoSymlinks     []string          `json:"head_go_symlinks"`
	AddedMapNonRegular []string          `json:"added_map_nonregular"`
	HasMaps            bool              `json:"has_maps"`
	Base               string            `json:"base,omitempty"`
	Head               string            `json:"head,omitempty"`
	ObjectFormat       string            `json:"object_format,omitempty"`
}

var producerHiddenEnv = []string{"LEGION_TEST_CHECKOUT", "TEST_TMPDIR", "TMPDIR", "TEMP", "TMP"}

type sandboxTools struct {
	producer, bun, typescriptKey, modules string
}

func readCrossingInputs(file string) (crossingInputs, error) {
	var inputs crossingInputs
	data, err := os.ReadFile(file)
	if err != nil {
		return inputs, fmt.Errorf("read @crossing_inputs: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&inputs); err != nil {
		return inputs, fmt.Errorf("read @crossing_inputs: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return inputs, errors.New("@crossing_inputs holds more than one JSON value")
	}
	switch {
	case inputs.Version != 1:
		return inputs, fmt.Errorf("@crossing_inputs is version %d; this check reads version 1", inputs.Version)
	case inputs.State != "base":
		return inputs, fmt.Errorf("@crossing_inputs state is %q, not base: supply LEGION_BASE_SHA; no shrink comparison was made", inputs.State)
	case inputs.Mode != "head" && inputs.Mode != "merged-range":
		return inputs, fmt.Errorf("@crossing_inputs registry mode is %q; want head or merged-range", inputs.Mode)
	}
	return inputs, nil
}

func prepareCrossingBase(t *testing.T, root, state, comparison string, tools sandboxTools) (*crossingBase, error) {
	t.Helper()
	inputs, err := readCrossingInputs(comparison)
	if err != nil {
		return nil, err
	}
	for _, link := range inputs.HeadGoSymlinks {
		if !fs.ValidPath(link) || !strings.HasSuffix(link, ".go") {
			return nil, fmt.Errorf("@crossing_inputs names %q as a tracked Go symbolic link", link)
		}
	}
	if err := refuseHeadEntries(inputs.HeadGoSymlinks, inputs.AddedMapNonRegular); err != nil {
		return nil, err
	}
	if selected, exists := os.LookupEnv("REGISTRY_MODE"); exists && selected != inputs.Mode {
		return nil, fmt.Errorf("@crossing_inputs registry mode %q does not match selected mode %q", inputs.Mode, selected)
	}
	snapshot := filepath.Dir(state)
	stage, err := os.ReadFile(state)
	if err != nil {
		return nil, fmt.Errorf("read the staged dispatch_crossing_base state: %w", err)
	}
	if string(stage) != "base\n" {
		return nil, fmt.Errorf("the staged dispatch_crossing_base state is %q, not base: supply LEGION_BASE_SHA and its snapshot; no shrink comparison was made", strings.TrimSpace(string(stage)))
	}
	for _, declared := range []struct{ name, want string }{
		{"paths", strings.Join(crossingBasePaths, "\n") + "\n"},
		{"names", "manifest.json\n"},
	} {
		data, err := os.ReadFile(filepath.Join(snapshot, declared.name))
		if err != nil {
			return nil, fmt.Errorf("read the staged dispatch_crossing_base %s: %w", declared.name, err)
		}
		if string(data) != declared.want {
			return nil, fmt.Errorf("the staged dispatch_crossing_base %s is %q, not %q from MODULE.bazel's dispatch_crossing_base", declared.name, data, declared.want)
		}
	}
	base := &crossingBase{name: "staged dispatch_crossing_base", manifests: map[string]bool{}, mode: inputs.Mode}
	lists := 0
	for _, file := range crossingBasePaths {
		data, err := os.ReadFile(filepath.Join(snapshot, "files", filepath.FromSlash(file)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		projected, holds := inputs.Lists[file]
		if (err == nil) != holds || string(data) != projected {
			return nil, fmt.Errorf("the staged dispatch_crossing_base %s differs from the file at the @crossing_inputs base", file)
		}
		if !holds {
			continue
		}
		lists++
		if file == crossingListPath {
			base.crossing = data
		} else {
			base.kits = data
		}
	}
	if lists != len(inputs.Lists) {
		return nil, errors.New("@crossing_inputs holds a base list that dispatch_crossing_base does not stage")
	}
	named, err := os.ReadFile(filepath.Join(snapshot, "named"))
	if err != nil {
		return nil, fmt.Errorf("read the staged dispatch_crossing_base named: %w", err)
	}
	var projected []byte
	previous := ""
	for _, manifest := range inputs.Named {
		if !fs.ValidPath(manifest) || path.Base(manifest) != "manifest.json" || manifest <= previous {
			return nil, fmt.Errorf("@crossing_inputs names %q among the base's manifests, which must be distinct, sorted manifest.json paths", manifest)
		}
		previous = manifest
		base.manifests[manifest] = true
		projected = append(projected, manifest+"\x00"...)
	}
	if !bytes.Equal(named, projected) {
		return nil, errors.New("the staged dispatch_crossing_base manifests differ from those at the @crossing_inputs base")
	}
	manifests, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(movesRegistry), "*", "manifest.json"))
	if err != nil {
		return nil, err
	}
	var added []string
	for _, manifest := range manifests {
		if id := filepath.Base(filepath.Dir(manifest)); !base.manifests[movesRegistry+"/"+id+"/manifest.json"] {
			added = append(added, id)
		}
	}
	slices.Sort(added)
	committed := slices.Sorted(slices.Values(inputs.Added))
	if !slices.Equal(added, committed) {
		return nil, fmt.Errorf("the checkout's registry adds the maps %q, and HEAD commits %q: commit each new map before the crossing check", added, committed)
	}
	provenance := lists == len(crossingBasePaths) && (inputs.Mode == "merged-range" || len(added) > 0)
	if provenance != (inputs.Base != "") {
		return nil, fmt.Errorf("@crossing_inputs selected provenance %t for a comparison that needs %t", inputs.Base != "", provenance)
	}
	if provenance {
		if base.origins, err = sandboxOrigins(t, root, filepath.Dir(comparison), inputs, tools); err != nil {
			return nil, err
		}
	}
	return base, base.validateLists()
}

func commitID(value string) bool {
	return (len(value) == 40 || len(value) == 64) && strings.Trim(value, "0123456789abcdef") == ""
}

func sandboxOrigins(t *testing.T, root, repository string, inputs crossingInputs, tools sandboxTools) ([]byte, error) {
	t.Helper()
	if !commitID(inputs.Base) || !commitID(inputs.Head) || (inputs.ObjectFormat != "sha1" && inputs.ObjectFormat != "sha256") {
		return nil, errors.New("@crossing_inputs names no base, head and object format for the provenance producer")
	}
	checkout := t.TempDir()
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return strings.HasPrefix(name, "GIT_") || slices.Contains(producerHiddenEnv, name)
	}), "TMPDIR="+t.TempDir(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	git := func(stdin io.Reader, args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir, cmd.Env, cmd.Stdin = checkout, env, stdin
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s over @crossing_inputs//:trees.pack: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
		}
		return strings.TrimSpace(string(out)), nil
	}
	pack, err := os.Open(filepath.Join(repository, "trees.pack"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = pack.Close() }()
	if _, err := git(nil, "init", "-q", "--template=", "--object-format="+inputs.ObjectFormat); err != nil {
		return nil, err
	}
	if _, err := git(pack, "index-pack", "--stdin"); err != nil {
		return nil, err
	}
	if _, err := git(nil, "update-ref", "--no-deref", "HEAD", inputs.Head); err != nil {
		return nil, err
	}
	for _, commit := range []string{inputs.Base, inputs.Head} {
		if got, err := git(nil, "rev-parse", "--verify", "--end-of-options", commit+"^{commit}"); err != nil || got != commit {
			return nil, fmt.Errorf("@crossing_inputs//:trees.pack lacks the commit %s: %v", commit, err)
		}
	}
	if err := copyMapInputs(root, checkout); err != nil {
		return nil, err
	}
	if inputs.HasMaps {
		mapEnv, err := sandboxMapTools(t, tools)
		if err != nil {
			return nil, err
		}
		env = append(env, mapEnv...)
	}
	cmd := exec.CommandContext(t.Context(), tools.producer, producerArgs(inputs.Mode, inputs.Head, tables.EnvoyTree, checkout, inputs.Base, true, crossingBasePaths)...)
	cmd.Dir, cmd.Env = checkout, env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	before, err := checkoutSnapshot(root)
	if err != nil {
		return nil, err
	}
	out, err := cmd.Output()
	after, snapshotErr := checkoutSnapshot(root)
	if snapshotErr != nil {
		return nil, snapshotErr
	}
	if changed := changedPaths(before, after); len(changed) > 0 {
		return nil, fmt.Errorf("crossing-provenance over @crossing_inputs changed the checked checkout at %q: a map program may write only its own scratch", changed)
	}
	if err != nil {
		return nil, fmt.Errorf("crossing-provenance over @crossing_inputs: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if !json.Valid(out) {
		return nil, errors.New("crossing-provenance over @crossing_inputs wrote no JSON document")
	}
	return out, nil
}

func checkoutSnapshot(root string) (map[string]string, error) {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	snapshot := map[string]string{}
	err = filepath.WalkDir(resolved, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(resolved, file)
		if err != nil {
			return err
		}
		if rel == ".git" {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		content := ""
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			content, err = os.Readlink(file)
		case entry.Type().IsRegular():
			content, err = fileDigest(file)
		}
		if err != nil {
			return err
		}
		snapshot[filepath.ToSlash(rel)] = info.Mode().String() + " " + content
		return nil
	})
	return snapshot, err
}

func fileDigest(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

func changedPaths(before, after map[string]string) []string {
	var changed []string
	for name, entry := range before {
		if now, exists := after[name]; !exists || now != entry {
			changed = append(changed, name)
		}
	}
	for name := range after {
		if _, exists := before[name]; !exists {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	return changed
}

func copyMapInputs(root, checkout string) error {
	manifests, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(movesRegistry), "*", "manifest.json"))
	if err != nil {
		return err
	}
	for _, manifest := range manifests {
		err := filepath.WalkDir(filepath.Dir(manifest), func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			target := filepath.Join(checkout, rel)
			if entry.IsDir() {
				return os.MkdirAll(target, 0o755)
			}
			if !entry.Type().IsRegular() {
				return fmt.Errorf("map input %q is not a regular file", filepath.ToSlash(rel))
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			data, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			return os.WriteFile(target, data, info.Mode().Perm())
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func sandboxMapTools(t *testing.T, tools sandboxTools) ([]string, error) {
	t.Helper()
	scratch := t.TempDir()
	cache := filepath.Join(scratch, "modcache")
	env := []string{"GOCACHE=" + filepath.Join(scratch, "gocache"), "GOPATH=" + filepath.Join(scratch, "gopath"), "GOMODCACHE=" + cache,
		"GOFLAGS=-modcacherw", "GOENV=off", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "DO_NOT_TRACK=1"}
	if tools.bun != "" {
		bin := filepath.Join(scratch, "bin")
		if err := os.MkdirAll(bin, 0o755); err != nil {
			return nil, err
		}
		if err := os.Symlink(tools.bun, filepath.Join(bin, "bun")); err != nil {
			return nil, err
		}
		env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	if tools.typescriptKey != "" {
		key, err := os.ReadFile(tools.typescriptKey)
		if err != nil {
			return nil, err
		}
		home := filepath.Join(scratch, "cache")
		link := filepath.Join(home, "legion-carry", "typescript-"+strings.TrimSpace(string(key)))
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			return nil, err
		}
		if err := os.Symlink(filepath.Dir(tools.typescriptKey), link); err != nil {
			return nil, err
		}
		env = append(env, "XDG_CACHE_HOME="+home)
	}
	if info, err := os.Stat(tools.modules); err == nil && info.IsDir() {
		moduleRoot, err := filepath.EvalSymlinks(tools.modules)
		if err != nil {
			return nil, err
		}
		download := filepath.Join(cache, "cache", "download")
		err = filepath.WalkDir(moduleRoot, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(moduleRoot, file)
			if err != nil {
				return err
			}
			if entry.IsDir() {
				return os.MkdirAll(filepath.Join(download, rel), 0o755)
			}
			return os.Symlink(file, filepath.Join(download, rel))
		})
		if err != nil {
			return nil, err
		}
	}
	return env, nil
}
