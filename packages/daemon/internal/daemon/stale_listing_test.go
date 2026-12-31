package daemon

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type overtakenBoard struct {
	*historyBoard
	overtake sync.Once
	newer    func()
}

func (b *overtakenBoard) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
	children, err := b.historyBoard.ListChildren(ctx, parent)
	if parent == xpRoot {
		b.overtake.Do(b.newer)
	}
	return children, err
}

func TestAStopFromAListingLeavesTheRunOfATodoTakenMeanwhile(t *testing.T) {
	t.Parallel()
	unlabelled, relabelled := rootStep{unlabels: true}, rootStep{labels: true}
	for _, tc := range []struct {
		name         string
		shown, newer []rootStep
	}{
		{"a backlog", []rootStep{parkRoot}, []rootStep{todoRoot}},
		{"the label gone", []rootStep{unlabelled}, []rootStep{relabelled, parkRoot, todoRoot}},
		{"the label gone and a close", []rootStep{unlabelled, otherClose}, []rootStep{relabelled, parkRoot, todoRoot}},
	} {
		for _, edit := range []rootEdit{renameOfAFreeRoot, {name: "a rename of a linked root", before: liveParent, after: liveParent}} {
			t.Run(tc.name+", "+edit.name, func(t *testing.T) {
				t.Parallel()
				end := func(listed bool) rootEnd {
					h := newHistoryRig(t, edit)
					hints := h.storeAll(tc.shown)
					overtaken := !listed
					newer := func() {
						overtaken = true
						h.deliver(append(hints, h.storeAll(tc.newer)...)...)
					}
					if listed {
						board := &overtakenBoard{historyBoard: h.served, newer: newer}
						h.w.dispatch = board
						h.list(false)
						h.w.dispatch = h.served
					} else {
						newer()
					}
					if !overtaken {
						t.Fatal("premise: the listing read no children of the root, so no event came between")
					}
					for range 2 {
						h.admit()
						h.list(false)
					}
					return h.end()
				}
				want := end(false)
				if want.Ends != "runs" || want.Failing != "" {
					t.Fatalf("control: the delivered events leave %+v, want the root to run", want)
				}
				if got := end(true); got != want {
					t.Errorf("events taken while a listing is read leave\n%+v\nwant, as without the listing,\n%+v", got, want)
				}
			})
		}
	}
}
