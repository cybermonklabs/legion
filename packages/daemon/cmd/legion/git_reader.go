package main

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

type gitReader struct {
	ctx     context.Context
	path    string
	globals []string
	env     []string
}

func (g gitReader) command(args ...string) *exec.Cmd {
	ctx := g.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, g.path, args...)
	cmd.Env = g.env
	return cmd
}

func (g gitReader) output(stdin string, args ...string) (string, error) {
	cmd := g.command(slices.Concat(g.globals, args)...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.Output()
	return string(out), err
}

func (g gitReader) atLeast(major, minor int) bool {
	out, err := g.command("version").Output()
	if err != nil {
		return false
	}
	fields := strings.Fields(string(out))
	if len(fields) < 3 || fields[0] != "git" || fields[1] != "version" {
		return false
	}
	parts := strings.SplitN(fields[2], ".", 3)
	if len(parts) < 2 {
		return false
	}
	got, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	gotMinor, err := strconv.Atoi(parts[1])
	if err != nil {
		return false
	}
	return got > major || got == major && gotMinor >= minor
}

func (g gitReader) config(name string, typ ...string) (value string, found bool, err error) {
	out, found, err := g.configOutput(slices.Concat(typ, []string{"--get", name})...)
	return strings.TrimSuffix(out, "\n"), found, err
}

func (g gitReader) configOutput(args ...string) (string, bool, error) {
	out, err := g.output("", append([]string{"config"}, args...)...)
	if procgroup.Ended(err).ExitedWith(1) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return out, true, nil
}

func (g gitReader) configEntries(pattern string, typ ...string) (map[string]string, error) {
	out, found, err := g.configOutput(slices.Concat([]string{"--null"}, typ, []string{"--get-regexp", pattern})...)
	if err != nil || !found {
		return nil, err
	}
	values, ok := strings.CutSuffix(out, "\x00")
	if !ok {
		return nil, fmt.Errorf("git config did not terminate its entries for %s", pattern)
	}
	entries := make(map[string]string)
	for item := range strings.SplitSeq(values, "\x00") {
		split := strings.LastIndexByte(item, '\n')
		if split < 0 {
			return nil, fmt.Errorf("git config did not print a value for %s", pattern)
		}
		entries[item[:split]] = item[split+1:]
	}
	return entries, nil
}

type commitText struct {
	subject, body, message string
}

func (g gitReader) commitMessage(name string) (commitText, error) {
	out, err := g.output("", "log", "-1", "--no-show-signature", "--format=%s%x00%b%x00%B", "--end-of-options", name, "--")
	if err != nil {
		return commitText{}, err
	}
	parts := strings.Split(out, "\x00")
	message, ok := strings.CutSuffix(parts[len(parts)-1], "\n")
	if len(parts) != 3 || !ok {
		return commitText{}, fmt.Errorf("git log -1 %s printed no commit", name)
	}
	return commitText{subject: parts[0], body: parts[1], message: message}, nil
}

func (g gitReader) stripComments(text string) (string, error) {
	return g.output(text, "stripspace", "--strip-comments")
}

func (g gitReader) interpretTrailers(text string, values []string) (string, error) {
	args := []string{"interpret-trailers", "--no-divider"}
	for _, value := range values {
		args = append(args, "--trailer="+value)
	}
	return g.output(text, args...)
}

func (g gitReader) trailers(message string) ([]string, error) {
	out, err := g.output(message, "interpret-trailers", "--parse", "--no-divider")
	if err != nil || out == "" {
		return nil, err
	}
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n"), nil
}

func (g gitReader) committer() (string, error) {
	out, err := g.output("", "var", "GIT_COMMITTER_IDENT")
	if err != nil {
		return "", err
	}
	ident := strings.TrimSuffix(out, "\n")
	for range 2 {
		end := strings.LastIndexByte(ident, ' ')
		if end < 0 {
			return "", fmt.Errorf("git var printed no committer: %q", out)
		}
		ident = ident[:end]
	}
	return ident, nil
}

type commitConfig struct {
	cleanup        commitString
	includeStatus  bool
	comment        string
	autoComment    bool
	trailerCommand bool
}

func (g gitReader) commitConfig() (cfg commitConfig, ok bool) {
	cfg = commitConfig{includeStatus: true, comment: "#"}
	out, err := g.output("", "config", "-z", "--get-regexp", `^(commit\.(cleanup|status)|core\.comment(char|string)|trailer\..+\.(command|cmd))$`)
	if procgroup.Ended(err).ExitedWith(1) {
		return cfg, true
	}
	if err != nil {
		return cfg, false
	}
	for _, entry := range strings.Split(strings.TrimSuffix(out, "\x00"), "\x00") {
		key, value, hasValue := strings.Cut(entry, "\n")
		switch key {
		case "commit.cleanup":
			if !hasValue {
				return cfg, false
			}
			cfg.cleanup = commitString{true, value}
		case "commit.status":
			if cfg.includeStatus, ok = gitBool(value, hasValue); !ok {
				return cfg, false
			}
		case "core.commentchar", "core.commentstring":
			switch {
			case !hasValue || value == "" || strings.Contains(value, "\n"):
				return cfg, false
			case strings.EqualFold(value, "auto"):
				cfg.comment, cfg.autoComment = "#", true
			default:
				cfg.comment, cfg.autoComment = value, false
			}
		default:
			cfg.trailerCommand = true
		}
	}
	return cfg, true
}

func gitBool(value string, hasValue bool) (b, ok bool) {
	if !hasValue {
		return true, true
	}
	if b, ok := gitBoolWord(value); ok {
		return b, true
	}
	n, err := strconv.Atoi(value)
	return n != 0, err == nil
}

func gitBoolWord(value string) (b, ok bool) {
	switch strings.ToLower(value) {
	case "true", "yes", "on":
		return true, true
	case "", "false", "no", "off":
		return false, true
	}
	return false, false
}

type gitPaths struct {
	top, prefix, merge, squash string
}

func (g gitReader) paths() (gitPaths, error) {
	out, err := g.output("", "rev-parse", "--path-format=absolute", "--show-toplevel", "--show-prefix", "--git-path", "MERGE_MSG", "--git-path", "SQUASH_MSG")
	if err != nil {
		return gitPaths{}, err
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 {
		return gitPaths{}, fmt.Errorf("git rev-parse printed %d lines, not 4", len(lines))
	}
	return gitPaths{top: lines[0], prefix: lines[1], merge: lines[2], squash: lines[3]}, nil
}

func (p gitPaths) cliPath(file string) string {
	switch {
	case filepath.IsAbs(file):
		return file
	case file == "-":
		return p.top + "/-"
	}
	return p.top + "/" + p.prefix + file
}

func (p gitPaths) configPath(file string) string {
	if filepath.IsAbs(file) {
		return file
	}
	return p.top + "/" + file
}
