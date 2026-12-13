package redact

import (
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Runes is text cut to at most n runes, n at least 1, once URLCredentials has read it whole: what
// the rule leaves of it when that is n runes or fewer, and otherwise its first n-1 runes and "…".
// The rule reads first because a cut made first can end inside a URL's userinfo, before its "@",
// where the rule then finds no userinfo and keeps the start of a user name or a password as the
// URL's host. A rune is what utf8.DecodeRuneInString reads, so a byte that starts no valid
// character counts as one rune and is kept as it is.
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

// Bytes is text cut to at most n bytes, n at least 0, once URLCredentials has read it whole, and
// whether it was cut: what the rule leaves of it when that is n bytes or fewer, and otherwise its
// first n bytes, the end moved back to where a rune starts, looking at most utf8.UTFMax-1 bytes
// back and staying put where none starts there, so a valid character is never split and a run of
// bytes that start no character cannot take the whole result. The rule reads first for the reason
// Runes gives. Bytes writes no ellipsis: a caller that wants one appends it where cut is true.
func Bytes(text string, n int) (kept string, cut bool) {
	text = URLCredentials(text)
	return headOf(text, n), len(text) > n
}

// Head is Bytes' cut of text, and how many bytes of what URLCredentials leaves of text it does
// not keep, 0 when it keeps them all. The count is of the rule's text, not of text: the rule can
// make a text longer, so a count against text could be none, or less than none, for a text Head
// does not keep whole. The rule reads text once, as Bytes reads it.
func Head(text string, n int) (kept string, cut int) {
	text = URLCredentials(text)
	kept = headOf(text, n)
	return kept, len(text) - len(kept)
}

// headOf is Bytes' cut of text, which the rule has read: text where it is n bytes or fewer, and
// otherwise its first n bytes, the end moved back as Bytes says.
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

// Tail is the end of text, at most n bytes of it, n at least 0, once URLCredentials has read it
// whole, and how many bytes of what the rule leaves come before it, 0 when none do. The rule reads
// first because a cut that keeps a text's end can start inside a URL's userinfo or its query,
// after the "://" or the "?", where the rule then finds neither and keeps what the cut left of
// them. Where it cuts, the start moves forward to where a rune starts, looking at most
// utf8.UTFMax-1 bytes ahead and staying put where none starts there, so a valid character is
// never split and a run of bytes that start no character cannot take the whole tail.
func Tail(text string, n int) (tail string, cut int) {
	return tailOf(URLCredentials(text), n)
}

// tailOf is Tail's cut of text, which the rule has read.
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

// Ends is text cut to at most n bytes keeping both its ends, once URLCredentials has read it
// whole: what the rule leaves of it when that is n bytes or fewer, and otherwise its start and its
// end, cut where a rune starts as Bytes and Tail cut, with one mark between them that names how
// many bytes it left out there, ` [<count> bytes cut] ` (EndsMark). What it answers, the mark
// included, is at most n bytes, so Ends of what Ends answered with the same n is that same text:
// a text one process cut, which another cuts again to the same bound, keeps the first cut's count.
// The two ends share what the mark leaves of n, the start taking the first half and the end the
// rest. Both are kept because a text such as an error says what failed at its start and what to
// do about it at its end. The rule reads first for the reason Runes gives. Where n is too small to
// hold the mark of a text this long, Ends keeps the start alone, as Bytes does.
//
// No cut falls inside a word that holds a "://" (urlWordAround): the start ends before such a
// word and the end starts after it, so each URL is kept whole or left out whole. The rule reads a
// URL only whole — it keeps the query of a `file:` URL, the "@" in a local file URL's path and a
// Dispatch reference's pin — and the piece of one that a cut left, read again from inside its
// scheme or without its version, would be a URL the rule takes apart, so the second cut would not
// be the first. A URL longer than the room its end has is left out whole, with the bytes it holds
// counted by the mark.
func Ends(text string, n int) string {
	text = URLCredentials(text)
	if len(text) <= n {
		return text
	}
	// The count the mark names is less than the text's length, so the mark of that length is as
	// long as any mark this text can take.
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

// endsMarkOpen and endsMarkClose are what EndsMark writes before and after its count.
const (
	endsMarkOpen  = " ["
	endsMarkClose = " bytes cut] "
)

// EndsMark is the mark Ends writes between the two ends of a text it cut, naming the count of
// bytes it left out there: ` [<count> bytes cut] `, a space on each side.
func EndsMark(cut int) string {
	return endsMarkOpen + strconv.Itoa(cut) + endsMarkClose
}

// endsMarkLen is len(EndsMark(cut)), cut at least 0, counted rather than built.
func endsMarkLen(cut int) int {
	digits := 1
	for ; cut >= 10; cut /= 10 {
		digits++
	}
	return len(endsMarkOpen) + digits + len(endsMarkClose)
}

// headOutsideURLs is headOf's start of text, which the rule has read, its end moved back to the
// start of the word that holds a "://" it falls inside (urlWordAround).
func headOutsideURLs(text string, n int) string {
	head := headOf(text, n)
	if start, _, inside := urlWordAround(text, len(head)); inside {
		return text[:start]
	}
	return head
}

// tailOutsideURLs is tailOf's end of text, which the rule has read, its start moved forward to the
// end of the word that holds a "://" it falls inside (urlWordAround).
func tailOutsideURLs(text string, n int) string {
	tail, cut := tailOf(text, n)
	if _, end, inside := urlWordAround(text, cut); inside {
		return text[end:]
	}
	return tail
}

// urlWordAround is the word of text a cut at the index at falls inside, text[start:end], where
// that word holds a "://": a run of runes none of which ends a URL (endsURL), the run the rule
// reads a URL in, which starts before at and ends after it. inside is false where at is at either
// end of text or next to a rune that ends a URL, so between two words, and where the word holds
// no "://".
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

// Read is the text a bounded read kept, through URLCredentials, where cut says whether the read's
// bound cut it: whether there was more to read than the read took. Such a cut comes before any
// rule can read the text, and can stop inside a URL before the "@" that ends its userinfo, which
// the rule then cannot find. So where cut is true, Read looks at the run after the last byte that
// ends a URL (EndsURLByte), the whole text where none does: the run the bound stopped inside. It
// drops that run where it holds a "://", since it may then be a URL whose "@" was never read, and
// keeps it otherwise: a URL holds no byte that ends a URL, so one that reaches into the run starts
// in it, its "://" with it, and a run with no "://" holds no part of a URL's userinfo or query.
// Every URL before the run ends at or before the byte before it, as it does in the whole text. The
// rule then reads what is left, which Read answers; with cut false, that is the whole text.
//
// A read tells whether its bound cut it by reading one byte past the bound, as ReadBounded does.
// A read that ended on an error stopped where the error came, which is as unknown a place as the
// bound's, so it is cut too.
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

// ReadBounded reads r to its end or to limit bytes, limit at least 0, and one byte more, so a read
// its bound cut is told from one read whole: it answers the first limit bytes, whether they were
// cut, and the read's error. A read that ended on an error is cut as well, where the error came:
// that can be inside a URL before its "@", as the bound's place can, so a caller that quotes what
// was kept and drops the error still gives it to Read as cut.
func ReadBounded(r io.Reader, limit int) (kept []byte, cut bool, err error) {
	kept, err = io.ReadAll(io.LimitReader(r, int64(limit)+1))
	cut = len(kept) > limit || err != nil
	return kept[:min(len(kept), limit)], cut, err
}
