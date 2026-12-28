package codexbridge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var threadIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type threadMarker struct {
	ThreadID       string `json:"threadId"`
	TranscriptPath string `json:"transcriptPath"`
}

const (
	freshGenerationEnv = "LEGION_CODEX_FRESH_GENERATION"
	launchLockFDEnv    = "LEGION_CODEX_LAUNCH_LOCK_FD"
	launchLockName     = ".native-launch.lock"
	openingMarker      = "thread-opening.json"
)

func prepareNativeLaunch(cfg *Config) (lock *os.File, err error) {
	fresh := shimwire.EnvValue(cfg.Env, freshGenerationEnv)
	if fresh == "" {
		if shimwire.EnvValue(cfg.Env, "LEGION_ROLE") == "" {
			return nil, nil
		}
		fresh = "0"
	}
	home := shimwire.EnvValue(cfg.Env, "CODEX_HOME")
	homeGeneration := launchGeneration(filepath.Base(home))
	marker := filepath.Base(cfg.ThreadFile)
	generation := launchGeneration(strings.TrimSuffix(strings.TrimPrefix(marker, "thread-"), ".json"))
	if homeGeneration == 0 || generation < homeGeneration || !filepath.IsAbs(home) || home != filepath.Clean(home) ||
		cfg.ThreadFile != filepath.Join(home, fmt.Sprintf("thread-%d.json", generation)) {
		return nil, errors.New("a managed Codex launch needs its generation's home and thread marker paths")
	}
	freshGeneration, err := strconv.ParseUint(fresh, 10, 64)
	if err != nil || freshGeneration > homeGeneration || fresh != strconv.FormatUint(freshGeneration, 10) {
		return nil, errors.New("the Codex launch's fresh session generation is invalid")
	}
	claimHome, err := os.OpenRoot(filepath.Dir(home))
	if err != nil {
		return nil, fmt.Errorf("open the Codex claim home: %w", err)
	}
	defer claimHome.Close()
	owned, err := takeNativeLaunchLock(claimHome, shimwire.EnvValue(cfg.Env, launchLockFDEnv))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = owned.Close()
		}
	}()
	if cfg.ResumeMarker != "" || cfg.ResumeThreadID != "" || cfg.ResumeTranscript != "" {
		return owned, nil
	}
	if err := refuseUnrecordedLegacyLaunch(claimHome, filepath.Base(home), freshGeneration, generation); err != nil {
		return nil, err
	}
	cfg.nativeOrigin = "thread-" + filepath.Base(home) + ".json"
	root, err := claimHome.OpenRoot(filepath.Base(home))
	if err != nil {
		return nil, fmt.Errorf("open the authorized Codex home: %w", err)
	}
	defer root.Close()
	cfg.recoveredThread, err = recoverNativeThread(root, home, cfg.nativeOrigin)
	if err != nil {
		return nil, err
	}
	return owned, nil
}

func launchGeneration(name string) uint64 {
	generation, err := strconv.ParseUint(name, 10, 64)
	if err != nil || name != strconv.FormatUint(generation, 10) {
		return 0
	}
	return generation
}

func takeNativeLaunchLock(root *os.Root, inherited string) (*os.File, error) {
	var lock *os.File
	if inherited != "" {
		if inherited != "9" {
			return nil, errors.New("the inherited Codex launch lock must be on file descriptor 9")
		}
		lock = os.NewFile(9, launchLockName)
		syscall.CloseOnExec(9)
	} else {
		file, err := root.OpenFile(launchLockName, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, fmt.Errorf("open the Codex launch lock: %w", err)
		}
		lock = file
	}
	opened, openErr := lock.Stat()
	named, nameErr := root.Lstat(launchLockName)
	if err := errors.Join(openErr, nameErr); err != nil {
		lock.Close()
		return nil, fmt.Errorf("inspect the Codex launch lock: %w", err)
	}
	if !named.Mode().IsRegular() || named.Mode().Perm() != 0o600 || !os.SameFile(opened, named) {
		lock.Close()
		return nil, errors.New("the Codex launch lock must be the claim's mode-0600 regular file")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errors.New("another native Codex process still holds this claim")
		}
		return nil, fmt.Errorf("lock the Codex claim for launch: %w", err)
	}
	return lock, nil
}

