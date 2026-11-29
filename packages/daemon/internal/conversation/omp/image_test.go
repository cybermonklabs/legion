package omp

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/conversation"
)

func TestReadOmitsUnreadableNativeResponsesImages(t *testing.T) {
	const top = `{"type":"input_image","image_url":"data:image/png;base64,@@","detail":"low"}`
	const valid = `{"type":"input_image","image_url":"data:image/png;base64,` + attachmentFixturePNG + `"}`
	const withoutComma = `{"type":"input_image","image_url":"data:image/png%GG"}`
	const url = `{"type":"input_image","image_url":"https://example.invalid/image.png"}`
	const file = `{"type":"input_image","file_id":"file_picture","detail":"high"}`
	const invalid = `{"type":"input_image","image_url":"DaTa:image/png,%GG"}`
	const percent = `{"type":"input_image","image_url":"data:image/png,%70lum"}`
	const invalidBase64Note = `{"type":"input_text","text":"[image omitted: undecodable image/png data (invalid base64 image data)]"}`
	const malformedNote = `{"type":"input_text","text":"[image omitted: undecodable application/octet-stream data (empty image data)]"}`
	const percentNote = `{"type":"input_text","text":"[image omitted: undecodable image/png data (Image: unrecognised format (expected JPEG, PNG, WebP, GIF, BMP, TIFF, HEIC or AVIF))]"}`
	for _, role := range []string{"user", "developer"} {
		t.Run(role, func(t *testing.T) {
			f := newFixture()
			prefix := `{"type":"message","role":` + quote(role) + `,"content":[{"type":"input_text","text":"Before."},`
			suffix := `,` + valid + `,` + url + `,` + file + `,` + withoutComma + `,{"type":"input_text","text":"After."}]}`
			payload := `{"type":"openaiResponsesHistory","provider":"openai","items":[` + top + `,` + prefix + invalid + `,` + percent + suffix + `]}`
			f.add(`{"type":"message","message":{"role":` + quote(role) + `,"content":"Fallback text.","providerPayload":` + payload + `}}`)
			f.add(assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "stop", `[{"type":"text","text":"Seen."}]`))
			native := read(t, f.bytes()).Messages[0].Native
			if native == nil || string(native.Payload) != payload {
				t.Fatalf("native = %+v, want the recorded payload preserved beside the replay items", native)
			}
			wantJSON := `[` + invalidBase64Note + `,` + prefix + malformedNote + `,` + percentNote + suffix + `]`
			gotJSON, err := json.Marshal(native.Items)
			if err != nil {
				t.Fatal(err)
			}
			var got, want any
			if json.Unmarshal(gotJSON, &got) != nil || json.Unmarshal([]byte(wantJSON), &want) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("native replay = %s\nwant %s", gotJSON, wantJSON)
			}
		})
	}
}

func TestReadDropsUnreadableComputerScreenshotMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, kind, uri string
		drop            bool
	}{
		{"invalid image", "computer", "data:image/png;base64,cGx1bQ==", true},
		{"invalid escape", "computer", "data:image/png,%GG", true},
		{"valid image", "computer", "data:image/png;base64," + attachmentFixturePNG, false},
		{"external URL", "computer", "https://example.invalid/image.png", false},
		{"other metadata", "custom", "data:image/png;base64,@@", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.add(assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "toolUse", `[{"type":"toolCall","id":"call_screen|cu_screen","name":"computer","arguments":{}}]`))
			metadata := fmt.Sprintf(`{"type":%q,"screenshot":{"type":"computer_screenshot","image_url":%q},"acknowledgedSafetyChecks":[{"id":"check_1"}]}`, tc.kind, tc.uri)
			f.add(withMessageFields(toolResultEntry("call_screen|cu_screen", "computer", "Screenshot captured.", false), `,"providerMetadata":`+metadata))
			got := read(t, f.bytes()).Messages[1].Content[0]
			if tc.drop {
				metadata = ""
			}
			if string(got.ProviderMetadata) != metadata || !reflect.DeepEqual(got.Content, []conversation.Block{text("Screenshot captured.")}) {
				t.Fatalf("result = %+v with metadata %s, want recorded text and metadata %q", got, got.ProviderMetadata, metadata)
			}
		})
	}
}

func jpegWithThumbnail(t *testing.T, truncated bool) string {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	photo := buf.Bytes()
	end := len(photo)
	if truncated {
		end -= 2 // Remove the outer EOI, not the thumbnail's EOI.
	}
	payload := append([]byte("Exif\x00\x00"), photo...)
	app1 := binary.BigEndian.AppendUint16([]byte{0xff, 0xd8, 0xff, 0xe1}, uint16(2+len(payload)))
	app1 = append(app1, payload...)
	return base64.StdEncoding.EncodeToString(append(app1, photo[2:end]...))
}

