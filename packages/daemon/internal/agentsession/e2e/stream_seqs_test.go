package e2e

import (
	"fmt"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type shownUpdate struct {
	seq    int64
	window bool
}

func shownOf(updates []acp.SessionNotification) []shownUpdate {
	var out []shownUpdate
	for _, n := range updates {
		var seq int64
		if n.Meta.Get(legionacp.KeySeq, &seq) != nil || seq <= 0 {
			continue
		}
		var window bool
		_ = n.Meta.Get(legionacp.KeyCheckpoint, &window)
		out = append(out, shownUpdate{seq: seq, window: window})
	}
	return out
}

func eventSeqs(shown []shownUpdate) []int64 {
	var out []int64
	for _, s := range shown {
		if !s.window {
			out = append(out, s.seq)
		}
	}
	return out
}

func highestSeq(shown []shownUpdate) int64 {
	var highest int64
	for _, seq := range eventSeqs(shown) {
		highest = max(highest, seq)
	}
	return highest
}

func seqRange(first, last int64) []int64 {
	var out []int64
	for seq := first; seq <= last; seq++ {
		out = append(out, seq)
	}
	return out
}

func seqsAfter(seqs []int64, covered int64) []int64 {
	var out []int64
	for _, seq := range seqs {
		if seq > covered {
			out = append(out, seq)
		}
	}
	return out
}

func (c *client) until(t *testing.T, who string, last int64) []shownUpdate {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%s to get seq %d", who, last), func() ([]shownUpdate, bool) {
		shown := shownOf(c.received())
		return shown, highestSeq(shown) >= last
	})
}

func requireSeqs(t *testing.T, who string, got, want []int64) {
	t.Helper()
	for i := range min(len(got), len(want)) {
		switch {
		case got[i] > want[i]:
			t.Fatalf("%s: update %d shows seq %d where seq %d belongs: a gap", who, i, got[i], want[i])
		case got[i] < want[i]:
			t.Fatalf("%s: update %d shows seq %d where seq %d belongs: a repeat", who, i, got[i], want[i])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%s: got %d seqs, want %d, seqs %d to %d once each", who, len(got), len(want), want[0], want[len(want)-1])
	}
}

func requireReplayBeforeAnswer(t *testing.T, who string, a answer, want []int64) {
	t.Helper()
	var through int64
	for _, seq := range want {
		if seq <= a.load.HeadSeq {
			through = seq
		}
	}
	if had := highestSeq(shownOf(a.updates)); had < through {
		t.Fatalf("%s: session/load answered head %d when the client had seq %d, want every replayed seq through %d first", who, a.load.HeadSeq, had, through)
	}
}

func requireWindowFirst(t *testing.T, who string, shown []shownUpdate, checkpoint int64) {
	t.Helper()
	opened := 0
	for opened < len(shown) && shown[opened].window {
		if shown[opened].seq != checkpoint {
			t.Fatalf("%s: window update %d carries seq %d, want the checkpoint's seq %d", who, opened, shown[opened].seq, checkpoint)
		}
		opened++
	}
	if opened == 0 {
		t.Fatalf("%s: the replay does not open with the window of the checkpoint at seq %d", who, checkpoint)
	}
	requireNoWindow(t, who, shown[opened:])
}

func requireNoWindow(t *testing.T, who string, shown []shownUpdate) {
	t.Helper()
	for i, s := range shown {
		if s.window {
			t.Fatalf("%s: update %d shows a checkpoint's window (seq %d) among the events", who, i, s.seq)
		}
	}
}
