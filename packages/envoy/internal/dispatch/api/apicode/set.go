package apicode

import (
	"fmt"
	"sync"
)

// Set is a set of the codes this package declares. It holds a bit for each, by the order the
// package declares them.
type Set struct {
	bits string
}

var ordinals = sync.OnceValue(func() map[Code]int {
	ordinal := make(map[Code]int, len(all))
	for i, code := range all {
		ordinal[code] = i
	}
	return ordinal
})

// NewSet is the set of codes. It panics on a code this package does not declare, such as a
// Relayed one.
func NewSet(codes ...Code) Set {
	return Set{}.With(codes...)
}

// With is s with codes added. s is unchanged. It panics on a code this package does not declare.
func (s Set) With(codes ...Code) Set {
	bits := []byte(s.bits)
	for _, code := range codes {
		i, declared := ordinals()[code]
		if !declared {
			panic(fmt.Sprintf("apicode: a Set holds only declared codes, not %s", code))
		}
		if need := i/8 + 1; need > len(bits) {
			bits = append(bits, make([]byte, need-len(bits))...)
		}
		bits[i/8] |= 1 << (i % 8)
	}
	return Set{bits: string(bits)}
}

// Has reports whether s holds code.
func (s Set) Has(code Code) bool {
	i, declared := ordinals()[code]
	return declared && i/8 < len(s.bits) && s.bits[i/8]&(1<<(i%8)) != 0
}
