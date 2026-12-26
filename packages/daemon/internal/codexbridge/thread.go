package codexbridge

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var threadIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type threadMarker struct {
	ThreadID       string `json:"threadId"`
	TranscriptPath string `json:"transcriptPath"`
}

func (b *bridge) openThread(ctx context.Context, cfg Config) error {
	home := shimwire.EnvValue(cfg.Env, "CODEX_HOME")
	if !filepath.IsAbs(home) || !filepath.IsAbs(cfg.ThreadFile) {
		return errors.New("CODEX_HOME and LEGION_CODEX_THREAD_FILE must both be absolute")
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return fmt.Errorf("open the private Codex home: %w", err)
	}
	defer root.Close()
	markerPath, err := withinHome(home, cfg.ThreadFile)
	if err != nil {
		return fmt.Errorf("the Codex thread marker: %w", err)
	}
	kept, err := resumeThread(cfg, root, markerPath, home)
	if err != nil {
		return err
	}
	if _, err := b.callStartup(ctx, "initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "legion", "version": "1"},
		"capabilities": map[string]bool{"experimentalApi": true},
	}); err != nil {
		return err
	}
	if err := b.sendNative("initialized", 0, nil); err != nil {
		return err
	}
	if cfg.Marketplace != "" {
		if err := b.installEnvoy(ctx, root, home, cfg.Marketplace, cfg.Dir); err != nil {
			return err
		}
	}
	method := "thread/start"
	params := map[string]any{"cwd": cfg.Dir}
	if kept.ThreadID != "" {
		method = "thread/resume"
		params = map[string]any{"threadId": kept.ThreadID, "path": kept.TranscriptPath, "excludeTurns": true}
	}
	data, err := b.callStartup(ctx, method, params)
	if err != nil {
		return err
	}
	var opened struct {
		Thread struct {
			ID   string `json:"id"`
			Path string `json:"path"`
		} `json:"thread"`
		Cwd string `json:"cwd"`
	}
	if err := json.Unmarshal(data, &opened); err != nil {
		return fmt.Errorf("Codex %s returned malformed thread metadata", method)
	}
	marker := threadMarker{ThreadID: opened.Thread.ID, TranscriptPath: opened.Thread.Path}
	if kept.ThreadID != "" && marker.ThreadID != kept.ThreadID {
		return errors.New("Codex returned a different thread than the requested resume")
	}
	if err := marker.validate(home); err != nil {
		return fmt.Errorf("Codex %s returned an invalid thread binding: %w", method, err)
	}
	if kept.TranscriptPath != "" && filepath.Clean(marker.TranscriptPath) != filepath.Clean(kept.TranscriptPath) {
		return errors.New("Codex resumed a different transcript than the launch marker")
	}
	if kept.ThreadID == "" {
		// Naming the thread makes Codex persist its rollout before the first turn.
		name := "Legion implementer"
		if issue := shimwire.EnvValue(cfg.Env, "LEGION_ISSUE"); issue != "" {
			name += " · " + issue
		}
		if _, err := b.callStartup(ctx, "thread/name/set", map[string]string{"threadId": marker.ThreadID, "name": name}); err != nil {
			return err
		}
	}
	if err := openTranscript(root, home, marker.TranscriptPath); err != nil {
		return fmt.Errorf("verify the native Codex transcript before registration: %w", err)
	}
	if err := writeThreadMarker(root, markerPath, marker); err != nil {
		return fmt.Errorf("write the Codex thread marker: %w", err)
	}
	b.threadID = marker.ThreadID
	b.cwd = cfg.Dir
	b.issueWorkspace = shimwire.EnvValue(cfg.Env, "LEGION_WORKSPACE")
	if b.issueWorkspace == "" {
		b.issueWorkspace = cfg.Dir
	}
	if filepath.IsAbs(opened.Cwd) {
		b.cwd = opened.Cwd
	}
	return nil
}

