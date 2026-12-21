package gateway

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	_ "golang.org/x/image/webp"
)

const (
	// The Claude API limits images to 8000 pixels per side and 10 MB in base64.
	// https://platform.claude.com/docs/en/build-with-claude/vision#image-limits-and-costs
	maxImageSide    = 8000
	maxEncodedImage = 10_000_000
	// JPEG and WebP need full decoding. Bound the native decoded raster and any
	// temporary component planes without excluding ordinary 12 MP photos.
	maxDecodedImagePixels = 16_000_000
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
		return fmt.Errorf("base64 image is %d bytes; the limit is %d", len(data), maxEncodedImage)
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
		return fmt.Errorf("image is %d×%d pixels; each side must be between 1 and %d", cfg.Width, cfg.Height, maxImageSide)
	}
	switch format {
	case "png":
		err = checkPNG(raw, cfg.Width, cfg.Height)
	case "gif":
		err = checkGIF(raw, cfg.Width, cfg.Height)
	default:
		if cfg.Width*cfg.Height > maxDecodedImagePixels {
			return fmt.Errorf("%s image is %d×%d pixels; the gateway can validate at most %d pixels; resize or send PNG", format, cfg.Width, cfg.Height, maxDecodedImagePixels)
		}
		_, _, err = image.Decode(bytes.NewReader(raw))
	}
	if err != nil {
		return fmt.Errorf("invalid %s image: %w", format, err)
	}
	return nil
}
