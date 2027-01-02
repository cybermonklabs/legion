package hooks

import (
	"context"
	"path/filepath"
	"strconv"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

type servedCodexSession struct {
	Record     *codexSessionRecord
	IsMoveOver bool
}

func sessionHandoffFile(pd string, pid int) string {
	return filepath.Join(pd, "sessions", strconv.Itoa(pid), "session-id")
}

func leftSessionFile(handoff, session string) string {
	return filepath.Join(filepath.Dir(handoff), kit.EncodeURIComponent(session)+".left")
}

func (r *Invocation) readServedCodexSession(pd string, pid int) (*servedCodexSession, error) {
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

func (r *Invocation) comesFromRegistered(handoff string, record *codexSessionRecord) bool {
	registered, known, err := readSessionHandoff(handoff)
	fork := false
	if err == nil && known {
		fork, err = isForkOf(record.CodexHome, record.TranscriptPath, registered)
	}
	if err != nil {
		r.ErrRaw("envoy: could not read which session this fork came from, so it follows none of the earlier topics — " + kit.MessageFor(err) + "\n")
		return false
	}
	return fork
}

func (r *Invocation) serveCodexSession(ctx context.Context, pd string, pid int, record *codexSessionRecord) error {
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
			if err := kit.WriteAtomicStateFile(leftSessionFile(handoff, record.SessionID), []byte(served.SessionID+"\n")); err != nil {
				return err
			}
		}
	}
	if err := kit.RemoveForce(codexEndedFile(pd, pid, record.SessionID)); err != nil {
		return err
	}
	if err := writeCodexSessionRecord(file, record); err != nil {
		return err
	}
	return writeSessionHandoff(handoff, record.SessionID, isFork)
}
