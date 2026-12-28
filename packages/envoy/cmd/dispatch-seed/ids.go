package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const randomSeed = 20260325

var baseTime = time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)

const serverURL = "https://dispatch.seed.invalid"

var seedOrigins = text.ServerOrigins(serverURL, nil, nil)

func newRandom() *rand.Rand {
	return rand.New(rand.NewPCG(randomSeed, randomSeed^0x9e3779b97f4a7c15))
}

func uuidFor(space string, n int) string {
	var buffer [8]byte
	binary.BigEndian.PutUint64(buffer[:], uint64(n))
	sum := sha256.Sum256(append([]byte(space+":"), buffer[:]...))
	sum[6] = sum[6]&0x0f | 0x40
	sum[8] = sum[8]&0x3f | 0x80
	text := make([]byte, 36)
	hex.Encode(text[0:8], sum[0:4])
	text[8] = '-'
	hex.Encode(text[9:13], sum[4:6])
	text[13] = '-'
	hex.Encode(text[14:18], sum[6:8])
	text[18] = '-'
	hex.Encode(text[19:23], sum[8:10])
	text[23] = '-'
	hex.Encode(text[24:36], sum[10:16])
	return string(text)
}

func seedCommit(n int64) string {
	return fmt.Sprintf("%0*x", commitid.SHA1.HexLength(), n)
}

const seedSpan = 365 * 24 * time.Hour

func timeAt(n, total int) time.Time {
	if total <= 1 {
		return baseTime
	}
	offset := time.Duration(int64(seedSpan/time.Second) * int64(n) / int64(total-1) * int64(time.Second))
	return baseTime.Add(offset)
}
