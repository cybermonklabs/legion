//go:build unix

package main

import (
	"slices"
	"time"
)

// writerView is what the writer holds, as a test reads it.
type writerView struct {
	key             string
	ready           bool
	p               uint64
	pKey            string
	seen            map[string]seenState
	created         time.Time
	newest          *mark
	claimed         []string
	gaps            []gapRow
	fallbackFrom    uint64
	fallbackThrough uint64
	tail            tailState
	reread          *rereadRange
	stopped         error
}

// view is a copy of what the writer holds now.
func (w *writer) view() writerView {
	w.mu.Lock()
	defer w.mu.Unlock()
	v := writerView{key: w.current, ready: w.ready, p: w.p, pKey: w.pKey, seen: map[string]seenState{}, created: w.created, claimed: slices.Clone(w.claimed), fallbackFrom: w.fallbackFrom, fallbackThrough: w.fallbackThrough, tail: w.tail, stopped: w.ch.stopped()}
	for key, seen := range w.seen {
		v.seen[key] = seen
	}
	if w.newest != nil {
		newest := w.newest.clone()
		v.newest = &newest
	}
	for _, g := range w.gaps {
		v.gaps = append(v.gaps, g.row())
	}
	if w.reread != nil {
		reread := *w.reread
		v.reread = &reread
	}
	return v
}
