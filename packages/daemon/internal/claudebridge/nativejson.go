package claudebridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// nativeJSON extracts output-record metadata, and a line's type and isReplay, without
// materializing ignored strings or tool input. An output record's runs only after every raw chunk
// of the line is durable; a stop's held read runs it on a spooled line before then, to tell
// whether the step rules read that line (readHead). Normal handling still uses the original whole
// line, so this projection never changes tool arguments, errors or echo text.
type nativeJSON struct {
	r   *bufio.Reader
	out bytes.Buffer
}

func projectNative(r io.Reader) ([]byte, error) {
	p := nativeJSON{r: bufio.NewReaderSize(r, nativeReadBuffer)}
	if err := p.object(0); err != nil {
		return nil, err
	}
	return p.out.Bytes(), nil
}

func (p *nativeJSON) byte() (byte, error) {
	for {
		b, err := p.r.ReadByte()
		if err != nil || b != ' ' && b != '\n' && b != '\t' && b != '\r' {
			return b, err
		}
	}
}

func (p *nativeJSON) emit(b byte) error { return p.out.WriteByte(b) }

// value copies or skips one complete JSON value. String contents are consumed byte by byte, so a
// string being skipped costs no memory proportional to its length.
func (p *nativeJSON) value(copy bool) error {
	first, err := p.byte()
	if err != nil {
		return err
	}
	depth, quoted, escaped := 0, false, false
	b := first
	for {
		if copy {
			if err := p.emit(b); err != nil {
				return err
			}
		}
		if quoted {
			if escaped {
				escaped = false
			} else if b == '\\' {
				escaped = true
			} else if b == '"' {
				quoted = false
				if depth == 0 {
					return nil
				}
			}
		} else {
			switch b {
			case '"':
				quoted = true
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return nil
				}
			}
		}
		b, err = p.r.ReadByte()
		if err != nil {
			if err == io.EOF && depth == 0 && !quoted {
				return nil
			}
			return err
		}
		if !quoted && depth == 0 && first != '"' && (b == ',' || b == '}' || b == ']') {
			return p.r.UnreadByte()
		}
	}
}

// object reads the native envelope (0), message (1), or a content block (2).
func (p *nativeJSON) object(level int) error {
	b, err := p.byte()
	if err != nil {
		return err
	}
	if b != '{' {
		if level == 0 {
			return fmt.Errorf("native output envelope starts with %q", b)
		}
		_ = p.r.UnreadByte()
		if err := p.value(false); err != nil {
			return err
		}
		p.out.WriteString("null")
		return nil
	}
	p.out.WriteByte('{')
	comma := false
	for {
		b, err = p.byte()
		if err != nil {
			return err
		}
		if b == '}' {
			p.out.WriteByte('}')
			return nil
		}
		_ = p.r.UnreadByte()
		start := p.out.Len()
		if err := p.value(true); err != nil {
			return err
		}
		var key string
		if err := json.Unmarshal(p.out.Bytes()[start:], &key); err != nil {
			return err
		}
		p.out.Truncate(start)
		if b, err = p.byte(); err != nil || b != ':' {
			return fmt.Errorf("native output key %q has no colon", key)
		}
		selected := level == 0 && (key == "type" || key == "isReplay" || key == "message") ||
			level == 1 && (key == "id" || key == "content") ||
			level == 2 && (key == "type" || key == "id")
		if selected {
			if comma {
				p.out.WriteByte(',')
			}
			encoded, _ := json.Marshal(key)
			p.out.Write(encoded)
			p.out.WriteByte(':')
			comma = true
		}
		switch {
		case selected && level == 0 && key == "message":
			err = p.object(1)
		case selected && level == 1 && key == "content":
			err = p.content()
		default:
			err = p.value(selected)
		}
		if err != nil {
			return err
		}
		b, err = p.byte()
		if err != nil {
			return err
		}
		if b == '}' {
			p.out.WriteByte('}')
			return nil
		}
		if b != ',' {
			return fmt.Errorf("native output object has delimiter %q", b)
		}
	}
}

func (p *nativeJSON) content() error {
	b, err := p.byte()
	if err != nil {
		return err
	}
	if b != '[' {
		_ = p.r.UnreadByte()
		if err := p.value(false); err != nil {
			return err
		}
		p.out.WriteString("[]")
		return nil
	}
	p.out.WriteByte('[')
	comma := false
	for {
		b, err = p.byte()
		if err != nil {
			return err
		}
		if b == ']' {
			p.out.WriteByte(']')
			return nil
		}
		_ = p.r.UnreadByte()
		if comma {
			p.out.WriteByte(',')
		}
		comma = true
		if err := p.object(2); err != nil {
			return err
		}
		b, err = p.byte()
		if err != nil {
			return err
		}
		if b == ']' {
			p.out.WriteByte(']')
			return nil
		}
		if b != ',' {
			return fmt.Errorf("native output content has delimiter %q", b)
		}
	}
}
