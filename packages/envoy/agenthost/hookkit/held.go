package hookkit

import (
	"io"
	"strings"
	"sync"
)

// Withheld stands where a held secret was.
const Withheld = "<withheld>"

const scrubRun = 10

// Held is the set of secrets that one hook run holds, so that nothing it prints shows one: each
// run of ten UTF-16 code units of a held value is withheld wherever it appears, as the plugins'
// scrub does.
type Held struct {
	mu      sync.Mutex
	values  map[string]bool
	windows map[[scrubRun]uint16]bool
}

// Hold adds value to the secrets that the run withholds. A value shorter than ten UTF-16 code units
// is not held.
func (h *Held) Hold(value string) string {
	units := UTF16(value)
	if len(units) < scrubRun {
		return value
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.values == nil {
		h.values = map[string]bool{}
		h.windows = map[[scrubRun]uint16]bool{}
	}
	if h.values[value] {
		return value
	}
	h.values[value] = true
	for at := 0; at+scrubRun <= len(units); at++ {
		h.windows[[scrubRun]uint16(units[at:at+scrubRun])] = true
	}
	return value
}

// Scrub is text with each held secret withheld.
func (h *Held) Scrub(text string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.windows) == 0 || len(text) < scrubRun {
		return text
	}
	units := UTF16(text)
	type span struct{ start, end int }
	var spans []span
	for at := 0; at+scrubRun <= len(units); at++ {
		if !h.windows[[scrubRun]uint16(units[at:at+scrubRun])] {
			continue
		}
		end := at + scrubRun
		if n := len(spans); n > 0 && at <= spans[n-1].end {
			spans[n-1].end = end
		} else {
			spans = append(spans, span{at, end})
		}
	}
	if len(spans) == 0 {
		return text
	}
	var out strings.Builder
	from := 0
	for _, s := range spans {
		out.WriteString(FromUTF16(units[from:s.start]))
		out.WriteString(Withheld)
		from = s.end
	}
	out.WriteString(FromUTF16(units[from:]))
	return out.String()
}

// Writer is w with every write scrubbed of h's secrets.
func (h *Held) Writer(w io.Writer) io.Writer { return scrubbing{h, w} }

type scrubbing struct {
	held *Held
	w    io.Writer
}

func (s scrubbing) Write(p []byte) (int, error) {
	if _, err := io.WriteString(s.w, s.held.Scrub(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}
