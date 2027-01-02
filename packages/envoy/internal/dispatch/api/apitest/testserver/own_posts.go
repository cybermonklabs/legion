//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (rig *ReleaseOneRig) FramesOf(t *testing.T, post string) []apitest.FramedPost {
	t.Helper()
	var frames []apitest.FramedPost
	for _, frame := range rig.CapturedFrames(t) {
		if frame.Post() == post {
			frames = append(frames, apitest.DecodeFramedPost(t, frame.Raw))
		}
	}
	return frames
}