func TestReadOmitsTruncatedJPEGWithEmbeddedEOI(t *testing.T) {
	for _, tc := range []struct {
		name      string
		truncated bool
	}{{"complete", false}, {"truncated", true}} {
		t.Run(tc.name, func(t *testing.T) {
			data := jpegWithThumbnail(t, tc.truncated)
			f := newFixture()
			f.add(`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"Inspect."},{"type":"image","mimeType":"image/jpeg","data":` + quote(data) + `}]}}`)
			f.add(claudeEntry("stop", `[{"type":"text","text":"Seen."}]`))
			want := conversation.Block{Type: conversation.Image, MediaType: "image/jpeg", ImageData: data}
			if tc.truncated {
				want = text("[image omitted: undecodable image/jpeg data (truncated JPEG data: no EOI marker)]")
			}
			assertMessages(t, read(t, f.bytes()).Messages[:1], []conversation.Message{{Role: conversation.User, Content: []conversation.Block{text("Inspect."), want}}})
		})
	}
}

func TestJPEGCompletenessWalksStuffedAndRestartMarkers(t *testing.T) {
	// The synthetic scan skips FF00 and a restart marker, then ends on EOI.
	const jpeg = "\xff\xd8\xff\xda\x00\x02" + "\x01\xff\x00\xd9\xff\xff\xd0\x42" + "\xff\xd9" + "metadata"
	if !jpegStreamIsComplete([]byte(jpeg)) {
		t.Fatal("complete scan with stuffed bytes, restart marker and trailing metadata was rejected")
	}
}

func largeFixturePNG(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 8192, 4097))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestReadKeepsDecodableImageAboveFormerPixelLimit(t *testing.T) {
	data := largeFixturePNG(t)
	f := newFixture()
	f.add(`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"Inspect."},{"type":"image","mimeType":"image/png","data":` + quote(data) + `}]}}`)
	f.add(claudeEntry("stop", `[{"type":"text","text":"Seen."}]`))
	got := read(t, f.bytes()).Messages[0].Content
	if len(got) != 2 || got[1].Type != conversation.Image || got[1].MediaType != "image/png" || got[1].ImageData != data {
		t.Fatal("reader did not retain decodable PNG above 32 megapixels")
	}
}

func middleCutPNG(t *testing.T) string {
	t.Helper()
	// Leave a valid IHDR, IDAT framing and CRC, and IEND. The missing
	// bytes are inside the compressed image, not the PNG chunk framing.
	body, err := base64.StdEncoding.DecodeString(attachmentFixturePNG)
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(body, []byte("IDAT"))
	end := start + 4 + int(binary.BigEndian.Uint32(body[start-4:]))
	broken := append(bytes.Clone(body[start:start+6]), body[end-4:end]...)
	cut := binary.BigEndian.AppendUint32(bytes.Clone(body[:start-4]), uint32(len(broken)-4))
	cut = append(cut, broken...)
	cut = binary.BigEndian.AppendUint32(cut, crc32.ChecksumIEEE(broken))
	return base64.StdEncoding.EncodeToString(append(cut, body[end+4:]...))
}

