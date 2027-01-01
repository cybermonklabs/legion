package daemon

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const probeSearchCases = 1300

type searchEvent struct {
	name   string
	allows func(status string, labeled bool) bool
	step   rootStep
}

var searchEvents = []searchEvent{
	{"park", func(s string, _ bool) bool { return s != "backlog" }, parkRoot},
	{"todo", func(s string, _ bool) bool { return s != "todo" }, todoRoot},
	{"todo", func(s string, _ bool) bool { return s != "todo" }, todoRoot},
	{"asked todo", func(s string, _ bool) bool { return s != "todo" }, askedTodo},
	{"session todo", func(s string, _ bool) bool { return s != "todo" }, rootStep{status: "todo", session: "ses_other"}},
	{"controller todo", func(s string, _ bool) bool { return s != "todo" }, rootStep{}},
	{"in_progress", func(s string, _ bool) bool { return s != "in_progress" }, rootStep{status: "in_progress"}},
	{"session in_progress", func(s string, _ bool) bool { return s != "in_progress" }, begunBySome},
	{"unlabel", func(_ string, l bool) bool { return l }, rootStep{unlabels: true}},
	{"label", func(_ string, l bool) bool { return !l }, rootStep{labels: true}},
	{"label", func(_ string, l bool) bool { return !l }, rootStep{labels: true}},
	{"verified close", func(s string, _ bool) bool { return s != record.DoneStatus }, verifiedClose},
	{"person close", func(s string, _ bool) bool { return s != record.DoneStatus }, otherClose},
	{"failed check", func(s string, _ bool) bool { return s == record.DoneStatus }, failedCheck},
	{"ancestor stop", func(s string, _ bool) bool { return s == "todo" || s == "in_progress" }, rootStep{}},
	{"edit", func(string, bool) bool { return true }, editRoot},
}

func (h *historyRig) searchStore(event searchEvent, at int) intake.IssueHint {
	switch event.name {
	case "ancestor stop":
		return h.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": liveParent, "by_seq": at + 2, "cause": "backlog"})
	case "controller todo":
		changed := []string{"status"}
		if h.status == record.DoneStatus {
			changed = append(changed, "closed_at")
		}
		h.status = "todo"
		h.board.setStatus(xpRoot, "todo")
		labels := []string{}
		if h.labeled {
			labels = append(labels, dispatch.LegionLabel)
		}
		payload := map[string]any{"key": xpRoot, "title": xpRoot, "rank": "Y", "resolved_repo": gcRepo, "status": "todo", "status_role": "controller",
			"labels": labels, "changed": changed, "parent": nil}
		if h.parent != "" {
			payload["parent"] = h.parent
		}
		hint := h.board.store(xpRoot, "issue.updated", dispatch.Actor{Kind: "session", ID: "ses_controller"}, payload)
		hint.Lifecycle = true
		return hint
	}
	return h.store(event.step)
}

func searchHistory(r *rand.Rand) []searchEvent {
	status, labeled := "in_progress", true
	var history []searchEvent
	for length := 2 + r.Intn(5); len(history) < length; {
		event := searchEvents[r.Intn(len(searchEvents))]
		if !event.allows(status, labeled) {
			continue
		}
		switch {
		case event.name == "controller todo":
			status = "todo"
		case event.step.status != "":
			status = event.step.status
		}
		labeled = (labeled || event.step.labels) && !event.step.unlabels
		history = append(history, event)
	}
	return history
}

func (h *historyRig) searchStart() string {
	end := h.end()
	if end.Ends != "runs" {
		return "-"
	}
	if end.Generation < 2 {
		return "first run"
	}
	if err := h.startReadmittedArchitect(end.Generation - 1); err != nil {
		return "waits(" + strings.SplitN(err.Error(), " of root", 2)[0] + ")"
	}
	return "starts"
}

func (h *historyRig) searchSettle() {
	for range 3 {
		h.list(false)
		h.admit()
		h.deliver()
	}
}

func TestProbeSearch(t *testing.T) {
	t.Parallel()
	for seed := range probeSearchCases {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			edit := []rootEdit{renameOfAFreeRoot, linkUnderALiveTree, renameOfAFreeRoot, linkToATask}[seed%4]
			r := rand.New(rand.NewSource(int64(seed)))
			history := searchHistory(r)
			names := make([]string, 0, len(history))
			for _, event := range history {
				names = append(names, event.name)
			}

			ordered := newHistoryRig(t, edit)
			for at, event := range history {
				ordered.deliver(ordered.searchStore(event, at))
				ordered.admit()
			}
			ordered.searchSettle()
			want, wantStart := ordered.end(), ordered.searchStart()

			h := newHistoryRig(t, edit)
			var late []intake.IssueHint
			var plan []string
			flush := func() {
				r.Shuffle(len(late), func(i, j int) { late[i], late[j] = late[j], late[i] })
				h.deliver(late...)
				late = nil
			}
			for at, event := range history {
				hint := h.searchStore(event, at)
				switch n := r.Intn(10); {
				case n < 4:
					plan = append(plan, "now")
					h.deliver(hint)
				case n < 7:
					plan = append(plan, "late")
					late = append(late, hint)
				default:
					plan = append(plan, "lost")
				}
				switch r.Intn(8) {
				case 0:
					plan = append(plan, "[list]")
					h.list(false)
				case 1:
					plan = append(plan, "[list admit]")
					h.list(false)
					h.admit()
				case 2:
					plan = append(plan, "[restart]")
					h.restart()
				case 3, 4:
					plan = append(plan, "[admit]")
					h.admit()
				case 5:
					plan = append(plan, "[flush]")
					flush()
				}
			}
			flush()
			h.searchSettle()
			got, gotStart := h.end(), h.searchStart()
			mark := "same"
			if got.Ends != want.Ends || gotStart != wantStart {
				mark = "DIFF"
			}
			say("F|%s|%d|%s|%s|%s|want %s/%s|got %s/%s|%+v|%+v", mark, seed, edit.name, strings.Join(names, ", "), strings.Join(plan, " "), want.Ends, wantStart, got.Ends, gotStart, want, got)
		})
	}
}
