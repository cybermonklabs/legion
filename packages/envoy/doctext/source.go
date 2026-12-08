package doctext

import (
	"bytes"
	"sort"
)

// parseView holds normalized parser input and the original CR offsets omitted from CRLF pairs.
// Lone CR bytes occupy their original positions and become LF only in the parser's view.
type parseView struct {
	source  []byte
	dropped []int
}

func newParseView(source []byte) parseView {
	first := bytes.IndexByte(source, '\r')
	if first < 0 {
		return parseView{source: source}
	}
	view := parseView{source: make([]byte, 0, len(source))}
	view.source = append(view.source, source[:first]...)
	for at := first; at < len(source); at++ {
		if source[at] != '\r' {
			view.source = append(view.source, source[at])
			continue
		}
		if at+1 < len(source) && source[at+1] == '\n' {
			view.dropped = append(view.dropped, at)
			at++
		}
		view.source = append(view.source, '\n')
	}
	return view
}

func (view parseView) original(at int) int {
	return at + sort.Search(len(view.dropped), func(i int) bool { return view.dropped[i]-i >= at })
}

func (view parseView) originalRanges(ranges [][2]int) [][2]int {
	for i := range ranges {
		ranges[i][0] = view.original(ranges[i][0])
		ranges[i][1] = view.original(ranges[i][1])
	}
	return ranges
}

func (view parseView) originalMask(mask []bool, length int) []bool {
	if len(view.dropped) == 0 && len(mask) == length {
		return mask
	}
	original := make([]bool, length)
	for at, allowed := range mask {
		if allowed {
			for i, end := view.original(at), view.original(at+1); i < end; i++ {
				original[i] = true
			}
		}
	}
	return original
}
