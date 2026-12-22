package gateway

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"embed"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

//go:embed testdata/*-*.gz
var cameraFixtures embed.FS

func TestPromptImageValidationHeap(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		name, mediaType string
		pixels          int
		limit           uint64
		fixture         func(*testing.T) string
	}{
		{"PNG", "image/png", 64_000_000, 16 * mib, solidRGBA8000},
		{"GIF", "image/gif", 64_000_000, 16 * mib, func(t *testing.T) string {
			var b bytes.Buffer
			frame := image.NewPaletted(image.Rect(0, 0, 8000, 8000), color.Palette{color.Black})
			if err := gif.Encode(&b, frame, nil); err != nil {
				t.Fatal(err)
			}
			return base64.StdEncoding.EncodeToString(b.Bytes())
		}},
		{"baseline JPEG", "image/jpeg", 50_000_000, 96 * mib, func(t *testing.T) string {
			var b bytes.Buffer
			frame := image.NewYCbCr(image.Rect(0, 0, 8000, 6250), image.YCbCrSubsampleRatio420)
			if err := jpeg.Encode(&b, frame, nil); err != nil {
				t.Fatal(err)
			}
			return base64.StdEncoding.EncodeToString(b.Bytes())
		}},
		{"progressive JPEG", "image/jpeg", 16_000_000, 256 * mib, cameraFixture("progressive-4000x4000.jpeg.gz")},
		{"CMYK JPEG", "image/jpeg", 10_000_000, 256 * mib, cameraFixture("progressive-cmyk-4000x2500.jpeg.gz")},
		{"opaque lossy WebP", "image/webp", 50_000_000, 96 * mib, cameraFixture("opaque-8000x6250.webp.gz")},
		{"WebP with alpha", "image/webp", 12_000_000, 96 * mib, cameraFixture("alpha-4000x3000.webp.gz")},
		{"lossless WebP", "image/webp", 16_000_000, 96 * mib, func(*testing.T) string { return solidLosslessWebP4000() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := tc.fixture(t)
			cfg, _, err := image.DecodeConfig(base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
			if err != nil || cfg.Width*cfg.Height != tc.pixels {
				t.Fatalf("reading fixture dimensions: %dx%d (%v), want %d pixels", cfg.Width, cfg.Height, err, tc.pixels)
			}
			runtime.GC()
			// With no GC, the heap delta includes allocations even if the decoder releases them.
			gc, memory := debug.SetGCPercent(-1), debug.SetMemoryLimit(math.MaxInt64)
			defer debug.SetGCPercent(gc)
			defer debug.SetMemoryLimit(memory)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			err = checkImage(tc.mediaType, data)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatal(err)
			}
			if after.NumGC != before.NumGC || after.HeapAlloc < before.HeapAlloc {
				t.Fatal("the managed heap changed outside validation; the peak could not be measured")
			}
			peak := after.HeapAlloc - before.HeapAlloc
			t.Logf("validation peak heap increase: %d bytes (limit %d)", peak, tc.limit)
			if peak > tc.limit {
				t.Errorf("validation used %d bytes of heap, want at most %d", peak, tc.limit)
			}
		})
	}
}

func TestRejectsLargeJPEGWithColorConversion(t *testing.T) {
	data := cameraFixture("progressive-cmyk-4000x4000.jpeg.gz")(t)
	cfg, _, err := image.DecodeConfig(base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
	if err != nil || cfg.ColorModel != color.CMYKModel || cfg.Width != 4000 || cfg.Height != 4000 {
		t.Fatalf("reading 4000×4000 CMYK fixture: %+v, %v", cfg, err)
	}
	err = checkImage("image/jpeg", data)
	if err == nil || !strings.Contains(err.Error(), "JPEG with color conversion") ||
		!strings.Contains(err.Error(), "4000×4000") || !strings.Contains(err.Error(), "10000000 pixels") {
		t.Fatalf("checkImage = %v, want the named color-conversion limit", err)
	}
}

func cameraFixture(name string) func(*testing.T) string {
	return func(t *testing.T) string {
		t.Helper()
		packed, err := cameraFixtures.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		reader, err := gzip.NewReader(bytes.NewReader(packed))
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		image, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(image)
	}
}

func TestPNGChecksRowsAcrossDataChunks(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  []byte
		ok   bool
	}{
		{"one pixel in the first Adam7 pass", []byte{0, 0, 0, 0, 0}, true},
		{"short row", []byte{0, 0, 0, 0}, false},
		{"invalid filter", []byte{5, 0, 0, 0, 0}, false},
		{"extra pixel data", []byte{0, 0, 0, 0, 0, 0}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkImage("image/png", pngWithRows(t, 1, 1, 1, tc.row, 1)); (err == nil) != tc.ok {
				t.Fatalf("checkImage = %v, want accepted: %t", err, tc.ok)
			}
		})
	}
}

