package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"strings"

	"golang.org/x/image/riff"
	_ "golang.org/x/image/webp"
)

const (
	// The Claude API limits images to 8000 pixels per side and 10 MB in base64.
	// https://platform.claude.com/docs/en/build-with-claude/vision#image-limits-and-costs
	maxImageSide    = 8000
	maxEncodedImage = 10_000_000
	// Progressive JPEG retains coefficient planes. Lossless WebP expands to
	// NRGBA, and alpha on lossy WebP can allocate both an NRGBA scratch raster
	// and a separate alpha plane. Their bounds differ from native YCbCr.
	maxNativeYCbCrPixels     = 50_000_000
	maxProgressiveJPEGPixels = 16_000_000
	maxOtherJPEGPixels       = 10_000_000
	maxLosslessWebPPixels    = 16_000_000
	maxAlphaWebPPixels       = 12_000_000
)

// A session can fall back to either provider. Both must be able to decode the stored input.
// https://developers.openai.com/api/docs/guides/images-vision#image-input-requirements
func checkImage(mediaType, data string) error {
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return fmt.Errorf("image type %q is not supported; send PNG, JPEG, GIF or WebP", mediaType)
	}
	if len(data) > maxEncodedImage {
		return fmt.Errorf("base64 %s image is %d bytes; the limit is %d", mediaType, len(data), maxEncodedImage)
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return fmt.Errorf("image data is not base64: %w", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("invalid image header: %w", err)
	}
	if format != strings.TrimPrefix(mediaType, "image/") {
		return fmt.Errorf("image data is %s, not the declared %s", format, mediaType)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxImageSide || cfg.Height > maxImageSide {
		return fmt.Errorf("%s image is %d×%d pixels; each side must be between 1 and %d", format, cfg.Width, cfg.Height, maxImageSide)
	}
	switch format {
	case "png":
		err = checkPNG(raw, cfg.Width, cfg.Height)
	case "gif":
		err = checkGIF(raw, cfg.Width, cfg.Height)
	default:
		label, limit := rasterLimit(format, cfg.ColorModel, raw)
		if cfg.Width*cfg.Height > limit {
			return fmt.Errorf("%s image is %d×%d pixels; the gateway can validate at most %d pixels; resize or send PNG", label, cfg.Width, cfg.Height, limit)
		}
		_, _, err = image.Decode(bytes.NewReader(raw))
	}
	if err != nil {
		return fmt.Errorf("invalid %s image: %w", format, err)
	}
	return nil
}

func rasterLimit(format string, model color.Model, raw []byte) (string, int) {
	if format == "jpeg" {
		if model != color.YCbCrModel && model != color.GrayModel {
			return "JPEG with color conversion", maxOtherJPEGPixels
		}
		switch jpegFrameMarker(raw) {
		case 0xc2:
			return "progressive JPEG", maxProgressiveJPEGPixels
		case 0xc0, 0xc1:
			return "sequential JPEG", maxNativeYCbCrPixels
		}
		return "JPEG", maxOtherJPEGPixels
	}
	_, r, err := riff.NewReader(bytes.NewReader(raw))
	if err != nil {
		return "WebP", maxLosslessWebPPixels
	}
	hasAlpha := false
	for {
		chunk, _, data, err := r.Next()
		if err != nil {
			return "WebP", maxLosslessWebPPixels
		}
		switch string(chunk[:]) {
		case "VP8X":
			var flags [1]byte
			if _, err := io.ReadFull(data, flags[:]); err != nil {
				return "WebP", maxLosslessWebPPixels
			}
			hasAlpha = flags[0]&0x10 != 0
		case "ALPH":
			return "WebP with alpha", maxAlphaWebPPixels
		case "VP8L":
			return "lossless WebP", maxLosslessWebPPixels
		case "VP8 ":
			if hasAlpha {
				return "WebP with alpha", maxAlphaWebPPixels
			}
			return "opaque lossy WebP", maxNativeYCbCrPixels
		}
	}
}

// JPEG's DecodeConfig does not expose whether the scan is progressive.
func jpegFrameMarker(raw []byte) byte {
	for raw = raw[2:]; len(raw) != 0; {
		at := bytes.IndexByte(raw, 0xff)
		if at < 0 {
			break
		}
		raw = raw[at+1:]
		for len(raw) != 0 && raw[0] == 0xff {
			raw = raw[1:]
		}
		if len(raw) == 0 {
			break
		}
		marker := raw[0]
		raw = raw[1:]
		switch {
		case marker >= 0xc0 && marker <= 0xc2:
			return marker
		case marker == 0xd9 || marker == 0xda:
			return 0
		case marker == 0 || marker >= 0xd0 && marker <= 0xd7:
			continue
		}
		if len(raw) < 2 {
			break
		}
		n := int(binary.BigEndian.Uint16(raw))
		if n < 2 || n > len(raw) {
			break
		}
		raw = raw[n:]
	}
	return 0
}
