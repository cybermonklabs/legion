package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/procgroup"
)

//go:embed leanreader/Reader.lean
var leanReaderSource []byte

const (
	leanToolchainUnsupported   = "lean_toolchain_not_supported"
	leanEnvironmentUnavailable = "lean_environment_unavailable"
	leanNotAModule             = "lean_not_a_module"
	leanBuildFailed            = "lean_build_failed"
	leanImportMissing          = "lean_import_missing"
	leanTimedOut               = "lean_timeout"
	leanReaderFailed           = "lean_reader_failed"
	leanDoesNotCompile         = "lean_does_not_compile"
	leanCustomCommandTheorem   = "lean_custom_command_theorem"
)

type leanSide struct {
	Count        *uint32
	Declarations []sideDeclaration
	Reason       string
}

type leanModuleOptions struct {
	File     string          `json:"file"`
	Module   *string         `json:"module"`
	Options  json.RawMessage `json:"options"`
	LeanPath []string        `json:"lean_path"`
}

type leanReadAnswer struct {
	Version      int     `json:"v"`
	File         string  `json:"file"`
	Module       string  `json:"module"`
	HeaderErrors *uint64 `json:"header_errors"`
	Errors       *uint64 `json:"errors"`
	ImportMillis *uint64 `json:"import_ms"`
	ElabMillis   *uint64 `json:"elab_ms"`
	Declarations []struct {
		Kind        string          `json:"kind"`
		Name        json.RawMessage `json:"name"`
		Const       string          `json:"const"`
		Count       *uint32         `json:"count"`
		SyntaxCount *uint32         `json:"syntax_count"`
	} `json:"declarations"`
	CustomCommandTheorems []string `json:"custom_command_theorems"`
}

type leanReadDiagnostic struct {
	Repository string          `json:"repository"`
	Commit     string          `json:"commit"`
	File       string          `json:"file"`
	Answer     json.RawMessage `json:"answer"`
}

func (e *leanEnv) readCommit(ctx context.Context, read *repoRead, c commitRead) (map[string]leanSide, error) {
	return e.readCommitWithEnvironment(ctx, read, c, e.resolve(ctx, read, c.Commit))
}

