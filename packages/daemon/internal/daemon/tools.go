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

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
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

func answersGH(lookupEnv func(string) (string, bool), stateDir string, resolved map[string]string) (string, error) {
	if gh := resolved["gh"]; gh != "" {
		return gh, nil
	}
	gh, err := resolveTool(lookupEnv, stateDir, "gh")
	if err != nil {
		return "", err
	}
	if gh == "" {
		return "", fmt.Errorf("answers needs gh on the daemon's host, which the answer loop's gh tool runs, and none was found: set %s to an absolute executable path, or put gh on PATH", toolEnv("gh"))
	}
	return gh, nil
}

const dispatchInstall = "/opt/legion/pi-envoy/bin/dispatch"

type dispatchFound struct {
	dispatch, bunDir, tokenFile string
	absent                      string
}

func answersDispatch(lookupEnv func(string) (string, bool), stateDir, dispatchURL, tokenFile, install string, broker bool) dispatchFound {
	if dispatchURL == "" {
		return dispatchFound{absent: "no dispatch_url, so no Dispatch to run it against"}
	}
	if !broker && tokenFile == "" {
		return dispatchFound{absent: "no dispatch_token_file, so no Dispatch token for an agent's session"}
	}
	dispatch, err := resolveTool(lookupEnv, stateDir, "dispatch")
	if err != nil {
		return dispatchFound{absent: err.Error()}
	}
	if dispatch == "" && isExecutable(install) {
		dispatch = install
	}
	if dispatch == "" {
		return dispatchFound{absent: fmt.Sprintf("no dispatch command on PATH or at %s (set %s)", install, toolEnv("dispatch"))}
	}
	bun, err := resolveTool(lookupEnv, stateDir, "bun")
	if err != nil {
		return dispatchFound{absent: err.Error()}
	}
	if bun == "" {
		return dispatchFound{absent: fmt.Sprintf("no bun for %s, which runs on it (set %s, or put bun on PATH)", dispatch, toolEnv("bun"))}
	}
	if broker {
		return dispatchFound{dispatch: dispatch, bunDir: filepath.Dir(bun)}
	}
	token, err := filepath.Abs(tokenFile)
	if err != nil {
		return dispatchFound{absent: fmt.Sprintf("dispatch_token_file %s: %v", tokenFile, err)}
	}
	return dispatchFound{dispatch: dispatch, bunDir: filepath.Dir(bun), tokenFile: token}
}

type loopTools struct {
	offered []string
	absent  []absentTool
}

type absentTool struct {
	name, reason string
}

func loopToolsOf(dispatch dispatchFound, answers config.Answers) loopTools {
	tools := loopTools{offered: []string{store.ToolGH}}
	if dispatch.dispatch != "" {
		tools.offered = append(tools.offered, store.ToolDispatch)
	} else {
		tools.absent = append(tools.absent, absentTool{store.ToolDispatch, dispatch.absent})
	}
	if off := answers.WebSearchOff(); off == "" {
		tools.offered = append(tools.offered, store.ToolWebSearch)
	} else {
		tools.absent = append(tools.absent, absentTool{store.ToolWebSearch, off})
	}
	return tools
}

func (t loopTools) attrs() []any {
	attrs := []any{"tools", t.offered}
	for _, absent := range t.absent {
		attrs = append(attrs, absent.name, absent.reason)
	}
	return attrs
}

func (t loopTools) String() string {
	line := fmt.Sprintf("%s [%s]", answersToolsMessage, strings.Join(t.offered, " "))
	for _, absent := range t.absent {
		line += fmt.Sprintf("; %s: %s", absent.name, absent.reason)
	}
	return line
}

func answersLeakCheck(runtimeName string, setting leakguard.Setting, lookupEnv func(string) (string, bool)) (check, tag string, err error) {
	if runtimeName == "kubernetes" {
		const needs = "answers needs the shared public leak check, which the answer loop's gh tool runs before every call"
		if !setting.Configured() {
			return "", "", errors.New(needs + ", and a Kubernetes daemon reads it from the repository the deployment's leak check setting names, " +
				"which names none: set " + leakguard.RepositoryVar + " and " + leakguard.ManifestVar + " in the daemon's environment, " +
				"or leak_check.repository and leak_check.manifest_sha256 in legion.yaml")
		}
		const pin = needs + ", and a Kubernetes daemon installs it at the tag " + leakguard.TagVariable + " names"
		tag, _ = lookupEnv(leakguard.TagVariable)
		switch {
		case tag == "":
			return "", "", errors.New(pin + ", which the daemon's environment does not set: run the daemon from the worker image, " +
				"which sets it to the image's pin, or set it to the tag runtime.kubernetes.image pins (its ARG LEAK_CHECK_TAG)")
		case !shimwire.ValidLeakCheckTag(tag):
			return "", "", fmt.Errorf("%s, which is %q, not of the published shape leak-check-v<n>", pin, tag)
		}
		return "", tag, nil
	}
	env := []string{}
	for _, name := range []string{leakguard.CheckVar, "PATH", "XDG_CONFIG_HOME", "HOME"} {
		if value, ok := lookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	if check, err = leakguard.New(leakguard.Options{Env: env}).Resolve(); err != nil {
		return "", "", fmt.Errorf("answers needs the shared public leak check on the daemon's host, which the answer loop's gh tool runs before every call, "+
			"and none was found: %w: install it with the check's own installer, or set %s to its path", err, leakguard.CheckVar)
	}
	return check, "", nil
}
