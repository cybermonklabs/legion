package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

type crossingInputs struct {
	Version        int               `json:"version"`
	State          string            `json:"state"`
	Mode           string            `json:"mode"`
	Lists          map[string]string `json:"lists"`
	Named          []string          `json:"named"`
	Added          []string          `json:"added"`
	HeadGoSymlinks []string          `json:"head_go_symlinks"`
	HasMaps        bool              `json:"has_maps"`
	Base           string            `json:"base,omitempty"`
	Head           string            `json:"head,omitempty"`
	ObjectFormat   string            `json:"object_format,omitempty"`
}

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

func refuseHeadGoSymlinks(links []string) error {
	tree := fstest.MapFS{tables.EnvoyTree: {Mode: fs.ModeDir}}
	for _, link := range links {
		if !fs.ValidPath(link) || !strings.HasSuffix(link, ".go") {
			return fmt.Errorf("@crossing_inputs names %q as a tracked Go symbolic link", link)
		}
		tree[link] = &fstest.MapFile{}
	}
	eligible, err := crossingFiles(tree)
	if err != nil {
		return err
	}
	if len(eligible) > 0 {
		return fmt.Errorf("HEAD tracks Go symbolic links that the crossing check reads as importers: %s; commit each as the file it names", strings.Join(eligible, ", "))
	}
	return nil
}

func prepareCrossingBase(t *testing.T, root, state, comparison string, tools sandboxTools) (string, error) {
	t.Helper()
	inputs, err := readCrossingInputs(comparison)
	if err != nil {
		return "", err
	}
	if err := refuseHeadGoSymlinks(inputs.HeadGoSymlinks); err != nil {
		return "", err
	}
	snapshot := filepath.Dir(state)
	stage, err := os.ReadFile(state)
	if err != nil {
		return "", fmt.Errorf("read the staged dispatch_crossing_base state: %w", err)
	}
	if string(stage) != "base\n" {
		return "", fmt.Errorf("the staged dispatch_crossing_base state is %q, not base: supply LEGION_BASE_SHA and its snapshot; no shrink comparison was made", strings.TrimSpace(string(stage)))
	}
	files := map[string][]byte{"state": stage}
	for _, name := range []string{"paths", "names", "named"} {
		data, err := os.ReadFile(filepath.Join(snapshot, name))
		if err != nil {
			return "", fmt.Errorf("read the staged dispatch_crossing_base %s: %w", name, err)
		}
		files[name] = data
	}
	var present []byte
	lists := 0
	for _, file := range crossingBasePaths {
		data, err := os.ReadFile(filepath.Join(snapshot, "files", filepath.FromSlash(file)))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		projected, holds := inputs.Lists[file]
		if (err == nil) != holds || string(data) != projected {
			return "", fmt.Errorf("the staged dispatch_crossing_base %s differs from the file at the @crossing_inputs base", file)
		}
		if holds {
			files["files/"+file] = data
			present = append(present, file+"\n"...)
			lists++
		}
	}
	if lists != len(inputs.Lists) {
		return "", errors.New("@crossing_inputs holds a base list that dispatch_crossing_base does not stage")
	}
	var named []byte
	for _, manifest := range inputs.Named {
		named = append(named, manifest+"\x00"...)
	}
	if !bytes.Equal(files["named"], named) {
		return "", errors.New("the staged dispatch_crossing_base manifests differ from those at the @crossing_inputs base")
	}
	manifests, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(movesRegistry), "*", "manifest.json"))
	if err != nil {
		return "", err
	}
	var added []string
	for _, manifest := range manifests {
		if id := filepath.Base(filepath.Dir(manifest)); !slices.Contains(inputs.Named, movesRegistry+"/"+id+"/manifest.json") {
			added = append(added, id)
		}
	}
	if !slices.Equal(added, inputs.Added) {
		return "", fmt.Errorf("the checkout's registry adds the maps %v, and HEAD commits %v: commit each new map before the crossing check", added, inputs.Added)
	}
	provenance := lists == len(crossingBasePaths) && (inputs.Mode == "merged-range" || len(added) > 0)
	if provenance != (inputs.Base != "") {
		return "", fmt.Errorf("@crossing_inputs selected provenance %t for a comparison that needs %t", inputs.Base != "", provenance)
	}
	files["registry-mode"] = []byte(inputs.Mode + "\n")
	files["lists-present"] = present
	if provenance {
		files["origins.json"], err = sandboxOrigins(t, root, filepath.Dir(comparison), inputs, tools)
		if err != nil {
			return "", err
		}
	}
	files["selection-validated"] = []byte("validated\n")
	private := t.TempDir()
	for name, data := range files {
		file := filepath.Join(private, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(file, data, 0o644); err != nil {
			return "", err
		}
	}
	return filepath.Join(private, "state"), nil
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
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") }),
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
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
	args := slices.Concat([]string{"--no-lazy-fetch", "--mode", inputs.Mode, "--head", inputs.Head, "--scan-root", tables.EnvoyTree, checkout, inputs.Base}, crossingBasePaths)
	cmd := exec.CommandContext(t.Context(), tools.producer, args...)
	cmd.Dir, cmd.Env = checkout, env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("crossing-provenance over @crossing_inputs: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if !json.Valid(out) {
		return nil, errors.New("crossing-provenance over @crossing_inputs wrote no JSON document")
	}
	return out, nil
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
				return fmt.Errorf("map input %s is not a regular file", filepath.ToSlash(rel))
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
