package main

import (
	"math"
	"math/rand/v2"
	"sort"
	"strings"
)

type vocabulary struct {
	words      []string
	cumulative []float64
}

const (
	vocabularySize = 20_000
	zipfExponent   = 1.0
)

var (
	wordOnsets = []string{"b", "br", "d", "dr", "f", "fl", "g", "gl", "k", "kr",
		"m", "n", "p", "pl", "r", "s", "sk", "t", "tr", "v"}
	wordNuclei = []string{"a", "e", "i", "o", "u", "ai", "au", "ea", "ei", "eo", "ia", "ie", "io",
		"iu", "oa", "oe", "oi", "ou", "ua", "ue", "ui", "uo", "ya", "ye", "yo"}
	wordCodas = []string{"b", "d", "f", "g", "k", "l", "m", "n", "p", "r", "t", "v", "x", "z",
		"bd", "bl", "dn", "dr", "fn", "gl", "kl", "kn", "lm", "ln", "lp", "lt", "mb", "mp",
		"nd", "nk", "nt", "pl", "pt", "rb", "rd", "rk", "rl", "rm", "rn", "rt"}
)

func newVocabulary() *vocabulary {
	v := &vocabulary{
		words:      make([]string, 0, vocabularySize),
		cumulative: make([]float64, 0, vocabularySize),
	}
	total := 0.0
	for index := range vocabularySize {
		onset := wordOnsets[index%len(wordOnsets)]
		nucleus := wordNuclei[(index/len(wordOnsets))%len(wordNuclei)]
		coda := wordCodas[(index/(len(wordOnsets)*len(wordNuclei)))%len(wordCodas)]
		v.words = append(v.words, onset+nucleus+coda)
		total += weightOfRank(index + 1)
		v.cumulative = append(v.cumulative, total)
	}
	return v
}

func weightOfRank(rank int) float64 {
	return 1 / math.Pow(float64(rank), zipfExponent)
}

func (v *vocabulary) word(random *rand.Rand) string {
	target := random.Float64() * v.cumulative[len(v.cumulative)-1]
	index := sort.SearchFloat64s(v.cumulative, target)
	if index >= len(v.words) {
		index = len(v.words) - 1
	}
	return v.words[index]
}

func (v *vocabulary) sentence(builder *strings.Builder, random *rand.Rand, words int) {
	for index := range words {
		if index > 0 {
			builder.WriteByte(' ')
		}
		word := v.word(random)
		if index == 0 {
			builder.WriteString(strings.ToUpper(word[:1]))
			builder.WriteString(word[1:])
			continue
		}
		builder.WriteString(word)
	}
	builder.WriteByte('.')
}

func (v *vocabulary) paragraph(builder *strings.Builder, random *rand.Rand, bytes int) {
	start := builder.Len()
	for first := true; builder.Len()-start < bytes; first = false {
		if !first {
			builder.WriteByte(' ')
		}
		v.sentence(builder, random, 6+random.IntN(10))
	}
}

func (v *vocabulary) phrase(random *rand.Rand, words int) string {
	var builder strings.Builder
	for index := range words {
		if index > 0 {
			builder.WriteByte(' ')
		}
		word := v.word(random)
		if index == 0 {
			builder.WriteString(strings.ToUpper(word[:1]))
			builder.WriteString(word[1:])
			continue
		}
		builder.WriteString(word)
	}
	return builder.String()
}

func (v *vocabulary) wordAtRank(rank int) string {
	return v.words[min(max(rank, 1), len(v.words))-1]
}
