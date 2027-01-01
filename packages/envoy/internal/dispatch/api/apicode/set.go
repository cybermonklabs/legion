package apicode

import "fmt"

// Set is a set of the codes this package declares. It holds a bit for each, by the order the
// package declares them.
type Set struct {
	bits string
}

// NewSet is the set of codes. It panics on a code this package does not declare, such as a
// Relayed one.
func NewSet(codes ...Code) Set {
	return Set{}.With(codes...)
}

// With is s with codes added. s is unchanged. It panics on a code this package does not declare.
func (s Set) With(codes ...Code) Set {
	bits := []byte(s.bits)
	for _, code := range codes {
		i := code.place - 1
		if i < 0 {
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
	i := code.place - 1
	return i >= 0 && i/8 < len(s.bits) && s.bits[i/8]&(1<<(i%8)) != 0
}
