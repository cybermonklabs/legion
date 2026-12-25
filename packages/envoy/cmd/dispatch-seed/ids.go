package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math/rand/v2"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const randomSeed = 20260325

// baseTime is the instant the seeded history starts at. It is a whole second in UTC, so a
// timestamp survives a dump and a restore unchanged. Every time the seed writes is timeAt's, a
// fixed offset from one, or a moment between two such times (inside an issue's Legion life,
// legionLife, or inside a delivery span, each of which ends by the span's end, planDeliveries): a
// done issue closes a tenth of seedSpan after its creation (writeIssues, and its Legion life,
// legionLife), a document's versions are versionStep apart (writeDocument: the documents of 28
// versions are the first ones, dated in the span's first tenth, and no other document's last
// version is more than nine days past the span's end at any scale), an edited comment is indexed
// again an hour after it (writeComments); and each time held inside a value (a workflow
// attribute, a value tuple's to_id, a waiting observation's since, an ask's answer and
// resolution, an event's payload) is a copy of one of those. So the newest time the seed writes
// is at most seedSpan and a tenth of it after baseTime, 2026-02-06T12:00:00Z: before every run of
// the command, so no row is dated after its run, and a server that reads its clock over the
// seeded rows finds each in its past. TestSeedAtASmallScale's "no row the seed wrote holds a
// time after its run" holds it (assertNoSeededTimeAfterTheRead).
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

const seedSpan = 365 * 24 * time.Hour

func timeAt(n, total int) time.Time {
	if total <= 1 {
		return baseTime
	}
	offset := time.Duration(int64(seedSpan/time.Second) * int64(n) / int64(total-1) * int64(time.Second))
	return baseTime.Add(offset)
}
