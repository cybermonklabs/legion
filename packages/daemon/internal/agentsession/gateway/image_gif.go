package gateway

import (
	"compress/lzw"
	"encoding/binary"
	"fmt"
	"io"
)

// A full GIF decoder retains at least a frame of pixels. The wire format lets us
// validate the single permitted frame and its palette indices without composing it.
// https://www.w3.org/Graphics/GIF/spec-gif89a.txt
func checkGIF(raw []byte, width, height int) error {
	// DecodeConfig already checked the screen descriptor and global color table.
	globalColors := gifColorCount(raw[10])
	rest := raw[13+3*globalColors:]
	seenFrame := false
	for len(rest) != 0 {
		tag := rest[0]
		rest = rest[1:]
		switch tag {
		case 0x3b: // Trailer
			if !seenFrame {
				return fmt.Errorf("GIF is missing an image frame")
			}
			return nil
		case 0x21: // Extension introducer
			if len(rest) < 2 {
				return fmt.Errorf("incomplete GIF extension")
			}
			switch rest[0] {
			case 0xf9: // Graphic control
				if len(rest) < 7 || rest[1] != 4 || rest[6] != 0 {
					return fmt.Errorf("invalid GIF graphic control extension")
				}
			case 0xff: // Application
				if rest[1] != 11 {
					return fmt.Errorf("invalid GIF application extension")
				}
			case 0x01: // Plain text
				if rest[1] != 12 {
					return fmt.Errorf("invalid GIF plain text extension")
				}
			case 0xfe: // Comment
			default:
				return fmt.Errorf("unknown GIF extension 0x%02x", rest[0])
			}
			_, next, err := gifSubBlocks(rest[1:])
			if err != nil {
				return err
			}
			rest = next
		case 0x2c: // Image descriptor
			if seenFrame {
				return fmt.Errorf("animated GIF images are not supported")
			}
			if len(rest) < 9 {
				return fmt.Errorf("incomplete GIF image descriptor")
			}
			x, y := int(binary.LittleEndian.Uint16(rest)), int(binary.LittleEndian.Uint16(rest[2:]))
			w, h := int(binary.LittleEndian.Uint16(rest[4:])), int(binary.LittleEndian.Uint16(rest[6:]))
			if w == 0 || h == 0 || x+w > width || y+h > height {
				return fmt.Errorf("GIF frame falls outside its dimensions")
			}
			colors := gifColorCount(rest[8])
			dataOffset := 9 + 3*colors
			if len(rest) <= dataOffset || rest[dataOffset] < 2 || rest[dataOffset] > 8 {
				return fmt.Errorf("invalid GIF frame data header")
			}
			if colors == 0 {
				colors = globalColors
			}
			if colors == 0 {
				return fmt.Errorf("GIF frame has no color table")
			}
			blocks, next, err := gifSubBlocks(rest[dataOffset+1:])
			if err != nil {
				return err
			}
			if err := checkGIFPixels(blocks, int(rest[dataOffset]), w*h, colors); err != nil {
				return err
			}
			seenFrame, rest = true, next
		default:
			return fmt.Errorf("unknown GIF block 0x%02x", tag)
		}
	}
	return fmt.Errorf("missing GIF trailer")
}

func gifColorCount(flags byte) int {
	if flags&0x80 == 0 {
		return 0
	}
	return 2 << (flags & 7)
}

func gifSubBlocks(data []byte) (gifData, []byte, error) {
	for i := 0; i < len(data); {
		n := int(data[i])
		if n == 0 {
			return gifData{blocks: data[:i]}, data[i+1:], nil
		}
		i += 1 + n
	}
	return gifData{}, nil, fmt.Errorf("incomplete GIF data sub-blocks")
}

func checkGIFPixels(data gifData, literalWidth, remaining, colors int) error {
	decoder := lzw.NewReader(&data, lzw.LSB, literalWidth)
	defer decoder.Close()
	var buf [8192]byte
	for remaining > 0 {
		pixels := buf[:min(remaining, len(buf))]
		if _, err := io.ReadFull(decoder, pixels); err != nil {
			return fmt.Errorf("incomplete GIF pixels: %w", err)
		}
		if colors < 256 {
			for _, p := range pixels {
				if int(p) >= colors {
					return fmt.Errorf("GIF pixel is outside its palette")
				}
			}
		}
		remaining -= len(pixels)
	}
	// Like image/gif, accept a missing LZW end code once all pixels have been read.
	// https://golang.org/issue/9856
	if n, err := decoder.Read(buf[:1]); n != 0 || (err != io.EOF && err != io.ErrUnexpectedEOF) {
		return fmt.Errorf("invalid GIF image stream end (extra output: %d, error: %v)", n, err)
	}
	return nil
}

type gifData struct {
	blocks, part []byte
}

func (r *gifData) Read(p []byte) (int, error) {
	if !r.next() {
		return 0, io.EOF
	}
	n := copy(p, r.part)
	r.part = r.part[n:]
	return n, nil
}

func (r *gifData) ReadByte() (byte, error) {
	if !r.next() {
		return 0, io.EOF
	}
	b := r.part[0]
	r.part = r.part[1:]
	return b, nil
}

func (r *gifData) next() bool {
	if len(r.part) == 0 && len(r.blocks) != 0 {
		n := int(r.blocks[0])
		r.part, r.blocks = r.blocks[1:1+n], r.blocks[1+n:]
	}
	return len(r.part) != 0
}
