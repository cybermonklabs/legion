package omp

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"reflect"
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
			if got := inlineImageFailure(tc.mime, tc.data); got != tc.want {
				t.Errorf("failure = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInlineImageDecodesPNGBody(t *testing.T) {
	got := inlineImageFailure("image/png", middleCutPNG(t))
	if !strings.HasPrefix(got, "Image: ") {
		t.Fatalf("middle-cut PNG failure = %q, want Go's decoder error", got)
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
		{"GIF canvas over maxPixels", "image/gif", smallGIF(t, 16384), ""},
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
			if got := imageBytesFailure(tc.mime, tc.raw); got != tc.reason {
				t.Errorf("failure = %q, want %q", got, tc.reason)
			}
		})
	}
}