func TestPromptImageDecoderCompatibility(t *testing.T) {
	// A one-pixel GIF with two palette entries. Its LZW codes are clear (4), black (0),
	// and optionally end (5), packed least-significant bit first.
	const gifPrefix = "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff" +
		"\x2c\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02"
	rawPNG, err := base64.StdEncoding.DecodeString(pngWithRows(t, 1, 1, 0, []byte{0, 0, 0, 0, 0}, 1))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mediaType string
		raw             []byte
	}{
		{"bytes after PNG end", "image/png", append(rawPNG, "padding"...)},
		{"bytes after GIF trailer", "image/gif", []byte(gifPrefix + "\x02\x44\x01\x00\x3bpadding")},
		{"GIF without LZW end code", "image/gif", []byte(gifPrefix + "\x01\x04\x00\x3b")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := bytes.NewReader(tc.raw)
			var err error
			if tc.mediaType == "image/gif" {
				_, err = gif.DecodeAll(reader)
			} else {
				_, err = png.Decode(reader)
			}
			if err != nil {
				t.Fatalf("reference decoder refused fixture: %v", err)
			}
			if err := checkImage(tc.mediaType, base64.StdEncoding.EncodeToString(tc.raw)); err != nil {
				t.Fatalf("gateway refused an image the reference decoder accepts: %v", err)
			}
		})
	}
}

func solidRGBA8000(t *testing.T) string {
	t.Helper()
	return pngWithRows(t, 8000, 8000, 0, make([]byte, 1+4*8000), 8000)
}

func pngWithRows(t *testing.T, width, height uint32, interlace byte, row []byte, count int) string {
	t.Helper()
	var png, idat bytes.Buffer
	png.WriteString("\x89PNG\r\n\x1a\n")
	chunk := func(kind string, data []byte) {
		png.Write(binary.BigEndian.AppendUint32(nil, uint32(len(data))))
		start := png.Len()
		png.WriteString(kind)
		png.Write(data)
		png.Write(binary.BigEndian.AppendUint32(nil, crc32.ChecksumIEEE(png.Bytes()[start:])))
	}
	var header [13]byte
	binary.BigEndian.PutUint32(header[:4], width)
	binary.BigEndian.PutUint32(header[4:8], height)
	header[8], header[9], header[12] = 8, 6, interlace // 8-bit RGBA.
	chunk("IHDR", header[:])
	z := zlib.NewWriter(&idat)
	for range count {
		if _, err := z.Write(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	cut := idat.Len() / 2
	chunk("IDAT", idat.Bytes()[:cut])
	chunk("IDAT", idat.Bytes()[cut:])
	chunk("IEND", nil)
	return base64.StdEncoding.EncodeToString(png.Bytes())
}

func solidLosslessWebP4000() string {
	// RIFF/VP8L for a single transparent color, produced by libwebp's WebPEncodeLosslessRGBA.
	const start = "UklGRpwCAABXRUJQVlA4TJACAAAvn8/nEwcQERHGEhIk+H+7PSJSbxS0bcOUP/tdSxH9nwAgSf7/D0JEREqe//jPf//995///Pfff//5z3///ffff"
	const cycle = "//9999///3333///ffff"
	const end = "//957+dAw=="
	// Repeated codes in this fixture cover the same color across the full image.
	return start + strings.Repeat(cycle, 39) + end
}
