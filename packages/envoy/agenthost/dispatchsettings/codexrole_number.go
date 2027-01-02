package dispatchsettings

import (
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

var jsDecimalLiteral = regexp.MustCompile(`^[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

var jsRadixLiteral = regexp.MustCompile(`^0([xXoObB])([0-9a-fA-F]+)$`)

func jsNumber(text string) float64 {
	text = hookkit.TrimJS(text)
	switch text {
	case "":
		return 0
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	if match := jsRadixLiteral.FindStringSubmatch(text); match != nil {
		base := map[string]int{"x": 16, "o": 8, "b": 2}[strings.ToLower(match[1])]
		value, ok := new(big.Int).SetString(match[2], base)
		if !ok {
			return math.NaN()
		}
		f, _ := new(big.Float).SetInt(value).Float64()
		return f
	}
	if !jsDecimalLiteral.MatchString(text) {
		return math.NaN()
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil && !math.IsInf(value, 0) && value != 0 {
		return math.NaN()
	}
	return value
}

func isSafeInteger(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && math.Trunc(value) == value && math.Abs(value) <= 1<<53-1
}
