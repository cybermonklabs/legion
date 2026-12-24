package bus

import (
	"errors"
	"strings"

	"github.com/synadia-io/orbit.go/jetstreamext"
)

func orbitUnsent(err error) bool {
	if errors.Is(err, jetstreamext.ErrBatchClosed) {
		return true
	}
	text := err.Error()
	return strings.Contains(text, "publish failed:") || strings.Contains(text, "commit failed:")
}

func orbitAnswerTimedOut(err error) bool {
	return err != nil && strings.Contains(err.Error(), "ack timeout")
}
