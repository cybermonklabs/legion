package core

import (
	"bytes"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	publicKeyLength = 1 + 32 + 2
	seedLength      = 2 + 32 + 2
)

func IsUserPublicKey(key string) bool { return isPublicKey(key, nkeys.PrefixByteUser) }

func isPublicKey(key string, prefix nkeys.PrefixByte) bool {
	raw, ok := decodeBase32([]byte(key))
	return ok && len(raw) == publicKeyLength && raw[0] == byte(prefix) && checksumMatches(raw) &&
		nkeys.IsValidPublicKey(key)
}

func UserSeedPublicKey(value []byte) (string, error) {
	raw, ok := decodeBase32(value)
	if !ok {
		return "", errors.New("the value is not base32")
	}
	defer clear(raw)
	if len(raw) != seedLength {
		return "", fmt.Errorf("the value decodes to %d bytes, not the 36 of a seed", len(raw))
	}
	if !checksumMatches(raw) {
		return "", errors.New("the value's checksum does not match")
	}
	if nkeys.PrefixByte(raw[0]&0xF8) != nkeys.PrefixByteSeed {
		return "", errors.New("the value is not a seed (wrong prefix byte)")
	}
	if nkeys.PrefixByte((raw[0]&0x07)<<5|(raw[1]&0xF8)>>3) != nkeys.PrefixByteUser {
		return "", errors.New("the value is a seed, but not a user's")
	}
	private := raw[2 : seedLength-2]
	canonical, err := nkeys.EncodeSeed(nkeys.PrefixByteUser, private)
	if err != nil {
		return "", err
	}
	defer clear(canonical)
	if !bytes.Equal(canonical, value) {
		return "", errors.New("the value is not the canonical encoding of its seed")
	}
	user, err := nkeys.FromRawSeed(nkeys.PrefixByteUser, private)
	if err != nil {
		return "", err
	}
	defer user.Wipe()
	return user.PublicKey()
}

func SeedRefusal(field string) error {
	return errors.New(field + " holds an nkey seed (not echoed)")
}

// RefuseSeededPlainInputs reports a seed without echoing it. The provider supplies the type of
// deferred inputs, whose values it checks separately when they resolve.
func RefuseSeededPlainInputs(args any, inputType reflect.Type) error {
	if path, ok := seededPlainInputPath("", reflect.ValueOf(args), inputType); ok {
		return SeedRefusal(path)
	}
	return nil
}

func seededPlainInputPath(path string, v reflect.Value, inputType reflect.Type) (string, bool) {
	if !v.IsValid() || v.Type().Implements(inputType) {
		return "", false
	}
	switch v.Kind() {
	case reflect.String:
		return path, bus.HoldsSeed(v.String())
	case reflect.Bool, reflect.Int, reflect.Float64:
		return "", false
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return "", false
		}
		return seededPlainInputPath(path, v.Elem(), inputType)
	case reflect.Slice:
		for i := range v.Len() {
			if at, ok := seededPlainInputPath(fmt.Sprintf("%s[%d]", path, i), v.Index(i), inputType); ok {
				return at, true
			}
		}
		return "", false
	case reflect.Map:
		keys := v.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		for _, key := range keys {
			if bus.HoldsSeed(key.String()) {
				return "a key of " + path, true
			}
			if at, ok := seededPlainInputPath(fmt.Sprintf("%s[%s]", path, key.String()), v.MapIndex(key), inputType); ok {
				return at, true
			}
		}
		return "", false
	case reflect.Struct:
		for i := range v.NumField() {
			name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("pulumi"), ",")
			if path != "" {
				name = path + "." + name
			}
			if at, ok := seededPlainInputPath(name, v.Field(i), inputType); ok {
				return at, true
			}
		}
		return "", false
	}
	panic(fmt.Sprintf("seed validation has no rule for %s input %s", v.Kind(), path))
}

const base32Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"

func decodeBase32(value []byte) ([]byte, bool) {
	for _, b := range value {
		if b != '=' && strings.IndexByte(base32Alphabet, b) < 0 {
			return nil, false
		}
	}
	padded := make([]byte, len(value), len(value)+7)
	copy(padded, value)
	for len(padded)%8 != 0 {
		padded = append(padded, '=')
	}
	raw := make([]byte, base32.StdEncoding.DecodedLen(len(padded)))
	n, err := base32.StdEncoding.Decode(raw, padded)
	clear(padded)
	if err != nil {
		clear(raw)
		return nil, false
	}
	return raw[:n], true
}

func checksumMatches(raw []byte) bool {
	n := len(raw) - 2
	return crc16(raw[:n]) == binary.LittleEndian.Uint16(raw[n:])
}

func crc16(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
