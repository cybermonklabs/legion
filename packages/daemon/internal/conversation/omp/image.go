package omp

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"net/url"
	"strings"
)

const (
	unrecognizedImage  = "Image: unrecognised format (expected JPEG, PNG, WebP, GIF, BMP, TIFF, HEIC or AVIF)"
	imageDecodeFailed  = "Image: decode failed"
	imageOverMaxPixels = "Image: input exceeds maxPixels limit"
	imageNeedsOSCodec  = "Image: format not supported on this machine (HEIC/AVIF/TIFF require the OS codec; AVIF encode needs an AV1 encoder)"
	maxImagePixels     = 16383 * 16383
)

func imageOmission(mime, reason string) string {
	if mime == "" {
		mime = "image"
	}
	return "[image omitted: undecodable " + mime + " data (" + reason + ")]"
}

// imageURIOmission checks only data URIs. The pin's URI parser treats ;base64
// payloads as literal base64 and all other payloads as percent-encoded bytes.
func imageURIOmission(uri string) string {
	if len(uri) < 5 || !strings.EqualFold(uri[:5], "data:") {
		return ""
	}
	header, payload, ok := strings.Cut(uri[5:], ",")
	if !ok {
		return ""
	}
	const flag, octets = ";base64", "application/octet-stream"
	cut := len(header) - len(flag)
	encoded := cut >= 0 && strings.EqualFold(header[cut:], flag)
	if encoded {
		header = header[:cut]
	}
	if header == "" {
		header = octets
	}
	var reason string
	if encoded {
		reason = inlineImageFailure(header, payload)
	} else {
		body, err := url.PathUnescape(payload) // Unlike QueryUnescape, this leaves '+' alone.
		if err != nil {
			return imageOmission(octets, "empty image data")
		}
		reason = imageBytesFailure(header, []byte(body))
	}
	if reason == "" {
		return ""
	}
	return imageOmission(header, reason)
}

func unreadableComputerScreenshot(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var metadata struct {
		Type       string
		Screenshot struct {
			ImageURL string `json:"image_url"`
		}
	}
	return json.Unmarshal(raw, &metadata) == nil && metadata.Type == "computer" &&
		imageURIOmission(metadata.Screenshot.ImageURL) != ""
}

// inlineImageFailure mirrors the pin's base64, MIME and pixel-limit checks.
// Go decodes JPEG, PNG and GIF. It may keep damaged WebP or BMP bodies with
// valid headers. On Linux the pin cannot decode TIFF, HEIC or AVIF.
func inlineImageFailure(mime, data string) string {
	if data == "" {
		return "empty image data"
	}
	if strings.ContainsAny(data, "\r\n") {
		return "invalid base64 image data"
	}
	encoding := base64.RawStdEncoding.Strict()
	if strings.HasSuffix(data, "=") {
		encoding = base64.StdEncoding.Strict()
	}
	body, err := encoding.DecodeString(data)
	if err != nil {
		return "invalid base64 image data"
	}
	return imageBytesFailure(mime, body)
}

func imageBytesFailure(mime string, body []byte) string {
	if len(body) == 0 {
		return "empty image data"
	}
	detected := imageHeaderType(body)
	switch detected {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		if detected != strings.ToLower(mime) {
			return "declared " + mime + " but contains " + detected
		}
	}
	if strings.EqualFold(mime, "image/jpeg") && !jpegStreamIsComplete(body) {
		return "truncated JPEG data: no EOI marker"
	}
	switch detected {
	case "image/png", "image/jpeg", "image/gif":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(body))
		if err != nil {
			return "Image: " + err.Error()
		}
		tooLarge := overImagePixelLimit(uint32(cfg.Width), uint32(cfg.Height))
		if tooLarge && detected == "image/gif" {
			// DecodeConfig reports the logical screen. The pin checks the first
			// frame, which can be smaller. Go Decode also allocates by frame size.
			width, height, complete := gifFirstFrameSize(body)
			tooLarge = overImagePixelLimit(width, height)
			if tooLarge && !complete {
				return imageDecodeFailed
			}
		}
		if tooLarge {
			return imageOverMaxPixels
		}
		if _, _, err := image.Decode(bytes.NewReader(body)); err != nil {
			return "Image: " + err.Error()
		}
	case "image/webp":
		width, height, hasPayload := webpSize(body)
		if overImagePixelLimit(width, height) {
			return imageOverMaxPixels
		}
		if width == 0 || height == 0 || !hasPayload {
			return imageDecodeFailed
		}
	case "image/bmp":
		width, height := bmpSize(body)
		if overImagePixelLimit(width, height) {
			return imageOverMaxPixels
		}
		if width == 0 || height == 0 || !bmpHasPixelBytes(body, width, height) {
			return imageDecodeFailed
		}
	case "image/tiff", "image/heic", "image/avif":
		return imageNeedsOSCodec
	case "":
		return unrecognizedImage
	}
	return ""
}