func TestInlineImageDataChecks(t *testing.T) {
	const invalid = "invalid base64 image data"
	for _, tc := range []struct{ name, mime, data, want string }{
		{"declared type", "image/gif", attachmentFixturePNG, "declared image/gif but contains image/png"},
		{"carriage return", "image/png", attachmentFixturePNG[:8] + "\r" + attachmentFixturePNG[8:], invalid},
		{"line feed", "image/png", attachmentFixturePNG[:8] + "\n" + attachmentFixturePNG[8:], invalid},
		{"unpadded", "image/png", strings.TrimRight(attachmentFixturePNG, "="), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := inlineImageFailure(tc.mime, tc.data); got != tc.want || err != nil {
				t.Errorf("failure = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestInlineImageDecodesPNGBody(t *testing.T) {
	got, err := inlineImageFailure("image/png", middleCutPNG(t))
	if !strings.HasPrefix(got, "Image: ") || err != nil {
		t.Fatalf("middle-cut PNG failure = %q, %v, want Go's decoder error", got, err)
	}
}

// oversizedJPEG keeps a 2x2 JPEG's headers through its scan header and EOI,
// declares 16384x16384 pixels, and has no entropy-coded data. Go's
// DecodeConfig needs the scan header of a JPEG with no JFIF segment.
func oversizedJPEG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	body := buf.Bytes()
	sof := bytes.Index(body, []byte{0xff, 0xc0})
	binary.BigEndian.PutUint16(body[sof+5:], 16384)
	binary.BigEndian.PutUint16(body[sof+7:], 16384)
	sos := bytes.Index(body, []byte{0xff, 0xda})
	scan := sos + 2 + int(binary.BigEndian.Uint16(body[sos+2:]))
	return append(bytes.Clone(body[:scan]), 0xff, 0xd9)
}

func pngChunk(kind string, data []byte) []byte {
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	chunk = append(append(chunk, kind...), data...)
	return binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
}

// oversizedPNG declares 16384x16384 RGBA pixels. Its IDAT is not a zlib
// stream, so Go's decoder fails before it allocates the image.
func oversizedPNG() []byte {
	ihdr := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 16384), 16384)
	body := append([]byte("\x89PNG\r\n\x1a\n"), pngChunk("IHDR", append(ihdr, 8, 6, 0, 0, 0))...)
	body = append(body, pngChunk("IDAT", []byte{0, 0})...)
	return append(body, pngChunk("IEND", nil)...)
}

// gifHeader is a GIF with a 2x2 global color table, the given logical screen
// and first frame sizes, and the frame's LZW code size when codeSize is set.
func gifHeader(screen, frame uint16, codeSize bool) []byte {
	body := append([]byte("GIF89a"), 0, 0, 0, 0, 0x80, 0, 0, 0, 0, 0, 0xff, 0xff, 0xff)
	binary.LittleEndian.PutUint16(body[6:], screen)
	binary.LittleEndian.PutUint16(body[8:], screen)
	body = append(body, 0x2c, 0, 0, 0, 0, 0, 0, 0, 0, 0)
	binary.LittleEndian.PutUint16(body[len(body)-5:], frame)
	binary.LittleEndian.PutUint16(body[len(body)-3:], frame)
	if codeSize {
		body = append(body, 2)
	}
	return body
}

func smallGIF(t *testing.T, screen uint16) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := gif.Encode(&buf, image.NewPaletted(image.Rect(0, 0, 2, 2), color.Palette{color.Black, color.White}), nil); err != nil {
		t.Fatal(err)
	}
	body := buf.Bytes()
	binary.LittleEndian.PutUint16(body[6:], screen)
	binary.LittleEndian.PutUint16(body[8:], screen)
	return body
}

func webpChunks(chunks ...[]byte) []byte {
	body := []byte("RIFF\x00\x00\x00\x00WEBP")
	for _, chunk := range chunks {
		body = append(body, chunk...)
	}
	binary.LittleEndian.PutUint32(body[4:], uint32(len(body)-8))
	return body
}

func webpChunk(kind string, data []byte) []byte {
	chunk := binary.LittleEndian.AppendUint32([]byte(kind), uint32(len(data)))
	chunk = append(chunk, data...)
	if len(data)%2 != 0 {
		chunk = append(chunk, 0)
	}
	return chunk
}

func vp8l(size uint32, payload ...byte) []byte {
	return append(binary.LittleEndian.AppendUint32([]byte{0x2f}, (size-1)|(size-1)<<14), payload...)
}

// bmp is an uncompressed 24-bit BMP with pixels bytes after its 54-byte header.
func bmp(width, height int32, dibSize uint32, pixels int) []byte {
	body := append([]byte("BM"), make([]byte, 52+pixels)...)
	binary.LittleEndian.PutUint32(body[2:], uint32(len(body)))
	binary.LittleEndian.PutUint32(body[10:], 54)
	binary.LittleEndian.PutUint32(body[14:], dibSize)
	binary.LittleEndian.PutUint32(body[18:], uint32(width))
	binary.LittleEndian.PutUint32(body[22:], uint32(height))
	binary.LittleEndian.PutUint16(body[26:], 1)
	binary.LittleEndian.PutUint16(body[28:], 24)
	return body
}

