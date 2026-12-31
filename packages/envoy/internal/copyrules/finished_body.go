package copyrules

import (
	"bytes"
	"encoding/json"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// MaxFinishedBody is the most bytes a message's finished body may hold. It leaves room within the
// hub's own 1,048,576 bytes for what stands beside the body in a read's answer.
const MaxFinishedBody = 1_000_000

// EncodedBytes measures the stored envelope without allocating its encoded copy.
func EncodedBytes(message contracts.Envelope) (int64, error) {
	var counted bodyCount
	if err := json.NewEncoder(&counted).Encode(message); err != nil {
		return 0, err
	}
	return counted.stored - 1, nil
}

// FinishedBody measures message in the form in which a reader receives it: the envelope as the
// stream stores it (json.Encoder's output, which escapes <, > and &, without its trailing newline),
// encoded again as one JSON string value, as a copy's body field and the read service's answer
// carry it. That second encoding escapes each quotation mark and backslash of the stored text and
// nothing else, since the first leaves no control character, <, >, & or U+2028 and U+2029 bare. So
// a quotation mark of the text counts four times, and a line feed three times, and a text can be
// too large though its stored form is well under MaxFinishedBody. No copy carries github_body, so it
// counts for nothing. tooLarge says whether size is over MaxFinishedBody. An error is an envelope the
// stream cannot store.
func FinishedBody(message contracts.Envelope) (size int64, tooLarge bool, err error) {
	message.GithubBody = ""
	counted := bodyCount{countEscapes: true}
	if err := json.NewEncoder(&counted).Encode(message); err != nil {
		return 0, false, err
	}
	size = counted.stored - 1 + counted.escaped + 2
	return size, size > MaxFinishedBody, nil
}

type bodyCount struct {
	stored, escaped int64
	countEscapes    bool
}

func (n *bodyCount) Write(p []byte) (int, error) {
	n.stored += int64(len(p))
	if n.countEscapes {
		n.escaped += int64(bytes.Count(p, []byte{'"'}) + bytes.Count(p, []byte{'\\'}))
	}
	return len(p), nil
}
