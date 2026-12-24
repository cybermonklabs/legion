package main

import (
	"log/slog"
	"time"
)

const (
	relaySettleGrace = 750 * time.Millisecond
	relaySettlePoll  = 10 * time.Millisecond
)

func (m *sessionRelays) endFrames(run *relayRun) map[string]*relayFrame {
	if !m.owned.Load() {
		return m.settleStoppedFrames(run)
	}
	return m.forget(run, relayForgetHandOver)
}

func (m *sessionRelays) settleStoppedFrames(run *relayRun) map[string]*relayFrame {
	deadline := time.Now().Add(relaySettleGrace)
	for m.outstanding(run) > 0 && time.Now().Before(deadline) {
		time.Sleep(relaySettlePoll)
	}
	inDoubt := m.forget(run, relayForgetHandOver)
	for _, frame := range inDoubt {
		item := frame.envelope()
		m.logger.DeliveryLog(slog.LevelWarn, relayFrameInDoubtLine, run.sessionID, item.Topic, item.EventID, "retrying",
			slog.String("subject", frame.subject), slog.Uint64("stream_seq", frame.streamSeq))
	}
	return inDoubt
}

const relayFrameInDoubtLine = "session relay left a frame in doubt: its settle bound ended with the session's reply still out"
