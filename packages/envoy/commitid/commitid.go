package commitid

import (
	"crypto/sha1"
	"crypto/sha256"
	"hash"
	"iter"
	"slices"
	"strings"
)

type Format struct {
	name      string
	hexLength int
	emptyTree string
}

func (f Format) Name() string { return f.name }

func (f Format) HexLength() int { return f.hexLength }

func (f Format) EmptyTree() string { return f.emptyTree }

func (f Format) Size() int { return f.hexLength / 2 }

func (f Format) Hash() func() hash.Hash {
	switch f.name {
	case "sha256":
		return sha256.New
	case "sha1":
		return sha1.New
	}
	return nil
}

func Formats() iter.Seq[Format] {
	return slices.Values(formats)
}

// FormatOf is the format whose full commit id id is: its length is a format's and every digit is
// lower-case hex.
func FormatOf(id string) (Format, bool) {
	for _, f := range formats {
		if len(id) == f.hexLength && lowerHex(id) {
			return f, true
		}
	}
	return Format{}, false
}

func FormatNamed(name string) (Format, bool) {
	for _, f := range formats {
		if f.name == name {
			return f, true
		}
	}
	return Format{}, false
}

func FormatOfSize(size int) (Format, bool) {
	for _, f := range formats {
		if f.Size() == size {
			return f, true
		}
	}
	return Format{}, false
}

var SHA1 = func() Format {
	f, ok := FormatNamed("sha1")
	if !ok {
		panic("commitid: the table of formats holds no sha1")
	}
	return f
}()

// SHA256 returns the SHA-256 object format if the generated definition supports it.
func SHA256() (Format, bool) { return FormatNamed("sha256") }

func Valid(id string) bool {
	_, ok := FormatOf(id)
	return ok
}

func Zero(id string) bool {
	return Valid(id) && strings.TrimLeft(id, "0") == ""
}

func lowerHex(s string) bool {
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