// The reasons are the pinned Bun's, measured on Linux by the image differential
// test's corresponding cases.
func TestImageHeaderFailure(t *testing.T) {
	const failed, tooLarge = "Image: decode failed", "Image: input exceeds maxPixels limit"
	extended := binary.LittleEndian.AppendUint32(make([]byte, 4), 16383)
	extended = append(extended[:7], extended[4:7]...)
	for _, tc := range []struct {
		name, mime string
		raw        []byte
		reason     string
	}{
		{"TIFF", "image/png", []byte("II*\x00\x08\x00\x00\x00"), "Image: format not supported on this machine (HEIC/AVIF/TIFF require the OS codec; AVIF encode needs an AV1 encoder)"},
		{"HEIC", "image/png", []byte("\x00\x00\x00\x10ftypheic\x00\x00\x00\x00"), imageNeedsOSCodec},
		{"AVIF", "image/png", []byte("\x00\x00\x00\x10ftypavif\x00\x00\x00\x00"), imageNeedsOSCodec},
		{"BM junk", "image/png", []byte("BMW is a car brand"), failed},
		{"PNG over maxPixels", "image/png", oversizedPNG(), tooLarge},
		{"JPEG over maxPixels", "image/jpeg", oversizedJPEG(t), tooLarge},
		{"GIF canvas within maxPixels", "image/gif", smallGIF(t, 11000), ""},
		{"GIF frame over maxPixels", "image/gif", gifHeader(16384, 16384, true), tooLarge},
		{"GIF frame without code size", "image/gif", gifHeader(16384, 16384, false), failed},
		{"WebP over maxPixels", "image/webp", webpChunks(webpChunk("VP8L", vp8l(16384))), tooLarge},
		{"WebP without payload", "image/webp", webpChunks(webpChunk("VP8L", vp8l(16383))), failed},
		{"WebP canvas mismatch", "image/webp", webpChunks(webpChunk("VP8X", extended), webpChunk("VP8L", vp8l(1, 0, 0, 0))), failed},
		{"short WebP", "image/webp", []byte("RIFF\x04\x00\x00\x00WEBP"), failed},
		{"BMP over maxPixels", "image/bmp", bmp(16384, -16384, 40, 0), tooLarge},
		{"BMP DIB size", "image/bmp", bmp(2, 2, 17, 16), failed},
		{"BMP truncated pixels", "image/bmp", bmp(2, 2, 40, 1), failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := imageBytesFailure(tc.mime, tc.raw); got != tc.reason || err != nil {
				t.Errorf("failure = %q, %v, want %q", got, err, tc.reason)
			}
		})
	}
}

// plainTextSkewGIF has a 65535×65535 screen and a plain-text extension whose first sub-block is
// 2 bytes long, not 12. The pin's walk, a chain of sub-blocks, reaches a 1×1 frame first. Go's
// readExtension reads a fixed 13 bytes that end inside that frame's descriptor, reads the frame's
// flags (4) as a sub-block length, and reaches a 4000×4000 frame, which it allocates (16 MB).
func plainTextSkewGIF() []byte {
	body := []byte("GIF89a\xff\xff\xff\xff\x80\x00\x00\x00\x00\x00\xff\xff\xff")
	body = append(body, 0x21, 0x01, 0x02, 0, 0, 0x00)
	body = append(body, 0x2c, 0, 0, 0, 0, 1, 0, 1, 0, 0x04, 0x02, 0x02, 0x44, 0x01, 0x00)
	return append(body, 0x2c, 0, 0, 0, 0, 0xa0, 0x0f, 0xa0, 0x0f, 0x00, 0x02, 0x00, 0x3b)
}

// overLimitGIFWithExtension is a GIF with a 65535×65535 screen, the given extension, then a 1×1 frame.
func overLimitGIFWithExtension(extension ...byte) []byte {
	body := append([]byte("GIF89a\xff\xff\xff\xff\x80\x00\x00\x00\x00\x00\xff\xff\xff\x21"), extension...)
	return append(body, 0x2c, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0x02, 0x02, 0x44, 0x01, 0x00, 0x3b)
}

// Where the screen is past the pixel limit, the reader checks the first frame as the pin's walk
// finds it. Where image/gif's walk of an extension can reach another frame, which Go would
// decode bounded only by the screen, the reader decodes nothing and sends Bun's decode note.
func TestGIFWalksGoReadsApartAreNotDecoded(t *testing.T) {
	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"plain text block size 2", plainTextSkewGIF()},
		{"graphic control block size 5", overLimitGIFWithExtension(0xf9, 5, 0, 0, 0, 0, 0, 0x00)},
		{"graphic control without terminator", overLimitGIFWithExtension(0xf9, 4, 0, 0, 0, 0, 1, 0, 0x00)},
		{"application block size 0", overLimitGIFWithExtension(0xff, 0x00)},
		{"unknown label", overLimitGIFWithExtension(0x99, 1, 0, 0x00)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			reason, err := imageBytesFailure("image/gif", tc.body)
			runtime.ReadMemStats(&after)
			if allocated := after.TotalAlloc - before.TotalAlloc; reason != imageDecodeFailed || err != nil || allocated > 1<<20 {
				t.Errorf("failure = %q, %v with %d bytes allocated, want %q from the header", reason, err, allocated, imageDecodeFailed)
			}
		})
	}
	// The walks agree on a plain-text extension of block size 12, a comment, a well-formed graphic
	// control extension and an application extension.
	for _, body := range [][]byte{
		overLimitGIFWithExtension(0x01, 12, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x00),
		overLimitGIFWithExtension(0xfe, 1, 'x', 0x00),
		overLimitGIFWithExtension(0xf9, 4, 0, 0, 0, 0, 0x00),
		overLimitGIFWithExtension(0xff, 1, 'x', 0x00),
	} {
		var budget *imageBudgetError
		if reason, err := imageBytesFailure("image/gif", body); reason != "" || !errors.As(err, &budget) {
			t.Errorf("agreed walk = %q, %v, want the screen's decode budget refusal", reason, err)
		}
	}
}

