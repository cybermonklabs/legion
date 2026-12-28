package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/xdgstate"
)

type ghHelpKeep struct {
	fresh  func(path []string) (string, error)
	dir    string
	uid    int
	inputs ghHelpInputs
}

type ghHelpInputs struct {
	Gh         ghFileState `json:"gh"`
	Config     ghFileState `json:"config"`
	Hosts      ghFileState `json:"hosts"`
	Extensions ghFileState `json:"extensions"`
	Env        string      `json:"env"`
}

type ghFileState struct {
	Path       string `json:"path"`
	Missing    bool   `json:"missing,omitempty"`
	Dev        uint64 `json:"dev,omitempty"`
	Ino        uint64 `json:"ino,omitempty"`
	Size       int64  `json:"size,omitempty"`
	ModTime    int64  `json:"mtime,omitempty"`
	ChangeTime int64  `json:"ctime,omitempty"`
	Mode       uint32 `json:"mode,omitempty"`
}

type ghHelpEntry struct {
	Inputs ghHelpInputs `json:"inputs"`
	Path   []string     `json:"path"`
	Help   string       `json:"help"`
}

var ghPrintingVariables = map[string]bool{"CLICOLOR": true, "CLICOLOR_FORCE": true, "NO_COLOR": true, "TERM": true, "COLORTERM": true}

func newGhHelpKeep(ctx context.Context, gh, roleState string, env map[string]string, helpEnv []string) *ghHelpKeep {
	keep := &ghHelpKeep{fresh: func(path []string) (string, error) { return ghroute.ReadHelp(ctx, gh, helpEnv, path) }, uid: os.Getuid()}
	state, config := xdgstate.StateHome(func(name string) string { return env[name] }), env["GH_CONFIG_DIR"]
	if base := leakguard.WritableRoleState(roleState); base != "" {
		state = base
	}
	if state == "" || config == "" || !filepath.IsAbs(gh) {
		return keep
	}
	binary, err := filepath.EvalSymlinks(gh)
	if err != nil || filepath.Base(binary) != "gh" {
		return keep
	}
	data := filepath.Join(env["HOME"], ".local", "share", "gh")
	if xdg := env["XDG_DATA_HOME"]; xdg != "" {
		data = filepath.Join(xdg, "gh")
	}
	var inputs ghHelpInputs
	if inputs.Gh, err = ghFileStateOf(binary); err != nil || inputs.Gh.Missing {
		return keep
	}
	if inputs.Config, err = ghFileStateOf(filepath.Join(config, "config.yml")); err != nil {
		return keep
	}
	if inputs.Hosts, err = ghFileStateOf(filepath.Join(config, "hosts.yml")); err != nil {
		return keep
	}
	if inputs.Extensions, err = ghFileStateOf(filepath.Join(data, "extensions")); err != nil {
		return keep
	}
	inputs.Env = ghHelpEnvDigest(helpEnv)
	keep.dir, keep.inputs = filepath.Join(state, "legion-gh", "help"), inputs
	return keep
}

func ghFileStateOf(path string) (ghFileState, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return ghFileState{}, err
	}
	var st unix.Stat_t
	err = unix.Stat(abs, &st)
	if errors.Is(err, fs.ErrNotExist) {
		return ghFileState{Path: abs, Missing: true}, nil
	}
	if err != nil {
		return ghFileState{}, err
	}
	return ghFileState{
		Path: abs, Dev: uint64(st.Dev), Ino: st.Ino, Size: st.Size,
		ModTime: st.Mtim.Nano(), ChangeTime: st.Ctim.Nano(), Mode: uint32(st.Mode),
	}, nil
}

func ghHelpEnvDigest(helpEnv []string) string {
	values := map[string]string{}
	for _, pair := range helpEnv {
		if name, value, ok := strings.Cut(pair, "="); ok {
			values[name] = value
		}
	}
	var pairs []string
	for name, value := range values {
		if strings.HasPrefix(name, "GH_") || ghPrintingVariables[name] {
			pairs = append(pairs, name+"="+value)
		}
	}
	slices.Sort(pairs)
	sum := sha256.Sum256([]byte(strings.Join(pairs, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (k *ghHelpKeep) read(path []string) (string, error) {
	if k.dir == "" {
		return k.fresh(path)
	}
	name := k.fileName(path)
	if help, ok := k.kept(name, path); ok {
		return help, nil
	}
	help, err := k.fresh(path)
	if err == nil {
		k.keep(name, path, help)
	}
	return help, err
}

func (k *ghHelpKeep) fileName(path []string) string {
	named, err := json.Marshal([]any{k.inputs.Gh.Path, k.inputs.Config.Path, k.inputs.Extensions.Path, k.inputs.Env, append([]string{}, path...)})
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(named)
	return hex.EncodeToString(sum[:]) + ".json"
}

func (k *ghHelpKeep) kept(name string, path []string) (string, bool) {
	file, _, err := ghOpenPrivate(k.dir, name, k.uid)
	if err != nil {
		return "", false
	}
	defer file.Close()
	content, err := io.ReadAll(file)
	if err != nil {
		return "", false
	}
	var entry ghHelpEntry
	if json.Unmarshal(content, &entry) != nil || entry.Inputs != k.inputs || !slices.Equal(entry.Path, path) || entry.Help == "" {
		return "", false
	}
	return entry.Help, true
}

func (k *ghHelpKeep) keep(name string, path []string, help string) {
	if !ghStateDir(k.dir, k.uid) {
		return
	}
	encoded, err := json.Marshal(ghHelpEntry{Inputs: k.inputs, Path: path, Help: help})
	if err != nil {
		return
	}
	ghReplaceFile(filepath.Join(k.dir, name), ".help-", encoded)
}
