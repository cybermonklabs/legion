package eventlinetest_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
)

// A Log installed for a test takes the lines written while the test runs. Once the test ends, its
// mark loop has stopped, no line that it still queues reaches its output, and the Log installed
// before it takes the lines again.
// The inner test runs in a synctest bubble, which ends only once every goroutine it started has
// returned, the inner Log's mark loop and writer among them.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestALogInstalledForATestStopsAtItsEndAndPutsThePreviousLogBack(t *testing.T) {
	outer := eventlinetest.Install(t, eventline.Dispatch, "outer", time.Hour)
	var inner *eventlinetest.Lines
	t.Run("inner", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			inner = eventlinetest.Install(t, eventline.Dispatch, "inner", time.Millisecond)
			eventline.NewRoleSend(eventline.ViaPublish, "role-a", eventline.CallerSession, "ses_inner").Write()
			time.Sleep(time.Millisecond)
			synctest.Wait()
			if entries := inner.Entries(t); len(entries) < 3 {
				t.Fatalf("the inner Log wrote %v; want a mark of its loop after its line", entries)
			}
		})
	})
	ended := inner.Entries(t)
	eventline.NewRoleSend(eventline.ViaPublish, "role-a", eventline.CallerSession, "ses_outer").Write()
	if after := inner.Entries(t); len(after) != len(ended) {
		t.Errorf("after its test the inner Log wrote %v; want nothing more", after[len(ended):])
	}
	entries := outer.Entries(t)
	if len(entries) != 2 || entries[0]["event"] != "envoy.mark" || entries[1]["caller"] != "ses_outer" || entries[1]["line"] != 2.0 {
		t.Fatalf("the outer Log wrote %v; want its mark, then the line written after the inner test, as line 2", entries)
	}
	for _, entry := range ended {
		if entry["replica"] != "inner" || entry["caller"] == "ses_outer" {
			t.Errorf("the inner Log wrote %v; want only its own lines", entry)
		}
	}
}
