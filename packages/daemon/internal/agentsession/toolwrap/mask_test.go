package toolwrap

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"sort"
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

func TestMaskCanonicalAcrossChunks(t *testing.T) {
	const parts = "/>ab+cde?|Lz5hYitjZGU/|Lz5hYitjZGU_|%2F%3eab%2Bcde%3f"
	const marker = "[redacted:CRED]"
	forms := maskForms([]string{"CRED=/>ab+cde?", "SHORT=normal"}, []string{"CRED", "SHORT"})
	for _, tc := range []struct{ block, offset int }{{1, 0}, {17, 32767}, {4096, 32768}} {
		left := strings.Repeat("!", tc.offset) + "\xf0\x9f"
		right := "\x8d\x95|normal|" + strings.Repeat("?", tc.offset%31)
		var got bytes.Buffer
		err := maskOutput(&got, &segmentedOutput{input: left + parts + right, step: 1 + tc.block, end: io.EOF}, forms)
		want := left + marker + "|" + marker + "|" + marker + "|" + marker + right
		if err != nil || got.String() != want {
			t.Fatalf("partition %d, offset %d: got %d bytes and error %v, want %d masked bytes", tc.block, tc.offset, got.Len(), err, len(want))
		}
	}
}

func TestMaskBase64Alignments(t *testing.T) {
	// These bytes produce alphabet-specific characters at all three alignments.
	const value = "ab\xff\xff\xff/cdef"
	for _, variant := range []struct {
		name string
		enc  *base64.Encoding
	}{
		{"standard", base64.StdEncoding},
		{"standard-unpadded", base64.RawStdEncoding},
		{"url", base64.URLEncoding},
		{"url-unpadded", base64.RawURLEncoding},
	} {
		for _, tc := range []struct{ name, prefix, suffix string }{
			{"whole", "", ""},
			{"following-byte", "", "\xff"},
			{"offset-one", "a", ""},
			{"offset-two", "user:", ""},
			{"offset-two-following-byte", "user:", "\xff"},
			{"newline", "", "\n"},
		} {
			t.Run(variant.name+"/"+tc.name, func(t *testing.T) {
				for _, secret := range []string{value[:8], value[:9], value} {
					forms := maskForms([]string{"CRED=" + secret}, []string{"CRED"})
					encoded := variant.enc.EncodeToString([]byte(tc.prefix + secret + tc.suffix))
					const left, right = "Authorization: Basic ", "\nuntouched text\n"
					var got bytes.Buffer
					err := maskOutput(&got, &segmentedOutput{input: left + encoded + right, step: 2, end: io.EOF}, forms)
					text := got.String()
					if err != nil || !strings.HasPrefix(text, left) || !strings.HasSuffix(text, right) ||
						strings.Count(text, "[redacted:CRED]") != 1 || strings.Contains(text, encoded) {
						t.Fatalf("length %d: output %q, %v; want one marker in the encoded value only", len(secret), text, err)
					}
					if tc.prefix == "" && tc.suffix == "" && text != left+"[redacted:CRED]"+right {
						t.Fatalf("standalone encoding was not fully replaced: %q", text)
					}
				}
			})
		}
	}
}

// referenceMask enumerates matches in the complete input before merging overlaps.
// A span uses the marker of the earliest, longest match, with ties in form order.
func referenceMask(in []byte, forms []maskForm) []byte {
	type span struct {
		start, end int
		marker     string
	}
	var spans []span
	for _, f := range forms {
		for p := f.find(in, 0); p >= 0; p = f.find(in, p+1) {
			spans = append(spans, span{p, p + len(f.value), f.marker})
		}
	}
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].start != spans[j].start {
			return spans[i].start < spans[j].start
		}
		return spans[i].end > spans[j].end
	})
	var out []byte
	at := 0
	for _, s := range spans {
		if s.start >= at {
			out = append(out, in[at:s.start]...)
			out = append(out, s.marker...)
		}
		at = max(at, s.end)
	}
	return append(out, in[at:]...)
}

type maskStepReader struct {
	in    []byte
	steps []byte
	i     int
}

func (r *maskStepReader) Read(p []byte) (int, error) {
	if len(r.in) == 0 {
		return 0, io.EOF
	}
	step := 1
	if len(r.steps) != 0 {
		step += int(r.steps[r.i%len(r.steps)]) * int(r.steps[(r.i+1)%len(r.steps)])
		r.i++
	}
	n := copy(p[:min(len(p), step)], r.in)
	r.in = r.in[n:]
	return n, nil
}

func FuzzMaskAcrossChunks(f *testing.F) {
	f.Add("abcdefgh", "12345678", []byte("xxabcdefgh12345678yy"), []byte{3, 7})
	f.Add("ab/cd+ef?", "cd+ef?gh", []byte("ab%2Fcd%2bef%3Fgh YWIvY2QrZWY/"), []byte{1})
	f.Add("12345678", "678abcde", []byte(":12345678abcde:"), []byte{0})
	f.Fuzz(func(t *testing.T, one, two string, body, steps []byte) {
		if len(one) > 128 || len(two) > 128 || len(body) > 1<<15 ||
			strings.ContainsAny(one, "=\x00") || strings.ContainsAny(two, "=\x00") {
			t.Skip()
		}
		forms := maskForms([]string{"ONE=" + one, "TWO=" + two}, []string{"ONE", "TWO"})
		var input []byte
		for i, b := range body {
			input = append(input, b)
			if len(forms) != 0 && b%5 == 0 {
				input = append(input, forms[i%len(forms)].value...)
			}
		}
		want := referenceMask(input, forms)
		var got bytes.Buffer
		if err := maskOutput(&got, &maskStepReader{in: input, steps: steps}, forms); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Bytes(), want) {
			t.Fatalf("streamed %q\nreference %q", got.Bytes(), want)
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

func TestMaskCutKeepsOrdinaryTailAndDropsAPartialCredential(t *testing.T) {
	forms := maskForms([]string{"CRED=ab/cdefg"}, []string{"CRED"})
	lost := errors.New("read stopped")
	safe := strings.Repeat("!", 40)
	for _, tc := range []struct {
		name, input, want string
		end, err          error
	}{
		{"cut, ordinary tail without newline", "ordinary tail, no newline", "ordinary tail, no newline", errOutputCut, nil},
		{"cut, partial literal", "token=ab/cd", "token=", errOutputCut, nil},
		{"cut, partial percent with lower-case hex", "token=ab%2fc", "token=", errOutputCut, nil},
		{"cut, whole credential then partial", "ab/cdefg ab/c", "[redacted:CRED] ", errOutputCut, nil},
		{"end of stream writes what the tool printed", "token=ab/cd", "token=ab/cd", io.EOF, nil},
		{"read error keeps the ordinary bytes", safe + "ab/cd", safe, lost, lost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for step := 1; step <= len(tc.input); step++ {
				var got bytes.Buffer
				err := maskOutput(&got, &segmentedOutput{input: tc.input, step: step, end: tc.end}, forms)
				if !errors.Is(err, tc.err) || got.String() != tc.want {
					t.Fatalf("step %d: got %q, %v; want %q, %v", step, got.String(), err, tc.want, tc.err)
				}
			}
		})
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
