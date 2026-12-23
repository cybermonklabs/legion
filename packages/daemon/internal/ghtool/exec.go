package ghtool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func (a *Answer) env(configDir string) []string {
	env := make([]string, 0, 8+len(ghSettings))
	env = append(env,
		"PATH="+a.toolPath(),
		"HOME="+a.home,
		"XDG_CONFIG_HOME="+a.config,
		"XDG_CACHE_HOME="+a.cache,
		"XDG_DATA_HOME="+a.data,
		"XDG_STATE_HOME="+a.state,
		"GH_CONFIG_DIR="+configDir,
		"GH_PATH="+a.wrapper,
	)
	return append(env, ghSettings...)
}

var ghSettings = []string{"GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GH_SPINNER_DISABLED=1", "NO_COLOR=1"}

func (a *Answer) toolPath() string {
	path := filepath.Dir(a.host.GH)
	if a.host.Git != "" && filepath.Dir(a.host.Git) != path {
		path += string(filepath.ListSeparator) + filepath.Dir(a.host.Git)
	}
	return path
}

func (a *Answer) leakGuard(ctx context.Context, check, bytecodeEnv string, argv []string, target ghroute.Target, configDir string) error {
	if check == "" {
		return &leakguard.SetupFailure{
			What: leakguard.WhatGhCall,
			Why:  "the daemon handed the guard no shared public leak check for this call, and the gh tool runs no check but the one the daemon hands it",
			Err:  errors.New("the check's path is empty"),
		}
	}
	_, err := leakguard.New(leakguard.Options{Check: check, Env: a.guardEnv(configDir, bytecodeEnv), PrivateCopyBase: a.copies}).GhCall(ctx, leakguard.GhRequest{
		Args:  argv,
		Stdin: nil,
		Repo:  targetRepo(target),
		Sent:  target.Sent,
	})
	return err
}

func targetRepo(target ghroute.Target) string {
	if target.Owner == "" || target.Repo == "" {
		return ""
	}
	return target.Owner + "/" + target.Repo
}

func (a *Answer) guardEnv(configDir, bytecodeEnv string) []string {
	base := a.host.Environ
	if base == nil {
		base = os.Environ()
	}
	env := make([]string, 0, len(base)+len(ghSettings)+5)
	path := ""
	keeps := guardKeeps(base)
	for _, pair := range base {
		switch name, value, _ := strings.Cut(pair, "="); {
		case name == "PATH":
			path = value
		case keeps(name, value):
			env = append(env, pair)
		}
	}
	if path != "" {
		path = string(filepath.ListSeparator) + path
	}
	env = append(env, ghSettings...)
	if a.host.LeakCheckManifestSHA256 != "" {
		env = append(env, leakguard.CheckerVar+"="+a.host.LeakCheckManifestSHA256)
	}
	if bytecodeEnv != "" {
		env = append(env, bytecodeEnv)
	}
	if a.rules != "" {
		env = append(env, leakguard.RulesFileVar+"="+a.rules)
	}
	return append(env, "PATH="+a.toolPath()+path, "GH_CONFIG_DIR="+configDir)
}

func guardKeeps(environ []string) func(name, value string) bool {
	tokenChild := leakguard.TokenChildKeeps(environ, leakguard.DirectoryToken, "")
	return func(name, value string) bool { return tokenChild(name, value) || guardNames[name] }
}

var guardNames = map[string]bool{
	"XDG_CONFIG_HOME": true, "XDG_CACHE_HOME": true, "XDG_DATA_HOME": true, "XDG_STATE_HOME": true,
}

func (a *Answer) route(ctx context.Context, argv []string) (ghroute.Target, string, string, error) {
	env := a.env(a.defaultDir)
	vars := make(map[string]string, len(env))
	for _, pair := range env {
		name, value, _ := strings.Cut(pair, "=")
		vars[name] = value
	}
	noRemotes := func() ([]ghroute.Remote, error) { return nil, nil }
	dirFor := func(owner, name string) (string, error) { return ghroute.DirFor(a.owners, owner, name) }
	target, err := ghroute.TargetOf(argv, vars, a.help(ctx, env), noRemotes, dirFor)
	if err != nil {
		return ghroute.Target{}, "", "", err
	}
	dir := target.Dir
	if dir == "" {
		dir = a.defaultDir
	}
	return target, filepath.Base(dir), dir, nil
}

