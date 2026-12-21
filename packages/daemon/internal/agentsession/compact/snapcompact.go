package compact

import (
	"context"
	"fmt"
	"slices"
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
)

type snapcompact struct{}

// NewSnapcompact packs covered history into a vision model's next window without calling a model.
func NewSnapcompact() Method   { return snapcompact{} }
func (snapcompact) Name() Name { return Name(event.MethodSnapcompact) }

func (snapcompact) Available(in Input) (bool, string) {
	if !in.Model.Entry.Vision {
		return false, "the selected model does not support vision"
	}
	_, _, _, err := scanSnapTranscript(in.Source.Through(in.CoversTo))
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
	text, face, scan, err := scanSnapTranscript(w)
	if err != nil {
		return Result{}, err
	}
	kept, err := retainedUserParts(w.Events)
	if err != nil {
		return Result{}, err
	}
	shape := ShapeFor(string(in.Model.Model.Endpoint.Kind))
	capacity := (shape.Width / shape.CellW) * (maxFrameEdge / shape.CellH)
	head := runePrefix(text, capacity)
	tail, middle := "", ""
	middleCells := max(0, scan.cells-2*capacity)
	if len(head) < len(text) {
		middle = runePrefix(text[len(head):], middleCells)
		tail = text[len(head)+len(middle):]
	}
	parts := make(event.Parts, 1, 3+len(kept))
	if head != "" {
		parts = append(parts, snapText(head))
	}
	if tail != "" {
		parts = append(parts, snapText(tail))
	}
	frameAt := len(parts) - 1
	parts = append(parts, kept...)
	res := Result{WindowItems: []event.Item{{Type: event.ItemMessage, Role: event.RoleUser, Content: parts[1:]}}}
	lead := snapLead
	if middleCells > 0 {
		// Estimate text-only first so the next head and the untouched tail are
		// counted with the same policy as the candidate the runner will judge.
		fixed, err := in.Estimate(m.Name(), res)
		if err != nil {
			return Result{}, err
		}
		threshold := in.Threshold
		room := (threshold/5*3 + threshold%5*3/5 - fixed) / 2
		limit := max(1, min(maxSnapFrames, in.Model.Entry.ImageLimit/2, room/frameTokenBudget))
		scan.cells = min(middleCells, limit*capacity)
		if dropped := middleCells - scan.cells; dropped > 0 {
			middle = middle[len(runePrefix(middle, dropped)):]
			lead += fmt.Sprintf(" %d characters of the oldest middle were dropped.", dropped)
		}
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		res.Frames, _, _, err = renderScanned(middle, shape, face, scan)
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

func scanSnapTranscript(w reqctx.Window) (string, *sfnt.Font, renderScan, error) {
	// A preceding shake can save space on its own candidate. It must not
	// replace the original tool output before we turn the covered window into images.
	items, err := reqctx.Items(w, reqctx.Target{})
	if err != nil {
		return "", nil, renderScan{}, err
	}
	text := normalizeRenderText(serializeSnapcompact(items))
	face, err := goMono()
	if err != nil {
		return "", nil, renderScan{}, err
	}
	scan, err := scanRenderText(text, face)
	if err == nil && scan.ratio > maxUncovered {
		err = fmt.Errorf("Go Mono lacks %.1f%% of graphic characters; first %U at byte offset %d", 100*scan.ratio, scan.first, scan.firstOffset)
	}
	return text, face, scan, err
}

func snapText(text string) event.Part { return event.Part{Type: "input_text", Text: text} }

func retainedUserParts(events []event.Event) (event.Parts, error) {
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
	return kept, nil
}
