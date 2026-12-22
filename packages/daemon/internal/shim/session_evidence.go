package shim

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Bound each operation so the opt-in recorder cannot hold a stalled database connection open
// indefinitely or prevent the shim from processing its stream.
const evidenceWriteTimeout = 3 * time.Second

func (s *shim) openEvidence() error {
	session := s.cfg.SessionEvidenceID
	if session == "" {
		return nil
	}
	if len(session) > claim.MaxSessionNameBytes {
		return errors.New("native session ID is too long for evidence capture")
	}
	dsnFile := shimwire.EnvValue(s.cfg.Env, ompsessions.DSNFileVariable)
	if !filepath.IsAbs(dsnFile) {
		return errors.New("session evidence requires an absolute session database URL file")
	}
	at := -1
	for i := len(s.cfg.Argv) - 1; i >= 0; i-- {
		if s.cfg.Argv[i] == "--append-system-prompt" {
			at = i
			break
		}
	}
	if at < 0 || at+1 == len(s.cfg.Argv) || !filepath.IsAbs(s.cfg.Argv[at+1]) {
		return errors.New("session evidence requires the appended prompt file")
	}
	file, err := os.OpenFile(s.cfg.Argv[at+1], os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errors.New("cannot open the appended prompt file for session evidence")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("session evidence requires a regular appended prompt file")
	}
	prompt, err := io.ReadAll(io.LimitReader(file, int64(shimwire.MaxFrameBytes)+1))
	if err != nil || len(prompt) > shimwire.MaxFrameBytes {
		return errors.New("cannot read the entire appended prompt file within the launch frame limit")
	}
	ctx, cancel := context.WithTimeout(s.commands, evidenceWriteTimeout)
	defer cancel()
	s.evidence, err = ompsessions.OpenEvidence(ctx, dsnFile, session, prompt)
	return err
}

func (s *shim) closeEvidence() {
	if s.evidence == nil {
		return
	}
	// This connection is private to one launch. Close its socket without starting another
	// network timeout after the stdout drain and the child have already ended.
	s.cancelEvidence()
	_ = s.evidence.Close(s.evidenceContext)
}
