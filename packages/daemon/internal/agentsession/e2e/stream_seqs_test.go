package e2e

import (
	"slices"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

type shownUpdate struct {
	seq    int64
	window bool
	answer bool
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
		if !s.window && !s.answer {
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

func requireReplayBeforeAnswer(t *testing.T, who string, shown []shownUpdate, load legionacp.LoadResult, want []int64) {
	t.Helper()
	at := slices.IndexFunc(shown, func(s shownUpdate) bool { return s.answer })
	if at < 0 {
		t.Fatalf("%s: no session/load answer on the wire", who)
	}
	var through int64
	for _, seq := range want {
		if seq <= load.HeadSeq {
			through = seq
		}
	}
	if had := highestSeq(shown[:at]); had < through {
		t.Fatalf("%s: the session/load answer of head %d came after seq %d, want every replayed seq through %d before it", who, load.HeadSeq, had, through)
	}
	for _, s := range shown[at+1:] {
		if !s.answer && (s.window || s.seq <= through) {
			t.Fatalf("%s: seq %d (window %v) of the replay came after the session/load answer", who, s.seq, s.window)
		}
	}
}

func requireWindowFirst(t *testing.T, who string, shown []shownUpdate, checkpoint int64, items int) {
	t.Helper()
	updates := slices.DeleteFunc(slices.Clone(shown), func(s shownUpdate) bool { return s.answer })
	opened := 0
	for opened < len(updates) && updates[opened].window {
		if updates[opened].seq != checkpoint {
			t.Fatalf("%s: window update %d carries seq %d, want the checkpoint's seq %d", who, opened, updates[opened].seq, checkpoint)
		}
		opened++
	}
	if opened != items {
		t.Fatalf("%s: the replay opens with %d window updates of the checkpoint at seq %d, want %d", who, opened, checkpoint, items)
	}
	requireNoWindow(t, who, updates[opened:])
}

func requireNoWindow(t *testing.T, who string, shown []shownUpdate) {
	t.Helper()
	for _, s := range shown {
		if s.window {
			t.Fatalf("%s: a checkpoint's window (seq %d) shows among the events", who, s.seq)
		}
	}
}
