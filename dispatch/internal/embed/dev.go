package embed

import (
	"context"
	"math"
	"strings"
	"unicode"
)

const (
	devModel                     = "hashed-words-v1"
	devIdentity                  = devIdentityPrefix + devModel
	devMaxBatchTexts             = 96
	devBackgroundTokensPerMinute = 100_000_000
)

type DevClient struct{}

func NewDev() *DevClient { return &DevClient{} }

func (*DevClient) Identity() string { return devIdentity }

func (*DevClient) Limits() Limits {
	return Limits{MaxBatchTexts: devMaxBatchTexts, BackgroundTokensPerMinute: devBackgroundTokensPerMinute}
}

func (*DevClient) Embed(_ context.Context, texts []string, _ InputType) ([][]float32, error) {
	bounded, err := boundBatch(texts, devMaxBatchTexts)
	if err != nil {
		return nil, err
	}
	vectors := make([][]float32, len(bounded))
	for i, t := range bounded {
		vectors[i] = devVector(t)
	}
	return vectors, nil
}

func devVector(t string) []float32 {
	vector := make([]float32, Dimension)
	words := 0
	for word := range strings.FieldsFuncSeq(t, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		vector[devBucket(word)%Dimension]++
		words++
	}
	if words == 0 {
		vector[0] = 1
		return vector
	}
	length := float32(0)
	for _, count := range vector {
		length += count * count
	}
	length = float32(math.Sqrt(float64(length)))
	for i, count := range vector {
		vector[i] = count / length
	}
	return vector
}

func devBucket(word string) uint32 {
	const offset, prime = 2166136261, 16777619
	hash := uint32(offset)
	for i := range len(word) {
		letter := word[i]
		if letter >= 'A' && letter <= 'Z' {
			letter += 'a' - 'A'
		}
		hash = (hash ^ uint32(letter)) * prime
	}
	return hash
}
