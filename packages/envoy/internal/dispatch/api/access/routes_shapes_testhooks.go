//go:build testhooks

package access

type publishFrameQuery struct {
	As     string `query:"as"`
	Before string `query:"before"`
}
