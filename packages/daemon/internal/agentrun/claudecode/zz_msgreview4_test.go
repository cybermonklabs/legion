package claudecode_test

import (
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

func TestMsgReview4UnusablePictureMatchesItsPlace(t *testing.T) {
	program, settings := prepare(t)
	keep(t, settings, `{"type":"user","uuid":"picture-row","timestamp":"2026-12-27T07:19:00.000Z","origin":{"kind":"human"},"message":{"role":"user","content":[{"type":"text","text":"Inspect."},{"type":"text","text":"[Image could not be processed: unable to resize]"},{"type":"text","text":"After."}]}}`)
	for _, tc := range []struct {
		name   string
		blocks []acp.ContentBlock
		want   bool
	}{
		{"image replaced by its error text", []acp.ContentBlock{acp.TextBlock("Inspect."), acp.ImageBlock("QUJD", "image/png"), acp.TextBlock("After.")}, true},
		{"ordinary different text", []acp.ContentBlock{acp.TextBlock("Inspect."), acp.TextBlock("not a picture"), acp.TextBlock("After.")}, false},
		{"wrong block order", []acp.ContentBlock{acp.TextBlock("Inspect."), acp.TextBlock("After."), acp.ImageBlock("QUJD", "image/png")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			places, err := program.Shows(conversation, agentrun.Sought{Blocks: tc.blocks})
			if err != nil || (len(places) == 1 && places[0].Row == "picture-row") != tc.want || !tc.want && len(places) != 0 {
				t.Fatalf("found %+v (%v), want matching=%t", places, err, tc.want)
			}
			t.Logf("matching=%t places=%+v", tc.want, places)
		})
	}
}
