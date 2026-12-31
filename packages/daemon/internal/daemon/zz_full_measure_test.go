package daemon

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var measuredTime = regexp.MustCompile(`"[1-9]\d{3}-\d\d-\d\dT[^"]+"`)

func measureField(issue record.Issue, i int) string {
	raw, err := json.Marshal(reflect.ValueOf(issue).Field(i).Interface())
	if err != nil {
		return err.Error()
	}
	return measuredTime.ReplaceAllString(string(raw), `"T"`)
}

func measuredHistory(t *testing.T, edit rootEdit, history rootHistory, order string) (*historyRig, rootEnd, record.Issue) {
	t.Helper()
	h := newHistoryRig(t, edit)
	shows := func(when string) {
		got := h.issue()
		if recorded := intake.ParentKey(got.Parent); recorded != h.parent {
			t.Logf("PARENT|%s|%s|%s|%s|recorded %q, Dispatch shows %q, phase %s, status %s, generation %d", history.name, order, edit.name, when, recorded, h.parent,
				got.Phase, got.Status, got.Generation)
		}
	}
	for _, step := range history.steps[:history.known] {
		h.deliver(h.store(step))
		if !history.waits {
			h.admit()
		}
	}
	readOrders[order](h, history.steps[history.known:])
	shows("before the last listing")
	h.list(false)
	h.admit()
	h.deliver()
	h.admit()
	shows("at the end")
	return h, h.end(), h.issue()
}

func TestMeasureEachHistoryEditAndOrder(t *testing.T) {
	t.Parallel()
	expected := []string{"Parent", "Title", "ToldParent"}
	for _, history := range rootHistories {
		for order := range readOrders {
			t.Run(history.name+"/"+order, func(t *testing.T) {
				t.Parallel()
				_, want, stored := measuredHistory(t, renameOfAFreeRoot, history, order)
				t.Logf("OUT|%s|%s|%s|%+v", history.name, order, renameOfAFreeRoot.name, want)
				if ends := history.endsIn(order); ends != "" && (want.Ends != ends || want.Failing != "") || want.Kept != history.keptIn(order) {
					t.Errorf("BASE|%s|%s|%s|want %s with %d kept failures, got %+v", history.name, order, renameOfAFreeRoot.name, ends, history.keptIn(order), want)
				}
				for _, edit := range linkEdits {
					_, got, linked := measuredHistory(t, edit, history, order)
					t.Logf("OUT|%s|%s|%s|%+v", history.name, order, edit.name, got)
					if got != want {
						t.Errorf("DIFF|%s|%s|%s|%+v|want %+v", history.name, order, edit.name, got, want)
					}
					for i := range reflect.TypeFor[record.Issue]().NumField() {
						name := reflect.TypeFor[record.Issue]().Field(i).Name
						if a, b := measureField(linked, i), measureField(stored, i); a != b && !slices.Contains(expected, name) {
							t.Errorf("RECORD|%s|%s|%s|%s|%s|without a link %s", history.name, order, edit.name, name, a, b)
						}
					}
				}
				for _, edit := range taskEdits {
					h, end, _ := measuredHistory(t, edit, history, order)
					t.Logf("BOUND|%s|%s|%s|%+v", history.name, order, edit.name, end)
					if end.Ends == "between" {
						h.list(false)
						h.admit()
						t.Logf("AGAIN|%s|%s|%s|%+v", history.name, order, edit.name, h.end())
					}
				}
			})
		}
	}
}
