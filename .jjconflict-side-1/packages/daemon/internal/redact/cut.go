package redact

import (
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

func Runes(text string, n int) string {
	text = URLCredentials(text)
	if len(text) <= n {
		return text
	}
	runes, end := 0, 0
	for at := range text {
		switch runes {
		case n - 1:
			end = at
		case n:
			return text[:end] + "…"
		}
		runes++
	}
	return text
}

func Bytes(text string, n int) (kept string, cut bool) {
	text = URLCredentials(text)
	return headOf(text, n), len(text) > n
}

func Head(text string, n int) (kept string, cut int) {
	text = URLCredentials(text)
	kept = headOf(text, n)
	return kept, len(text) - len(kept)
}

func headOf(text string, n int) string {
	if len(text) <= n {
		return text
	}
	end := n
	for i := n; i >= max(0, n-utf8.UTFMax+1); i-- {
		if utf8.RuneStart(text[i]) {
			end = i
			break
		}
	}
	return text[:end]
}

func Tail(text string, n int) (tail string, cut int) {
	return tailOf(URLCredentials(text), n)
}

func tailOf(text string, n int) (tail string, cut int) {
	if len(text) <= n {
		return text, 0
	}
	cut = len(text) - n
	for i := cut; i < min(cut+utf8.UTFMax, len(text)); i++ {
		if utf8.RuneStart(text[i]) {
			cut = i
			break
		}
	}
	return text[cut:], cut
}

func Ends(text string, n int) string {
	text = URLCredentials(text)
	if len(text) <= n {
		return text
	}
	room := n - endsMarkLen(len(text))
	if room < 0 {
		return headOutsideURLs(text, n)
	}
	head := headOutsideURLs(text, room/2)
	tail := tailOutsideURLs(text, room-len(head))
	cut := len(text) - len(head) - len(tail)
	var ends strings.Builder
	ends.Grow(len(head) + endsMarkLen(cut) + len(tail))
	ends.WriteString(head)
	ends.WriteString(endsMarkOpen)
	var count [20]byte
	ends.Write(strconv.AppendInt(count[:0], int64(cut), 10))
	ends.WriteString(endsMarkClose)
	ends.WriteString(tail)
	return ends.String()
}

const (
	endsMarkOpen  = " ["
	endsMarkClose = " bytes cut] "
)

func EndsMark(cut int) string {
	return endsMarkOpen + strconv.Itoa(cut) + endsMarkClose
}

func endsMarkLen(cut int) int {
	digits := 1
	for ; cut >= 10; cut /= 10 {
		digits++
	}
	return len(endsMarkOpen) + digits + len(endsMarkClose)
}

func headOutsideURLs(text string, n int) string {
	head := headOf(text, n)
	if start, _, inside := urlWordAround(text, len(head)); inside {
		return text[:start]
	}
	return head
}

func tailOutsideURLs(text string, n int) string {
	tail, cut := tailOf(text, n)
	if _, end, inside := urlWordAround(text, cut); inside {
		return text[end:]
	}
	return tail
}

func urlWordAround(text string, at int) (start, end int, inside bool) {
	if at <= 0 || at >= len(text) {
		return 0, 0, false
	}
	if start = strings.LastIndexFunc(text[:at], endsURL); start >= 0 {
		_, size := utf8.DecodeRuneInString(text[start:])
		start += size
	} else {
		start = 0
	}
	end = at + orLen(strings.IndexFunc(text[at:], endsURL), len(text)-at)
	if start == at || end == at {
		return 0, 0, false
	}
	return start, end, strings.Contains(text[start:end], "://")
}

func Read(text string, cut bool) string {
	if cut {
		end := len(text)
		for end > 0 && !EndsURLByte(text[end-1]) {
			end--
		}
		if strings.Contains(text[end:], "://") {
			text = text[:end]
		}
	}
	return URLCredentials(text)
}

func ReadBounded(r io.Reader, limit int) (kept []byte, cut bool, err error) {
	kept, err = io.ReadAll(io.LimitReader(r, int64(limit)+1))
	cut = len(kept) > limit || err != nil
	return kept[:min(len(kept), limit)], cut, err
}