func refuseUnrecordedLegacyLaunch(root *os.Root, home string, freshGeneration, generation uint64) error {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return fmt.Errorf("read the Codex claim's legacy homes: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		prior := launchGeneration(name)
		if name == home || prior == 0 || prior < freshGeneration || prior > generation {
			continue
		}
		for _, path := range []string{filepath.Join(name, "sessions"), filepath.Join(name, "thread-"+name+".json")} {
			if _, err := root.Lstat(path); errors.Is(err, os.ErrNotExist) {
				continue
			} else if err != nil {
				return fmt.Errorf("inspect the Codex claim's legacy launch: %w", err)
			}
			return errors.New("this Codex claim has native data outside its authorized home; request a fresh session to open another")
		}
	}
	return nil
}

func recoverNativeThread(root *os.Root, home, origin string) (threadMarker, error) {
	established, err := readThreadMarker(root, origin, home)
	if err != nil {
		return threadMarker{}, err
	}
	pending, err := readThreadMarker(root, openingMarker, home)
	if err != nil {
		return threadMarker{}, err
	}
	if established.ThreadID != "" {
		if pending.ThreadID != "" && pending != established {
			return threadMarker{}, errors.New("the Codex origin and opening markers name different native threads")
		}
		_, err := recoverRollout(root, home, established, false)
		return established, err
	}
	if pending.ThreadID != "" {
		kept, err := recoverRollout(root, home, pending, true)
		if kept {
			return pending, nil
		}
		if err != nil {
			return threadMarker{}, err
		}
	}
	return threadMarker{}, requireEmptySessions(root, "")
}