func (a *Answer) help(ctx context.Context, env []string) func(path []string) (string, error) {
	return func(path []string) (string, error) {
		key := strconv.Itoa(len(path)) + "\x00" + strings.Join(path, "\x00")
		a.helpsMu.Lock()
		help, kept := a.helps[key]
		a.helpsMu.Unlock()
		if kept {
			return help, nil
		}
		help, err := ghroute.ReadHelp(ctx, a.host.GH, env, path)
		if err != nil {
			return "", err
		}
		a.helpsMu.Lock()
		a.helps[key] = help
		a.helpsMu.Unlock()
		return help, nil
	}
}

func (a *Answer) runGH(ctx context.Context, argv []string, configDir string, bounds config.AnswerBounds) Result {
	cmd := exec.CommandContext(ctx, a.host.GH, argv...)
	cmd.Env, cmd.Dir = a.env(configDir), a.cwd
	return RunCapped(ctx, cmd, "gh", bounds)
}

// RunCapped runs cmd, made with ctx and its environment, working directory and stdin already set,
// as the loop's every tool that starts a program runs it: its stdout and stderr interleaved and cut
// at bounds.GHOutputChars (CappedOutput), and stopped, its whole process group, at ctx's end (the
// gh_seconds bound). name is the program as the result's notes name it. A program that could not
// start did not run, and its exit is -1. A program a signal ended ran and answered no status
// (procgroup.Ended): what it printed stands, with the bound's note where ctx's end stopped it and
// the signal's words where something else did, and its exit is -1.
func RunCapped(ctx context.Context, cmd *exec.Cmd, name string, bounds config.AnswerBounds) Result {
	procgroup.Configure(cmd)
	out := NewCappedOutput(bounds.GHOutputChars)
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	end := procgroup.Ended(err)
	if err := procgroup.Err(err); err != nil && end.Signal == "" {
		return Result{Output: fmt.Sprintf("%s could not run: %v", name, err), Exit: -1}
	}
	output := out.String()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		output += fmt.Sprintf("\n[stopped: %s ran past its %s bound (answers.bounds.gh_seconds)]", name, bounds.GHCall)
	case end.Signal != "":
		output += fmt.Sprintf("\n[%s was ended by %s]", name, end.Signal)
	}
	return Result{Output: output, Exit: cmd.ProcessState.ExitCode(), Ran: true}
}

// CappedOutput keeps the first limit characters written to it and counts the rest. A character is
// a UTF-8 sequence, counted by its leading byte, so a sequence split across writes counts once.
// The answer loop's every tool cuts what its model reads with it, so a cut reads the same whatever
// tool made it (internal/dispatchtool).
type CappedOutput struct {
	limit int
	kept  []byte
	chars int
}

// NewCappedOutput keeps the first limit characters written to it.
func NewCappedOutput(limit int) *CappedOutput { return &CappedOutput{limit: limit} }

var _ io.Writer = (*CappedOutput)(nil)

func (c *CappedOutput) Write(p []byte) (int, error) {
	keep := 0
	if c.chars <= c.limit {
		keep = len(p)
	}
	for i, b := range p {
		if b&0xC0 != 0x80 {
			c.chars++
			if c.chars == c.limit+1 {
				keep = i
			}
		}
	}
	c.kept = append(c.kept, p[:keep]...)
	return len(p), nil
}

// String is what was kept, and a note of how many characters were cut after it.
func (c *CappedOutput) String() string {
	if c.chars <= c.limit {
		return string(c.kept)
	}
	return fmt.Sprintf("%s\n[cut: %d more characters]", c.kept, c.chars-c.limit)
}

// Cut is text as a CappedOutput of limit holds it once text is written to it: its first limit
// characters, and a note of how many were cut after them.
func Cut(text string, limit int) string {
	out := NewCappedOutput(limit)
	_, _ = io.WriteString(out, text)
	return out.String()
}
