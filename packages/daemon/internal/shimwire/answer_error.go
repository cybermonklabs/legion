package shimwire

import "github.com/sjawhar/legion/daemon/internal/redact"

// MaxAnswerErrorBytes bounds the portion of an untrusted refusal that a daemon
// can log or record.
const MaxAnswerErrorBytes = 4 << 10

// CutAnswerError removes URL credentials and keeps both ends of a long
// refusal. The start can name what failed and the end can say what to do.
func CutAnswerError(reason string) string {
	return redact.Ends(reason, MaxAnswerErrorBytes)
}
