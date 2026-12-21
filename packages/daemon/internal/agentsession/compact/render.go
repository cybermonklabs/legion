package compact

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/agentloop"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/text/unicode/norm"
)

const (
	maxFrameEdge   = 1568
	minFrameHeight = 64
	paragraph      = '¶'
)

// Shape is the pixel size of a text cell and the width of a frame.
type Shape struct{ CellW, CellH, Width int }

func (s Shape) capacity() int { return (s.Width / s.CellW) * (maxFrameEdge / s.CellH) }

var (
	Anthropic = Shape{11, 16, maxFrameEdge}
	Wide      = Shape{8, 22, maxFrameEdge}
	goMono    = sync.OnceValues(func() (*sfnt.Font, error) { return sfnt.Parse(gomono.TTF) })
)

// ShapeFor chooses the grid for the model's API kind.
func ShapeFor(api string) Shape {
	switch api {
	case string(agentloop.AnthropicMessages), string(agentloop.AzureAnthropic):
		return Anthropic
	default:
		return Wide
	}
}

// Render turns text into 2-bit grayscale PNG frames. It substitutes '?' for missing
// glyphs and reports their share of graphic runes and the first missing rune, even
// if the caller decides that the text is too degraded to use the frames.
func Render(text string, s Shape) (frames [][]byte, uncovered float64, first rune, err error) {
	if s.CellW < 1 || s.CellW > s.Width || s.Width > maxFrameEdge || s.CellH < 1 || s.CellH > maxFrameEdge {
		return nil, 0, 0, fmt.Errorf("invalid snapcompact shape: %+v", s)
	}
	text = normalizeRenderText(text)
	if text == "" {
		return nil, 0, 0, nil
	}
	ttf, err := goMono()
	if err != nil {
		return nil, 0, 0, err
	}
	scan, err := scanRenderText(text, ttf)
	if err != nil {
		return nil, 0, 0, err
	}
	return renderScanned(text, s, ttf, scan)
}

func renderScanned(text string, s Shape, ttf *sfnt.Font, scan renderScan) (frames [][]byte, uncovered float64, first rune, err error) {
	face, dot, err := rendererFace(ttf, s)
	if err != nil {
		return nil, scan.ratio, scan.first, err
	}
	defer func() {
		if closeErr := face.Close(); err == nil && closeErr != nil {
			frames, err = nil, closeErr
		}
	}()

	cols, capacity := s.Width/s.CellW, s.capacity()
	minRows := (minFrameHeight + s.CellH - 1) / s.CellH
	stride := 1 + (s.Width+3)/4 // filter byte, then four pixels per byte
	frames = make([][]byte, 0, (scan.cells-1)/capacity+1)
	height := func(cells int) int { return max(minRows, (cells+cols-1)/cols) * s.CellH }
	pixels := make([]byte, stride*height(min(scan.cells, capacity)))
	glyphs := make(map[rune]cellGlyph, len(scan.covered)+1)
	cellBounds := image.Rect(0, 0, s.CellW, s.CellH)
	zw := zlib.NewWriter(nil)
	for remaining := scan.cells; remaining > 0; {
		cells := min(remaining, capacity)
		h := height(cells)
		scanlines := pixels[:stride*h]
		for i := range scanlines {
			scanlines[i] = 0xff
		}
		for y := range h {
			scanlines[y*stride] = 0 // PNG filter None
		}

		for cell := range cells {
			r, n := utf8.DecodeRuneInString(text)
			text = text[n:]
			if r == ' ' {
				continue
			}
			if r == '\n' {
				r = paragraph
			}
			if r != paragraph && !scan.covered[r] {
				r = '?'
			}
			g, ok := glyphs[r]
			if !ok {
				g, err = rasterizeCell(face, dot, cellBounds, r)
				if err != nil {
					return nil, scan.ratio, scan.first, err
				}
				glyphs[r] = g
			}
			g.blit(scanlines, stride, (cell%cols)*s.CellW, (cell/cols)*s.CellH)
		}

		frame, err := encodeGray2(zw, scanlines, s.Width, h)
		if err != nil {
			return nil, scan.ratio, scan.first, err
		}
		frames = append(frames, frame)
		remaining -= cells
	}
	return frames, scan.ratio, scan.first, nil
}

