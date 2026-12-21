package gateway

import (
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
)

// DecodeConfig checks the IHDR fields, but does not read the image data. PNG filters
// reconstruct bytes modulo 256, so validation only needs the filter byte and row length,
// not the reconstructed pixels. See https://www.w3.org/TR/png-3/#11IDAT.
func checkPNG(raw []byte, width, height int) error {
	if len(raw) < 33 || string(raw[12:16]) != "IHDR" {
		return fmt.Errorf("missing PNG header")
	}
	depth, colorType := int(raw[24]), raw[25]
	channels := [...]int{1, 0, 3, 1, 2, 0, 4}
	if colorType >= byte(len(channels)) || channels[colorType] == 0 {
		return fmt.Errorf("invalid PNG color type %d", colorType)
	}
	var firstIDAT, afterIDAT, paletteEntries int
	var seenTransparency bool
	for at := 8; len(raw)-at >= 12; {
		length := binary.BigEndian.Uint32(raw[at:])
		if uint64(length) > uint64(len(raw)-at-12) {
			return fmt.Errorf("incomplete PNG chunk")
		}
		end := at + 8 + int(length)
		kind := string(raw[at+4 : at+8])
		if crc32.ChecksumIEEE(raw[at+4:end]) != binary.BigEndian.Uint32(raw[end:]) {
			return fmt.Errorf("invalid PNG %s checksum", kind)
		}
		switch kind {
		case "IHDR":
			if at != 8 || length != 13 {
				return fmt.Errorf("invalid PNG header order or length")
			}
		case "PLTE":
			if firstIDAT != 0 || paletteEntries != 0 || seenTransparency || colorType == 0 || colorType == 4 ||
				length == 0 || length%3 != 0 || length > 768 || colorType == 3 && length/3 > 1<<depth {
				return fmt.Errorf("invalid PNG palette")
			}
			paletteEntries = int(length) / 3
		case "tRNS":
			if seenTransparency || firstIDAT != 0 || !(colorType == 0 && length == 2 || colorType == 2 && length == 6 ||
				colorType == 3 && paletteEntries != 0 && length <= uint32(paletteEntries)) {
				return fmt.Errorf("invalid PNG transparency chunk")
			}
			seenTransparency = true
		case "IDAT":
			if firstIDAT == 0 {
				firstIDAT = at
			} else if at != afterIDAT {
				return fmt.Errorf("nonconsecutive PNG image data chunks")
			}
			afterIDAT = end + 4
		case "IEND":
			if length != 0 || end+4 != len(raw) || firstIDAT == 0 || colorType == 3 && paletteEntries == 0 {
				return fmt.Errorf("invalid PNG end or missing image data")
			}
			return checkPNGScanlines(raw[firstIDAT:afterIDAT], width, height, depth*channels[colorType], raw[28] == 1)
		default:
			if kind[0]&0x20 == 0 {
				return fmt.Errorf("unknown critical PNG chunk %q", kind)
			}
		}
		at = end + 4
	}
	return fmt.Errorf("missing PNG end chunk")
}

func checkPNGScanlines(chunks []byte, width, height, bitsPerPixel int, interlaced bool) error {
	data := pngData{chunks: chunks}
	z, err := zlib.NewReader(&data)
	if err != nil {
		return err
	}
	defer z.Close()
	row := make([]byte, 1+(width*bitsPerPixel+7)/8)
	checkPass := func(w, h int) error {
		if w <= 0 || h <= 0 {
			return nil
		}
		line := row[:1+(w*bitsPerPixel+7)/8]
		for range h {
			if _, err := io.ReadFull(z, line); err != nil {
				return fmt.Errorf("incomplete PNG scanline: %w", err)
			}
			if line[0] > 4 {
				return fmt.Errorf("invalid PNG scanline filter %d", line[0])
			}
		}
		return nil
	}
	if interlaced {
		// The seven Adam7 passes, in (x offset, y offset, x stride, y stride) order.
		for _, pass := range [...][4]int{{0, 0, 8, 8}, {4, 0, 8, 8}, {0, 4, 4, 8}, {2, 0, 4, 4}, {0, 2, 2, 4}, {1, 0, 2, 2}, {0, 1, 1, 2}} {
			x, y, dx, dy := pass[0], pass[1], pass[2], pass[3]
			if err := checkPass((width+dx-1-x)/dx, (height+dy-1-y)/dy); err != nil {
				return err
			}
		}
	} else if err := checkPass(width, height); err != nil {
		return err
	}
	// Read through the zlib checksum, but don't inflate a stream past its declared raster.
	if n, err := z.Read(row[:1]); n != 0 || err != io.EOF {
		return fmt.Errorf("invalid PNG scanline stream end (extra output: %d, error: %v)", n, err)
	}
	if data.next() {
		return fmt.Errorf("extra compressed bytes in PNG image data")
	}
	return nil
}

// pngData presents the payloads of already checked, consecutive IDAT chunks to zlib.
type pngData struct {
	chunks, part []byte
}

func (r *pngData) next() bool {
	for len(r.part) == 0 && len(r.chunks) != 0 {
		n := int(binary.BigEndian.Uint32(r.chunks))
		r.part = r.chunks[8 : 8+n]
		r.chunks = r.chunks[12+n:]
	}
	return len(r.part) != 0
}

func (r *pngData) Read(p []byte) (int, error) {
	if !r.next() {
		return 0, io.EOF
	}
	n := copy(p, r.part)
	r.part = r.part[n:]
	return n, nil
}

func (r *pngData) ReadByte() (byte, error) {
	if !r.next() {
		return 0, io.EOF
	}
	b := r.part[0]
	r.part = r.part[1:]
	return b, nil
}
