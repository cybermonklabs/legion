package eventlinetest_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
)

// A Log installed for a test takes the lines written while the test runs; once the test ends its
// mark loop has stopped, it takes no more lines, and the Log installed before it takes them again.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestALogInstalledForATestStopsAtItsEndAndPutsThePreviousLogBack(t *testing.T) {
	outer := eventlinetest.Install(t, eventline.Dispatch, "outer", time.Hour)
	var inner *eventlinetest.Lines
	t.Run("inner", func(t *testing.T) {
		inner = eventlinetest.Install(t, eventline.Dispatch, "inner", time.Millisecond)
		eventline.NewSessionStart("ses_inner").Write()
		for deadline := time.Now().Add(10 * time.Second); len(inner.Entries(t)) < 3; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the inner Log wrote %v; want a mark of its loop after its line", inner.Entries(t))
			}
		}
	})
	ended := inner.Entries(t)
	eventline.NewSessionStart("ses_outer").Write()
	time.Sleep(20 * time.Millisecond)
	if after := inner.Entries(t); len(after) != len(ended) {
		t.Errorf("after its test the inner Log wrote %v; want nothing more", after[len(ended):])
	}
	entries := outer.Entries(t)
	if len(entries) != 2 || entries[0]["event"] != "envoy.mark" || entries[1]["session"] != "ses_outer" || entries[1]["line"] != 2.0 {
		t.Fatalf("the outer Log wrote %v; want its mark, then the line written after the inner test, as line 2", entries)
	}
	for _, entry := range ended {
		if entry["replica"] != "inner" || entry["session"] == "ses_outer" {
			t.Errorf("the inner Log wrote %v; want only its own lines", entry)
		}
	}
}
