package compact

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"os"
	"strings"
	"testing"
)

func TestRenderDeterministic(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile("testdata/snapcompact-input.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, api  string
		maxHeight  int
		cellHeight int
	}{
		{"11on16-bw", "anthropic-messages", 1568, 16},
		{"8on22-bw", "openai-responses", 1562, 22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			frames, uncovered, first, err := Render(string(text), ShapeFor(tc.api))
			if err != nil {
				t.Fatal(err)
			}
			if len(frames) != 2 || uncovered != 0 || first != 0 {
				t.Fatalf("got %d frames, uncovered %g, first %U; want 2 frames and full coverage", len(frames), uncovered, first)
			}
			var digests strings.Builder
			for i, frame := range frames {
				img := decodeFrame(t, frame)
				w, h := img.Bounds().Dx(), img.Bounds().Dy()
				if w != 1568 || h < 64 || h%tc.cellHeight != 0 || h > tc.maxHeight || (i == 0 && h != tc.maxHeight) {
					t.Fatalf("frame %d has unexpected dimensions %dx%d", i, w, h)
				}
				fmt.Fprintln(&digests, pixelDigest(img))
			}
			golden, err := os.ReadFile("testdata/snapcompact-" + tc.name + ".pixels.sha256")
			if err != nil {
				t.Fatal(err)
			}
			if digests.String() != string(golden) {
				t.Errorf("decoded pixel digests:\n%s\nwant:\n%s", digests.String(), golden)
			}
		})
	}
}

func TestRenderNormalizesLayout(t *testing.T) {
	t.Parallel()
	noisy := "a\t\u00a0b \r\n\t\n \x1b[31mc\x1b[0m \x1b]8;;https://example.org\x1b\\d\x1b]8;;\x1b\\"
	want := renderOne(t, "a b¶ c d", Anthropic)
	for _, input := range []string{noisy, "a \u200d b\r\nc d"} {
		got := renderOne(t, input, Anthropic)
		if !bytes.Equal(got.Pix, want.Pix) {
			t.Errorf("layout differs from normalized text for %q", input)
		}
	}
	if bytes.Equal(want.Pix, renderOne(t, "a b c d", Anthropic).Pix) {
		t.Fatal("the newline marker has no ink")
	}
	for _, tc := range []struct{ input, want string }{
		{"a\x1b]8;;u\ab\x1b]8;;\a", "ab"},
		{"a\x1bP+q544e\x1b\\\x1b_Gi=31\x1b\\\x1b(B\x1b7b\x1b8", "ab"},
		{"a\x1b]8;;u b", "a]8;;u b"},
		{"a\x1b]8;;u b\nuser: tail\x1b[0m", "a]8;;u b¶ user: tail"},
		{"a\x1bP+q544e b\x1b_Gi=31 c\x1bX d\x1b^ e", "aP+q544e b_Gi=31 cX d^ e"},
	} {
		if !bytes.Equal(renderOne(t, tc.input, Anthropic).Pix, renderOne(t, tc.want, Anthropic).Pix) {
			t.Errorf("escape handling for %q changed the pixels from %q", tc.input, tc.want)
		}
	}
}

