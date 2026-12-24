package toolwrap

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/url"
	"strings"
)

// errOutputCut ends a transcript while more bytes could still follow: the drain
// deadline after a normal exit, or the end of the pipe after a stop. Every byte
// is decided except a trailing partial credential, which stays unwritten.
var errOutputCut = errors.New("tool output cut before its writers finished")

// MinSecretBytes excludes short ordinary words from automatic output masking.
const MinSecretBytes = 8

// maskForms derives exact byte forms from the marked entries of the final tool
// environment. The set stays in the supervisor; the child gets only its usual env.
func maskForms(env, names []string) []maskForm {
	var forms []maskForm
	for _, name := range names {
		for _, variable := range env {
			key, value, _ := strings.Cut(variable, "=")
			if key != name || len(value) < MinSecretBytes {
				continue
			}
			marker := "[redacted:" + name + "]"
			add := func(form string, percent bool) {
				// Escape templates only fold the case of digits inside %XX. Literal
				// and Base64 values remain case-sensitive.
				for _, old := range forms {
					if old.value == form && old.percent == percent {
						return
					}
				}
				forms = append(forms, maskForm{value: form, marker: marker, percent: percent})
			}
			add(value, false)
			padded := make([]byte, len(value)+2)
			copy(padded[2:], value)
			buf := make([]byte, 0, base64.StdEncoding.EncodedLen(len(padded)))
			for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding} {
				for shift, skip := range [...]int{0, 2, 3} {
					encoded := enc.AppendEncode(buf[:0], padded[2-shift:])
					raw := bytes.TrimRight(encoded, "=")
					partial := len(raw) < len(encoded)
					if shift == 0 {
						add(string(encoded), false)
						if !partial {
							continue
						}
						add(string(raw), false)
					}
					// Match the characters that depend only on the secret. Skip
					// those that include preceding or following bits.
					if partial {
						raw = raw[:len(raw)-1]
					}
					add(string(raw[skip:]), false)
				}
			}
			add(url.PathEscape(value), true)
			add(url.QueryEscape(value), true)
			const hex = "0123456789ABCDEF"
			all := make([]byte, 0, len(value)*3)
			for i := range len(value) {
				b := value[i]
				all = append(all, '%', hex[b>>4], hex[b&15])
			}
			add(string(all), true)
			break
		}
	}
	return forms
}

type maskForm struct {
	value, marker string
	percent       bool
}

func hexUpper(b byte) byte {
	if b >= 'a' && b <= 'f' {
		return b - ('a' - 'A')
	}
	return b
}

// begins reports whether b, shorter than the form, is how the form begins.
func (form maskForm) begins(b []byte) bool {
	if len(b) >= len(form.value) {
		return false
	}
	for n, got := range b {
		if form.percent && n > 0 && (form.value[n-1] == '%' || n > 1 && form.value[n-2] == '%') {
			got = hexUpper(got)
		}
		if got != form.value[n] {
			return false
		}
	}
	return true
}

// partialStart returns where a trailing partial credential begins in b, at or
// after from, or len(b) when b does not end with one.
func partialStart(b []byte, from int, forms []maskForm) int {
	for p := from; p < len(b); p++ {
		for _, f := range forms {
			if f.begins(b[p:]) {
				return p
			}
		}
	}
	return len(b)
}

func (form maskForm) find(b []byte, from int) int {
	if from+len(form.value) > len(b) {
		return -1
	}
	if !form.percent {
		if i := bytes.Index(b[from:], []byte(form.value)); i >= 0 {
			return from + i
		}
		return -1
	}
	for candidates := b[:len(b)-len(form.value)+1]; from < len(candidates); from++ {
		i := bytes.IndexByte(candidates[from:], form.value[0])
		if i < 0 {
			break
		}
		from += i
		part := b[from : from+len(form.value)]
		matches := true
		for n := 0; n < len(part); n++ {
			if part[n] != form.value[n] {
				matches = false
				break
			}
			if form.value[n] == '%' && n+2 < len(part) {
				if hexUpper(part[n+1]) != form.value[n+1] || hexUpper(part[n+2]) != form.value[n+2] {
					matches = false
					break
				}
				n += 2
			}
		}
		if matches {
			return from
		}
	}
	return -1
}

// maskOutput reads one stream and writes only masked bytes. It waits until the
// start of every possible match is decided, even when reads cut a credential in
// two. When input stops early it writes everything except a trailing partial
// credential. Its working storage depends on the largest form and number of
// forms, not output size.
func maskOutput(dst io.Writer, src io.Reader, forms []maskForm) error {
	lookahead := 0
	for _, form := range forms {
		lookahead = max(lookahead, len(form.value)-1)
	}
	const block = 32 << 10
	buf := make([]byte, block+lookahead)
	pos := make([]int, len(forms))
	out := bufio.NewWriterSize(dst, block)
	pending, masked := 0, 0
	for {
		n, readErr := src.Read(buf[pending:])
		b := buf[:pending+n]
		limit := max(0, len(b)-lookahead)
		switch {
		case readErr == io.EOF:
			limit = len(b)
		case readErr != nil:
			limit = partialStart(b, limit, forms)
		}
		for i, f := range forms {
			pos[i] = f.find(b, 0)
		}
		for {
			first, start := -1, limit
			for i, p := range pos {
				if p >= 0 && (p < start || p == start && first >= 0 && len(forms[i].value) > len(forms[first].value)) {
					first, start = i, p
				}
			}
			if first < 0 {
				break
			}
			f := forms[first]
			if start >= masked {
				if _, err := out.Write(b[masked:start]); err != nil {
					return err
				}
				if _, err := out.WriteString(f.marker); err != nil {
					return err
				}
			}
			masked = max(masked, start+len(f.value))
			pos[first] = f.find(b, start+1)
		}
		if masked < limit {
			if _, err := out.Write(b[masked:limit]); err != nil {
				return err
			}
		}
		if err := out.Flush(); err != nil {
			return err
		}
		if readErr != nil {
			if readErr == io.EOF || readErr == errOutputCut {
				return nil
			}
			return readErr
		}
		pending = copy(buf, b[limit:])
		masked = max(0, masked-limit)
	}
}
