package daemon

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestMeasureTheTodoAfterEachStoppedEnd(t *testing.T) {
	t.Parallel()
	expected := []string{"Parent", "Title", "ToldParent"}
	next := func(t *testing.T, edit rootEdit, history rootHistory, order string) (rootEnd, record.Issue, bool) {
		h, end, _ := measuredHistory(t, edit, history, order)
		if end.Ends != "stopped" {
			return end, record.Issue{}, false
		}
		if h.status == "todo" {
			h.deliver(h.store(parkRoot))
		}
		h.deliver(h.store(rootStep{status: "todo", labels: !h.labeled}))
		h.admit()
		h.list(false)
		h.admit()
		got := h.issue()
		if recorded := intake.ParentKey(got.Parent); recorded != h.parent {
			t.Errorf("NEXTPARENT|%s|%s|%s|recorded %q, Dispatch shows %q, phase %s, status %s, generation %d", history.name, order, edit.name, recorded, h.parent, got.Phase, got.Status, got.Generation)
		}
		return h.end(), got, true
	}
	for _, history := range rootHistories {
		for order := range readOrders {
			t.Run(history.name+"/"+order, func(t *testing.T) {
				t.Parallel()
				want, stored, stopped := next(t, renameOfAFreeRoot, history, order)
				if !stopped {
					return
				}
				t.Logf("NEXT|%s|%s|%s|%+v", history.name, order, renameOfAFreeRoot.name, want)
				if want.Ends != "runs" || want.Failing != "" {
					t.Errorf("NEXTBASE|%s|%s|%+v", history.name, order, want)
				}
				for _, edit := range linkEdits {
					got, linked, _ := next(t, edit, history, order)
					t.Logf("NEXT|%s|%s|%s|%+v", history.name, order, edit.name, got)
					if got != want {
						t.Errorf("NEXTDIFF|%s|%s|%s|%+v|want %+v", history.name, order, edit.name, got, want)
					}
					for i := range reflect.TypeFor[record.Issue]().NumField() {
						name := reflect.TypeFor[record.Issue]().Field(i).Name
						if a, b := measureField(linked, i), measureField(stored, i); a != b && !slices.Contains(expected, name) {
							t.Errorf("NEXTRECORD|%s|%s|%s|%s|%s|without a link %s", history.name, order, edit.name, name, a, b)
						}
					}
				}
				for _, edit := range taskEdits {
					got, _, _ := next(t, edit, history, order)
					t.Logf("NEXTBOUND|%s|%s|%s|%+v", history.name, order, edit.name, got)
				}
			})
		}
	}
}
