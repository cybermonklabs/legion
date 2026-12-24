package toolwrap

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

type segmentedOutput struct {
	input string
	step  int
	end   error
}

func (r *segmentedOutput) Read(p []byte) (int, error) {
	if len(r.input) == 0 {
		return 0, r.end
	}
	n := copy(p[:min(len(p), r.step)], r.input)
	r.input = r.input[n:]
	return n, nil
}

func FuzzMaskAcrossChunks(f *testing.F) {
	f.Add(uint16(1), uint16(0))
	f.Add(uint16(17), uint16(32767))
	f.Add(uint16(4096), uint16(32768))
	f.Fuzz(func(t *testing.T, block, offset uint16) {
		const parts = "/>ab+cde?|Lz5hYitjZGU/|Lz5hYitjZGU_|%2F%3eab%2Bcde%3f"
		const marker = "[redacted:CRED]"
		left := strings.Repeat("!", int(offset)) + "\xf0\x9f"
		right := "\x8d\x95|normal|" + strings.Repeat("?", int(offset)%31)
		forms := maskForms([]string{"CRED=/>ab+cde?", "SHORT=normal"}, []string{"CRED", "SHORT"})
		var got bytes.Buffer
		err := maskOutput(&got, &segmentedOutput{input: left + parts + right, step: 1 + int(block)%32768, end: io.EOF}, forms)
		want := left + marker + "|" + marker + "|" + marker + "|" + marker + right
		if err != nil || got.String() != want {
			t.Fatalf("partition %d, offset %d: got %d bytes and error %v, want %d masked bytes", block, offset, got.Len(), err, len(want))
		}
	})
}

func TestMaskWholeOverlappingSpan(t *testing.T) {
	forms := maskForms([]string{"ONE=12345678", "TWO=678abcde"}, []string{"ONE", "TWO"})
	var got bytes.Buffer
	err := maskOutput(&got, &segmentedOutput{input: ":12345678abcde:", step: 1, end: io.EOF}, forms)
	if err != nil || got.String() != ":[redacted:ONE]:" {
		t.Fatalf("got %q, %v; want the overlapping range fully masked", got.String(), err)
	}
}

func TestMaskedOutputDoesNotFlushUndecidedSuffixOnPipeError(t *testing.T) {
	forms := maskForms([]string{"CRED=ab/cdefg"}, []string{"CRED"})
	var got bytes.Buffer
	lost := errors.New("read stopped")
	input := strings.Repeat("!", 40) + "ab/cd"
	err := maskOutput(&got, &segmentedOutput{input: input, step: 4, end: lost}, forms)
	if !errors.Is(err, lost) || got.Len() == 0 || strings.Trim(got.String(), "!") != "" {
		t.Fatalf("got %q, %v; want only part of the safe prefix and the read error", got.String(), err)
	}
}

func BenchmarkMaskOutput(b *testing.B) {
	forms := maskForms([]string{"CRED=/>ab+cde?"}, []string{"CRED"})
	for _, size := range []int{64 << 10, 64 << 20} {
		name := "64KiB"
		if size > 64<<10 {
			name = "64MiB"
		}
		input := strings.Repeat("plain tool output\n", size/18)
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(input)))
			for b.Loop() {
				if err := maskOutput(io.Discard, strings.NewReader(input), forms); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
