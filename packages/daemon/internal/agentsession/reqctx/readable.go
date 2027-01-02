package reqctx

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

const frameURLPrefix = "data:image/png;base64,"

// Readable reports whether the target can replay the provider item and whether it can see frames.
func Readable(cp event.Checkpoint, target Target) (provider, images bool) {
	p := cp.Provider
	return cp.RemoteItem() && p != nil && p.Provider == target.Provider &&
		p.API == string(target.API) && p.ModelID == target.Model &&
		(p.ReplayScope == "" || p.ReplayScope == target.ReplayScope), target.Vision
}

type checkpointRawReader interface {
	Raw(ctx context.Context, sid uuid.UUID, seq int64) ([]byte, error)
}

// LoadCheckpointRaw reads the native opening of this checkpoint. General log reads return
// only raw sizes, so no model reply's raw output is loaded while rebuilding a window.
func (w *Window) LoadCheckpointRaw(ctx context.Context, log checkpointRawReader) error {
	if w.Checkpoint == nil || !w.Checkpoint.RemoteItem() || w.Checkpoint.Provider == nil || len(w.CheckpointRaw) > 0 {
		return nil
	}
	raw, err := log.Raw(ctx, w.checkpointSession, w.OpenedAt)
	if err != nil {
		return err
	}
	w.CheckpointRaw = raw
	w.projections = nil
	return nil
}

type frameReader interface {
	Frames(ctx context.Context, sid uuid.UUID, checkpointSeq int64) ([][]byte, error)
	Head(context.Context, uuid.UUID) (sessionlog.Head, error)
}

type frameOrigin struct {
	session uuid.UUID
	seq     int64
}

type copiedFrame struct {
	urls   []string
	covers int64
}

func (w *Window) loadCopiedFrames(ctx context.Context, log frameReader) error {
	w.copiedFrames = nil
	var bounds map[uuid.UUID]int64
	for _, items := range [...][]event.Item{w.Checkpoint.WindowItems, w.Checkpoint.AfterItems} {
		for _, item := range items {
			for _, parts := range [...]event.Parts{item.Content, item.Output} {
				for _, part := range parts {
					if part.Type != "input_image" || !strings.HasPrefix(part.ImageURL, framePrefix) {
						continue
					}
					sid, seq, n, ok := ParseFrameRef(part.ImageURL, w.checkpointSession, w.OpenedAt)
					if !ok {
						return fmt.Errorf("invalid frame reference at checkpoint %d", w.OpenedAt)
					}
					if sid == w.checkpointSession && seq == w.OpenedAt {
						if n >= len(w.frameURLs) {
							return fmt.Errorf("missing relative frame at checkpoint %d", w.OpenedAt)
						}
						continue
					}
					if bounds == nil {
						var err error
						bounds, err = w.frameSourceBounds(ctx, log)
						if err != nil {
							return err
						}
					}
					if seq < 1 || seq > bounds[sid] {
						return fmt.Errorf("frame source checkpoint %d is outside the copied window", seq)
					}
					key := frameOrigin{session: sid, seq: seq}
					entry, exists := w.copiedFrames[key]
					if !exists {
						refs := w.Checkpoint.FrameSources
						i := slices.IndexFunc(refs, func(source event.FrameSource) bool {
							return source.Session == sid && source.Seq == seq
						})
						if i < 0 || refs[i].CoversTo < 0 || refs[i].CoversTo >= seq {
							return fmt.Errorf("missing saved range for frame source checkpoint %d", seq)
						}
						frames, err := log.Frames(ctx, sid, seq)
						if err != nil {
							return err
						}
						if len(frames) != refs[i].Frames {
							return fmt.Errorf("incomplete frame source checkpoint %d", seq)
						}
						entry = copiedFrame{covers: refs[i].CoversTo, urls: encodeFrames(frames)}
						if w.copiedFrames == nil {
							w.copiedFrames = make(map[frameOrigin]copiedFrame)
						}
						w.copiedFrames[key] = entry
					}
					if n >= len(entry.urls) {
						return fmt.Errorf("missing frame at source checkpoint %d", seq)
					}
				}
			}
		}
	}
	if len(w.copiedFrames) > 0 {
		w.projections = nil
	}
	return nil
}

