package hook

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type servedCodexSession struct {
	Record     *codexSessionRecord
	IsMoveOver bool
}

func isJSWhite(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func trimJSWhite(text string) string { return strings.TrimFunc(text, isJSWhite) }

func sessionHandoffFile(pd string, pid int) string {
	return filepath.Join(pd, "sessions", strconv.Itoa(pid), "session-id")
}

func forkedFromFile(handoff string) string {
	return filepath.Join(filepath.Dir(handoff), "forked-from")
}

func leftSessionFile(handoff, session string) string {
	return filepath.Join(filepath.Dir(handoff), hookkit.EncodeURIComponent(session)+".left")
}

func readSessionHandoff(file string) (string, bool, error) {
	content, err := nodeReadFile(file)
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return "", false, nil
		}
		return "", false, err
	}
	id := trimJSWhite(bytesToJSString(content))
	return id, id != "", nil
}

func readForkedFrom(file, session string) ([]string, error) {
	content, err := nodeReadFile(forkedFromFile(file))
	if err != nil {
		if hookkit.HasErrnoCode(err, "ENOENT") {
			return nil, nil
		}
		return nil, err
	}
	lines := strings.Split(trimJSWhite(bytesToJSString(content)), "\n")
	if lines[0] != session {
		return nil, nil
	}
	return lines[1:], nil
}

func writeSessionHandoff(file, session string, isFork bool) error {
	next := trimJSWhite(session)
	source, known, err := readSessionHandoff(file)
	if err != nil {
		return err
	}
	if !known || source != next {
		if isFork && known {
			earlier, err := readForkedFrom(file, source)
			if err != nil {
				return err
			}
			lines := append([]string{next, source}, earlier...)
			if err := hookkit.WriteAtomicStateFile(forkedFromFile(file), []byte(strings.Join(lines, "\n")+"\n")); err != nil {
				return err
			}
		} else if err := hookkit.RemoveForce(forkedFromFile(file)); err != nil {
			return err
		}
	}
	return hookkit.WriteAtomicStateFile(file, []byte(next+"\n"))
}

func (r *Run) readServedCodexSession(pd string, pid int) (*servedCodexSession, error) {
	file := codexSessionRecordFile(pd, pid)
	record, err := readCodexSessionRecord(file)
	if err != nil {
		return nil, err
	}
	for record != nil {
		registered, known, err := readSessionHandoff(sessionHandoffFile(pd, pid))
		if err != nil {
			return nil, err
		}
		now, err := readCodexSessionRecord(file)
		if err != nil {
			return nil, err
		}
		if now != nil && now.SessionID == record.SessionID {
			return &servedCodexSession{Record: now, IsMoveOver: known && registered == now.SessionID}, nil
		}
		record = now
	}
	return nil, nil
}

func (r *Run) comesFromRegistered(handoff string, record *codexSessionRecord) bool {
	registered, known, err := readSessionHandoff(handoff)
	fork := false
	if err == nil && known {
		fork, err = isForkOf(record.CodexHome, record.TranscriptPath, registered)
	}
	if err != nil {
		r.ErrRaw("envoy: could not read which session this fork came from, so it follows none of the earlier topics — " + hookkit.MessageFor(err) + "\n")
		return false
	}
	return fork
}

func (r *Run) serveCodexSession(ctx context.Context, pd string, pid int, record *codexSessionRecord) error {
	handoff := sessionHandoffFile(pd, pid)
	isFork := record.Source != nil && *record.Source == "fork" && r.comesFromRegistered(handoff, record)
	file := codexSessionRecordFile(pd, pid)
	served, err := readCodexSessionRecord(file)
	if err != nil {
		return err
	}
	if served == nil || served.SessionID != record.SessionID {
		if err := r.discardStatusLines(ctx, codexInboxDirectory(pd, record.SessionID)); err != nil {
			return err
		}
		if served != nil && equalOptional(served.CodexStarted, record.CodexStarted) {
			if err := hookkit.WriteAtomicStateFile(leftSessionFile(handoff, record.SessionID), []byte(served.SessionID+"\n")); err != nil {
				return err
			}
		}
	}
	if err := hookkit.RemoveForce(codexEndedFile(pd, pid, record.SessionID)); err != nil {
		return err
	}
	if err := writeCodexSessionRecord(file, record); err != nil {
		return err
	}
	return writeSessionHandoff(handoff, record.SessionID, isFork)
}