// Check 9b0e3c4a's crafted GIF past the budget (cases.py gif-budget-plain-text-frame): a 12000×12000
// screen, the plain-text extension of block size 2 and a 1×1 frame, then an interlaced 12000×12000
// frame B, which Go's walk reaches and would allocate twice over (288 MB with its uninterlace
// copy). The reader refuses it from its header for the decode budget and decodes nothing.
func TestPlainTextGIFPastTheBudgetIsNotDecoded(t *testing.T) {
	body := []byte("GIF89a\xe0\x2e\xe0\x2e\x80\x00\x00\x00\x00\x00\xff\xff\xff")
	body = append(body, 0x21, 0x01, 0x02, 0, 0, 0x00)
	body = append(body, 0x2c, 0, 0, 0, 0, 1, 0, 1, 0, 0x04, 0x02, 0x02, 0x44, 0x01, 0x00)
	body = append(body, 0x2c, 0, 0, 0, 0, 0xe0, 0x2e, 0xe0, 0x2e, 0x40, 0x02, 0x00, 0x3b)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	reason, err := imageBytesFailure("image/gif", body)
	runtime.ReadMemStats(&after)
	var budget *imageBudgetError
	allocated := after.TotalAlloc - before.TotalAlloc
	if reason != "" || !errors.As(err, &budget) || budget.bound != 2*12000*12000+decoderStateBytes || allocated > 1<<20 {
		t.Errorf("failure = %q, %v with %d bytes allocated, want the decode budget refusal from the header", reason, err, allocated)
	}
}

// budgetPNG is a PNG of the given size, bit depth, color type and interlace method, with a tRNS
// chunk when transparent, whose IDAT is no zlib stream: Go's decoder stops there before it
// allocates the image.
func budgetPNG(width, height uint32, depth, colorType, interlace byte, transparent bool) []byte {
	ihdr := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, width), height)
	body := append([]byte("\x89PNG\r\n\x1a\n"), pngChunk("IHDR", append(ihdr, depth, colorType, 0, 0, interlace))...)
	if transparent {
		body = append(body, pngChunk("tRNS", make([]byte, 2))...)
	}
	body = append(body, pngChunk("IDAT", []byte{0, 0})...)
	return append(body, pngChunk("IEND", nil)...)
}

// budgetJPEG is a JFIF JPEG of one frame header, with the given marker and components (id and
// sampling factors), and no scan: DecodeConfig reads its size, and Go's decoder stops at its EOI
// ("missing SOS marker") before it allocates anything.
func budgetJPEG(marker byte, width, height uint16, components ...[2]byte) []byte {
	body := []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")
	frame := []byte{8, byte(height >> 8), byte(height), byte(width >> 8), byte(width), byte(len(components))}
	for _, c := range components {
		frame = append(frame, c[0], c[1], 0)
	}
	body = append(body, 0xff, marker, 0, byte(len(frame)+2))
	return append(append(body, frame...), 0xff, 0xd9)
}

