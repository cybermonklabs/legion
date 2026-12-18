package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// neededSet matches replay.Needed's serialized JSON shape. Unknown fields such
// as Pairs are tolerated and ignored.
type neededSet struct {
	Repo  string       `json:"Repo"`
	Bases []neededBase `json:"Bases"`
}

type neededBase struct {
	Base      string               `json:"Base"`
	Questions []conflicts.Question `json:"Questions"`
}

// isFullSHA is whether s is a whole commit id: 40 lowercase hex digits in a repository whose
// objects GitHub names in SHA-1, 64 in one it names in SHA-256.
func isFullSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// loadQuestions reads a plain or gzipped JSON file in replay.Needed shape and
// validates its repository name and every commit SHA without echoing any SHA in
// returned errors.
func loadQuestions(path, repoFlag string) (neededSet, int64, error) {
	if repoFlag != "" {
		if err := conflicts.CheckRepo(repoFlag); err != nil {
			return neededSet{}, 0, fmt.Errorf("invalid --repo: %w", err)
		}
	}

	f, err := os.Open(path)
	if err != nil {
		return neededSet{}, 0, fmt.Errorf("open questions file: %w", err)
	}
	defer f.Close()

	var fileBytes int64
	if info, err := f.Stat(); err == nil {
		fileBytes = info.Size()
	}

	br := bufio.NewReader(f)
	magic, peekErr := br.Peek(2)
	isGzip := (peekErr == nil && len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b) ||
		strings.HasSuffix(strings.ToLower(path), ".gz")

	var reader io.Reader = br
	if isGzip {
		gz, err := gzip.NewReader(br)
		if err != nil {
			return neededSet{}, 0, fmt.Errorf("open gzip questions stream: %w", err)
		}
		defer gz.Close()
		reader = gz
	}

	var needed neededSet
	dec := json.NewDecoder(reader)
	if err := dec.Decode(&needed); err != nil {
		return neededSet{}, 0, fmt.Errorf("decode questions JSON: %w", err)
	}

	if err := conflicts.CheckRepo(needed.Repo); err != nil {
		return neededSet{}, 0, fmt.Errorf("invalid questions repo: %w", err)
	}
	if repoFlag != "" && repoFlag != needed.Repo {
		return neededSet{}, 0, fmt.Errorf("--repo %q does not match questions repo %q", repoFlag, needed.Repo)
	}
	if len(needed.Bases) == 0 {
		return neededSet{}, 0, errors.New("questions file contains no bases")
	}

	for i, b := range needed.Bases {
		if !isFullSHA(b.Base) {
			return neededSet{}, 0, fmt.Errorf("bases[%d].base is not a 40-char lowercase hex commit SHA", i)
		}
		for j, q := range b.Questions {
			if !isFullSHA(q.Head) {
				return neededSet{}, 0, fmt.Errorf("bases[%d].questions[%d].head is not a 40-char lowercase hex commit SHA", i, j)
			}
			if !isFullSHA(q.Protected) {
				return neededSet{}, 0, fmt.Errorf("bases[%d].questions[%d].protected is not a 40-char lowercase hex commit SHA", i, j)
			}
			if q.Below != "" && !isFullSHA(q.Below) {
				return neededSet{}, 0, fmt.Errorf("bases[%d].questions[%d].below is not a 40-char lowercase hex commit SHA", i, j)
			}
		}
	}

	return needed, fileBytes, nil
}

// readOnlyOrigin serves an existing local git clone (bare, regular, or worktree)
// through a temporary bare repository whose objects/info/alternates points to
// the clone's resolved common objects directory. The source clone is never
// modified.
type readOnlyOrigin struct {
	root string
	url  string
}

func (o *readOnlyOrigin) close() {
	if o != nil && o.root != "" {
		_ = os.RemoveAll(o.root)
	}
}

