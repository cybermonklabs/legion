package reqctx

import (
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

const framePrefix = "legion-frame:"

// ParseFrameRef reads a checkpoint-relative frame reference or its absolute form.
func ParseFrameRef(ref string, holder uuid.UUID, holderSeq int64) (session uuid.UUID, seq int64, n int, ok bool) {
	ref, ok = strings.CutPrefix(ref, framePrefix)
	if !ok {
		return uuid.Nil, 0, 0, false
	}
	if id, rest, absolute := strings.Cut(ref, ":"); absolute {
		s, frame, found := strings.Cut(rest, ":")
		if !found || len(id) != 36 {
			return uuid.Nil, 0, 0, false
		}
		var err error
		holder, err = uuid.Parse(id)
		if err != nil {
			return uuid.Nil, 0, 0, false
		}
		v, err := strconv.ParseUint(s, 10, 63)
		if err != nil || v == 0 {
			return uuid.Nil, 0, 0, false
		}
		holderSeq, ref = int64(v), frame
	}
	v, err := strconv.ParseUint(ref, 10, strconv.IntSize-1)
	if err != nil || holder == uuid.Nil || holderSeq < 1 {
		return uuid.Nil, 0, 0, false
	}
	return holder, holderSeq, int(v), true
}

// AbsoluteFrameRef names a frame independently of the checkpoint that contains the reference.
func AbsoluteFrameRef(session uuid.UUID, seq int64, n int) string {
	return framePrefix + session.String() + ":" + strconv.FormatInt(seq, 10) + ":" + strconv.Itoa(n)
}

func absolutizeFrames(items []event.Item, sid uuid.UUID, seq int64) {
	for i := range items {
		for _, parts := range [...]event.Parts{items[i].Content, items[i].Output, items[i].Summary} {
			for j := range parts {
				if parts[j].Type != "input_image" {
					continue
				}
				ref := parts[j].ImageURL
				if !strings.HasPrefix(ref, framePrefix) || strings.Contains(ref[len(framePrefix):], ":") {
					continue
				}
				if _, _, n, ok := ParseFrameRef(ref, sid, seq); ok {
					parts[j].ImageURL = AbsoluteFrameRef(sid, seq, n)
				}
			}
		}
	}
}
