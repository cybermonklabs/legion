package pmdoc

import (
	"slices"
	"unicode"
	"unicode/utf8"
)

// WordsOf returns the words and the single signs of text as sorted numbers. known holds the number of each, and it grows.
func WordsOf(text string, known map[string]int32) []int32 {
	var words []int32
	for from := 0; from < len(text); {
		first, width := utf8.DecodeRuneInString(text[from:])
		to := from + width
		for isWordRune(first) && to < len(text) {
			next, width := utf8.DecodeRuneInString(text[to:])
			if !isWordRune(next) {
				break
			}
			to += width
		}
		if !unicode.IsSpace(first) {
			number, seen := known[text[from:to]]
			if !seen {
				number = int32(len(known))
				known[text[from:to]] = number
			}
			words = append(words, number)
		}
		from = to
	}
	slices.Sort(words)
	return words
}

func isWordRune(char rune) bool { return unicode.IsLetter(char) || unicode.IsDigit(char) }

// SharedWords counts the words that one and other share, and the words it read for that.
// It stops where the count can no longer reach needed.
func SharedWords(one, other []int32, needed int) (shared, read int) {
	i, j := 0, 0
	for i < len(one) && j < len(other) && shared+min(len(one)-i, len(other)-j) >= needed {
		switch {
		case one[i] < other[j]:
			i++
		case one[i] > other[j]:
			j++
		default:
			shared, i, j = shared+1, i+1, j+1
		}
	}
	return shared, i + j
}

// ShareMoreThanHalf reports whether one and other share more than half of the words of each, and the words it read for that.
func ShareMoreThanHalf(one, other []int32) (alike bool, read int) {
	half := max(len(one), len(other)) / 2
	shared, read := SharedWords(one, other, half+1)
	return shared > half, read
}
