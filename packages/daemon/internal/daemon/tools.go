package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

var daemonTools = []string{"git", "jj", "gh"}

func toolEnv(tool string) string { return "LEGION_" + strings.ToUpper(tool) + "_PATH" }

func resolveTools(lookupEnv func(string) (string, bool), stateDir string) (map[string]string, error) {
	tools := map[string]string{}
	var missing []string
	for _, tool := range daemonTools {
		found, err := resolveTool(lookupEnv, stateDir, tool)
		if err != nil {
			return nil, err
		}
		if found == "" {
			missing = append(missing, fmt.Sprintf("%s (set %s to an absolute executable path)", tool, toolEnv(tool)))
			continue
		}
		tools[tool] = found
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required daemon tools: %s", strings.Join(missing, ", "))
	}
	if err := checkJJVersion(tools["jj"]); err != nil {
		return nil, err
	}
	return tools, nil
}

func resolveTool(lookupEnv func(string) (string, bool), stateDir, tool string) (string, error) {
	if configured, ok := lookupEnv(toolEnv(tool)); ok && configured != "" {
		if !filepath.IsAbs(configured) || !isExecutable(configured) {
			return "", fmt.Errorf("%s is not an absolute executable path: %q", toolEnv(tool), configured)
		}
		return configured, nil
	}
	path, _ := lookupEnv("PATH")
	return ToolPastLauncher(path, stateDir, tool)
}

// ToolPastLauncher is the first executable tool on path — the daemon's own PATH, or the PATH of
// the operator who starts a controller — past the launcher directory under stateDir
// (workerbin.LauncherDir), and "" where that PATH holds none. The launcher directory is passed
// over because what it holds is Legion's own wrapper, which would run `legion gh`, `legion git`
// or `legion jj` again: the tool Legion runs itself is the real one behind it. Boot holds the
// daemon's PATH to that directory first (tmux.CheckLauncherFirst), so this is what makes
// Legion's own lookup reach past it.
//
// A relative entry of path is passed over, as exec.LookPath passes one over (exec.ErrDot), and a
// gh found on PATH that is a script is refused (RefuseScriptGH). It is the daemon's boot rule
// (resolveTool) and `legion controller start`'s one rule (cmd/legion's controllerRealGH), which
// resolves the real gh the controller's `legion gh` runs.
func ToolPastLauncher(path, stateDir, tool string) (string, error) {
	launcher := workerbin.LauncherDir(stateDir)
	for _, dir := range filepath.SplitList(path) {
		if dir == "" || !filepath.IsAbs(dir) || filepath.Clean(dir) == launcher {
			continue
		}
		candidate := filepath.Join(dir, tool)
		if isExecutable(candidate) {
			if tool == "gh" {
				if err := RefuseScriptGH(candidate); err != nil {
					return "", err
				}
			}
			return candidate, nil
		}
	}
	return "", nil
}

func resolveSudo(lookupEnv func(string) (string, bool), stateDir, paneUser string) (string, error) {
	sudo, err := resolveTool(lookupEnv, stateDir, "sudo")
	if err != nil {
		return "", err
	}
	if sudo == "" {
		return "", fmt.Errorf("runtime.tmux.pane_user is %s, and this host has no sudo on the daemon's PATH past its launcher directory: every pane and every act on a pane's state runs through `sudo -n -u %s` (set %s to an absolute executable path, or install sudo)", paneUser, paneUser, toolEnv("sudo"))
	}
	return sudo, nil
}

func resolveTmux(lookupEnv func(string) (string, bool), stateDir string) (string, error) {
	found, err := resolveTool(lookupEnv, stateDir, "tmux")
	if err != nil {
		return "", err
	}
	if found == "" {
		path, _ := lookupEnv("PATH")
		return "", fmt.Errorf("tmux is on no entry of the daemon's PATH past its launcher directory %s (%s); install tmux, or set %s to an absolute executable path",
			workerbin.LauncherDir(stateDir), path, toolEnv("tmux"))
	}
	return found, nil
}

func resolveReviewGit(preferred, searchPath string) string {
	if filepath.IsAbs(preferred) && isExecutable(preferred) {
		if _, compiled, err := lookpath.Kind(preferred); err == nil && compiled {
			return preferred
		}
	}
	return lookpath.CompiledOn(searchPath, "git")
}

// RefuseScriptGH refuses gh, the first gh on PATH, when it is a script, a file whose first two
// bytes are `#!`. The real gh is a compiled program, so a script there is a gh wrapper: a
// machine's own shim, which picks a token of its own (or loops back through the `legion gh`
// wrapper first on a pane's PATH), a version manager's shim (asdf's), or a `legion gh` wrapper,
// which would run `legion gh` again. Run as the real gh, a wrapper answers in place of the GitHub
// App token of the owner's gh directory `legion gh` hands it. The check reads scripts only: a
// compiled multiplexer such as mise's shim passes, and falls back to the next gh on PATH when mise
// has no gh for the directory, so the refusal names an install path, not a shims directory. A
// LEGION_GH_PATH override is the operator's own word and is taken as it is; this check reads only
// what PATH found. `legion controller start` makes the same check on the operator's PATH.
func RefuseScriptGH(gh string) error {
	script, _, err := lookpath.Kind(gh)
	if err != nil {
		return fmt.Errorf("read %s, the first gh on PATH: %w", gh, err)
	}
	if script {
		return fmt.Errorf("the first gh on PATH, %s, is a script, not the real gh: a gh wrapper would answer in place of the GitHub App token `legion gh` gives it; set LEGION_GH_PATH to the real gh's install path (`mise which gh` or `asdf which gh` prints it; a version manager's shims directory is no install path)", gh)
	}
	return nil
}

var minimumJJ = [2]int{0, 38}

const jjVersionTimeout = 30 * time.Second

var jjVersion = regexp.MustCompile(`^jj (\d+)\.(\d+)\.\d+`)

func checkJJVersion(jj string) error {
	override := toolEnv("jj")
	floor := fmt.Sprintf("%d.%d", minimumJJ[0], minimumJJ[1])
	ctx, cancel := context.WithTimeout(context.Background(), jjVersionTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, jj, "--version")
	command.Env = runtime.WithoutNATSSeeds(os.Environ())
	command.WaitDelay = time.Second
	output, err := command.Output()
	if err != nil {
		var exited *exec.ExitError
		if errors.As(err, &exited) {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exited.Stderr)))
		}
		return fmt.Errorf("could not read the version of the jj at %s (`jj --version`: %v): set %s to an absolute path of jj %s or later", jj, err, override, floor)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(output)), "\n")
	match := jjVersion.FindStringSubmatch(first)
	if match == nil {
		return fmt.Errorf("could not read the version of the jj at %s (`jj --version` printed %q): set %s to an absolute path of jj %s or later", jj, first, override, floor)
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	if major < minimumJJ[0] || (major == minimumJJ[0] && minor < minimumJJ[1]) {
		return fmt.Errorf("the jj at %s is %s, older than %s, the oldest the daemon runs: set %s to an absolute path of jj %s or later", jj, strings.TrimPrefix(first, "jj "), floor, override, floor)
	}
	return nil
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func envValue(environ []string, name string) (string, bool) {
	for i := len(environ) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(environ[i], name+"="); ok {
			return value, true
		}
	}
	return "", false
}
