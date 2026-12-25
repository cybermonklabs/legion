package nativeclient_test

import (
	"testing"

	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell9CutRequestReportsWithheldCount(t *testing.T) {
	t.Parallel()
	for _, cut := range []string{"identity", "scope"} {
		t.Run(cut, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, activatedAt(9))
			read := r.connect(11).Request.RequestID
			w := one[nativeclient.WritePosition](t, r.live(cellWithheld(t, r, read, 10, 9)))
			r.written(w.Write)
			var effects []nativeclient.Effect
			if cut == "scope" {
				effects = r.step(nativeclient.ChangeScope{Now: r.now, From: r.ctx, To: nativeclient.ContextConfig{ID: r.sibling, Scope: "scope-n", Projects: []string{"INFRA"}, Topics: []string{originTopic}}})
			} else {
				tail := one[nativeclient.SendTail](t, r.live(r.liveCopyOf(streamB, 11, 0)))
				effects = r.tailOK(tail.Request.RequestID, streamB, 11)
			}
			if notice := one[nativeclient.WithheldCopies](t, effects); notice.Count != 1 {
				t.Fatalf("withheld %+v, want request's one count", notice)
			}
		})
	}
}