// An image within the pin's pixel limit whose decode its header bounds above 256 MiB is refused
// before Go decodes it, with that bound: Go's image buffer at the bytes a pixel of its color type
// and bit depth (a 16-bit PNG's RGBA64 or NRGBA64 at 8), a gray PNG made transparent by tRNS, an
// Adam7 PNG's pass images and rows, a progressive JPEG's coefficients, unsubsampled JPEG chroma,
// the RGBA or CMYK image of an RGB or 4-component JPEG, and a GIF's frame, within its logical
// screen, twice over for interlacing. The images under the budget reach Go's decoder, which
// stops before it allocates: at a PNG's IDAT, which is no zlib stream, and at a JPEG's end,
// which has no scan. An image past the pixel limit still gets the pin's note.
func TestImageDecodeBudget(t *testing.T) {
	const zlibFailure, noScan = "Image: zlib: invalid header", "Image: invalid JPEG format: missing SOS marker"
	const state = decoderStateBytes
	ycc := [][2]byte{{1, 0x11}, {2, 0x11}, {3, 0x11}}
	for _, tc := range []struct {
		name, mime string
		body       []byte
		bound      uint64 // The refusal's bound, or 0 where the image reaches the decoder.
		reason     string
	}{
		{"PNG 16-bit RGBA", "image/png", budgetPNG(6000, 6000, 16, 6, 0, false), 8*6000*6000 + 2*(1+8*6000) + state, ""},
		{"PNG 8-bit RGBA", "image/png", budgetPNG(6000, 6000, 8, 6, 0, false), 0, zlibFailure},
		{"PNG 16-bit gray", "image/png", budgetPNG(12000, 12000, 16, 0, 0, false), 2*12000*12000 + 2*(1+8*12000) + state, ""},
		{"PNG 8-bit gray", "image/png", budgetPNG(12000, 12000, 8, 0, 0, false), 0, zlibFailure},
		{"PNG interlaced gray", "image/png", budgetPNG(12000, 12000, 8, 0, 1, false), 2*12000*12000 + 14*(1+8*12000) + state, ""},
		{"PNG transparent gray", "image/png", budgetPNG(9000, 9000, 8, 0, 0, true), 4*9000*9000 + 2*(1+8*9000) + state, ""},
		{"PNG gray", "image/png", budgetPNG(9000, 9000, 8, 0, 0, false), 0, zlibFailure},
		{"PNG 1-bit gray at the pixel limit", "image/png", budgetPNG(16383, 16383, 1, 0, 0, false), 16383*16383 + 2*(1+8*16383) + state, ""},
		{"PNG past the pixel limit", "image/png", budgetPNG(16384, 16384, 16, 6, 0, false), 0, imageOverMaxPixels},
		{"JPEG progressive", "image/jpeg", budgetJPEG(0xc2, 4500, 4500, ycc...), 3*4504*4504 + 3*563*563*256 + state, ""},
		{"JPEG baseline", "image/jpeg", budgetJPEG(0xc0, 4500, 4500, ycc...), 0, noScan},
		{"JPEG 4:4:4", "image/jpeg", budgetJPEG(0xc0, 12000, 12000, ycc...), 3*12000*12000 + state, ""},
		{"JPEG 4:2:0", "image/jpeg", budgetJPEG(0xc0, 12000, 12000, [2]byte{1, 0x22}, [2]byte{2, 0x11}, [2]byte{3, 0x11}), 0, noScan},
		{"JPEG CMYK", "image/jpeg", budgetJPEG(0xc0, 6000, 6000, append(ycc, [2]byte{4, 0x11})...), 3*6000*6000 + 6000*6000 + 4*6000*6000 + state, ""},
		{"JPEG YCbCr", "image/jpeg", budgetJPEG(0xc0, 6000, 6000, ycc...), 0, noScan},
		{"JPEG RGB", "image/jpeg", budgetJPEG(0xc0, 6500, 6500, [2]byte{'R', 0x11}, [2]byte{'G', 0x11}, [2]byte{'B', 0x11}), 3*6504*6504 + 4*6500*6500 + state, ""},
		{"JPEG YCbCr like RGB", "image/jpeg", budgetJPEG(0xc0, 6500, 6500, ycc...), 0, noScan},
		{"JPEG progressive gray", "image/jpeg", budgetJPEG(0xc2, 16000, 16000, [2]byte{1, 0x11}), 16000*16000 + 2000*2000*256 + state, ""},
		{"JPEG gray", "image/jpeg", budgetJPEG(0xc0, 16000, 16000, [2]byte{1, 0x11}), 0, noScan},
		{"GIF screen", "image/gif", smallGIF(t, 12000), 2*12000*12000 + state, ""},
		{"GIF screen past the pixel limit", "image/gif", smallGIF(t, 16384), 2*16384*16384 + state, ""},
		{"GIF smaller screen", "image/gif", smallGIF(t, 11000), 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, err := imageBytesFailure(tc.mime, tc.body)
			var budget *imageBudgetError
			if tc.bound == 0 {
				if reason != tc.reason || err != nil {
					t.Errorf("failure = %q, %v, want %q", reason, err, tc.reason)
				}
				return
			}
			if reason != "" || !errors.As(err, &budget) || budget.bound != tc.bound || budget.bound <= maxImageDecodeBytes ||
				!strings.Contains(err.Error(), strconv.FormatUint(tc.bound, 10)) {
				t.Errorf("failure = %q, %v, want the decode budget refusal with a bound of %d bytes", reason, err, tc.bound)
			}
		})
	}
}

