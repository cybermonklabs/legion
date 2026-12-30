package main

import (
	"strings"
	"testing"
)

func TestCarryReview(t *testing.T) {
	dump := func(w *coverageWorld, at int) {
		w.mustRun(at)
		s := w.newest().Segments
		t.Logf("%d: %s ; %s ; anchor=%s", at, w.intervals(), w.facts(), w.names[s[0].Anchor])
	}
	t.Run("second-claim", func(t *testing.T) {
		w := newCoverageWorld(t)
		w.land(1, 10)
		s := w.land(2, 20)
		dump(w, 60)
		w.list(7, s, 30).base = "dev"
		dump(w, 120)
		if strings.Contains(w.intervals(), "0..105 complete") && !strings.Contains(w.facts(), "#2 ") {
			t.Error("complete lost the published merge")
		}
		dump(w, 180)
		dump(w, 240)
	})
	t.Run("direct-claim", func(t *testing.T) {
		w := newCoverageWorld(t)
		before := w.land(1, 10)
		s := w.commit("direct", 20, map[string]string{leanFile: leanText})
		w.enter(refPush, before, s, 20)
		w.write(w.source(s, before, provenFile(leanFile, 0, 1), 21))
		w.land(3, 30)
		dump(w, 60)
		w.list(7, s, 30).base = "dev"
		dump(w, 120)
		if strings.Contains(w.intervals(), "0..105 complete") && !strings.Contains(w.facts(), "direct ") {
			t.Error("complete lost a published direct proof")
		}
	})
	t.Run("lapsed", func(t *testing.T) {
		w := newCoverageWorld(t)
		root := w.tip
		w.land(1, 10)
		w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 0))
		dump(w, 60)
		w.land(3, 50)
		for _, at := range []int{120, 240} {
			w.github.refuse["repository"] = 404
			dump(w, at)
			clear(w.github.refuse)
			w.github.activity = w.github.activity[len(w.github.activity)-1:]
			dump(w, at+60)
			if w.newest().Segments[0].Anchor != root || len(w.newest().Segments) != 1 || !strings.HasSuffix(w.intervals(), " complete") {
				t.Error("failed to retain the original anchor and complete interval")
			}
		}
		dump(w, 360)
	})
	t.Run("later-start", func(t *testing.T) {
		w := newCoverageWorld(t)
		w.land(1, 10)
		dump(w, 60)
		w.land(3, 50)
		w.store.registry = append(w.store.registry, registration{Version: 2, Project: coverageProject, Repository: coverageRepo, FormerNames: []string{}, Start: stampOf(minute(15))})
		for _, at := range []int{120, 180, 240, 300, 360} {
			dump(w, at)
			if at > 180 && strings.Contains(w.intervals(), "late_merge") {
				t.Error("pre-start merge invalidates settled interval")
			}
		}
	})
	t.Run("off-chain", func(t *testing.T) {
		w := newCoverageWorld(t)
		old := w.land(1, 10)
		dump(w, 60)
		w.tip = ""
		fresh := w.commit("fresh", 70, map[string]string{"notes.md": "changed"})
		w.enter(refForcePush, old, fresh, 70)
		s := w.commit("direct", 80, map[string]string{leanFile: leanText})
		w.enter(refPush, fresh, s, 80)
		w.write(w.source(s, fresh, provenFile(leanFile, 0, 1), 81))
		w.land(3, 90)
		dump(w, 120)
		if strings.HasSuffix(w.intervals(), " complete") && !strings.Contains(w.facts(), "direct ") {
			t.Error("check complete tail against direct push at 80")
		}
		dump(w, 180)
		dump(w, 240)
	})
}
