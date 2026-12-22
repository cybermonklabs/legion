package compact

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/image/font/sfnt"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

const (
	maxUncovered      = 0.05
	maxSnapFrames     = 80
	frameTokenBudget  = 5024
	retainedUserChars = 4 * 64000
	snapLead          = "Earlier history of this session, rendered as images. Text at both ends and the user's messages are kept as text."
	snapTextLead      = "Earlier history of this session, kept as text, with the user's messages."
	snapKeptPrefix    = "legion-snapcompact-kept:"
)

type snapcompact struct{}

// NewSnapcompact packs covered history into a vision model's next window without calling a model.
func NewSnapcompact() Method   { return snapcompact{} }
func (snapcompact) Name() Name { return Name(event.MethodSnapcompact) }

func (snapcompact) Available(in Input) (bool, string) {
	if !in.Model.Entry.Vision {
		return false, "the selected model does not support vision"
	}
	shape := ShapeFor(string(in.Model.Model.Endpoint.Kind))
	archive, err := snapArchiveOf(in.Source.Through(in.CoversTo), shape)
	if err == nil {
		_, _, err = scanSnapMiddle(archive.middle)
	}
	if err != nil {
		return false, err.Error()
	}
	return true, ""
}

func (m snapcompact) Run(ctx context.Context, in Input) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if !in.Model.Entry.Vision {
		return Result{}, fmt.Errorf("the selected model does not support vision")
	}
	if in.Estimate == nil {
		return Result{}, fmt.Errorf("snapcompact requires an estimate of the next request")
	}
	w := in.Source.Through(in.CoversTo)
	shape := ShapeFor(string(in.Model.Model.Endpoint.Kind))
	archive, err := snapArchiveOf(w, shape)
	if err != nil {
		return Result{}, err
	}
	kept, err := retainedUserParts(w.Events, archive.kept)
	if err != nil {
		return Result{}, err
	}
	head, tail := archive.head, archive.tail
	parts := make(event.Parts, 1, 3+len(kept))
	if head != "" {
		parts = append(parts, snapText(strings.ReplaceAll(head, "\n ", "\n")))
	}
	frameAt := len(parts)
	if tail != "" {
		parts = append(parts, snapText(strings.ReplaceAll(tail, "\n ", "\n")))
	}
	parts = append(parts, kept...)
	item := event.Item{Type: event.ItemMessage, Role: event.RoleUser, Content: parts[1:]}
	if len(kept) > 0 {
		item.ID = snapKeptID(len(kept))
	}
	res := Result{WindowItems: []event.Item{item}}
	lead := snapTextLead
	if len(archive.middle) > 0 {
		lead = snapLead
		limit := min(maxSnapFrames, in.Model.Entry.ImageLimit/2)
		if threshold := in.Threshold; threshold > 0 {
			// Use the next head and the untouched tail, not the covered request.
			fixed, err := in.Estimate(m.Name(), res)
			if err != nil {
				return Result{}, err
			}
			room := (threshold/5*3 + threshold%5*3/5 - fixed) / 2
			limit = min(limit, room/frameTokenBudget)
		}
		chunks, droppedChars, droppedFrames := trimSnapMiddle(archive.middle, shape.capacity(), max(1, limit))
		var dropped []string
		if droppedChars > 0 {
			dropped = append(dropped, fmt.Sprintf("%d characters", droppedChars))
		}
		if droppedFrames == 1 {
			dropped = append(dropped, "1 earlier frame")
		} else if droppedFrames > 1 {
			dropped = append(dropped, fmt.Sprintf("%d earlier frames", droppedFrames))
		}
		if len(dropped) > 0 {
			lead += fmt.Sprintf(" %s of the oldest middle were dropped.", strings.Join(dropped, " and "))
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		res.Frames, err = renderSnapMiddle(ctx, w, chunks, shape)
		if err != nil {
			return Result{}, err
		}
		images := make(event.Parts, len(res.Frames))
		for i := range images {
			images[i] = event.Part{Type: "input_image", ImageURL: fmt.Sprintf("legion-frame:%d", i)}
		}
		parts = slices.Insert(parts, frameAt, images...)
	}
	parts[0] = snapText(lead)
	res.WindowItems[0].Content = parts
	res.TokensAfter, err = in.Estimate(m.Name(), res)
	return res, err
}

