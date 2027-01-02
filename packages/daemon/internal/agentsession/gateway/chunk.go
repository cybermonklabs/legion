package gateway

import (
	"unicode/utf8"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
)

const maxChunkBytes = 64 << 10

func chunkUpdate(u acp.SessionUpdate) []acp.SessionUpdate {
	switch {
	case u.UserMessageChunk != nil:
		c := *u.UserMessageChunk
		return splitChunk(u, c.Content, c.MessageId, func(b acp.ContentBlock, id *acp.MessageId) acp.SessionUpdate {
			piece := c
			piece.Content, piece.MessageId = b, id
			return acp.SessionUpdate{UserMessageChunk: &piece}
		})
	case u.AgentMessageChunk != nil:
		c := *u.AgentMessageChunk
		return splitChunk(u, c.Content, c.MessageId, func(b acp.ContentBlock, id *acp.MessageId) acp.SessionUpdate {
			piece := c
			piece.Content, piece.MessageId = b, id
			return acp.SessionUpdate{AgentMessageChunk: &piece}
		})
	case u.AgentThoughtChunk != nil:
		c := *u.AgentThoughtChunk
		return splitChunk(u, c.Content, c.MessageId, func(b acp.ContentBlock, id *acp.MessageId) acp.SessionUpdate {
			piece := c
			piece.Content, piece.MessageId = b, id
			return acp.SessionUpdate{AgentThoughtChunk: &piece}
		})
	case u.SessionMessageChunk != nil:
		c := *u.SessionMessageChunk
		pieces := splitBlock(c.Content)
		if pieces == nil {
			return []acp.SessionUpdate{u}
		}
		out := make([]acp.SessionUpdate, 0, len(pieces))
		for _, b := range pieces {
			piece := c
			piece.Content = b
			out = append(out, acp.SessionUpdate{SessionMessageChunk: &piece})
		}
		return out
	case u.CompactionUpdate != nil:
		return splitSummary(*u.CompactionUpdate, u)
	}
	return []acp.SessionUpdate{u}
}

func splitChunk(whole acp.SessionUpdate, content acp.ContentBlock, id *acp.MessageId, piece func(acp.ContentBlock, *acp.MessageId) acp.SessionUpdate) []acp.SessionUpdate {
	pieces := splitBlock(content)
	if pieces == nil {
		return []acp.SessionUpdate{whole}
	}
	shared := id
	if shared == nil {
		fresh := acp.MessageId(uuid.NewString())
		shared = &fresh
	}
	out := make([]acp.SessionUpdate, 0, len(pieces))
	for _, b := range pieces {
		out = append(out, piece(b, shared))
	}
	return out
}

func splitSummary(c acp.SessionCompactionUpdate, whole acp.SessionUpdate) []acp.SessionUpdate {
	blocks, ok := c.Summary.Value()
	if !ok {
		return []acp.SessionUpdate{whole}
	}
	var pieces []acp.ContentBlock
	for _, b := range blocks {
		if split := splitBlock(b); split != nil {
			pieces = append(pieces, split...)
		} else {
			pieces = append(pieces, b)
		}
	}
	if len(pieces) == len(blocks) {
		return []acp.SessionUpdate{whole}
	}
	c.Summary = acp.PatchSet(pieces[:1])
	out := []acp.SessionUpdate{{CompactionUpdate: &c}}
	for _, b := range pieces[1:] {
		out = append(out, acp.SessionUpdate{CompactionSummaryChunk: &acp.SessionUpdateCompactionSummaryChunk{CompactionId: c.CompactionId, Content: b}})
	}
	return out
}

func splitBlock(b acp.ContentBlock) []acp.ContentBlock {
	if b.Text == nil {
		return nil
	}
	texts := splitText(b.Text.Text)
	if texts == nil {
		return nil
	}
	out := make([]acp.ContentBlock, 0, len(texts))
	for _, t := range texts {
		piece := *b.Text
		piece.Text = t
		out = append(out, acp.ContentBlock{Text: &piece})
	}
	return out
}

func splitText(text string) []string {
	if len(text)*6 <= maxChunkBytes {
		return nil
	}
	var pieces []string
	start, cost := 0, 0
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		n := encodedLen(r, size)
		if cost+n > maxChunkBytes && i > start {
			pieces = append(pieces, text[start:i])
			start, cost = i, 0
		}
		cost += n
		i += size
	}
	if pieces == nil {
		return nil
	}
	return append(pieces, text[start:])
}

func encodedLen(r rune, size int) int {
	switch {
	case r == '"' || r == '\\' || r == '\n' || r == '\r' || r == '\t':
		return 2
	case r < 0x20 || r == '<' || r == '>' || r == '&' || r == '\u2028' || r == '\u2029' || r == utf8.RuneError && size == 1:
		return 6
	}
	return size
}
