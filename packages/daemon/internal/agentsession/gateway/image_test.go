package gateway

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"math"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
)

func TestPromptImageValidationHeap(t *testing.T) {
	const mib = 1 << 20
	for _, tc := range []struct {
		mediaType string
		limit     uint64
		fixture   func(*testing.T) string
	}{
		{"image/png", 16 * mib, solidRGBA8000},
		{"image/gif", 16 * mib, func(t *testing.T) string {
			var b bytes.Buffer
			frame := image.NewPaletted(image.Rect(0, 0, 8000, 8000), color.Palette{color.Black})
			if err := gif.Encode(&b, frame, nil); err != nil {
				t.Fatal(err)
			}
			return base64.StdEncoding.EncodeToString(b.Bytes())
		}},
		{"image/jpeg", 48 * mib, func(t *testing.T) string {
			var b bytes.Buffer
			frame := image.NewYCbCr(image.Rect(0, 0, 4000, 4000), image.YCbCrSubsampleRatio420)
			if err := jpeg.Encode(&b, frame, nil); err != nil {
				t.Fatal(err)
			}
			return base64.StdEncoding.EncodeToString(b.Bytes())
		}},
		{"image/webp", 120 * mib, func(*testing.T) string { return solidLosslessWebP4000() }},
	} {
		t.Run(tc.mediaType, func(t *testing.T) {
			data := tc.fixture(t)
			runtime.GC()
			// With no GC, the heap delta includes allocations even if the decoder releases them.
			gc, memory := debug.SetGCPercent(-1), debug.SetMemoryLimit(math.MaxInt64)
			defer debug.SetGCPercent(gc)
			defer debug.SetMemoryLimit(memory)
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			err := checkImage(tc.mediaType, data)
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
