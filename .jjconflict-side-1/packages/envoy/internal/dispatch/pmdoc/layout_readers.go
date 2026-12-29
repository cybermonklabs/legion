package pmdoc

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type blockFence struct {
	char  byte
	width int32
}

func (f blockFence) open() bool {
	return f.char != 0
}

func (f blockFence) line() string {
	return strings.Repeat(string(f.char), int(f.width))
}

type blockCarry struct {
	fence         blockFence
	questionFence blockFence
	frontMatter   bool
}

func (c blockCarry) mentionText(own string, first bool) (string, int) {
	context := c.frontMatterContext(own, first)
	if !c.fence.open() {
		return context + own, len(context)
	}
	line := c.fence.line()
	return context + line + "\n" + own, len(context) + len(line) + 1
}

func (c blockCarry) questionText(own string, first bool) string {
	prefix := c.frontMatterContext(own, first)
	if c.questionFence.open() {
		prefix += c.questionFence.line() + "\n"
	}
	return prefix + own
}

func (c blockCarry) frontMatterContext(own string, first bool) string {
	switch {
	case c.frontMatter:
		return "---\n"
	case !first && (frontMatterFence(firstLine(own)) || strings.HasPrefix(own, text.ByteOrderMark)):
		return "\n"
	}
	return ""
}

func (c blockCarry) after(own string, first bool) blockCarry {
	out := blockCarry{fence: c.fence, questionFence: c.questionFence, frontMatter: frontMatterAfter(own, first, c.frontMatter)}
	if strings.Contains(own, "```") || strings.Contains(own, "~~~") {
		scan, _ := c.mentionText(own, first)
		out.fence = fenceLeftOpen(scan)
		out.questionFence = questionFenceLeftOpen(c.questionText(own, first))
	}
	return out
}

func fenceLeftOpen(body string) blockFence {
	probe := body + "\nZ"
	at := len(body) + 1
	for _, code := range text.CodeRanges(probe) {
		if !code.Block || code.Start > at || code.End <= at {
			continue
		}
		line := firstLine(probe[code.Start:])
		line = strings.TrimLeft(line, " \t")
		if len(line) == 0 || line[0] != '`' && line[0] != '~' {
			return blockFence{}
		}
		width := 0
		for width < len(line) && line[width] == line[0] {
			width++
		}
		return blockFence{char: line[0], width: int32(width)}
	}
	return blockFence{}
}

func questionFenceLeftOpen(markdown string) blockFence {
	for _, block := range scanBlocks(markdown, false).opened {
		if block.kind == scanFence && block.parent != nil && block.parent.kind == scanDocument {
			return blockFence{char: block.char, width: int32(block.run)}
		}
	}
	return blockFence{}
}

func frontMatterAfter(own string, first bool, open bool) bool {
	at := 0
	if first {
		own, _ = text.WithoutLeadingMark(own)
		end, next := mentionLineEnd(own, 0)
		if !frontMatterFence(own[:end]) {
			return false
		}
		open, at = true, next
	}
	for open && at < len(own) {
		end, next := mentionLineEnd(own, at)
		if frontMatterFence(own[at:end]) {
			return false
		}
		at = next
	}
	return open
}

func firstLine(body string) string {
	end, _ := mentionLineEnd(body, 0)
	return body[:end]
}

func mentionLineEnd(body string, offset int) (end, next int) {
	found := strings.IndexByte(body[offset:], '\n')
	if found < 0 {
		return len(body), len(body)
	}
	end = offset + found
	if end > offset && body[end-1] == '\r' {
		return end - 1, end + 1
	}
	return end, end + 1
}
