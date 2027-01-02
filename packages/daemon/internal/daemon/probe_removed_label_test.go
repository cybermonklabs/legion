package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestProbeRemovedLabel(t *testing.T) {
	t.Parallel()
	type at struct {
		step rootStep
		lost bool
	}
	unlabel, label := rootStep{unlabels: true}, rootStep{labels: true}
	parkAndUnlabel := rootStep{status: "backlog", unlabels: true}
	asked := rootStep{status: "todo", session: dispatch.DaemonSession(xpRoot), asked: true}
	above := rootStep{stopFrom: liveParent}
	for _, row := range []struct {
		name  string
		steps []at
	}{
		{"v U L T", []at{{provenClose, true}, {unlabel, false}, {label, false}, {todoRoot, false}}},
		{"v U P L T", []at{{provenClose, true}, {unlabel, false}, {parkRoot, false}, {label, false}, {todoRoot, false}}},
		{"v U L P T", []at{{provenClose, true}, {unlabel, false}, {label, false}, {parkRoot, false}, {todoRoot, false}}},
		{"v p U L T", []at{{provenClose, true}, {parkRoot, true}, {unlabel, false}, {label, false}, {todoRoot, false}}},
		{"v PU L T", []at{{provenClose, true}, {parkAndUnlabel, false}, {label, false}, {todoRoot, false}}},
		{"v p U L Ta", []at{{provenClose, true}, {parkRoot, true}, {unlabel, false}, {label, false}, {asked, false}}},
		{"v U P L Ta", []at{{provenClose, true}, {unlabel, false}, {parkRoot, false}, {label, false}, {asked, false}}},
		{"v U S L T", []at{{provenClose, true}, {unlabel, false}, {above, false}, {label, false}, {todoRoot, false}}},
		{"v P T", []at{{provenClose, true}, {parkRoot, false}, {todoRoot, false}}},
		{"V P T", []at{{provenClose, false}, {parkRoot, false}, {todoRoot, false}}},
	} {
		for _, edit := range []rootEdit{
			{name: "free", field: "title"},
			{name: "linked", field: "title", before: idleParent, after: idleParent},
			{name: "bound", field: "title", before: liveParent, after: liveParent, bound: true},
		} {
			for _, late := range []bool{false, true} {
				name := row.name + "/" + edit.name + "/never"
				if late {
					name = row.name + "/" + edit.name + "/late"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, edit)
					var missed []intake.IssueHint
					for _, one := range row.steps {
						hint := h.store(one.step)
						if one.lost {
							missed = append(missed, hint)
							continue
						}
						h.deliver(hint)
						h.admit()
					}
					if late && len(missed) > 0 {
						h.deliver(missed...)
						h.admit()
					}
					t.Errorf("ZZU %s | %+v", name, h.end())
				})
			}
		}
	}
}