// stripEscapes drops only the ESC of a cut sequence. Waiting for its
// terminator could otherwise erase the transcript text after a truncated result.
func stripEscapes(text string) string {
	if strings.IndexByte(text, '\x1b') < 0 {
		return text
	}
	var out strings.Builder
	for {
		i := strings.IndexByte(text, '\x1b')
		if i < 0 {
			out.WriteString(text)
			return out.String()
		}
		out.WriteString(text[:i])
		text = text[i+1:]
		text = text[escapeLen(text):]
	}
}

// escapeLen counts bytes after ESC only when they form a complete sequence.
func escapeLen(text string) int {
	if text == "" {
		return 0
	}
	switch c := text[0]; {
	case c == '[': // CSI: parameters, intermediates, final byte
		i := 1
		for i < len(text) && text[i] >= 0x30 && text[i] <= 0x3f {
			i++
		}
		for i < len(text) && text[i] >= 0x20 && text[i] <= 0x2f {
			i++
		}
		if i < len(text) && text[i] >= 0x40 && text[i] <= 0x7e {
			return i + 1
		}
	case c == ']' || c == 'P' || c == 'X' || c == '^' || c == '_': // terminal control strings
		for i := 1; i < len(text); i++ {
			switch text[i] {
			case '\a':
				if c == ']' { // OSC also accepts BEL.
					return i + 1
				}
			case '\x1b':
				if i+1 < len(text) && text[i+1] == '\\' {
					return i + 2
				}
				return 0
			case '\r', '\n':
				return 0
			}
		}
	case c >= 0x20 && c <= 0x2f: // intermediates, then a final byte (e.g. ESC ( B)
		i := 1
		for i < len(text) && text[i] >= 0x20 && text[i] <= 0x2f {
			i++
		}
		if i < len(text) && text[i] >= 0x30 && text[i] <= 0x7e {
			return i + 1
		}
	case c >= 0x30 && c <= 0x7e:
		return 1
	}
	return 0
}

func normalizeRenderText(text string) string {
	return normalizeText(text, "¶ ")
}

func normalizeText(text, lineBreak string) string {
	text = stripEscapes(text)
	text = strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cf, unicode.Co) {
			return -1
		}
		return r
	}, text)
	text = norm.NFC.String(text)
	var out strings.Builder
	copied, start := 0, -1
	replacement := ""
	flush := func(end int) {
		if start < 0 {
			return
		}
		if text[start:end] != replacement {
			out.WriteString(text[copied:start])
			out.WriteString(replacement)
			copied = end
		}
		start, replacement = -1, ""
	}
	for i, r := range text {
		if !unicode.IsControl(r) && !unicode.IsSpace(r) {
			flush(i)
			continue
		}
		if start < 0 {
			start = i
		}
		switch r {
		case '\r', '\n', '\u0085', '\u2028', '\u2029':
			replacement = lineBreak
		default:
			if replacement == "" && unicode.IsSpace(r) {
				replacement = " "
			}
		}
	}
	flush(len(text))
	if copied == 0 {
		return text
	}
	out.WriteString(text[copied:])
	return out.String()
}

type renderScan struct {
	cells       int
	graphic     int
	missing     int
	covered     map[rune]bool
	ratio       float64
	first       rune
	firstOffset int // UTF-8 byte offset in the normalized text; -1 for full coverage
}

// scanRenderText measures coverage without allocating or encoding a frame.
func scanRenderText(normalized string, ttf *sfnt.Font) (renderScan, error) {
	s := renderScan{covered: make(map[rune]bool), firstOffset: -1}
	err := s.add(normalized, 0, ttf)
	return s, err
}

func (s *renderScan) add(normalized string, offset int, ttf *sfnt.Font) error {
	var buf sfnt.Buffer
	for i, r := range normalized {
		s.cells++
		if r == ' ' || r == paragraph || r == '\n' {
			continue
		}
		s.graphic++
		covered, seen := s.covered[r]
		if !seen {
			index, err := ttf.GlyphIndex(&buf, r)
			if err != nil {
				return err
			}
			covered = index != 0
			s.covered[r] = covered
		}
		if !covered {
			if s.missing == 0 {
				s.first, s.firstOffset = r, offset+i
			}
			s.missing++
		}
	}
	if s.graphic != 0 {
		s.ratio = float64(s.missing) / float64(s.graphic)
	}
	return nil
}

