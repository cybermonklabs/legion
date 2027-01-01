package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestZZVerifying(t *testing.T) {
	t.Parallel()
	for _, readmission := range []bool{true, false} {
		for _, way := range []string{"reload at the removal", "reload with no revision", "a listing", "a restart", "a later edit", "its event"} {
			name := way
			if !readmission {
				name += ", no readmission facts"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, rootEdit{field: "title"})
				h.served.omitReadmission = !readmission
				h.deliver(h.store(provenClose))
				h.admit()
				closed := h.issue()
				removed := h.store(unlabelled)
				switch way {
				case "reload at the removal":
					h.deliver(intake.IssueHint{Issue: xpRoot, Revision: removed.Revision, Reload: true})
				case "reload with no revision":
					h.deliver(intake.IssueHint{Issue: xpRoot, Reload: true})
				case "a listing":
					h.list(false)
				case "a restart":
					h.restart()
				case "a later edit":
					h.deliver(h.store(editRoot))
				case "its event":
					h.deliver(removed)
				}
				h.admit()
				h.deliver()
				first := h.issue()
				h.list(false)
				h.admit()
				h.deliver()
				root := h.issue()
				t.Errorf("ZZV %s| ends closed %t stopped %q at %d handed over %t; after one listing more stopped %q at %d handed over %t failing %q", name, closed.VerifiedClosedRoot(),
					first.StoppedBy, first.StopSeq, first.HandedOver, root.StoppedBy, root.StopSeq, root.HandedOver, h.failing)
			})
		}
	}
}
