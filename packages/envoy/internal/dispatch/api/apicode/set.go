package apicode

import (
	"slices"
	"sync"
	"unique"
)

// Set is a set of codes. It holds a bit for each code this package declares, by the order it
// declares them, and lists any other code (Relayed). Sets that hold the same declared codes share
// one copy of their bits.
type Set struct {
	bits  unique.Handle[string]
	other []Code
}

var ordinals = sync.OnceValue(func() map[Code]int {
	ordinal := make(map[Code]int, len(all))
	for i, code := range all {
		ordinal[code] = i
	}
	return ordinal
})

// NewSet is the set of codes.
func NewSet(codes ...Code) Set {
	return Set{}.With(codes...)
}

// With is s with codes added. s is unchanged.
func (s Set) With(codes ...Code) Set {
	bits := []byte(s.bitString())
	other := slices.Clone(s.other)
	for _, code := range codes {
		i, declared := ordinals()[code]
		if !declared {
			if !slices.Contains(other, code) {
				other = append(other, code)
			}
			continue
		}
		if need := i/8 + 1; need > len(bits) {
			bits = append(bits, make([]byte, need-len(bits))...)
		}
		bits[i/8] |= 1 << (i % 8)
	}
	return Set{bits: unique.Make(string(bits)), other: other}
}

// Has reports whether s holds code.
func (s Set) Has(code Code) bool {
	i, declared := ordinals()[code]
	if !declared {
		return slices.Contains(s.other, code)
	}
	bits := s.bitString()
	return i/8 < len(bits) && bits[i/8]&(1<<(i%8)) != 0
}

func (s Set) bitString() string {
	if s.bits == (unique.Handle[string]{}) {
		return ""
	}
	return s.bits.Value()
}