// adam7GrayPNG is an interlaced 8-bit gray PNG of zero pixels: each Adam7 pass's rows, each a
// filter byte and its pixels.
func adam7GrayPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var raw bytes.Buffer
	for _, pass := range [][4]int{{0, 0, 8, 8}, {4, 0, 8, 8}, {0, 4, 4, 8}, {2, 0, 4, 4}, {0, 2, 2, 4}, {1, 0, 2, 2}, {0, 1, 1, 2}} {
		passWidth := (width - pass[0] + pass[2] - 1) / pass[2]
		passHeight := (height - pass[1] + pass[3] - 1) / pass[3]
		if passWidth > 0 {
			raw.Write(make([]byte, passHeight*(1+passWidth)))
		}
	}
	var compressed bytes.Buffer
	w := zlib.NewWriter(&compressed)
	if _, err := w.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	ihdr := binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, uint32(width)), uint32(height))
	body := append([]byte("\x89PNG\r\n\x1a\n"), pngChunk("IHDR", append(ihdr, 8, 0, 0, 0, 1))...)
	body = append(body, pngChunk("IDAT", compressed.Bytes())...)
	return append(body, pngChunk("IEND", nil)...)
}

// The header bounds cover what Go's decoders allocate, measured, for images whose pixels
// outweigh the decoder's fixed state.
func TestImageDecodeBoundCoversGoDecoders(t *testing.T) {
	encode := func(write func(*bytes.Buffer) error) []byte {
		var buf bytes.Buffer
		if err := write(&buf); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	grayPNG := encode(func(b *bytes.Buffer) error { return png.Encode(b, image.NewGray(image.Rect(0, 0, 2000, 2000))) })
	ihdrEnd := 8 + 8 + 13 + 4
	transparentPNG := append(bytes.Clone(grayPNG[:ihdrEnd]), pngChunk("tRNS", []byte{0, 0})...)
	transparentPNG = append(transparentPNG, grayPNG[ihdrEnd:]...)
	plainGIF := encode(func(b *bytes.Buffer) error {
		return gif.Encode(b, image.NewPaletted(image.Rect(0, 0, 2000, 2000), color.Palette{color.Black, color.White}), nil)
	})
	interlacedGIF := bytes.Clone(plainGIF)
	interlacedGIF[gifDescriptor(t, interlacedGIF)+9] |= 0x40
	for _, tc := range []struct {
		name, mime string
		body       []byte
	}{
		{"PNG gray", "image/png", grayPNG},
		{"PNG transparent gray", "image/png", transparentPNG},
		{"PNG RGBA", "image/png", encode(func(b *bytes.Buffer) error { return png.Encode(b, image.NewNRGBA(image.Rect(0, 0, 2000, 2000))) })},
		{"PNG 16-bit RGBA", "image/png", encode(func(b *bytes.Buffer) error { return png.Encode(b, image.NewNRGBA64(image.Rect(0, 0, 1000, 1000))) })},
		{"PNG interlaced gray", "image/png", adam7GrayPNG(t, 2000, 2000)},
		{"JPEG 4:2:0", "image/jpeg", encode(func(b *bytes.Buffer) error { return jpeg.Encode(b, image.NewRGBA(image.Rect(0, 0, 2000, 2000)), nil) })},
		{"JPEG gray", "image/jpeg", encode(func(b *bytes.Buffer) error { return jpeg.Encode(b, image.NewGray(image.Rect(0, 0, 2000, 2000)), nil) })},
		{"GIF", "image/gif", plainGIF},
		{"GIF interlaced", "image/gif", interlacedGIF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, _, err := image.DecodeConfig(bytes.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			width, height := uint64(cfg.Width), uint64(cfg.Height)
			bound := map[string]func() uint64{
				"image/png":  func() uint64 { return pngDecodeBound(tc.body, width, height) },
				"image/jpeg": func() uint64 { return jpegDecodeBound(tc.body, width, height) },
				"image/gif":  func() uint64 { return gifDecodeBound(width, height) },
			}[tc.mime]()
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			reason, err := imageBytesFailure(tc.mime, tc.body)
			runtime.ReadMemStats(&after)
			allocated := after.TotalAlloc - before.TotalAlloc
			t.Logf("%d bytes allocated, bound %d bytes", allocated, bound)
			if reason != "" || err != nil || allocated > bound || allocated < width*height {
				t.Errorf("failure = %q, %v with %d bytes allocated, want a decode within the bound of %d bytes", reason, err, allocated, bound)
			}
		})
	}
}

// gifDescriptor is the offset of a GIF's first image descriptor, after its global color table.
func gifDescriptor(t *testing.T, body []byte) int {
	t.Helper()
	at := 13
	if body[10]&0x80 != 0 {
		at += 3 << ((body[10] & 7) + 1)
	}
	if body[at] != 0x2c {
		t.Fatalf("GIF has a block of type %#x before its first frame", body[at])
	}
	return at
}

// A session whose image is within the pin's pixel limit but over the decode budget is refused,
// naming the message that holds it and the bound: in content, in a Responses payload's data URI
// and in a computer screenshot's.
func TestReadRefusesAnImageOverTheDecodeBudget(t *testing.T) {
	data := base64.StdEncoding.EncodeToString(budgetPNG(6000, 6000, 16, 6, 0, false))
	uri := "data:image/png;base64," + data
	const bound = "289144578"
	call := assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "toolUse", `[{"type":"toolCall","id":"call_1|cu_1","name":"computer","arguments":{}}]`)
	reply := assistantEntry("openai", conversation.OpenAIResponses, "gpt-test", "stop", `[{"type":"text","text":"Seen."}]`)
	for _, tc := range []struct {
		name, message string
		entries       []string
	}{
		{"content", "context message 1 (user:10)", []string{imageUserEntry(10, textBlock("Look."), `{"type":"image","mimeType":"image/png","data":"`+data+`"}`), reply}},
		{"Responses payload", "context message 1 (user:1)", []string{`{"type":"message","message":{"role":"user","content":"Fallback.","timestamp":1,"providerPayload":` +
			`{"type":"openaiResponsesHistory","provider":"openai","items":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"` + uri + `"}]}]}}}`, reply}},
		{"computer screenshot", "context message 2 (toolResult:3:call_1|cu_1)", []string{call, withMessageFields(toolResultEntry("call_1|cu_1", "computer", "Shot.", false),
			`,"providerMetadata":{"type":"computer","screenshot":{"type":"computer_screenshot","image_url":"`+uri+`"}}`), reply}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			for _, e := range tc.entries {
				f.add(e)
			}
			_, err := Read(f.bytes(), Options{})
			if !errors.Is(err, conversation.ErrUnknownFormat) || !strings.Contains(fmt.Sprint(err), tc.message) || !strings.Contains(fmt.Sprint(err), bound) {
				t.Errorf("Read error = %v, want a refusal naming %s and the bound of %s bytes", err, tc.message, bound)
			}
		})
	}
}