func TestRenderFallback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, replacement string
		ratio                    float64
		first                    rune
		offset                   int
	}{
		{"few", strings.Repeat("a", 99) + "\t界\n", strings.Repeat("a", 99) + " ?¶ ", .01, '界', 100},
		{"at threshold", strings.Repeat("a", 19) + "✓", strings.Repeat("a", 19) + "?", .05, '✓', 19},
		{"many", "é123 45678\n🙂", "é123 45678¶ ?", .10, '🙂', 14},
		{"layout only", "\n\t", "¶ ", 0, 0, -1},
		{"decomposed", "Zu\u0308rich", "Zürich", 0, 0, -1},
		{"format before accent", "e\u200b\u0301", "é", 0, 0, -1},
		{"unassigned", "x\U000e0080y", "x?y", 1.0 / 3, '\U000e0080', 1},
		{"private use", "a\ue0b0b", "ab", 0, 0, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			frames, uncovered, first, err := Render(tc.input, Anthropic)
			if err != nil || len(frames) != 1 || uncovered != tc.ratio || first != tc.first {
				t.Fatalf("got %d frames, ratio %g, first %U, error %v; want 1 frame, ratio %g, first %U, no error", len(frames), uncovered, first, err, tc.ratio, tc.first)
			}
			if !bytes.Equal(decodeFrame(t, frames[0]).Pix, renderOne(t, tc.replacement, Anthropic).Pix) {
				t.Fatal("uncovered glyphs do not render as question marks")
			}
			ttf, err := goMono()
			if err != nil {
				t.Fatal(err)
			}
			scan, err := scanRenderText(normalizeRenderText(tc.input), ttf)
			if err != nil || scan.firstOffset != tc.offset {
				t.Errorf("first uncovered offset = %d, error %v; want %d", scan.firstOffset, err, tc.offset)
			}
		})
	}
}

func TestRenderShortFrames(t *testing.T) {
	t.Parallel()
	for api, want := range map[string]image.Point{
		"anthropic-messages": {X: 1568, Y: 64},
		"azure-anthropic":    {X: 1568, Y: 64},
		"openai-responses":   {X: 1568, Y: 66},
		"unknown":            {X: 1568, Y: 66},
	} {
		t.Run(api, func(t *testing.T) {
			t.Parallel()
			img := renderOne(t, "A", ShapeFor(api))
			if img.Bounds().Size() != want {
				t.Errorf("frame size = %v, want %v", img.Bounds().Size(), want)
			}
			var grays [256]bool
			for _, p := range img.Pix {
				grays[p] = true
			}
			for _, gray := range []uint8{0, 85, 170, 255} {
				if !grays[gray] {
					t.Errorf("missing gray level %d", gray)
				}
			}
		})
	}
}

func TestRenderEmptyAndInvalidShape(t *testing.T) {
	t.Parallel()
	frames, ratio, first, err := Render("", Anthropic)
	if err != nil || len(frames) != 0 || ratio != 0 || first != 0 {
		t.Fatalf("empty text: got %d frames, ratio %g, first %U, error %v", len(frames), ratio, first, err)
	}
	for _, shape := range []Shape{{}, {CellW: 8, CellH: 22, Width: 7}, {CellW: 8, CellH: 1569, Width: 1568}} {
		if _, _, _, err := Render("A", shape); err == nil {
			t.Errorf("Render accepted invalid shape %+v", shape)
		}
	}
}

func renderOne(t *testing.T, text string, shape Shape) *image.Gray {
	t.Helper()
	frames, _, _, err := Render(text, shape)
	if err != nil || len(frames) != 1 {
		t.Fatalf("Render: got %d frames, error %v; want one frame", len(frames), err)
	}
	return decodeFrame(t, frames[0])
}

func decodeFrame(t *testing.T, frame []byte) *image.Gray {
	t.Helper()
	im, err := png.Decode(bytes.NewReader(frame))
	if err != nil {
		t.Fatal(err)
	}
	// The Go decoder expands 2-bit gray pixels to bytes. Check the encoded depth and color type too.
	if depth, color := frame[24], frame[25]; depth != 2 || color != 0 {
		t.Fatalf("PNG depth %d, color type %d; want 2-bit grayscale", depth, color)
	}
	gray, ok := im.(*image.Gray)
	if !ok {
		t.Fatalf("decoded image is %T, want *image.Gray", im)
	}
	return gray
}

func pixelDigest(img *image.Gray) string {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	var dimensions [8]byte
	binary.BigEndian.PutUint32(dimensions[:4], uint32(w))
	binary.BigEndian.PutUint32(dimensions[4:], uint32(h))
	sum := sha256.New()
	sum.Write(dimensions[:])
	for y := range h {
		sum.Write(img.Pix[y*img.Stride : y*img.Stride+w])
	}
	return fmt.Sprintf("%x", sum.Sum(nil))
}
