package omp

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/conversation"
)

const (
	unrecognizedImage  = "Image: unrecognised format (expected JPEG, PNG, WebP, GIF, BMP, TIFF, HEIC or AVIF)"
	imageDecodeFailed  = "Image: decode failed"
	imageOverMaxPixels = "Image: input exceeds maxPixels limit"
	imageNeedsOSCodec  = "Image: format not supported on this machine (HEIC/AVIF/TIFF require the OS codec; AVIF encode needs an AV1 encoder)"
	maxImagePixels     = 16383 * 16383
	// maxImageDecodeBytes is R5's decode budget: the most bytes the reader lets Go's decoder
	// allocate for one image, by an upper bound computed from the image's header.
	maxImageDecodeBytes = 256 << 20
	// decoderStateBytes bounds what Go's decoders allocate whatever the image's size: the reader
	// image.Decode sniffs through, a PNG's zlib state, a JPEG decoder's tables, a GIF's LZW
	// tables. TestImageDecodeBoundCoversGoDecoders measures that the bounds cover them.
	decoderStateBytes = 1 << 20
)

// imageBudgetError refuses an image within the pin's pixel limit whose decode the header bounds
// above maxImageDecodeBytes (R5). It is conversation.ErrUnknownFormat; Read names the message
// that holds the image.
type imageBudgetError struct {
	mime  string
	bound uint64
}

func (e *imageBudgetError) Error() string {
	return fmt.Sprintf("an image (%s) whose decode needs up to %d bytes by its header, over the reader's decode budget of %d bytes",
		e.mime, e.bound, maxImageDecodeBytes)
}

func (e *imageBudgetError) Is(target error) bool { return target == conversation.ErrUnknownFormat }

func imageOmission(mime, reason string) string {
	if mime == "" {
		mime = "image"
	}
	return "[image omitted: undecodable " + mime + " data (" + reason + ")]"
}