type snapArchive struct {
	head, tail string
	kept       event.Parts
	middle     []snapChunk
}

type snapChunk struct {
	text   string
	offset int // bytes in the normalized transcript
	frame  int // relative checkpoint frame number when text is empty
	cells  int // retained text length after trimming
}

type snapFrameAt struct{ offset, index int }

func snapArchiveOf(w reqctx.Window, shape Shape) (snapArchive, error) {
	// Shake's result is a different candidate. Archive the covered items
	// before shake replaces their tool output with placeholders.
	items, err := reqctx.Items(w, reqctx.Target{})
	if err != nil {
		return snapArchive{}, err
	}
	var refs []snapFrameAt
	var kept event.Parts
	var openingItems int
	if cp := w.Checkpoint; cp != nil {
		openingItems = len(cp.WindowItems)
		if cp.Frames > 0 {
			refs = make([]snapFrameAt, 0, cp.Frames)
		}
		for i := range openingItems {
			item := &items[i]
			count, err := snapKeptCount(*item)
			if err != nil {
				return snapArchive{}, err
			}
			if count > 0 {
				// The archive already holds these inputs in their chronological
				// places. Keep the extra, newest-first copies out of the images.
				cut := len(item.Content) - count
				if len(kept) == 0 {
					kept = item.Content[cut:]
				} else {
					kept = slices.Concat(item.Content[cut:], kept)
				}
				item.Content = item.Content[:cut]
			}
		}
	}
	raw := serializeSnapcompact(items, func(i, offset int, url string) bool {
		if refs == nil || i >= openingItems {
			return false
		}
		ref, ok := strings.CutPrefix(url, "legion-frame:")
		if !ok {
			return false
		}
		index, err := strconv.Atoi(ref)
		if err != nil || index < 0 || index >= w.Checkpoint.Frames {
			index = -1
		}
		refs = append(refs, snapFrameAt{offset, index})
		return true
	})
	var text string
	if len(refs) == 0 {
		text = normalizeText(raw, "\n ")
	} else {
		var normalized strings.Builder
		prev := 0
		for i, ref := range refs {
			if ref.index < 0 {
				return snapArchive{}, fmt.Errorf("invalid earlier frame reference at transcript byte %d", ref.offset)
			}
			normalized.WriteString(normalizeText(raw[prev:ref.offset], "\n "))
			prev, refs[i].offset = ref.offset, normalized.Len()
		}
		normalized.WriteString(normalizeText(raw[prev:], "\n "))
		text = normalized.String()
	}
	capacity := shape.capacity()
	headEnd := len(runePrefix(text, capacity))
	tailStart := headEnd + len(runePrefix(text[headEnd:], max(0, utf8.RuneCountInString(text)-2*capacity)))
	a := snapArchive{head: text[:headEnd], tail: text[tailStart:], kept: kept}
	cursor := headEnd
	for _, ref := range refs {
		at := min(tailStart, max(headEnd, ref.offset))
		if at > cursor {
			a.middle = append(a.middle, snapChunk{text: text[cursor:at], offset: cursor})
		}
		a.middle = append(a.middle, snapChunk{frame: ref.index})
		cursor = at
	}
	if cursor < tailStart {
		a.middle = append(a.middle, snapChunk{text: text[cursor:tailStart], offset: cursor})
	}
	return a, nil
}

// Count from the newest end so rendered text and earlier frames share one
// limit. The oldest retained text span can use only the slots left for it.
func trimSnapMiddle(chunks []snapChunk, capacity, limit int) (kept []snapChunk, droppedChars, droppedFrames int) {
	start := len(chunks)
	for i := len(chunks) - 1; i >= 0; i-- {
		chunk := &chunks[i]
		if chunk.text == "" {
			if limit > 0 {
				limit--
				start = i
			} else {
				droppedFrames++
			}
			continue
		}
		cells := utf8.RuneCountInString(chunk.text)
		if limit == 0 {
			droppedChars += cells
			continue
		}
		if dropped := cells - limit*capacity; dropped > 0 {
			skip := len(runePrefix(chunk.text, dropped))
			chunk.text, chunk.offset = chunk.text[skip:], chunk.offset+skip
			droppedChars, cells = droppedChars+dropped, cells-dropped
		}
		chunk.cells = cells
		limit -= (cells-1)/capacity + 1
		start = i
	}
	return chunks[start:], droppedChars, droppedFrames
}