// A tool result whose computer metadata has no screenshot, or a null one, refuses the session on
// either target, text-only models too: the pin reads its screenshot.image_url before it sends a
// request and throws. A screenshot that names a file reads, as does other metadata.
func TestReadRefusesAComputerResultWithoutScreenshot(t *testing.T) {
	for _, api := range []string{conversation.AnthropicMessages, conversation.OpenAIResponses} {
		for _, tc := range []struct {
			name, metadata string
			opts           Options
			refused        bool
		}{
			{"missing", `{"type":"computer"}`, Options{}, true},
			{"null", `{"type":"computer","screenshot":null}`, Options{}, true},
			{"repeated null", `{"type":"computer","screenshot":{"type":"computer_screenshot","file_id":"file_1"},"screenshot":null}`, Options{}, true},
			{"missing on a text-only model", `{"type":"computer"}`, Options{TextOnly: true}, true},
			{"file", `{"type":"computer","screenshot":{"type":"computer_screenshot","file_id":"file_1"}}`, Options{}, false},
			{"other metadata", `{"type":"custom"}`, Options{}, false},
		} {
			t.Run(api+"/"+tc.name, func(t *testing.T) {
				provider, model := "anthropic", "claude-opus-5-5"
				if api == conversation.OpenAIResponses {
					provider, model = "openai", "gpt-test"
				}
				f := newFixture()
				f.add(assistantEntry(provider, api, model, "toolUse", `[{"type":"toolCall","id":"call_1","name":"computer","arguments":{}}]`))
				f.add(withMessageFields(toolResultEntry("call_1", "computer", "Shot.", false), `,"providerMetadata":`+tc.metadata))
				f.add(assistantEntry(provider, api, model, "stop", `[{"type":"text","text":"Seen."}]`))
				_, err := Read(f.bytes(), tc.opts)
				if refused := errors.Is(err, conversation.ErrUnknownFormat); refused != tc.refused || (!tc.refused && err != nil) {
					t.Errorf("Read error = %v, want refused %t", err, tc.refused)
				}
			})
		}
	}
}