func (e *leanEnv) readCommitWithEnvironment(ctx context.Context, read *repoRead, c commitRead, resolved resolvedLeanEnv) (map[string]leanSide, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	sides := make(map[string]leanSide, len(c.Files))
	unknown := func(reason string) (map[string]leanSide, error) {
		for _, file := range c.Files {
			sides[file] = leanSide{Reason: reason}
		}
		return sides, nil
	}
	if len(c.Files) == 0 {
		return sides, nil
	}
	if resolved.reason != "" {
		return unknown(resolved.reason)
	}
	e.treeMu.Lock()
	defer e.treeMu.Unlock()
	buildCtx, stop := context.WithTimeout(ctx, leanBuildTimeout)
	defer stop()
	tree, err := e.treeAt(buildCtx, read, c, resolved)
	var modules map[string]leanModuleOptions
	if err == nil {
		modules, tree.options = tree.options, nil
		if modules == nil {
			modules, err = e.leanOptions(buildCtx, tree.dir, resolved.toolchain, c.Files)
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		if leanDiskError(err) {
			return nil, err
		}
		slog.WarnContext(ctx, "merge proofs: Lean environment unavailable", "repository", read.repo.name, "commit", c.Commit, "error", err)
		return unknown(leanFailureReason(buildCtx, leanEnvironmentUnavailable))
	}
	dir := tree.dir

	var targets []string
	seen := map[string]bool{}
	for _, file := range c.Files {
		options := modules[file]
		if options.Module == nil {
			sides[file] = leanSide{Reason: leanNotAModule}
			continue
		}
		target := leanDepsTarget(options)
		if !seen[target] {
			seen[target] = true
			targets = append(targets, target)
		}
	}
	if len(targets) == 0 {
		return sides, tree.markReady()
	}
	batchOut, batchErr := e.lakeBuild(buildCtx, dir, resolved.toolchain, targets...)
	if leanDiskError(batchErr) {
		return nil, batchErr
	}
	var ready []leanModuleOptions
	for _, file := range c.Files {
		options := modules[file]
		if options.Module == nil {
			continue
		}
		out, err := batchOut, batchErr
		if err != nil && len(targets) > 1 && buildCtx.Err() == nil {
			out, err = e.lakeBuild(buildCtx, dir, resolved.toolchain, leanDepsTarget(options))
		}
		if leanDiskError(err) {
			return nil, err
		}
		if err == nil {
			ready = append(ready, options)
			continue
		}
		reason := e.leanDependencyFailure(buildCtx, dir, resolved.toolchain, options, out)
		slog.WarnContext(ctx, "merge proofs: Lake did not prepare a file's imports", "repository", read.repo.name,
			"commit", c.Commit, "path", file, "reason", reason, "error", err)
		sides[file] = leanSide{Reason: reason}
	}
	buildFinished := buildCtx.Err() == nil
	stop()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	var readers sync.WaitGroup
	fileResults := make([]leanSide, len(ready))
	diagnostics := make([]json.RawMessage, len(ready))
	for i, options := range ready {
		select {
		case <-ctx.Done():
			readers.Wait()
			return nil, ctx.Err()
		case e.readerSlots <- struct{}{}:
			readers.Go(func() {
				defer func() { <-e.readerSlots }()
				fileResults[i], diagnostics[i] = e.readLeanFile(ctx, dir, resolved.toolchain, options)
			})
		}
	}
	readers.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for i, options := range ready {
		sides[options.File] = fileResults[i]
		if fileResults[i].Reason != "" {
			slog.WarnContext(ctx, "merge proofs: Lean read incomplete", "repository", read.repo.name, "commit", c.Commit,
				"path", options.File, "reason", fileResults[i].Reason)
		}
		if e.diagnostics != nil && diagnostics[i] != nil {
			diagnostic := leanReadDiagnostic{read.repo.name, c.Commit, options.File, diagnostics[i]}
			if err := e.diagnostics.Encode(diagnostic); err != nil {
				return nil, fmt.Errorf("write Lean reader diagnostics: %w", err)
			}
		}
	}
	if buildFinished {
		return sides, tree.markReady()
	}
	return sides, nil
}

func leanDepsTarget(options leanModuleOptions) string { return "/+" + *options.Module + ":deps" }

func (e *leanEnv) leanOptions(ctx context.Context, dir string, toolchain leanToolchain, files []string) (map[string]leanModuleOptions, error) {
	// Lean's interpreter needs Lake's native symbols to evaluate lakefile.lean.
	libLake := filepath.Join(toolchain.Dir, "lib", "lean", "libLake_shared.so")
	args := append([]string{"--load-dynlib=" + libLake, "--run", e.readerSource, "options", dir}, files...)
	out, err := e.leanCommand(ctx, dir, toolchain, "lean", nil, args...)
	if err != nil {
		return nil, err
	}
	options := make(map[string]leanModuleOptions, len(files))
	decoder := json.NewDecoder(bytes.NewReader(out))
	for _, file := range files {
		var line leanModuleOptions
		if err := decoder.Decode(&line); err != nil {
			return nil, fmt.Errorf("read Lake module options for %q: %w", file, err)
		}
		if line.File != file || line.LeanPath == nil || len(line.Options) == 0 || line.Options[0] != '{' ||
			(line.Module != nil && *line.Module == "") {
			return nil, fmt.Errorf("invalid Lake module options for %q", file)
		}
		options[file] = line
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected output after Lake module options")
	}
	return options, nil
}

func (e *leanEnv) readLeanFile(parent context.Context, dir string, toolchain leanToolchain, options leanModuleOptions) (leanSide, json.RawMessage) {
	ctx, cancel := context.WithTimeout(parent, e.readerTimeout)
	defer cancel()
	out, err := e.leanCommand(ctx, dir, toolchain, "lean", options.LeanPath,
		"--run", e.readerSource, "read", options.File, *options.Module, string(options.Options))
	if err != nil {
		return leanSide{Reason: leanFailureReason(ctx, leanReaderFailed)}, nil
	}
	var answer leanReadAnswer
	if err := json.Unmarshal(out, &answer); err != nil || answer.Version != 1 || answer.File != options.File ||
		answer.Module != *options.Module || answer.Errors == nil || answer.HeaderErrors == nil ||
		answer.ImportMillis == nil || answer.ElabMillis == nil || answer.Declarations == nil || answer.CustomCommandTheorems == nil {
		return leanSide{Reason: leanReaderFailed}, nil
	}
	if *answer.HeaderErrors > 0 || *answer.Errors > 0 {
		reason := leanDoesNotCompile
		if *answer.HeaderErrors > 0 {
			if e.missingLeanObject(ctx, dir, toolchain, options) {
				reason = leanImportMissing
			}
			reason = leanFailureReason(ctx, reason)
		}
		return leanSide{Reason: reason}, out
	}
	if len(answer.CustomCommandTheorems) > 0 {
		return leanSide{Reason: leanCustomCommandTheorem}, out
	}
	var total uint64
	var result leanSide
	for _, decl := range answer.Declarations {
		var name *string
		if decl.Kind == "" || decl.Const == "" || decl.Count == nil || decl.SyntaxCount == nil || json.Unmarshal(decl.Name, &name) != nil {
			return leanSide{Reason: leanReaderFailed}, nil
		}
		total += uint64(*decl.Count)
		if total > math.MaxUint32 {
			return leanSide{Reason: leanReaderFailed}, nil
		}
		result.Declarations = append(result.Declarations, sideDeclaration{Kind: decl.Kind, Name: name, Count: *decl.Count})
	}
	count := uint32(total)
	result.Count = &count
	return result, out
}

func (e *leanEnv) missingLeanObject(ctx context.Context, dir string, toolchain leanToolchain, options leanModuleOptions) bool {
	out, err := e.leanCommand(ctx, dir, toolchain, "lean", options.LeanPath, "--deps", options.File)
	if err != nil {
		return strings.Contains(err.Error(), "unknown module prefix '")
	}
	for line := range strings.Lines(string(out)) {
		file := strings.TrimSuffix(line, "\n")
		if !filepath.IsAbs(file) {
			file = filepath.Join(dir, file)
		}
		if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

func (e *leanEnv) leanDependencyFailure(ctx context.Context, dir string, toolchain leanToolchain, options leanModuleOptions, lakeOutput []byte) string {
	if ctx.Err() != nil {
		return leanFailureReason(ctx, leanBuildFailed)
	}
	out, err := e.leanCommand(ctx, dir, toolchain, "lean", nil, "--deps-json", options.File)
	var headers struct {
		Imports []struct {
			Result *struct {
				Imports []struct {
					Module string `json:"module"`
				} `json:"imports"`
			}
			Errors []string `json:"errors"`
		} `json:"imports"`
	}
	if err != nil || json.Unmarshal(out, &headers) != nil || len(headers.Imports) != 1 {
		return leanFailureReason(ctx, leanBuildFailed)
	}
	header := headers.Imports[0]
	if header.Result == nil {
		for _, detail := range header.Errors {
			if strings.HasPrefix(detail, options.File+":") {
				return leanDoesNotCompile
			}
		}
		return leanBuildFailed
	}
	missing := map[string]bool{}
	var noFile bool
	for line := range strings.Lines(string(lakeOutput)) {
		if noFile {
			if file, ok := strings.CutPrefix(strings.TrimSpace(line), "file: "); ok && filepath.Ext(file) == ".lean" {
				missing[filepath.ToSlash(file)] = true
			}
		}
		noFile = strings.HasPrefix(line, "error: no such file or directory (error code: ")
	}
	for _, imp := range header.Result.Imports {
		file := strings.ReplaceAll(imp.Module, ".", "/") + ".lean"
		for candidate := range missing {
			if candidate == file || strings.HasSuffix(candidate, "/"+file) {
				return leanImportMissing
			}
		}
	}
	return leanBuildFailed
}

func leanFailureReason(ctx context.Context, otherwise string) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return leanTimedOut
	}
	return otherwise
}

func (e *leanEnv) lakeBuild(ctx context.Context, dir string, toolchain leanToolchain, targets ...string) ([]byte, error) {
	out, err := e.leanCommand(ctx, dir, toolchain, "lake", nil,
		append([]string{"build", "--no-ansi", "--no-cache", "--rehash"}, targets...)...)
	if err != nil {
		err = errors.Join(err, reportedLakeDiskError(out))
	}
	return out, err
}

func reportedLakeDiskError(output []byte) error {
	for line := range strings.Lines(string(output)) {
		diagnostic, ok := strings.CutPrefix(strings.TrimSpace(line), "error: ")
		if !ok {
			diagnostic, ok = strings.CutPrefix(diagnostic, "uncaught exception: ")
		}
		if !ok {
			continue
		}
		// Lean formats ENOSPC as resourceExhausted, EIO as hardwareFault,
		// and EDQUOT using libuv's unknown error description.
		switch diagnostic {
		case fmt.Sprintf("resource exhausted (error code: %d, no space left on device)", syscall.ENOSPC):
			return syscall.ENOSPC
		case fmt.Sprintf("hardware fault (error code: %d)", syscall.EIO):
			return syscall.EIO
		case fmt.Sprintf("unknown system error -%d (error code: %d)", syscall.EDQUOT, syscall.EDQUOT):
			return syscall.EDQUOT
		}
	}
	return nil
}

func (e *leanEnv) checkRestoredLean(ctx context.Context, read *repoRead, tree *leanTree, target string, resolved resolvedLeanEnv) error {
	out, err := e.lakeBuild(ctx, tree.dir, resolved.toolchain, append([]string{"--no-build"}, resolved.entry.Libraries...)...)
	if err == nil {
		return nil
	}
	var exited *exec.ExitError
	if tree.commit == target || !errors.As(err, &exited) || exited.ExitCode() != 3 {
		return err
	}
	changed, diffErr := e.git.gitOutput(ctx, read.dir, "diff", "--no-renames", "--name-only", "-z", tree.commit, target, "--", "*.lean")
	if diffErr != nil {
		return errors.Join(err, diffErr)
	}
	files := strings.Split(strings.TrimSuffix(string(changed), "\x00"), "\x00")
	files = slices.DeleteFunc(files, func(file string) bool { return file == "" })
	modules, optionsErr := e.leanOptions(ctx, tree.dir, resolved.toolchain, files)
	if optionsErr != nil {
		return errors.Join(err, optionsErr)
	}
	allowed := map[string]bool{}
	for _, options := range modules {
		if options.Module != nil {
			allowed[*options.Module] = true
		}
	}
	return validateStaleLeanTargets(out, allowed, err)
}

func validateStaleLeanTargets(out []byte, allowed map[string]bool, buildErr error) error {
	const heading = "Some required targets logged failures:\n"
	const stale = "error: target is out-of-date and needs to be rebuilt"
	log, calls, ok := strings.Cut(string(out), heading)
	if !ok {
		return buildErr
	}
	var errorsSeen int
	for line := range strings.Lines(log) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "error:") {
			if line != stale {
				return buildErr
			}
			errorsSeen++
		}
	}
	var targets int
	for line := range strings.Lines(calls) {
		module, ok := strings.CutPrefix(strings.TrimSpace(line), "- ")
		if !ok || !allowed[module] {
			return buildErr
		}
		targets++
	}
	if targets == 0 || targets != errorsSeen {
		return buildErr
	}
	return nil
}

func (e *leanEnv) leanCommand(ctx context.Context, dir string, toolchain leanToolchain, name string, searchPath []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, toolchain.executable(name), args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + filepath.Join(toolchain.Dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + e.work, "TMPDIR=" + e.work, "ELAN_TOOLCHAIN=" + toolchain.Pin,
		"LEAN_PATH=" + strings.Join(searchPath, string(os.PathListSeparator)),
	}
	procgroup.Prepare(cmd)
	cmd.WaitDelay = time.Second
	if name == "lake" {
		out, err := cmd.CombinedOutput()
		if err != nil {
			return out, fmt.Errorf("Lake build: %w: %s", err, leanCommandDetail(out))
		}
		return out, nil
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("Lean %s: %w: %s", args[0], err, leanCommandDetail(stderr.Bytes()))
	}
	return out, nil
}

func leanCommandDetail(output []byte) string {
	if len(output) > errorLimit {
		output = output[len(output)-errorLimit:]
	}
	return string(bytes.TrimSpace(output))
}