func resumeThread(cfg Config, root *os.Root, currentPath, home string) (threadMarker, error) {
	current, err := readThreadMarker(root, currentPath, home)
	if err != nil {
		return threadMarker{}, err
	}
	if current.ThreadID != "" {
		return threadMarker{}, errors.New("this Codex launch already has a native thread marker")
	}
	if cfg.ResumeMarker == "" && cfg.ResumeThreadID == "" && cfg.ResumeTranscript == "" {
		return threadMarker{}, nil
	}
	if cfg.ResumeMarker == "" || cfg.ResumeThreadID == "" || cfg.ResumeTranscript == "" {
		return threadMarker{}, errors.New("Codex resume requires the original marker, thread UUID, and transcript path")
	}
	originalPath, err := withinHome(home, cfg.ResumeMarker)
	if err != nil {
		return threadMarker{}, fmt.Errorf("the original Codex thread marker: %w", err)
	}
	kept, err := readThreadMarker(root, originalPath, home)
	if err != nil {
		return threadMarker{}, err
	}
	if cfg.ResumeThreadID != kept.ThreadID || cfg.ResumeTranscript != kept.TranscriptPath {
		return threadMarker{}, errors.New("the requested Codex resume differs from the original native thread marker")
	}
	if err := openTranscript(root, home, kept.TranscriptPath); err != nil {
		return threadMarker{}, fmt.Errorf("read the recorded Codex transcript before resume: %w", err)
	}
	return kept, nil
}

func (m threadMarker) validate(home string) error {
	if !threadIDPattern.MatchString(m.ThreadID) || !filepath.IsAbs(m.TranscriptPath) {
		return errors.New("expected a native thread UUID and an absolute transcript path")
	}
	rel, err := filepath.Rel(filepath.Join(home, "sessions"), m.TranscriptPath)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return errors.New("the transcript is outside the launch's Codex sessions directory")
	}
	return nil
}

func withinHome(home, path string) (string, error) {
	rel, err := filepath.Rel(home, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return "", errors.New("the path must be within CODEX_HOME")
	}
	return rel, nil
}

func openTranscript(root *os.Root, home, path string) error {
	rel, err := withinHome(home, path)
	if err != nil {
		return err
	}
	file, err := root.Open(rel)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("the native transcript must be a nonempty regular file")
	}
	return nil
}

func readThreadMarker(root *os.Root, path, home string) (threadMarker, error) {
	var marker threadMarker
	info, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return marker, nil
	}
	if err != nil {
		return marker, fmt.Errorf("inspect the Codex thread marker: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return marker, errors.New("the Codex thread marker must be a regular mode-0600 file")
	}
	data, err := root.ReadFile(path)
	if err != nil {
		return marker, fmt.Errorf("read the Codex thread marker: %w", err)
	}
	if err := json.Unmarshal(data, &marker); err != nil {
		return marker, errors.New("the Codex thread marker is malformed")
	}
	if err := marker.validate(home); err != nil {
		return marker, fmt.Errorf("the Codex thread marker is invalid: %w", err)
	}
	return marker, nil
}

func writeThreadMarker(root *os.Root, path string, marker threadMarker) error {
	dir := filepath.Dir(path)
	temp := filepath.Join(dir, ".codex-thread-"+rand.Text())
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	defer file.Close()
	if err := json.NewEncoder(file).Encode(marker); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := root.Rename(temp, path); err != nil {
		return err
	}
	parent, err := root.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

func taskDirectory(message string) (branch, dir string) {
	line, _, _ := strings.Cut(message, "\n")
	if !strings.HasPrefix(line, "Working copy: branch legion/") {
		return "", ""
	}
	branch, dir, ok := strings.Cut(strings.TrimPrefix(line, "Working copy: branch "), ", directory ")
	if !ok || !strings.HasSuffix(dir, ".") {
		return "", ""
	}
	return branch, strings.TrimSuffix(dir, ".")
}
