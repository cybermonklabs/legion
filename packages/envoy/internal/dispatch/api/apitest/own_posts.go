//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type FramedPost struct {
	Event struct {
		ID         int64                      `json:"id"`
		IssueKey   *string                    `json:"issue_key"`
		ArtifactID *string                    `json:"artifact_id"`
		Project    string                     `json:"project"`
		Seq        int                        `json:"seq"`
		Type       string                     `json:"type"`
		Actor      model.Actor                `json:"actor"`
		Notify     bool                       `json:"notify"`
		CreatedAt  time.Time                  `json:"created_at"`
		Payload    map[string]json.RawMessage `json:"payload"`
	} `json:"event"`
	Delivery map[string]json.RawMessage `json:"delivery"`
}

func DecodeFramedPost(t *testing.T, raw []byte) FramedPost {
	t.Helper()
	var frame FramedPost
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("decode the frame %s: %v", raw, err)
	}
	return frame
}

func (frame FramedPost) Text(member json.RawMessage) string {
	var value string
	_ = json.Unmarshal(member, &value)
	return value
}
