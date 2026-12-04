package continuation

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A page token is the base64url text, with no padding, of 29 bytes: the version byte 1, the
// continuation's 16-byte id, the place as a 4-byte unsigned big-endian integer and the expiry as an
// 8-byte big-endian count of Unix microseconds (dispatch://INFRA-7641/spec, "The token"). Each
// token Encode writes decodes to the id, place and expiry it was written from, laid out byte for
// byte as the spec says, and DecodeToken refuses every other text with ErrTokenInvalid alone: text
// that is not base64url, padding, 28 or 30 bytes, a version byte of 0 or 2, and the texts that
// base64 would read as one of its 29 bytes though they are not the text Encode writes.
//
// Base verdict: fails at the base commit (package continuation, its Token and DecodeToken do not
// exist).
func TestAContinuationTokenRoundTripsAndRefusesEveryOtherShape(t *testing.T) {
	t.Parallel()
	id := uuid.MustParse("6f1c2a5e-9b3d-4e7f-8a21-c4d5e6f70819")
	expires := time.Date(2026, 12, 4, 1, 23, 45, 678901000, time.UTC)
	for _, sent := range []Token{
		{ID: id, Place: 250, Expires: expires},
		{ID: id, Place: 1, Expires: expires.Add(Life)},
		{ID: uuid.Max, Place: math.MaxUint32, Expires: time.UnixMicro(math.MaxInt64).UTC()},
		{ID: uuid.Nil, Place: 0, Expires: time.UnixMicro(0).UTC()},
	} {
		text := sent.Encode()
		raw, err := base64.RawURLEncoding.DecodeString(text)
		if err != nil || len(text) != 39 || len(raw) != 29 {
			t.Fatalf("%+v encoded as %q (%d characters, %d bytes, %v), want the base64url of 29 bytes, 39 characters", sent, text, len(text), len(raw), err)
		}
		if raw[0] != 1 || !bytes.Equal(raw[1:17], sent.ID[:]) || binary.BigEndian.Uint32(raw[17:21]) != sent.Place ||
			int64(binary.BigEndian.Uint64(raw[21:29])) != sent.Expires.UnixMicro() {
			t.Errorf("%+v encoded as the bytes %x, want 01, the id, the place big-endian and the expiry in Unix microseconds big-endian", sent, raw)
		}
		got, err := DecodeToken(text)
		if err != nil || got.ID != sent.ID || got.Place != sent.Place || !got.Expires.Equal(sent.Expires) {
			t.Errorf("DecodeToken(%q) = %+v, %v; want %+v", text, got, err, sent)
		}
	}
	// The expiry is kept to the microsecond, as the expires_at column it is compared with holds it.
	nanos := Token{ID: id, Place: 7, Expires: expires.Add(999 * time.Nanosecond)}
	if got, err := DecodeToken(nanos.Encode()); err != nil || !got.Expires.Equal(expires) {
		t.Errorf("a token whose expiry holds nanoseconds decoded with expiry %v, %v; want %v, its microseconds", got.Expires, err, expires)
	}

	valid := Token{ID: id, Place: 250, Expires: expires}
	bytesOf := func(version byte, size int) []byte {
		raw, _ := base64.RawURLEncoding.DecodeString(valid.Encode())
		raw[0] = version
		return append(raw, make([]byte, max(0, size-len(raw)))...)[:size]
	}
	text := valid.Encode()
	// The last character of 29 bytes carries 2 bits no byte holds; Encode writes them 0.
	last := strings.IndexByte(base64URLAlphabet, text[len(text)-1])
	refused := []struct{ name, text string }{
		{"empty", ""},
		{"not base64url: the standard alphabet's + and /", "+/" + text[2:]},
		{"not base64url: a character of neither alphabet", "!" + text[1:]},
		{"padded", base64.URLEncoding.EncodeToString(bytesOf(1, 29))},
		{"padded past its length", text + "="},
		{"28 bytes", base64.RawURLEncoding.EncodeToString(bytesOf(1, 28))},
		{"30 bytes", base64.RawURLEncoding.EncodeToString(bytesOf(1, 30))},
		{"version byte 0", base64.RawURLEncoding.EncodeToString(bytesOf(0, 29))},
		{"version byte 2", base64.RawURLEncoding.EncodeToString(bytesOf(2, 29))},
		{"a bit set past the 29th byte", text[:len(text)-1] + string(base64URLAlphabet[last|1])},
		{"a line break base64 skips", text[:20] + "\n" + text[20:len(text)-1]},
		{"surrounding space", " " + text},
	}
	for _, row := range refused {
		got, err := DecodeToken(row.text)
		if !errors.Is(err, ErrTokenInvalid) || got != (Token{}) {
			t.Errorf("%s: DecodeToken(%q) = %+v, %v; want the zero Token and ErrTokenInvalid", row.name, row.text, got, err)
		}
	}
}

// base64URLAlphabet is base64url's 64 characters in the order of the values they stand for.
const base64URLAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
