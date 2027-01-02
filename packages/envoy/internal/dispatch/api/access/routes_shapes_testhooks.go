//go:build testhooks

package access

type publishFrameQuery struct {
	As     string `query:"as"`
	Before string `query:"before"`
}

// publishFrameInput is a frame or a history page, which the relay passes on as it was sent.
type publishFrameInput map[string]any
