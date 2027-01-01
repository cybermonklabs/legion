package copyrules

import (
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
// counted as FinishedText counts a text. That second encoding escapes each quotation mark and
// backslash of the stored text and nothing else, since the first leaves no control character bare. So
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
	size, tooLarge = finished(counted.stored-1, counted.escaped-1)
	return size, tooLarge, nil
}

// FinishedText measures text, an envelope as its reader gets it, as the one JSON string value that
// the body field of a stored copy (native.CopyBody.Encode) and of the read service's answer
// (native.EncodeSessionMailAnswer) holds. Those write a quotation mark, a backslash, \b, \f, \n, \r
// and \t in two bytes, every other control character in six, and all else as it stands: <, >, &,
// U+2028 and U+2029 too. A text that the listener did not encode can hold a line feed between two
// fields. tooLarge says whether size is over MaxFinishedBody, the codec's own bound for that field.
func FinishedText(text []byte) (size int64, tooLarge bool) {
	return finished(int64(len(text)), escapes(text))
}

func finished(stored, escaped int64) (size int64, tooLarge bool) {
	size = stored + escaped + 2
	return size, size > MaxFinishedBody
}

type bodyCount struct {
	stored, escaped int64
	countEscapes    bool
}

func (n *bodyCount) Write(p []byte) (int, error) {
	n.stored += int64(len(p))
	if n.countEscapes {
		n.escaped += escapes(p)
	}
	return len(p), nil
}

func escapes(text []byte) (added int64) {
	for _, c := range text {
		switch c {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			added++
		default:
			if c < 0x20 {
				added += 5
			}
		}
	}
	return added
}
