package hookkit

import (
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

// SplitJSSpace is s.split(/\s+/) in JavaScript.
func SplitJSSpace(s string) []string {
	if s == "" {
		return []string{""}
	}
	runes := []rune(s)
	words := []string{}
	if IsJSSpace(runes[0]) {
		words = append(words, "")
	}
	words = append(words, strings.FieldsFunc(s, IsJSSpace)...)
	if IsJSSpace(runes[len(runes)-1]) {
		words = append(words, "")
	}
	return words
}

// LessUTF16 is a < b for JavaScript strings, which compare by UTF-16 code units.
func LessUTF16(a, b string) bool {
	x, y := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] != y[i] {
			return x[i] < y[i]
		}
	}
	return len(x) < len(y)
}

var jsDecimal = regexp.MustCompile(`^[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

// StringToNumber is Number(s) in JavaScript for a string: white space is trimmed, "" is 0, and
// "Infinity", 0x, 0o and 0b forms are read; anything else that is no decimal number is NaN.
func StringToNumber(s string) float64 {
	s = TrimJS(s)
	switch s {
	case "":
		return 0
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if len(s) > 2 && s[0] == '0' {
		base := 0
		switch s[1] {
		case 'x', 'X':
			base = 16
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		if base != 0 {
			n, ok := new(big.Int).SetString(s[2:], base)
			if !ok || strings.ContainsAny(s[2:], "+-_") {
				return math.NaN()
			}
			f, _ := new(big.Float).SetInt(n).Float64()
			return f
		}
	}
	if !jsDecimal.MatchString(s) {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
			return f
		}
		return math.NaN()
	}
	return f
}

// ObjectOf is Object.fromEntries(fields): a later field of a key sets its value in the first one's
// place, and the keys take JavaScript's order.
func ObjectOf(fields ...Field) Object {
	var object Object
	for _, field := range fields {
		object = object.set(field.Key, field.Value)
	}
	return object.sorted()
}
