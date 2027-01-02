package hook

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func hasCodexHostRecords(pd string, sessionID any) bool {
	id := jsString(sessionID)
	if !sessionIDShape.MatchString(id) {
		return false
	}
	file := filepath.Join(pd, "codex-host-records", id+".jsonl")
	return pathPresent(file, false) || pathPresent(file+".lock", true)
}

func pathPresent(path string, nonEmptyOnly bool) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return !errors.Is(err, syscall.ENOENT)
	}
	return !nonEmptyOnly || info.Size() > 0
}

func recordCodexTake(pd string, take any) error {
	sessionID := jsGet(take, "sessionId")
	if hasCodexHostRecords(pd, sessionID) {
		return nil
	}
	return recordTakenMessage(pd, sessionID, jsGet(take, "messageId"))
}

func recordTakenMessage(pd string, sessionID, messageID any) error {
	session, isString := sessionID.(string)
	message, isMessage := messageID.(string)
	if !isString || session == "" || !isMessage || message == "" {
		return errors.New("a take needs a session and message id")
	}
	dir := filepath.Join(pd, "turns", hookkit.EncodeURIComponent(session)+".taken")
	if err := hookkit.MkdirAllMode(dir, 0o700); err != nil {
		return err
	}
	marker := filepath.Join(dir, hookkit.EncodeURIComponent(message)+".taken")
	file, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if hookkit.HasErrnoCode(hookkit.NodeError(err, "open", marker, ""), "EEXIST") {
			return nil
		}
		return hookkit.NodeError(err, "open", marker, "")
	}
	return file.Close()
}