func (w Window) frameSourceBounds(ctx context.Context, log frameReader) (map[uuid.UUID]int64, error) {
	sid, bound := w.checkpointSession, w.OpenedAt-1
	if rw := w.Checkpoint.Rewind; rw != nil {
		bound = min(bound, rw.ToSeq)
	}
	out := make(map[uuid.UUID]int64)
	for {
		if _, cyclic := out[sid]; cyclic {
			return nil, fmt.Errorf("cyclic frame source ancestry")
		}
		out[sid] = bound
		head, err := log.Head(ctx, sid)
		if err != nil {
			return nil, err
		}
		fork := head.Spec.Fork
		if fork == nil {
			return out, nil
		}
		sid, bound = fork.Session, min(bound, fork.Seq)
	}
}

// LoadFrames reads the opening's local frames and any checkpoint frames it copied.
func (w *Window) LoadFrames(ctx context.Context, log frameReader) error {
	if w.Checkpoint == nil {
		return nil
	}
	if w.Checkpoint.Frames > 0 {
		frames, err := log.Frames(ctx, w.checkpointSession, w.OpenedAt)
		if err != nil {
			return err
		}
		if err := w.SetFrames(frames); err != nil {
			return err
		}
	}
	return w.loadCopiedFrames(ctx, log)
}

// SetFrames attaches the ordered PNGs of w's checkpoint, including an unwritten candidate.
func (w *Window) SetFrames(frames [][]byte) error {
	var count int
	if w.Checkpoint != nil {
		count = w.Checkpoint.Frames
	}
	if len(frames) != count {
		return fmt.Errorf("checkpoint seq %d names %d frames but has %d", w.OpenedAt, count, len(frames))
	}
	w.frameURLs = encodeFrames(frames)
	w.projections = nil
	return nil
}

func encodeFrames(frames [][]byte) []string {
	urls := make([]string, len(frames))
	for i, png := range frames {
		var b strings.Builder
		b.Grow(len(frameURLPrefix) + base64.StdEncoding.EncodedLen(len(png)))
		b.WriteString(frameURLPrefix)
		encoder := base64.NewEncoder(base64.StdEncoding, &b)
		_, _ = encoder.Write(png)
		_ = encoder.Close()
		urls[i] = b.String()
	}
	return urls
}

// Frames returns the attached PNGs for a compaction that keeps the opening's relative references.
func (w Window) Frames() ([][]byte, error) {
	if len(w.frameURLs) == 0 {
		return nil, nil
	}
	frames := make([][]byte, len(w.frameURLs))
	for i, url := range w.frameURLs {
		png, err := base64.StdEncoding.DecodeString(url[len(frameURLPrefix):])
		if err != nil {
			return nil, fmt.Errorf("decode checkpoint seq %d frame %d: %w", w.OpenedAt, i, err)
		}
		frames[i] = png
	}
	return frames, nil
}