func rendererFace(ttf *sfnt.Font, s Shape) (font.Face, fixed.Point26_6, error) {
	var buf sfnt.Buffer
	em := fixed.I(int(ttf.UnitsPerEm()))
	metrics, err := ttf.Metrics(&buf, em, font.HintingNone)
	if err != nil {
		return nil, fixed.Point26_6{}, err
	}
	lineHeight := float64(metrics.Ascent+metrics.Descent) / float64(em)
	size := min(float64(s.CellW)/0.6, float64(s.CellH)/lineHeight)
	face, err := opentype.NewFace(ttf, &opentype.FaceOptions{Size: size, DPI: 72})
	if err != nil {
		return nil, fixed.Point26_6{}, err
	}
	m := face.Metrics()
	advance, _ := face.GlyphAdvance('M')
	return face, fixed.Point26_6{
		X: (fixed.I(s.CellW) - advance) / 2,
		Y: (fixed.I(s.CellH) + m.Ascent - m.Descent) / 2,
	}, nil
}

type cellGlyph struct {
	bounds image.Rectangle
	ink    []byte
}

func rasterizeCell(face font.Face, dot fixed.Point26_6, cell image.Rectangle, r rune) (cellGlyph, error) {
	box, mask, maskAt, _, ok := face.Glyph(dot, r)
	if !ok {
		return cellGlyph{}, fmt.Errorf("rasterize Go Mono glyph %U", r)
	}
	left := min(max(0, box.Min.X), max(0, cell.Dx()-box.Dx()))
	top := min(max(0, box.Min.Y), max(0, cell.Dy()-box.Dy()))
	bounds := box.Sub(box.Min).Add(image.Pt(left, top)).Intersect(cell)
	// The face reuses its mask on the next call; keep only the quantized ink.
	g := cellGlyph{bounds: bounds, ink: make([]byte, bounds.Dx()*bounds.Dy())}
	for y := range bounds.Dy() {
		for x := range bounds.Dx() {
			_, _, _, a := mask.At(maskAt.X+x, maskAt.Y+y).RGBA()
			g.ink[y*bounds.Dx()+x] = uint8((3*a + 32767) / 65535)
		}
	}
	return g, nil
}

func (g cellGlyph) blit(pixels []byte, stride, x, y int) {
	w := g.bounds.Dx()
	x += g.bounds.Min.X
	y += g.bounds.Min.Y
	for dy := range g.bounds.Dy() {
		row := pixels[(y+dy)*stride+1 : (y+dy+1)*stride]
		for dx, ink := range g.ink[dy*w : (dy+1)*w] {
			p := x + dx
			row[p/4] &^= ink << (6 - 2*(p%4))
		}
	}
}

// image/png can encode 2-bit indexed color, but not 2-bit grayscale. The
// scanlines already hold packed grayscale samples and their filter bytes.
func encodeGray2(zw *zlib.Writer, scanlines []byte, width, height int) ([]byte, error) {
	out := bytes.NewBuffer([]byte("\x89PNG\r\n\x1a\n"))
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[:4], uint32(width))
	binary.BigEndian.PutUint32(ihdr[4:8], uint32(height))
	ihdr[8] = 2
	writePNGChunk(out, "IHDR", ihdr[:])

	lengthAt := out.Len()
	out.WriteString("\x00\x00\x00\x00IDAT")
	zw.Reset(out)
	if _, err := zw.Write(scanlines); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	data := out.Bytes()
	binary.BigEndian.PutUint32(data[lengthAt:], uint32(len(data)-lengthAt-8))
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.ChecksumIEEE(data[lengthAt+4:]))
	out.Write(crc[:])
	writePNGChunk(out, "IEND", nil)
	return out.Bytes(), nil
}

func writePNGChunk(out *bytes.Buffer, kind string, data []byte) {
	var word [4]byte
	binary.BigEndian.PutUint32(word[:], uint32(len(data)))
	out.Write(word[:])
	start := out.Len()
	out.WriteString(kind)
	out.Write(data)
	binary.BigEndian.PutUint32(word[:], crc32.ChecksumIEEE(out.Bytes()[start:]))
	out.Write(word[:])
}
