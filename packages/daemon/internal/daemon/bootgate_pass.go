package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// gatePassFile, in the daemon's state directory, holds the sums of what the boot gate read when
// it last passed there.
const gatePassFile = "boot-gate-pass.json"

// gateInputs name what the boot gate's probes read: this daemon's executable, the Oh My Pi
// launch and the programs it names, the pane environment, the OMP profile's plugins, the role
// references and every overlay file a role's Oh My Pi loads.
type gateInputs struct {
	invocation string
	prefix     []string
	env        map[string]string
	workDir    string
	references promptrefs.Names
	files      []string
}

type gatePass struct {
	Sums map[string]string `json:"sums"`
}

func overlayFiles(cfg config.Config) []string {
	var files []string
	if block := cfg.Runtime.Tmux; block != nil {
		files = append(files, block.PiConfigFiles...)
	}
	declared := experiment.DeclaredVariants(cfg.ExperimentsDeclared())
	for _, role := range config.RoleConfigRoles {
		for _, value := range runtime.RoleOverlayValues(role, cfg.RoleConfigFiles[role], declared) {
			files = append(files, value.Files...)
		}
	}
	slices.Sort(files)
	return slices.Compact(files)
}

func (in gateInputs) sums() (map[string]string, int64, error) {
	var read int64
	sum := func(write func(h hash.Hash) error) (string, error) {
		h := sha256.New()
		counted := &countingHash{Hash: h}
		if err := write(counted); err != nil {
			return "", err
		}
		read += counted.n
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	sums := map[string]string{}
	exe, err := os.Executable()
	if err != nil {
		return nil, 0, fmt.Errorf("find this daemon's executable: %w", err)
	}
	if sums["daemon"], err = sum(func(h hash.Hash) error { return sumFile(h, exe) }); err != nil {
		return nil, 0, err
	}
	launch := slices.Concat(in.prefix, []string{in.invocation})
	if sums["launch"], err = sum(func(h hash.Hash) error {
		for _, word := range launch {
			fmt.Fprintf(h, "word %q\n", word)
			fields := strings.Fields(word)
			if len(fields) == 0 {
				continue
			}
			program, err := exec.LookPath(strings.Trim(fields[0], `'"`))
			if err != nil {
				fmt.Fprintf(h, "no program\n")
				continue
			}
			if err := sumFile(h, program); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, 0, err
	}
	if sums["environment"], err = sum(func(h hash.Hash) error {
		for _, pair := range environPairs(in.env) {
			fmt.Fprintf(h, "%q\n", pair)
		}
		return nil
	}); err != nil {
		return nil, 0, err
	}
	if sums["references"], err = sum(func(h hash.Hash) error {
		if !in.references.Zero() {
			io.WriteString(h, in.references.Encode())
		}
		return nil
	}); err != nil {
		return nil, 0, err
	}
	if sums["overlays"], err = sum(func(h hash.Hash) error {
		for _, file := range in.files {
			fmt.Fprintf(h, "overlay %q\n", file)
			if err := sumFile(h, file); errors.Is(err, fs.ErrNotExist) {
				fmt.Fprintf(h, "missing\n")
			} else if err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, 0, err
	}
	root, _, err := ompdirs.ProfileRoot(in.env, in.workDir)
	if err != nil {
		return nil, 0, err
	}
	if sums["plugins"], err = sum(func(h hash.Hash) error {
		return sumTree(h, filepath.Join(root, "plugins"), map[string]bool{})
	}); err != nil {
		return nil, 0, err
	}
	return sums, read, nil
}

type countingHash struct {
	hash.Hash
	n int64
}

func (c *countingHash) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return c.Hash.Write(p)
}

func sumFile(h hash.Hash, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	n, err := io.Copy(h, file)
	fmt.Fprintf(h, "\n%d bytes\n", n)
	return err
}

// sumTree sums every file under dir by its path and content. It follows a link to a directory
// once, since an installed plugin is often a link to the directory it was installed from.
func sumTree(h hash.Hash, dir string, walked map[string]bool) error {
	resolved, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(h, "missing %q\n", dir)
		return nil
	}
	if err != nil {
		return err
	}
	if walked[resolved] {
		fmt.Fprintf(h, "walked %q\n", resolved)
		return nil
	}
	walked[resolved] = true
	return filepath.WalkDir(resolved, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(resolved, path)
		if err != nil {
			return err
		}
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "link %q -> %q\n", rel, target)
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				return sumTree(h, path, walked)
			}
		case entry.Type().IsRegular():
			fmt.Fprintf(h, "file %q\n", rel)
			return sumFile(h, path)
		}
		return nil
	})
}

// rememberGatePass runs gate only when what it reads differs from what it read at its last pass
// in stateDir.
func rememberGatePass(stateDir string, in gateInputs, gate func(context.Context) error, log *slog.Logger) func(context.Context) error {
	return func(ctx context.Context) error {
		started := time.Now()
		sums, read, err := in.sums()
		hashed := time.Since(started)
		if err != nil {
			log.Warn("boot gate: the daemon could not sum what the gate reads, so the gate runs", "error", err)
			return gate(ctx)
		}
		path := filepath.Join(stateDir, gatePassFile)
		var last gatePass
		if raw, err := os.ReadFile(path); err == nil && json.Unmarshal(raw, &last) == nil && maps.Equal(last.Sums, sums) {
			log.Info("boot gate: what the gate reads is unchanged since its last pass in this state directory, so its probes are not run again",
				"hashedIn", hashed.String(), "bytesRead", read, "passFile", path)
			return nil
		}
		var changed []string
		for kind, value := range sums {
			if last.Sums[kind] != value {
				changed = append(changed, kind)
			}
		}
		slices.Sort(changed)
		if err := gate(ctx); err != nil {
			return err
		}
		raw, err := json.Marshal(gatePass{Sums: sums})
		if err == nil {
			err = os.WriteFile(path, raw, 0o600)
		}
		if err != nil {
			log.Warn("boot gate: the daemon could not record the gate's pass", "error", err)
			return nil
		}
		log.Info("boot gate: recorded the gate's pass", "changed", strings.Join(changed, ","),
			"hashedIn", hashed.String(), "bytesRead", read, "passFile", path)
		return nil
	}
}