func scanSnapMiddle(chunks []snapChunk) (*sfnt.Font, renderScan, error) {
	face, err := goMono()
	if err != nil {
		return nil, renderScan{}, err
	}
	scan := renderScan{covered: make(map[rune]bool), firstOffset: -1}
	for _, chunk := range chunks {
		if err := scan.add(chunk.text, chunk.offset, face); err != nil {
			return nil, renderScan{}, err
		}
	}
	if scan.ratio > maxUncovered {
		return nil, renderScan{}, fmt.Errorf("Go Mono lacks %.1f%% of graphic characters; first %U at byte offset %d", 100*scan.ratio, scan.first, scan.firstOffset)
	}
	return face, scan, nil
}

func renderSnapMiddle(ctx context.Context, w reqctx.Window, chunks []snapChunk, shape Shape) ([][]byte, error) {
	face, scan, err := scanSnapMiddle(chunks)
	if err != nil {
		return nil, err
	}
	var frames, earlier [][]byte
	for _, chunk := range chunks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if chunk.text == "" {
			if earlier == nil {
				earlier, err = w.Frames()
				if err != nil {
					return nil, err
				}
			}
			if chunk.frame >= len(earlier) {
				return nil, fmt.Errorf("missing earlier frame %d", chunk.frame)
			}
			frames = append(frames, earlier[chunk.frame])
			continue
		}
		scan.cells = chunk.cells
		rendered, _, _, err := renderScanned(chunk.text, shape, face, scan)
		if err != nil {
			return nil, err
		}
		frames = append(frames, rendered...)
	}
	return frames, nil
}

func snapText(text string) event.Part { return event.Part{Type: "input_text", Text: text} }

func snapKeptID(count int) string { return snapKeptPrefix + strconv.Itoa(count) }

// The item ID marks the final parts so the checkpoint still opens with one
// user message. The request builder does not send the ID to the model.
func snapKeptCount(item event.Item) (int, error) {
	suffix, ok := strings.CutPrefix(item.ID, snapKeptPrefix)
	if !ok {
		return 0, nil
	}
	n, err := strconv.Atoi(suffix)
	if err != nil || n <= 0 || n >= len(item.Content) || item.Type != event.ItemMessage || item.Role != event.RoleUser {
		return 0, fmt.Errorf("invalid retained-part count in snapcompact item ID %q", item.ID)
	}
	return n, nil
}

func retainedUserParts(events []event.Event, earlier event.Parts) (event.Parts, error) {
	var kept event.Parts
	left := retainedUserChars
	for i := len(events) - 1; i >= 0 && left > 0; i-- {
		if events[i].Kind != event.KindInput {
			continue
		}
		in, err := event.Decode[event.Input](events[i].Body)
		if err != nil {
			return nil, fmt.Errorf("retain user input at seq %d: %w", events[i].Seq, err)
		}
		for j := len(in.Items) - 1; j >= 0 && left > 0; j-- {
			item := in.Items[j]
			if item.Type != event.ItemMessage || item.Role != event.RoleUser {
				continue
			}
			var text strings.Builder
			for _, part := range item.Content {
				if left == 0 {
					break
				}
				prefix := runePrefix(part.Text, left)
				text.WriteString(prefix)
				left -= utf8.RuneCountInString(prefix)
			}
			if text.Len() != 0 {
				kept = append(kept, snapText(text.String()))
			}
		}
	}
	for _, part := range earlier {
		if left == 0 {
			break
		}
		if text := runePrefix(part.Text, left); text != "" {
			kept = append(kept, snapText(text))
			left -= utf8.RuneCountInString(text)
		}
	}
	return kept, nil
}
