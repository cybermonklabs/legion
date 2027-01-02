package apicode

import "fmt"

// Set is a set of the codes this package declares. It holds a bit for each, by the order the
// package declares them. That order starts at 1, so the bit of 0, which each undeclared code has, is
// in no Set.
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
		if code.ordinal == 0 {
			panic(fmt.Sprintf("apicode: a Set holds only declared codes, not %s", code))
		}
		at, bit := code.place()
		if need := at + 1; need > len(bits) {
			bits = append(bits, make([]byte, need-len(bits))...)
		}
		bits[at] |= bit
	}
	return Set{bits: string(bits)}
}

// Has reports whether s holds code.
func (s Set) Has(code Code) bool {
	at, bit := code.place()
	return at < len(s.bits) && s.bits[at]&bit != 0
}

func (c Code) place() (at int, bit byte) {
	return c.ordinal / 8, 1 << (c.ordinal % 8)
}
