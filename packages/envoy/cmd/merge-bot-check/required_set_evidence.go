package main

import (
	"encoding/json"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/cmd/merge-bot-check/internal/evidence"
)

func judgeEvidence(out *result, decide func()) bool {
	failures, summary, unread := len(out.failures), len(out.summary), len(out.unknown)
	if err := evidence.Decision(decide); err != nil {
		out.failures, out.summary = out.failures[:failures], out.summary[:summary]
		out.unread("%v", err)
		return false
	}
	return len(out.unknown) == unread
}

func evidenceVerdict(audit func(*result)) result {
	var out result
	judgeEvidence(&out, func() { audit(&out) })
	return out
}

func evidenceJSON(raw []byte) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	return readStrictJSONValue(decoder, nil, "")
}
