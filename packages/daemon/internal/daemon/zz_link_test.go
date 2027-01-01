package daemon

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestZZUnreadLink(t *testing.T) {
	t.Parallel()
	side := os.Getenv("ZZ_SIDE")
	free := rootEdit{name: "free", field: "title"}
	link := rootEdit{name: "link", field: "parent", after: liveParent}
	idle := rootEdit{name: "idle link", field: "parent", after: idleParent}
	linked := rootEdit{name: "linked before", field: "title", before: liveParent, after: liveParent}
	for name, hist := range map[string]struct {
		known int
		steps []rootStep
	}{
		"park, edit, asked todo":              {0, []rootStep{parkRoot, editRoot, askedTodo}},
		"known park, edit, asked todo":        {1, []rootStep{parkRoot, editRoot, askedTodo}},
		"park, asked todo, edit":              {0, []rootStep{parkRoot, askedTodo, editRoot}},
		"stop from above, edit, asked todo":   {0, []rootStep{stopFromAbove, editRoot, askedTodo}},
		"park, edit, todo":                    {0, []rootStep{parkRoot, editRoot, todoRoot}},
		"park, edit, session todo":            {0, []rootStep{parkRoot, editRoot, sessionTodo}},
		"session park, edit, its own todo":    {0, []rootStep{sessionPark, editRoot, sessionTodo}},
		"park, edit, controller todo":         {0, []rootStep{parkRoot, editRoot, controlTodo}},
		"park, edit, asked todo, park":        {0, []rootStep{parkRoot, editRoot, askedTodo, parkRoot}},
		"park, edit, asked todo, in_progress": {0, []rootStep{parkRoot, editRoot, askedTodo, begunBySome}},
	} {
		for _, edit := range []rootEdit{free, link, idle, linked} {
			for _, omit := range []bool{false, true} {
				field := map[bool]string{false: "filled", true: "empty"}[omit]
				for way, read := range map[string]func(*historyRig){
					"a later event, then a listing": func(h *historyRig) {
						h.deliver(h.store(rootStep{}))
						h.admit()
						h.list(false)
						h.admit()
					},
					"a restart, then a listing": func(h *historyRig) {
						h.restart()
						h.admit()
						h.list(false)
						h.admit()
					},
					"a reload, then a listing": func(h *historyRig) {
						h.deliver(intake.IssueHint{Issue: xpRoot, Reload: true})
						h.admit()
						h.list(false)
						h.admit()
					},
					"a later edit's event": func(h *historyRig) {
						h.deliver(h.store(rootStep{}))
						h.admit()
					},
					"two listings": func(h *historyRig) {
						h.list(false)
						h.admit()
						h.list(false)
						h.admit()
					},
					"a restart": func(h *historyRig) {
						h.restart()
						h.admit()
					},
				} {
					t.Run(edit.name+" "+field+" "+name+" "+way, func(t *testing.T) {
						t.Parallel()
						h := newHistoryRig(t, edit)
						h.served.omitLifecycle = omit
						for _, step := range hist.steps[:hist.known] {
							h.deliver(h.store(step))
							h.admit()
						}
						h.storeAll(hist.steps[hist.known:])
						read(h)
						got := h.issue()
						end := h.end()
						fail := end.Failing
						if len(fail) > 160 {
							fail = fail[:160]
						}
						t.Logf("ZZF %s|%s|%s|%s|%s|%s gen=%d readmitted=%d stopped=%q at %d cursor=%d parent=%q slot=%t|failing=%s", side, edit.name, field, name, way, end.Ends,
							got.Generation, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, got.LastDispatchSeq, intake.ParentKey(got.Parent), h.slotted(), fail)
					})
				}
			}
		}
	}
}