func recoverRollout(root *os.Root, home string, marker threadMarker, opening bool) (bool, error) {
	rel, err := withinHome(home, marker.TranscriptPath)
	if err != nil {
		return false, err
	}
	base := filepath.Base(rel)
	if !strings.HasPrefix(base, "rollout-") || !strings.HasSuffix(base, "-"+marker.ThreadID+".jsonl") {
		return false, errors.New("the recovered Codex rollout filename does not match the recorded thread UUID")
	}
	file, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if opening && errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open the recovered Codex rollout: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("the recovered Codex rollout must be a regular file")
	}
	const headerLimit = 64 << 10
	line, readErr := bufio.NewReaderSize(file, headerLimit).ReadSlice('\n')
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return false, fmt.Errorf("read the recovered Codex rollout header: %w", readErr)
	}
	var meta struct {
		Type    string `json:"type"`
		Payload struct {
			ID string `json:"id"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(line, &meta); err == nil && meta.Type == "session_meta" && meta.Payload.ID == marker.ThreadID {
		return true, nil
	}
	if opening && errors.Is(readErr, io.EOF) && interruptedOpeningHeader(line, marker.ThreadID) {
		return false, saveInterruptedRollout(root, rel, info)
	}
	return false, errors.New("the recovered Codex rollout header does not name the recorded thread UUID")
}

func interruptedOpeningHeader(line []byte, threadID string) bool {
	if len(line) == 0 {
		return true
	}
	var record json.RawMessage
	if err := json.NewDecoder(bytes.NewReader(line)).Decode(&record); !errors.Is(err, io.ErrUnexpectedEOF) {
		return false
	}

	// Codex writes one serialized session_meta line, starting with its UTC timestamp and the root thread's IDs.
	const prefix = `{"timestamp":"`
	const timestamp = "2006-01-02T15:04:05.000Z"
	text := string(line)
	if strings.HasPrefix(prefix, text) {
		return true
	}
	stamp, ok := strings.CutPrefix(text, prefix)
	if !ok {
		return false
	}
	for i := range min(len(stamp), len(timestamp)) {
		if c := timestamp[i]; c >= '0' && c <= '9' {
			if stamp[i] < '0' || stamp[i] > '9' {
				return false
			}
		} else if stamp[i] != c {
			return false
		}
	}
	if len(stamp) < len(timestamp) {
		return true
	}
	if _, err := time.Parse(timestamp, stamp[:len(timestamp)]); err != nil {
		return false
	}
	tail := stamp[len(timestamp):]
	for _, ordinal := range []string{"", `,"ordinal":0`} {
		header := `"` + ordinal + `,"type":"session_meta","payload":{"session_id":"` + threadID + `","id":"` + threadID + `"`
		if strings.HasPrefix(header, tail) || strings.HasPrefix(tail, header+",") || strings.HasPrefix(tail, header+"}") {
			return true
		}
	}
	return false
}

func saveInterruptedRollout(root *os.Root, rel string, opened os.FileInfo) error {
	if err := requireEmptySessions(root, rel); err != nil {
		return err
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return fmt.Errorf("inspect the Codex home before saving an interrupted rollout: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "archived_sessions" || name != openingMarker && strings.HasPrefix(name, "thread-") && strings.HasSuffix(name, ".json") {
			return errors.New("the Codex home holds other session data alongside its interrupted opening rollout")
		}
	}
	if opened.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("the interrupted Codex rollout has another filesystem link")
	}
	archive := ".interrupted-rollout-" + rand.Text()
	if err := root.Mkdir(archive, 0o700); err != nil {
		return fmt.Errorf("create a private archive for the interrupted Codex rollout: %w", err)
	}
	current, err := root.Lstat(rel)
	if err != nil {
		return fmt.Errorf("recheck the interrupted Codex rollout: %w", err)
	}
	if !os.SameFile(opened, current) || opened.Size() != current.Size() || opened.ModTime() != current.ModTime() ||
		current.Sys().(*syscall.Stat_t).Nlink != 1 {
		return errors.New("the interrupted Codex rollout changed during recovery")
	}
	if err := root.Rename(rel, filepath.Join(archive, filepath.Base(rel))); err != nil {
		return fmt.Errorf("preserve the interrupted Codex rollout: %w", err)
	}
	for _, dir := range []string{archive, filepath.Dir(rel), "."} {
		if err := syncThreadDirectory(root, dir); err != nil {
			return fmt.Errorf("save the interrupted Codex rollout archive: %w", err)
		}
	}
	return nil
}

func requireEmptySessions(root *os.Root, interrupted string) error {
	if _, err := root.Lstat("sessions"); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect Codex session data: %w", err)
	}
	entries := 0
	return fs.WalkDir(root.FS(), "sessions", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("inspect Codex session data: %w", err)
		}
		if path == interrupted && entry.Type().IsRegular() {
			return nil
		}
		entries++
		if !entry.IsDir() || entries > 128 || strings.Count(path, "/") > 3 {
			return errors.New("the Codex home may hold native session data without a recoverable binding")
		}
		return nil
	})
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
	if cfg.recoveredThread.ThreadID != "" {
		kept = cfg.recoveredThread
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
	if cfg.dispatch != nil {
		if err := b.checkWorkerDispatch(ctx, cfg.dispatch, cfg.Dir); err != nil {
			return fmt.Errorf("verify Dispatch policy before opening the Codex thread: %w", err)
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
	if cfg.dispatch != nil {
		if !filepath.IsAbs(opened.Cwd) {
			return errors.New("the managed Codex thread did not return an absolute working directory")
		}
		if err := b.checkWorkerDispatch(ctx, cfg.dispatch, opened.Cwd); err != nil {
			return fmt.Errorf("verify Dispatch policy for the opened Codex thread: %w", err)
		}
	}
	if kept.ThreadID == "" {
		if cfg.nativeOrigin != "" {
			if err := writeNativeState(root, openingMarker, marker); err != nil {
				return fmt.Errorf("record the opening Codex thread before persisting its rollout: %w", err)
			}
		}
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
	if cfg.nativeOrigin != "" && cfg.nativeOrigin != markerPath {
		origin, err := readThreadMarker(root, cfg.nativeOrigin, home)
		if err != nil {
			return err
		}
		switch {
		case origin.ThreadID == "":
			if err := writeNativeState(root, cfg.nativeOrigin, marker); err != nil {
				return fmt.Errorf("write the original Codex thread marker: %w", err)
			}
		case origin != marker:
			return errors.New("the original Codex thread marker names a different native binding")
		}
	}
	if cfg.dispatch != nil {
		if err := cfg.dispatch.publish(marker.ThreadID); err != nil {
			return fmt.Errorf("publish the Codex worker Dispatch proof: %w", err)
		}
	}
	if err := writeNativeState(root, markerPath, marker); err != nil {
		return fmt.Errorf("write the Codex thread marker: %w", err)
	}
	b.threadID = marker.ThreadID
	b.home = home
	b.launchGeneration = launchGeneration(shimwire.EnvValue(cfg.Env, "LEGION_GENERATION"))
	b.updateMarkPath = filepath.Join(markerPath+".update", "update-answered")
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

func (b *bridge) recordRelayConsumption(clientID string) error {
	if !threadIDPattern.MatchString(clientID) || clientID[14] != '7' {
		return nil
	}
	root, err := os.OpenRoot(b.home)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := filepath.Join(".legion-phase-news", b.threadID)
	receipt, err := root.Lstat(filepath.Join(dir, clientID+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !receipt.Mode().IsRegular() || receipt.Mode().Perm() != 0o600 {
		return errors.New("the Codex relay receipt must be a regular mode-0600 file")
	}
	consumed := filepath.Join(dir, clientID+".consumed.json")
	if _, err := root.Lstat(consumed); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	updateMark, err := readPrivatePhaseText(root, b.updateMarkPath)
	if err != nil {
		return err
	}
	fence, err := readPrivatePhaseText(root, filepath.Join(dir, "wait-declaration-sequence"))
	if err != nil {
		return err
	}
	var declarationSequence uint64
	if fence != "" {
		declarationSequence, err = strconv.ParseUint(fence, 10, 53)
		if err != nil || declarationSequence == 0 {
			return errors.New("the Codex wait declaration fence is not a positive sequence")
		}
	}
	var observedWaitID string
	if declarationSequence == 0 && b.launchGeneration != 0 {
		observedWaitID, err = readPrivatePhaseText(root, filepath.Join(dir, fmt.Sprintf("observed-wait-%d", b.launchGeneration)))
		if err != nil {
			return err
		}
	}
	return writeNativeState(root, consumed, relayConsumption{
		ThreadID: b.threadID, ClientID: clientID, UpdateMark: updateMark,
		DeclarationSequence: declarationSequence, ObservedWaitID: observedWaitID,
	})
}

type relayConsumption struct {
	ThreadID            string `json:"threadId"`
	ClientID            string `json:"clientId"`
	UpdateMark          string `json:"updateMark,omitempty"`
	DeclarationSequence uint64 `json:"declarationSequence"`
	ObservedWaitID      string `json:"observedWaitId,omitempty"`
}

func readPrivatePhaseText(root *os.Root, path string) (string, error) {
	file, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	const maxMarkSize = 128
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() > maxMarkSize {
		return "", errors.New("the Codex phase mark must be a small private file")
	}
	mark, err := io.ReadAll(io.LimitReader(file, maxMarkSize+1))
	if len(mark) > maxMarkSize {
		return "", errors.New("the Codex phase mark is too large")
	}
	return string(mark), err
}

func writeNativeState(root *os.Root, path string, value any) error {
	dir := filepath.Dir(path)
	temp := filepath.Join(dir, ".codex-state-"+rand.Text())
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	defer file.Close()
	if err := json.NewEncoder(file).Encode(value); err != nil {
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
	return syncThreadDirectory(root, dir)
}

func syncThreadDirectory(root *os.Root, dir string) error {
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
