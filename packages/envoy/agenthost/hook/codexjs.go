package hook

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func collapseJSSpace(text string) string {
	var out strings.Builder
	inRun := false
	for _, r := range text {
		if hookkit.IsJSSpace(r) {
			if !inRun {
				out.WriteByte(' ')
			}
			inRun = true
			continue
		}
		inRun = false
		out.WriteRune(r)
	}
	return out.String()
}

func jsParseInt(name string) float64 {
	text := strings.TrimLeftFunc(name, hookkit.IsJSSpace)
	sign := 1.0
	if strings.HasPrefix(text, "-") {
		sign = -1
		text = text[1:]
	} else if strings.HasPrefix(text, "+") {
		text = text[1:]
	}
	end := 0
	for end < len(text) && text[end] >= '0' && text[end] <= '9' {
		end++
	}
	if end == 0 {
		return math.NaN()
	}
	n, err := strconv.ParseFloat(text[:end], 64)
	if err != nil {
		return math.NaN()
	}
	return sign * n
}

func sortJSStrings(names []string) {
	sort.SliceStable(names, func(i, j int) bool { return hookkit.LessUTF16(names[i], names[j]) })
}
