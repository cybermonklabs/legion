package pmdoc

import (
	"github.com/cybermonklabs/legion/dispatch/internal/bytelru"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
)

// HeldDisplayExactUnder reads a parse judgement made under the captured effective schema.
func HeldDisplayExactUnder(schema Schema, sum [32]byte) (exact, held bool) {
	verdict, held := displayExactCache.Get(schema.DisplaySum(sum))
	return held && verdict[0] == displayExactYes[0], held
}

// DisplayExactUnder judges without keeping the result, for a caller's compare-at-use step.
func DisplayExactUnder(schema Schema, sum [32]byte, markdown string) bool {
	if exact, held := HeldDisplayExactUnder(schema, sum); held {
		return exact
	}
	verdict := displayExactNo
	if _, err := parseUnstamped(lineending.ToLF(markdown), NewWriteBudget()); err == nil {
		verdict = displayExactYes
	}
	return verdict[0] == displayExactYes[0]
}

// PutDisplayExactUnder keeps a judgement only while its captured schema remains served.
func PutDisplayExactUnder(schema Schema, sum [32]byte, exact bool) {
	if ServedSchema() != schema {
		return
	}
	verdict := displayExactNo
	if exact {
		verdict = displayExactYes
	}
	displayExactCache.PutSize(schema.DisplaySum(sum), verdict, displayExactEntryBytes)
}

var (
	displayExactYes = []byte{1}
	displayExactNo  = []byte{0}
)

const displayExactEntryBytes = 128

const displayExactCacheBytes = 1 << 20

var displayExactCache = bytelru.New[[32]byte, []byte](displayExactCacheBytes)