func overImagePixelLimit(width, height uint32) bool {
	return uint64(width)*uint64(height) > maxImagePixels
}

// GIF extensions are sub-block chains. Skip them to reach the first frame.
// The pin reads the LZW code size as part of the frame header.
func gifFirstFrameSize(body []byte) (uint32, uint32, bool) {
	at := 13 // Signature and logical screen descriptor (read by DecodeConfig).
	if fields := body[10]; fields&0x80 != 0 {
		at += 3 << ((fields & 7) + 1)
	}
	for at < len(body) {
		switch body[at] {
		case 0x2c: // Image descriptor: left, top, width, height, flags.
			if len(body)-at < 10 {
				return 0, 0, false
			}
			width := uint32(binary.LittleEndian.Uint16(body[at+5:]))
			height := uint32(binary.LittleEndian.Uint16(body[at+7:]))
			next := at + 10
			if flags := body[at+9]; flags&0x80 != 0 {
				next += 3 << ((flags & 7) + 1)
			}
			return width, height, next < len(body) && body[next] >= 2 && body[next] <= 8
		case 0x21: // Extension introducer and label.
			at += 2
			for at < len(body) {
				length := int(body[at])
				at += 1 + length
				if length == 0 {
					break
				}
			}
		default:
			return 0, 0, false
		}
	}
	return 0, 0, false
}

func bmpSize(body []byte) (uint32, uint32) {
	const fileHeader = 14
	if len(body) < fileHeader+40 {
		return 0, 0
	}
	dibSize := binary.LittleEndian.Uint32(body[fileHeader:])
	if dibSize < 40 || uint64(dibSize) > uint64(len(body)-fileHeader) {
		return 0, 0
	}
	width := int32(binary.LittleEndian.Uint32(body[18:]))
	height := int32(binary.LittleEndian.Uint32(body[22:]))
	if width <= 0 {
		return 0, 0
	}
	if height < 0 { // A negative height stores the rows top down.
		return uint32(width), uint32(-int64(height))
	}
	return uint32(width), uint32(height)
}

// bmpHasPixelBytes checks the fixed row length of an uncompressed BMP.
// Compressed BMP bodies have no size that can be checked from the header.
func bmpHasPixelBytes(body []byte, width, height uint32) bool {
	if binary.LittleEndian.Uint32(body[30:]) != 0 {
		return true
	}
	depth := binary.LittleEndian.Uint16(body[28:])
	switch depth {
	case 1, 4, 8, 16, 24, 32:
	default:
		return false
	}
	stride := ((uint64(width)*uint64(depth) + 31) / 32) * 4
	offset := uint64(binary.LittleEndian.Uint32(body[10:]))
	return offset+stride*uint64(height) <= uint64(len(body))
}