// imageURIOmission checks only data URIs. The pin's URI parser treats ;base64
// payloads as literal base64 and all other payloads as percent-encoded bytes.
// The error is an *imageBudgetError.
func imageURIOmission(uri string) (string, error) {
	if len(uri) < 5 || !strings.EqualFold(uri[:5], "data:") {
		return "", nil
	}
	header, payload, ok := strings.Cut(uri[5:], ",")
	if !ok {
		return "", nil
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
	var err error
	if encoded {
		reason, err = inlineImageFailure(header, payload)
	} else {
		body, unescapeErr := url.PathUnescape(payload) // Unlike QueryUnescape, this leaves '+' alone.
		if unescapeErr != nil {
			return imageOmission(octets, "empty image data"), nil
		}
		reason, err = imageBytesFailure(header, []byte(body))
	}
	if reason == "" || err != nil {
		return "", err
	}
	return imageOmission(header, reason), nil
}

func unreadableComputerScreenshot(raw json.RawMessage) (bool, error) {
	if len(raw) == 0 {
		return false, nil
	}
	var metadata struct {
		Type       string
		Screenshot struct {
			ImageURL string `json:"image_url"`
		}
	}
	if json.Unmarshal(raw, &metadata) != nil || metadata.Type != "computer" {
		return false, nil
	}
	note, err := imageURIOmission(metadata.Screenshot.ImageURL)
	return note != "", err
}

// computerResultWithoutScreenshot refuses a context that holds a tool result whose metadata type
// is "computer" and whose screenshot is missing or null. Before it sends a request the pin reads
// that screenshot's image_url, on either target in dropUnreadableContextImages
// (provider-image-budget.ts:1126–1129, unreadableComputerScreenshotReason) and on Responses first
// in the count clamp (:114–119 sentScreenshotBytes, :343–345 imageKeys), and throws ("undefined is
// not an object (evaluating 'e.providerMetadata.screenshot.image_url')", measured on the pinned
// binary), so it sends nothing.
func computerResultWithoutScreenshot(messages []llmMessage) error {
	for _, m := range messages {
		if m.role != "toolResult" || len(m.providerMetadata) == 0 {
			continue
		}
		var metadata map[string]json.RawMessage
		var kind string
		if json.Unmarshal(m.providerMetadata, &metadata) != nil || !startsJSON(metadata["type"], '"') ||
			json.Unmarshal(metadata["type"], &kind) != nil || kind != "computer" {
			continue
		}
		if screenshot := metadata["screenshot"]; screenshot == nil || string(screenshot) == "null" {
			return conversation.Unknown("tool result %s has computer metadata with no screenshot, which the pinned Oh My Pi reads before it sends a request", m.toolCallID)
		}
	}
	return nil
}

// inlineImageFailure mirrors the pin's base64, MIME and pixel-limit checks.
// Go decodes JPEG, PNG and GIF. It may keep damaged WebP or BMP bodies with
// valid headers. On Linux the pin cannot decode TIFF, HEIC or AVIF. The error
// is an *imageBudgetError.
func inlineImageFailure(mime, data string) (string, error) {
	if data == "" {
		return "empty image data", nil
	}
	if strings.ContainsAny(data, "\r\n") {
		return "invalid base64 image data", nil
	}
	encoding := base64.RawStdEncoding.Strict()
	if strings.HasSuffix(data, "=") {
		encoding = base64.StdEncoding.Strict()
	}
	body, err := encoding.DecodeString(data)
	if err != nil {
		return "invalid base64 image data", nil
	}
	return imageBytesFailure(mime, body)
}

// imageBytesFailure is the pin's verdict on body, or an *imageBudgetError for an image within
// the pin's pixel limit that Go would decode past maxImageDecodeBytes, which it never decodes.
func imageBytesFailure(mime string, body []byte) (string, error) {
	if len(body) == 0 {
		return "empty image data", nil
	}
	detected := imageHeaderType(body)
	switch detected {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		if detected != strings.ToLower(mime) {
			return "declared " + mime + " but contains " + detected, nil
		}
	}
	if strings.EqualFold(mime, "image/jpeg") && !jpegStreamIsComplete(body) {
		return "truncated JPEG data: no EOI marker", nil
	}
	switch detected {
	case "image/png", "image/jpeg", "image/gif":
		cfg, _, err := image.DecodeConfig(bytes.NewReader(body))
		if err != nil {
			return "Image: " + err.Error(), nil
		}
		width, height := uint64(cfg.Width), uint64(cfg.Height)
		tooLarge := overImagePixelLimit(uint32(width), uint32(height))
		if tooLarge && detected == "image/gif" {
			// DecodeConfig reports the logical screen. The pin checks the first
			// frame, which can be smaller.
			frameWidth, frameHeight, complete, agreed := gifFirstFrameSize(body)
			if !agreed {
				return imageDecodeFailed, nil
			}
			tooLarge = overImagePixelLimit(frameWidth, frameHeight)
			if tooLarge && !complete {
				return imageDecodeFailed, nil
			}
		}
		if tooLarge {
			return imageOverMaxPixels, nil
		}
		var bound uint64
		switch detected {
		case "image/png":
			bound = pngDecodeBound(body, width, height)
		case "image/jpeg":
			bound = jpegDecodeBound(body, width, height)
		default:
			bound = gifDecodeBound(width, height)
		}
		if bound > maxImageDecodeBytes {
			return "", &imageBudgetError{mime: mime, bound: bound}
		}
		if _, _, err := image.Decode(bytes.NewReader(body)); err != nil {
			return "Image: " + err.Error(), nil
		}
	case "image/webp":
		width, height, hasPayload := webpSize(body)
		if overImagePixelLimit(width, height) {
			return imageOverMaxPixels, nil
		}
		if width == 0 || height == 0 || !hasPayload {
			return imageDecodeFailed, nil
		}
	case "image/bmp":
		width, height := bmpSize(body)
		if overImagePixelLimit(width, height) {
			return imageOverMaxPixels, nil
		}
		if width == 0 || height == 0 || !bmpHasPixelBytes(body, width, height) {
			return imageDecodeFailed, nil
		}
	case "image/tiff", "image/heic", "image/avif":
		return imageNeedsOSCodec, nil
	case "":
		return unrecognizedImage, nil
	}
	return "", nil
}

func overImagePixelLimit(width, height uint32) bool {
	return uint64(width)*uint64(height) > maxImagePixels
}

// gifFirstFrameSize walks a GIF to its first frame as the pin does, each extension a chain of
// sub-blocks; the pin reads the LZW code size as part of the frame header. Go's decoder walks
// each extension its own way (image/gif reader.go readExtension, readGraphicControl), and Go
// bounds the frame it decodes only by the logical screen. agreed is false where the two walks
// can part (gifExtensionAgrees), so that Go could decode another frame than the one checked.
func gifFirstFrameSize(body []byte) (width, height uint32, complete, agreed bool) {
	at := 13 // Signature and logical screen descriptor (read by DecodeConfig).
	if fields := body[10]; fields&0x80 != 0 {
		at += 3 << ((fields & 7) + 1)
	}
	for at < len(body) {
		switch body[at] {
		case 0x2c: // Image descriptor: left, top, width, height, flags.
			if len(body)-at < 10 {
				return 0, 0, false, true
			}
			width := uint32(binary.LittleEndian.Uint16(body[at+5:]))
			height := uint32(binary.LittleEndian.Uint16(body[at+7:]))
			next := at + 10
			if flags := body[at+9]; flags&0x80 != 0 {
				next += 3 << ((flags & 7) + 1)
			}
			return width, height, next < len(body) && body[next] >= 2 && body[next] <= 8, true
		case 0x21: // Extension introducer and label.
			if len(body)-at > 2 && !gifExtensionAgrees(body[at+1], body[at+2:]) {
				return 0, 0, false, false
			}
			at += 2
			for at < len(body) {
				length := int(body[at])
				at += 1 + length
				if length == 0 {
					break
				}
			}
		default:
			return 0, 0, false, true
		}
	}
	return 0, 0, false, true
}

// gifExtensionAgrees reports whether image/gif's readExtension leaves an extension with the given
// label where its chain of sub-blocks ends, as the pin's walk does; rest is what follows the label.
func gifExtensionAgrees(label byte, rest []byte) bool {
	switch label {
	case 0x01: // Plain text: Go reads a fixed 13 bytes, the block size byte and 12, then the chain.
		return rest[0] == 12
	case 0xf9: // Graphic control: Go reads 6 bytes and needs block size 4 and a zero terminator.
		return rest[0] == 4 && (len(rest) < 6 || rest[5] == 0)
	case 0xfe: // Comment: Go reads the chain.
		return true
	case 0xff: // Application: Go reads a size byte, that many bytes, then a chain, also after a size of 0.
		return rest[0] != 0
	}
	return false // Go stops at any other label ("gif: unknown extension").
}

// gifDecodeBound bounds what Go's GIF decoder allocates (image/gif reader.go): the first frame
// at a byte a pixel, within the logical screen (newImageFromDescriptor), and as much again to
// undo interlacing (uninterlace).
func gifDecodeBound(width, height uint64) uint64 {
	return 2*width*height + decoderStateBytes
}

// pngDecodeBound bounds what Go's PNG decoder allocates (image/png reader.go decode and
// readImagePass): the image, at the bytes a pixel of the type its color type and bit depth give
// (Gray, Gray16 and Paletted at 1, 2 and 1; RGBA and NRGBA at 4; RGBA64 and NRGBA64 at 8; a
// gray image that a tRNS chunk makes transparent is NRGBA or NRGBA64); for an Adam7 image also
// the image of each pass, which together hold the same pixels; and each pass's current and
// previous rows, of at most 1 + 8×width bytes.
func pngDecodeBound(body []byte, width, height uint64) uint64 {
	ihdr := pngIHDR(body)
	if ihdr == nil {
		return math.MaxUint64 // Unreached: DecodeConfig read an IHDR chunk.
	}
	depth, colorType, interlaced := ihdr[8], ihdr[9], ihdr[12] == 1
	pixel := uint64(4)
	switch {
	case colorType == 3:
		pixel = 1
	case colorType == 0 && !bytes.Contains(body, []byte("tRNS")):
		pixel = 1
		if depth == 16 {
			pixel = 2
		}
	case depth == 16:
		pixel = 8
	}
	images, rows := uint64(1), uint64(2)
	if interlaced {
		images, rows = 2, 7*2
	}
	return images*width*height*pixel + rows*(1+8*width) + decoderStateBytes
}

// pngIHDR is the data of the IHDR chunk that DecodeConfig read: the first one, after any chunks
// Go ignores before it.
func pngIHDR(body []byte) []byte {
	for at := 8; len(body)-at >= 8+13; {
		length := uint64(binary.BigEndian.Uint32(body[at:]))
		if string(body[at+4:at+8]) == "IHDR" {
			return body[at+8 : at+8+13]
		}
		at += int(min(length+12, uint64(len(body))))
	}
	return nil
}

// jpegDecodeBound bounds what Go's JPEG decoder allocates (image/jpeg) from the frame header it
// reads: the image of makeImg (scan.go), Gray or YCbCr over whole MCUs, the YCbCr chroma planes
// at their subsampling, or at full size in flex mode, and the black plane of a 4-component image;
// for a progressive image the coefficients processSOS keeps, 64 int32 (256 bytes) for each block
// of each component; and the RGBA or CMYK image of 4 bytes a pixel that applyBlack builds for a
// 4-component image, or convertToRGB for an RGB one, which needs R, G and B component ids or an
// Adobe segment (isRGB).
func jpegDecodeBound(body []byte, width, height uint64) uint64 {
	sof, progressive := jpegFrameHeader(body)
	if len(sof) < 6 || (sof[5] != 1 && sof[5] != 3 && sof[5] != 4) || len(sof) < 6+3*int(sof[5]) {
		return math.MaxUint64 // Unreached: DecodeConfig read this frame header.
	}
	nComp := int(sof[5])
	type component struct{ h, v uint64 }
	var parts [4]component
	comps := parts[:nComp]
	maxH, maxV := uint64(1), uint64(1)
	for i := range comps {
		comps[i] = component{1, 1}
		if nComp > 1 {
			hv := sof[7+3*i]
			comps[i] = component{uint64(hv >> 4), uint64(hv & 0x0f)}
		}
		maxH, maxV = max(maxH, comps[i].h), max(maxV, comps[i].v)
	}
	mxx, myy := (width+8*maxH-1)/(8*maxH), (height+8*maxV-1)/(8*maxV)
	planeWidth, planeHeight := 8*maxH*mxx, 8*maxV*myy
	bound := planeWidth * planeHeight
	if nComp > 1 {
		hRatio, vRatio := maxH/comps[1].h, maxV/comps[1].v
		flex := comps[1] != comps[2] || comps[0].h != maxH || comps[0].v != maxV
		switch hRatio<<4 | vRatio {
		case 0x11, 0x12, 0x21, 0x22, 0x41, 0x42:
		default:
			flex = true
		}
		if flex {
			hRatio, vRatio = 1, 1
		}
		bound += 2 * (planeWidth / hRatio) * (planeHeight / vRatio)
		rgb := (sof[6] == 'R' && sof[9] == 'G' && sof[12] == 'B') || bytes.Contains(body, []byte("Adobe"))
		if nComp == 4 {
			bound += 8 * comps[3].h * mxx * 8 * comps[3].v * myy
		}
		if nComp == 4 || rgb {
			bound += 4 * width * height
		}
	}
	if progressive {
		for _, c := range comps {
			bound += mxx * myy * c.h * c.v * 256
		}
	}
	return bound + decoderStateBytes
}

// jpegFrameHeader is the data of the frame header (SOF0, SOF1 or SOF2) that Go's decoder reads,
// found by its walk of the markers (reader.go decode): extraneous bytes before a marker, fill
// bytes and restart markers skipped, every other segment by its length.
func jpegFrameHeader(body []byte) (sof []byte, progressive bool) {
	for at := 2; at+2 <= len(body); {
		previous, marker := body[at], body[at+1]
		at += 2
		for previous != 0xff && at < len(body) {
			previous, marker = marker, body[at]
			at++
		}
		for marker == 0xff && at < len(body) {
			marker = body[at]
			at++
		}
		if previous != 0xff || marker == 0 || jpegRestartMarker(marker) {
			continue
		}
		if marker == 0xd9 || at+2 > len(body) {
			break
		}
		length := int(binary.BigEndian.Uint16(body[at:]))
		at += 2
		if length < 2 || at+length-2 > len(body) {
			break
		}
		if marker == 0xc0 || marker == 0xc1 || marker == 0xc2 {
			return body[at : at+length-2], marker == 0xc2
		}
		at += length - 2
	}
	return nil, false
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
