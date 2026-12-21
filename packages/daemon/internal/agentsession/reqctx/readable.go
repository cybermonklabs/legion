package reqctx

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

const frameURLPrefix = "data:image/png;base64,"

// Readable reports whether the target can replay the provider item and whether it can see frames.
func Readable(cp event.Checkpoint, target Target) (provider, images bool) {
	p := cp.Provider
	return cp.RemoteItem() && p != nil && p.Provider == target.Provider && p.API == string(target.API) && p.ModelID == target.Model, target.Vision
}

type frameReader interface {
	Frames(ctx context.Context, sid uuid.UUID, checkpointSeq int64) ([][]byte, error)
}

// LoadFrames reads only the frames of the checkpoint that opened w.
func (w *Window) LoadFrames(ctx context.Context, log frameReader) error {
	if w.Checkpoint == nil || w.Checkpoint.Frames == 0 {
		return nil
	}
	frames, err := log.Frames(ctx, w.checkpointSession, w.checkpointSeq)
	if err != nil {
		return err
	}
	return w.SetFrames(frames)
}

// SetFrames attaches the ordered PNGs of w's checkpoint, including an unwritten candidate.
func (w *Window) SetFrames(frames [][]byte) error {
	var count int
	if w.Checkpoint != nil {
		count = w.Checkpoint.Frames
	}
	if len(frames) != count {
		return fmt.Errorf("checkpoint seq %d names %d frames but has %d", w.checkpointSeq, count, len(frames))
	}
	w.frameURLs = make([]string, len(frames))
	for i, png := range frames {
		var b strings.Builder
		b.Grow(len(frameURLPrefix) + base64.StdEncoding.EncodedLen(len(png)))
		b.WriteString(frameURLPrefix)
		encoder := base64.NewEncoder(base64.StdEncoding, &b)
		_, _ = encoder.Write(png)
		_ = encoder.Close()
		w.frameURLs[i] = b.String()
	}
	return nil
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
			return nil, fmt.Errorf("decode checkpoint seq %d frame %d: %w", w.checkpointSeq, i, err)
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

func (w Window) checkpointItems(vision, native bool) ([]event.Item, error) {
	cp := w.Checkpoint
	if native {
		return append([]event.Item(nil), cp.AfterItems...), nil
	}
	if cp.Frames == 0 {
		out := make([]event.Item, 0, len(cp.WindowItems)+len(cp.AfterItems))
		out = append(out, cp.WindowItems...)
		return append(out, cp.AfterItems...), nil
	}
	out := make([]event.Item, 0, len(cp.WindowItems)+len(cp.AfterItems)+1)
	omitted := 0
	for _, item := range cp.WindowItems {
		var err error
		if item.Content, err = w.frameParts(item.Content, vision, &omitted); err != nil {
			return nil, err
		}
		if item.Output, err = w.frameParts(item.Output, vision, &omitted); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	if omitted > 0 {
		out = append(out, event.Text(event.RoleUser, fmt.Sprintf("%d frames of earlier history are left out; read events 1-%d with the history tool.", omitted, cp.CoversToSeq)))
	}
	return append(out, cp.AfterItems...), nil
}

func (w Window) frameParts(parts event.Parts, vision bool, omitted *int) (event.Parts, error) {
	var out event.Parts
	for i, p := range parts {
		ref, ok := strings.CutPrefix(p.ImageURL, "legion-frame:")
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
		if !vision {
			(*omitted)++
			continue
		}
		n, err := strconv.Atoi(ref)
		if err != nil || n < 0 || n >= len(w.frameURLs) {
			return nil, fmt.Errorf("checkpoint seq %d has no frame %q", w.checkpointSeq, p.ImageURL)
		}
		p.ImageURL = w.frameURLs[n]
		out = append(out, p)
	}
	if out == nil {
		return parts, nil
	}
	return out, nil
}
