package gateway

import (
	"strconv"
	"unicode/utf8"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
)

const (
	maxChunkBytes  = 64 << 10
	chunkTextBytes = maxChunkBytes - 8<<10
)

func chunkKey(m updateMeta) string {
	if m.seq != 0 && !m.checkpoint {
		return strconv.FormatInt(m.seq, 10)
	}
	return uuid.NewString()
}

func chunkUpdate(u acp.SessionUpdate, key string) []acp.SessionUpdate {
	switch {
	case u.UserMessageChunk != nil:
		c := *u.UserMessageChunk
		return splitChunk(u, c.Content, messageID(c.MessageId, "user-"+key), func(b acp.ContentBlock, id *acp.MessageId) acp.SessionUpdate {
			piece := c
			piece.Content, piece.MessageId = b, id
			return acp.SessionUpdate{UserMessageChunk: &piece}
		})
	case u.AgentMessageChunk != nil:
		c := *u.AgentMessageChunk
		return splitChunk(u, c.Content, messageID(c.MessageId, "agent-"+key), func(b acp.ContentBlock, id *acp.MessageId) acp.SessionUpdate {
			piece := c
			piece.Content, piece.MessageId = b, id
			return acp.SessionUpdate{AgentMessageChunk: &piece}
		})
	case u.AgentThoughtChunk != nil:
		c := *u.AgentThoughtChunk
		return splitChunk(u, c.Content, messageID(c.MessageId, "thought-"+key), func(b acp.ContentBlock, id *acp.MessageId) acp.SessionUpdate {
			piece := c
			piece.Content, piece.MessageId = b, id
			return acp.SessionUpdate{AgentThoughtChunk: &piece}
		})
	case u.SessionMessageChunk != nil:
		c := *u.SessionMessageChunk
		return splitChunk(u, c.Content, nil, func(b acp.ContentBlock, _ *acp.MessageId) acp.SessionUpdate {
			piece := c
			piece.Content = b
			return acp.SessionUpdate{SessionMessageChunk: &piece}
		})
	case u.CompactionUpdate != nil:
		return splitSummary(*u.CompactionUpdate, u)
	case u.ToolCall != nil, u.ToolCallUpdate != nil:
		return []acp.SessionUpdate{capToolCall(u)}
	}
	return []acp.SessionUpdate{u}
}

func messageID(id *acp.MessageId, fallback string) *acp.MessageId {
	if id != nil {
		return id
	}
	fresh := acp.MessageId(fallback)
	return &fresh
}

func splitChunk(whole acp.SessionUpdate, content acp.ContentBlock, id *acp.MessageId, piece func(acp.ContentBlock, *acp.MessageId) acp.SessionUpdate) []acp.SessionUpdate {
	pieces := splitBlock(content)
	if pieces == nil {
		return []acp.SessionUpdate{whole}
	}
	out := make([]acp.SessionUpdate, 0, len(pieces))
	for _, b := range pieces {
		out = append(out, piece(b, id))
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
	if len(text)*6 <= chunkTextBytes || encodedCost(text) <= chunkTextBytes {
		return nil
	}
	var pieces []string
	for text != "" {
		piece := prefixWithin(text, chunkTextBytes)
		pieces = append(pieces, piece)
		text = text[len(piece):]
	}
	return pieces
}

func encodedCost(s string) int {
	n := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		n += encodedLen(r, size)
		i += size
	}
	return n
}

func prefixWithin(s string, budget int) string {
	cost := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		n := encodedLen(r, size)
		if cost+n > budget {
			return s[:i]
		}
		cost += n
		i += size
	}
	return s
}

func suffixWithin(s string, budget int) string {
	cost := 0
	for i := len(s); i > 0; {
		r, size := utf8.DecodeLastRuneInString(s[:i])
		n := encodedLen(r, size)
		if cost+n > budget {
			return s[i:]
		}
		cost += n
		i -= size
	}
	return s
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
