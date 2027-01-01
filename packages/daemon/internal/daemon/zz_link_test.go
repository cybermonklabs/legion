package daemon

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestZZUnreadLink(t *testing.T) {
	t.Parallel()
	side := os.Getenv("ZZ_SIDE")
	type kind struct {
		edit   rootEdit
		middle bool
	}
	kinds := []kind{
		{edit: rootEdit{name: "free", field: "title"}},
		{edit: rootEdit{name: "linked before the close", field: "title", before: liveParent, after: liveParent}},
		{edit: rootEdit{name: "linked after the close", field: "parent", after: liveParent}, middle: true},
		{edit: rootEdit{name: "moved after the close", field: "parent", before: idleParent, after: liveParent}, middle: true},
		{edit: rootEdit{name: "unlinked after the close", field: "parent", before: liveParent}, middle: true},
		{edit: rootEdit{name: "bound before the close", field: "title", before: liveParent, after: liveParent, bound: true}},
		{edit: rootEdit{name: "bound after the close", field: "parent", after: liveParent, binds: true}, middle: true},
	}
	closes := map[string]rootStep{"proven close": verifiedClose, "close without proof": otherClose}
	todos := map[string]rootStep{"person": todoRoot, "asked": askedTodo, "session": sessionTodo}
	ways := map[string]func(*historyRig, []rootStep){
		"in order": func(h *historyRig, steps []rootStep) {
			for _, step := range steps {
				h.deliver(h.store(step))
				h.admit()
			}
		},
		"close read, rest by listings": func(h *historyRig, steps []rootStep) {
			h.deliver(h.store(steps[0]))
			h.admit()
			h.storeAll(steps[1:])
		},
		"only by listings": func(h *historyRig, steps []rootStep) { h.storeAll(steps) },
		"a listing after each step": func(h *historyRig, steps []rootStep) {
			for _, step := range steps {
				h.store(step)
				h.list(false)
				h.admit()
			}
		},
		"late": func(h *historyRig, steps []rootStep) { h.deliver(h.storeAll(steps)...); h.admit() },
		"a reload": func(h *historyRig, steps []rootStep) {
			h.storeAll(steps)
			h.deliver(intake.IssueHint{Issue: xpRoot, Reload: true})
			h.admit()
		},
		"a restart": func(h *historyRig, steps []rootStep) {
			h.storeAll(steps)
			h.restart()
			h.admit()
		},
	}
	type sequence struct {
		name  string
		steps []rootStep
	}
	sequences := []sequence{
		{"in_progress by a session, person todo", []rootStep{verifiedClose, begunBySome, todoRoot}},
		{"person todo, in_progress by a session", []rootStep{verifiedClose, todoRoot, begunBySome}},
		{"person todo, in_progress by a person", []rootStep{verifiedClose, todoRoot, begunByPerson}},
		{"person todo, close without proof, session todo", []rootStep{verifiedClose, todoRoot, otherClose, sessionTodo}},
		{"person todo, close without proof, person todo", []rootStep{verifiedClose, todoRoot, otherClose, todoRoot}},
	}
	for _, field := range []string{"both", "lifecycle", "none"} {
		for _, k := range kinds[:2] {
			for _, seq := range sequences {
				for way, read := range ways {
					t.Run(field+" "+k.edit.name+" "+seq.name+" "+way, func(t *testing.T) {
						t.Parallel()
						h := newHistoryRig(t, k.edit)
						h.served.omitLifecycle = field == "none"
						h.served.omitReadmission = field != "both"
						read(h, seq.steps)
						for range 2 {
							h.list(false)
							h.admit()
						}
						h.deliver()
						got := h.issue()
						end := h.end()
						fail := end.Failing
						if len(fail) > 200 {
							fail = fail[:200]
						}
						t.Logf("ZZF %s|%s|%s|%s|%s|%s gen=%d readmitted=%d stopped=%q at %d cursor=%d parent=%q proof=%t slot=%t start=%q readmission %d of %d|failing=%s", side, k.edit.name, field, "proven close, "+seq.name, way, end.Ends,
							got.Generation, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, got.LastDispatchSeq, intake.ParentKey(got.Parent), got.ClosedOnChecksAt != nil, h.slotted(), end.Start,
							h.served.filled.Load(), h.served.asked.Load(), fail)
					})
				}
			}
		}
	}
	for _, field := range []string{"both", "lifecycle", "none"} {
		for _, k := range kinds {
			for closed, closing := range closes {
				for who, todo := range todos {
					for way, read := range ways {
						t.Run(field+" "+k.edit.name+" "+closed+" "+who+" "+way, func(t *testing.T) {
							t.Parallel()
							h := newHistoryRig(t, k.edit)
							h.served.omitLifecycle = field == "none"
							h.served.omitReadmission = field != "both"
							steps := []rootStep{closing, todo}
							if k.middle {
								steps = []rootStep{closing, editRoot, todo}
							}
							read(h, steps)
							for range 2 {
								h.list(false)
								h.admit()
							}
							h.deliver()
							got := h.issue()
							end := h.end()
							fail := end.Failing
							if len(fail) > 200 {
								fail = fail[:200]
							}
							t.Logf("ZZF %s|%s|%s|%s, %s todo|%s|%s gen=%d readmitted=%d stopped=%q at %d cursor=%d parent=%q proof=%t slot=%t start=%q readmission %d of %d|failing=%s", side, k.edit.name, field, closed, who, way, end.Ends,
								got.Generation, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, got.LastDispatchSeq, intake.ParentKey(got.Parent), got.ClosedOnChecksAt != nil, h.slotted(), end.Start,
								h.served.filled.Load(), h.served.asked.Load(), fail)
						})
					}
				}
			}
		}
	}
}