func webpSize(body []byte) (width, height uint32, hasPayload bool) {
	if len(body) < 20 {
		return 0, 0, false
	}
	var canvasWidth, canvasHeight uint32
	for chunks := body[12:]; len(chunks) >= 8; {
		size := uint64(binary.LittleEndian.Uint32(chunks[4:]))
		data := chunks[8:]
		var width, height uint32
		var headerSize uint64
		switch string(chunks[:4]) {
		case "VP8X":
			if size != 10 || len(data) < 10 {
				return 0, 0, false
			}
			canvasWidth = uint32(data[4]) | uint32(data[5])<<8 | uint32(data[6])<<16
			canvasHeight = uint32(data[7]) | uint32(data[8])<<8 | uint32(data[9])<<16
			canvasWidth++
			canvasHeight++
		case "VP8L":
			if size < 5 || len(data) < 5 || data[0] != 0x2f || data[4]&0xe0 != 0 {
				return 0, 0, false
			}
			bits := binary.LittleEndian.Uint32(data[1:])
			width, height = (bits&0x3fff)+1, ((bits>>14)&0x3fff)+1
			headerSize = 5
		case "VP8 ":
			if size < 10 || len(data) < 10 || data[0]&1 != 0 || !bytes.Equal(data[3:6], []byte{0x9d, 0x01, 0x2a}) {
				return 0, 0, false
			}
			width = uint32(binary.LittleEndian.Uint16(data[6:])) & 0x3fff
			height = uint32(binary.LittleEndian.Uint16(data[8:])) & 0x3fff
			headerSize = 10
		case "ANMF":
			if size >= 16 && len(data) >= 16 {
				return canvasWidth, canvasHeight, size > 16 && len(data) > 16
			}
			return 0, 0, false
		}
		if width != 0 && height != 0 {
			if canvasWidth != 0 && (width != canvasWidth || height != canvasHeight) {
				return 0, 0, false // Extended still-image dimensions must agree.
			}
			return width, height, min(size, uint64(len(data))) > headerSize
		}
		size += size % 2 // RIFF chunk padding.
		if size > uint64(len(data)) {
			return 0, 0, false
		}
		chunks = data[size:]
	}
	return 0, 0, false
}

// jpegStreamIsComplete finds the outer EOI marker, not an EOI in a thumbnail
// stored in an application segment. Bytes after the outer EOI are permitted.
func jpegStreamIsComplete(body []byte) bool {
	if len(body) < 4 || body[0] != 0xff || body[1] != 0xd8 {
		return false
	}
	for at := 2; at < len(body); {
		if body[at] != 0xff {
			return false
		}
		for at < len(body) && body[at] == 0xff {
			at++
		}
		if at == len(body) {
			return false
		}
		marker := body[at]
		at++
		switch {
		case marker == 0xd9:
			return true
		case marker == 0x01 || jpegRestartMarker(marker):
			continue
		case marker == 0xd8 || len(body)-at < 2:
			return false
		}
		length := int(binary.BigEndian.Uint16(body[at:]))
		if length < 2 || length > len(body)-at {
			return false
		}
		at += length
		if marker != 0xda {
			continue
		}
		// Inside a scan, FF00 is stuffed data and restart markers do not
		// end the scan. Any other marker returns to segment processing.
		for {
			next := bytes.IndexByte(body[at:], 0xff)
			if next < 0 {
				return false
			}
			at += next
			scan := at + 1
			for scan < len(body) && body[scan] == 0xff {
				scan++
			}
			if scan == len(body) {
				return false
			}
			if body[scan] != 0 && !jpegRestartMarker(body[scan]) {
				break
			}
			at = scan + 1
		}
	}
	return false
}

func jpegRestartMarker(marker byte) bool {
	return marker >= 0xd0 && marker <= 0xd7
}

func imageHeaderType(body []byte) string {
	// The pin checks the RIFF and WEBP signatures before it checks the chunks.
	if len(body) >= 12 && string(body[:4]) == "RIFF" && string(body[8:12]) == "WEBP" {
		return "image/webp"
	}
	switch sniffed := http.DetectContentType(body); sniffed {
	case "image/png", "image/jpeg", "image/gif", "image/bmp":
		return sniffed
	}
	if bytes.HasPrefix(body, []byte("II*\x00")) || bytes.HasPrefix(body, []byte("MM\x00*")) {
		return "image/tiff"
	}
	if len(body) >= 12 && string(body[4:8]) == "ftyp" {
		end := min(int(binary.BigEndian.Uint32(body)), len(body))
		for offset := 8; offset+4 <= end; {
			switch string(body[offset : offset+4]) {
			case "avif", "avis":
				return "image/avif"
			case "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1":
				return "image/heic"
			}
			if offset == 8 {
				offset += 8 // Skip the minor version after the major brand.
			} else {
				offset += 4
			}
		}
	}
	return ""
}
