package wirekit

import (
	"bufio"
	"io"

	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

// UnstorableText refuses a value that the database stores no text of. The refusal's Input is input, the
// name that the request gives the value, and its message calls the value by words, which can say more
// than the name ("path parameter id").
func UnstorableText(input, words, value string) *apicode.Refused {
	if text.Storable(value) {
		return nil
	}
	refusal, _ := UnstorableTextReader(input, words, strings.NewReader(value))
	return refusal
}

// UnstorableTextReader is UnstorableText for a value that is read as it comes.
func UnstorableTextReader(input, words string, value interface {
	io.RuneScanner
	io.ByteReader
}) (*apicode.Refused, error) {
	units := 0
	buffered, _ := value.(*bufio.Reader)
	for {
		if buffered != nil {
			if err := unstorableBufferedRunes(buffered, &units); err != nil {
				return nil, err
			}
		}
		char, width, err := value.ReadRune()
		if err == io.EOF {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		switch {
		case char == 0:
			return InputErrorf(input, apicode.NULCharacter,
				"%s holds a NUL character (U+0000) at character %d, which Dispatch cannot store", words, units+1), nil
		case char == utf8.RuneError && width == 1:
			if err := value.UnreadRune(); err != nil {
				return nil, err
			}
			invalid, err := value.ReadByte()
			if err != nil {
				return nil, err
			}
			return InputErrorf(input, apicode.InvalidUTF8,
				"%s holds a byte that is not UTF-8 (0x%02X) at character %d, which Dispatch cannot store", words, invalid, units+1), nil
		}
		units += text.RuneUnits16(char)
	}
}

func unstorableBufferedRunes(value *bufio.Reader, units *int) error {
	if value.Buffered() == 0 {
		return nil
	}
	held, err := value.Peek(value.Buffered())
	if err != nil {
		return err
	}
	read := 0
	for {
		char, width := rune(held[read]), 1
		if char >= utf8.RuneSelf {
			char, width = utf8.DecodeRune(held[read:])
		}
		if char == 0 || char == utf8.RuneError && width == 1 || read+width == len(held) {
			break
		}
		*units += text.RuneUnits16(char)
		read += width
	}
	_, err = value.Discard(read)
	return err
}

func UnstorableJSON(prefix string, data []byte) *apicode.Refused {
	place, value, found := nuljson.NulInJSON(prefix, data)
	if !found {
		return nil
	}
	return UnstorableText(place, place, value)
}
