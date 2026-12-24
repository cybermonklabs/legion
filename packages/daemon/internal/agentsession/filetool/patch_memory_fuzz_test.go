package filetool

import (
	"fmt"
	"strings"
	"testing"
)

// The matcher is pure, so its property runs in memory: thousands of patches a
// second instead of tens. Each patch comes from edits at known places in a
// file with repeated and whitespace-variant lines; the oracle splices those
// edits at those places. Hunks may share context with the hunk before them, as
// models write them; then only the intended bytes or a refusal is right.
func FuzzHunksAgreeWithSplice(f *testing.F) {
	f.Add([]byte("seed"), false)
	f.Add([]byte{9, 1, 0, 1, 2, 3, 4, 5, 1, 1, 1, 0, 1, 2, 1, 0, 1, 1}, true)
	// Found in review: hunk 2's context is a line hunk 1 used.
	f.Add([]byte{9, 0, 0, 1, 0, 2, 0, 2, 1, 1, 0, 1, 0, 1, 1, 1, 1, 0, 0, 0, 0, 0}, false)
	f.Fuzz(func(t *testing.T, data []byte, crlf bool) {
		next := func(n int) int {
			if len(data) == 0 {
				return 0
			}
			v := int(data[0]) % n
			data = data[1:]
			return v
		}
		eol := "\n"
		if crlf {
			eol = "\r\n"
		}
		vocab := []string{"a", "b", "c", "  a", "\tb", "d"}
		lines := make([]string, 2+next(12))
		for i := range lines {
			lines[i] = vocab[next(len(vocab))]
		}
		n := len(lines)
		type edit struct{ s, before, removed, after, added int }
		var edits []edit
		end := 0
		for k := 0; k < 1+next(3) && end < n; k++ {
			e := edit{s: end + next(n-end), before: next(3), removed: next(3), after: next(3), added: next(3)}
			e.before = min(e.before, e.s)
			e.removed = min(e.removed, n-e.s)
			e.after = min(e.after, n-e.s-e.removed)
			if e.before+e.removed+e.after == 0 || e.removed+e.added == 0 {
				continue
			}
			edits = append(edits, e)
			end = e.s + e.removed + e.after
		}
		if len(edits) == 0 {
			return
		}
		trim, anchor := next(2) == 1, next(2) == 1
		var body, want strings.Builder
		cursor, added := 0, 0
		for _, e := range edits {
			old := func(i int) string {
				if trim {
					return strings.TrimSpace(lines[i])
				}
				return lines[i]
			}
			body.WriteString("@@")
			if anchor {
				body.WriteString(" " + old(e.s-e.before))
			}
			body.WriteString("\n")
			for i := e.s - e.before; i < e.s; i++ {
				body.WriteString(" " + old(i) + "\n")
			}
			for i := e.s; i < e.s+e.removed; i++ {
				body.WriteString("-" + old(i) + "\n")
			}
			for ; cursor < e.s; cursor++ {
				want.WriteString(lines[cursor] + eol)
			}
			for range e.added {
				added++
				line := fmt.Sprintf("new%d", added)
				body.WriteString("+" + line + "\n")
				want.WriteString(line + eol)
			}
			for i := e.s + e.removed; i < e.s+e.removed+e.after; i++ {
				body.WriteString(" " + old(i) + "\n")
			}
			cursor = e.s + e.removed
		}
		for ; cursor < n; cursor++ {
			want.WriteString(lines[cursor] + eol)
		}
		ops, err := parsePatch("*** Begin Patch\n*** Update File: f\n" + body.String() + "*** End Patch")
		if err != nil {
			t.Fatalf("a derived patch does not parse: %v\n%s", err, body.String())
		}
		original := strings.Join(lines, eol) + eol
		got, err := applyHunks(original, ops[0].hunks)
		if err == nil && got != want.String() {
			t.Fatalf("success with wrong bytes (trim=%v anchor=%v)\nfile %q\npatch:\n%s\ngot  %q\nwant %q", trim, anchor, original, body.String(), got, want.String())
		}
	})
}