func remoteBlock(api agentloop.Kind, raw []byte) (agentloop.Block, error) {
	var body struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		Encrypted string `json:"encrypted_content"`
		Content   string `json:"content"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return agentloop.Block{}, fmt.Errorf("decode remote compaction item: %w", err)
	}
	if body.Type != "compaction" {
		return agentloop.Block{}, fmt.Errorf("remote compaction item has type %q", body.Type)
	}
	switch api {
	case agentloop.OpenAIResponses:
		return agentloop.Block{Kind: agentloop.CompactionBlock, ItemID: body.ID, Encrypted: body.Encrypted}, nil
	case agentloop.AnthropicMessages, agentloop.AzureAnthropic:
		return agentloop.Block{Kind: agentloop.CompactionBlock, Text: body.Content, Raw: raw}, nil
	default:
		return agentloop.Block{}, fmt.Errorf("remote compaction cannot be replayed to API %q", api)
	}
}

func nativeMessage(b agentloop.Block) agentloop.Message {
	return agentloop.Message{Role: agentloop.Assistant, Blocks: []agentloop.Block{b}}
}

func (w Window) requestOpening(target Target) ([]event.Item, agentloop.Block, error) {
	if w.Checkpoint == nil {
		return nil, agentloop.Block{}, nil
	}
	native, vision := Readable(*w.Checkpoint, target)
	if native && !target.nativeRefused {
		block, err := remoteBlock(target.API, w.CheckpointRaw)
		if err != nil {
			return nil, agentloop.Block{}, fmt.Errorf("checkpoint seq %d: %w", w.OpenedAt, err)
		}
		return filterReplay(w.Checkpoint.AfterItems, target), block, nil
	}
	items, err := w.checkpointItems(vision)
	return filterReplay(items, target), agentloop.Block{}, err
}

func (w Window) checkpointItems(vision bool) ([]event.Item, error) {
	cp := w.Checkpoint
	if cp.Frames == 0 && len(w.copiedFrames) == 0 {
		return storedOpening(cp), nil
	}
	out := make([]event.Item, 0, len(cp.WindowItems)+len(cp.AfterItems)+1)
	appendGroup := func(items []event.Item) error {
		var omitted []frameOmission
		for _, item := range items {
			var err error
			if item.Content, err = w.frameParts(item.Content, vision, &omitted); err != nil {
				return err
			}
			if item.Output, err = w.frameParts(item.Output, vision, &omitted); err != nil {
				return err
			}
			out = append(out, item)
		}
		for _, group := range omitted {
			out = append(out, event.Text(event.RoleUser, fmt.Sprintf("%d frames of earlier history are left out; read events 1-%d with the history tool.", group.count, group.covers)))
		}
		return nil
	}
	if err := appendGroup(cp.WindowItems); err != nil {
		return nil, err
	}
	if err := appendGroup(cp.AfterItems); err != nil {
		return nil, err
	}
	return out, nil
}

// storedOpening keeps frame references relative when the items are read by a compaction.
func storedOpening(cp *event.Checkpoint) []event.Item {
	switch {
	case len(cp.AfterItems) == 0:
		return cp.WindowItems
	case len(cp.WindowItems) == 0:
		return cp.AfterItems
	default:
		return slices.Concat(cp.WindowItems, cp.AfterItems)
	}
}

type frameOmission struct {
	covers int64
	count  int
}

func (w Window) frameParts(parts event.Parts, vision bool, omitted *[]frameOmission) (event.Parts, error) {
	var out event.Parts
	for i, p := range parts {
		ref, ok := strings.CutPrefix(p.ImageURL, framePrefix)
		if p.Type != "input_image" || !ok {
			if out != nil {
				out = append(out, p)
			}
			continue
		}
		if out == nil {
			out = make(event.Parts, i, len(parts))
			copy(out, parts[:i])
		}
		n, err := strconv.Atoi(ref)
		ok = err == nil
		urls, covers := w.frameURLs, w.Checkpoint.CoversToSeq
		if strings.Contains(ref, ":") {
			var sid uuid.UUID
			var seq int64
			sid, seq, n, ok = ParseFrameRef(p.ImageURL, w.checkpointSession, w.OpenedAt)
			if sid != w.checkpointSession || seq != w.OpenedAt {
				f := w.copiedFrames[frameOrigin{session: sid, seq: seq}]
				urls, covers = f.urls, f.covers
			}
		}
		if !ok || n < 0 || n >= len(urls) {
			return nil, fmt.Errorf("checkpoint seq %d has no frame %q", w.OpenedAt, p.ImageURL)
		}
		if !vision {
			if n := len(*omitted); n > 0 && (*omitted)[n-1].covers == covers {
				(*omitted)[n-1].count++
			} else {
				*omitted = append(*omitted, frameOmission{covers: covers, count: 1})
			}
			continue
		}
		p.ImageURL = urls[n]
		out = append(out, p)
	}
	if out == nil {
		return parts, nil
	}
	return out, nil
}
