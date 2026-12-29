package native

import (
	"math"
	"strconv"
	"testing"
)

// decimalShift is exact, or 400 past every double, at lengths no text in memory has.
func TestAnExponentCancelsZerosAtEveryLength(t *testing.T) {
	t.Parallel()
	const most = math.MaxInt
	past := func(length int, more uint64) string { return strconv.FormatUint(uint64(length)+more, 10) }
	for _, row := range []struct {
		name             string
		digits, fraction int
		exponent         string
		want             int
	}{
		{"no exponent", 3, 1, "", 2},
		{"an exponent with a plus", 1, 0, "+2", 3},
		{"zeros that a negative exponent cancels", 101, 0, "-100", 1},
		{"the longest fraction, cancelled", 1, most, past(most, 0), 1},
		{"the longest fraction, cancelled to a large double", 1, most, past(most, 300), 301},
		{"the longest fraction, an exponent past every double", 1, most, past(most, 5000), 400},
		{"a fraction 349 short of the longest, cancelled", 1, most - 349, past(most-349, 0), 1},
		{"a fraction 299 short of the longest, an exponent past the longest", 1, most - 299, past(most, 1), 301},
		{"digits 350 short of the most, cancelled", most - 350, 0, "-" + past(most-351, 0), 1},
		{"no digit that counts, an exponent one past the longest fraction", 0, most, past(most, 1), 1},
		{"a negative exponent two past the most digits", most, 0, "-" + past(most, 2), -2},
		{"the most digits, cancelled", most, 0, "-" + past(most, 0), 0},
		{"the most digits, cancelled to a small double", most, 0, "-" + past(most, 300), -300},
		{"the most digits, an exponent below every double", most, 0, "-" + past(most, 5000), -400},
		{"the most digits and the largest 64-bit exponent", most, 0, "18446744073709551615", 400},
		{"the longest fraction and an exponent past 64 bits", 1, most, "18446744073709551616", 400},
		{"the most digits and a negative exponent past 64 bits", most, 0, "-18446744073709551616", -400},
	} {
		if got := decimalShift(row.digits, row.fraction, row.exponent); got != row.want {
			t.Errorf("%s: shift %d, want %d", row.name, got, row.want)
		}
	}
}
