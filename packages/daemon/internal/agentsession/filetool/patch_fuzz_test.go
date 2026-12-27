package filetool

import (
	"fmt"
	"strings"
	"testing"
)

func FuzzPatchAgreesWithSplice(f *testing.F) {
	for _, flags := range []uint16{0, 1, 2, 3, 4, 5, 6, 7, 8, 16, 17, 24, 32, 33, 40, 48, 64, 96, 128, 135, 256, 263} {
		f.Add([]byte("seed\xff\x00"), flags)
	}
	f.Fuzz(func(t *testing.T, input []byte, flags uint16) {
		if len(input) > 256 {
			input = input[:256]
		}
		eol := "\n"
		if flags&1 != 0 {
			eol = "\r\n"
		}
		otherEnding := eol
		if flags&2 != 0 {
			if eol == "\n" {
				otherEnding = "\r\n"
			} else {
				otherEnding = "\n"
			}
		}
		old := fmt.Sprintf("\told ‘%x’ \t", input)
		after := "end\xff" + otherEnding
		ending := eol
		if flags&4 != 0 {
			after, ending = "", ""
		}
		before := string(input) + otherEnding + " context \t" + eol
		if flags&8 != 0 {
			before = before + old + eol + before
		}
		want := before + "\tnew" + ending + after
		original := before + old + ending + after
		context, remove, anchor := " context \t", old, ""
		if flags&16 != 0 {
			context, remove = strings.TrimSpace(context), strings.TrimSpace(remove)
		}
		if flags&32 != 0 {
			anchor, context = strings.TrimSpace(remove), ""
		}
		if flags&64 != 0 {
			remove = strings.NewReplacer("‘", "'", "’", "'").Replace(remove)
		}
		body := "@@ " + anchor + "\n"
		if context != "" {
			body += " " + context + "\n"
		}
		switch {
		case flags&256 != 0:
			body += "+\tnew\n " + remove
			want = before + "\tnew" + eol + old + ending + after
		case flags&128 != 0:
			body += "-" + remove
			want = before + after
		default:
			body += "-" + remove + "\n+\tnew"
		}
		patch, err := parsePatch("*** Begin Patch\n*** Update File: f\n" + body + "\n*** End Patch")
		if err != nil {
			t.Fatal(err)
		}
		got, err := applyHunks(original, patch[0].hunks)
		if err == nil {
			if got != want {
				t.Fatalf("patch %q changed wrong bytes: got %q, want %q", body, got, want)
			}
		} else if flags&(8|64) == 0 {
			t.Fatalf("patch %q refused: %v; original %q", body, err, original)
		}
	})
}