func setupReadOnlyOrigin(ctx context.Context, gitPath, repo string) (*readOnlyOrigin, error) {
	if err := conflicts.CheckRepo(repo); err != nil {
		return nil, fmt.Errorf("invalid repo for origin: %w", err)
	}
	absGit, err := filepath.Abs(gitPath)
	if err != nil {
		return nil, fmt.Errorf("resolve --git path: %w", err)
	}
	info, err := os.Stat(absGit)
	if err != nil {
		return nil, errors.New("--git path does not exist or is unreadable")
	}
	if !info.IsDir() {
		return nil, errors.New("--git path must be a directory")
	}

	root, err := os.MkdirTemp("", "mwr-origin-*")
	if err != nil {
		return nil, fmt.Errorf("create temporary origin dir: %w", err)
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			_ = os.RemoveAll(root)
		}
	}()

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve temporary origin dir: %w", err)
	}
	homeDir := filepath.Join(absRoot, "home")
	serverDir := filepath.Join(absRoot, "server")
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, fmt.Errorf("create temporary git home: %w", err)
	}

	commonOut, err := runIsolatedGit(ctx, absGit, homeDir, "rev-parse", "--git-common-dir")
	if err != nil {
		return nil, errors.New("resolve --git common directory: git rev-parse failed")
	}
	commonDir := strings.TrimSpace(string(commonOut))
	if commonDir == "" {
		return nil, errors.New("resolve --git common directory: empty result")
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(absGit, commonDir)
	}
	commonDir = filepath.Clean(commonDir)

	objectsDir := filepath.Join(commonDir, "objects")
	if resolved, err := filepath.EvalSymlinks(objectsDir); err == nil {
		objectsDir = resolved
	}
	objInfo, err := os.Stat(objectsDir)
	if err != nil || !objInfo.IsDir() {
		return nil, errors.New("resolved --git objects directory does not exist")
	}

	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return nil, errors.New("invalid repo format")
	}
	bareDir := filepath.Join(serverDir, owner, name+".git")
	if err := os.MkdirAll(filepath.Dir(bareDir), 0o700); err != nil {
		return nil, fmt.Errorf("create temporary origin repo dir: %w", err)
	}
	if _, err := runIsolatedGit(ctx, serverDir, homeDir, "init", "--quiet", "--bare", bareDir); err != nil {
		return nil, errors.New("initialize temporary bare origin: git init failed")
	}
	if _, err := runIsolatedGit(ctx, bareDir, homeDir, "config", "uploadpack.allowFilter", "true"); err != nil {
		return nil, errors.New("configure temporary bare origin allowFilter: git config failed")
	}
	if _, err := runIsolatedGit(ctx, bareDir, homeDir, "config", "uploadpack.allowAnySHA1InWant", "true"); err != nil {
		return nil, errors.New("configure temporary bare origin allowAnySHA1InWant: git config failed")
	}

	infoDir := filepath.Join(bareDir, "objects", "info")
	if err := os.MkdirAll(infoDir, 0o700); err != nil {
		return nil, fmt.Errorf("create temporary origin alternates dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(infoDir, "alternates"), []byte(objectsDir+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("write temporary origin alternates: %w", err)
	}

	cleanupOnErr = false
	return &readOnlyOrigin{
		root: absRoot,
		url:  "file://" + serverDir,
	}, nil
}

func runIsolatedGit(ctx context.Context, dir, homeDir string, args ...string) ([]byte, error) {
	fullArgs := append([]string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "core.attributesFile=/dev/null",
		"-c", "safe.directory=*",
	}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Dir = dir
	cmd.Env = []string{
		"HOME=" + homeDir,
		"XDG_CONFIG_HOME=" + homeDir,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ATTR_NOSYSTEM=1",
		"LC_ALL=C",
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

// writeJSONFile marshals v with indentation and writes it to path, creating
// parent directories as needed.
func writeJSONFile(path string, v any) (int, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return 0, fmt.Errorf("encode output JSON: %w", err)
	}
	data = append(data, '\n')
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return 0, fmt.Errorf("create output directory: %w", err)
		}
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return 0, fmt.Errorf("write output file: %w", err)
	}
	return len(data), nil
}
