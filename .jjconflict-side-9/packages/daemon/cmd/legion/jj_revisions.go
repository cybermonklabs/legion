package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type jjArgument struct {
	commits       []*jjFollowed
	set           []jjSent
	read, refused bool
}

type jjSent struct {
	id      string
	working bool
}

func (c jjSent) word() string {
	if c.working {
		return "@"
	}
	return c.id
}

func (s *jjStep) readRevisions() error {
	s.revisions = make([]jjArgument, len(s.push.revisions))
	var hidden []string
	for i := range s.push.revisions {
		_, argument := s.push.revision(i)
		commits, err := s.readRevision(argument)
		var failed jjStepFailure
		if errors.As(err, &failed) {
			s.revisions[i].refused = true
			continue
		}
		if err != nil {
			return err
		}
		for _, c := range commits {
			s.revisions[i].commits = append(s.revisions[i].commits, s.follow(c, true))
			if c.hidden && !slices.Contains(hidden, c.change) {
				hidden = append(hidden, c.change)
			}
		}
	}
	if len(hidden) == 0 {
		return nil
	}
	visible, err := s.visible(hidden)
	if err != nil {
		return err
	}
	for i := range s.revisions {
		stands := false
		for _, f := range s.revisions[i].commits {
			if now := visible[f.change]; f.hidden && len(now) == 1 {
				f.commit, f.hidden, f.working = now[0].commit, false, now[0].working
				stands = true
			}
		}
		if stands {
			s.revisionSet(i)
		}
	}
	return nil
}

func (s *jjStep) standsIn() bool {
	for _, a := range s.revisions {
		if slices.ContainsFunc(a.commits, func(f *jjFollowed) bool { return f.commit != f.origin }) {
			return true
		}
	}
	return false
}

func (s *jjStep) readRevision(argument string) ([]jjCommitRead, error) {
	return s.read("((" + argument + ") & mutable()) ~ ::remote_bookmarks()")
}

func (s *jjStep) revisionSets() {
	for i := range s.revisions {
		s.revisionSet(i)
	}
}

func (s *jjStep) revisionSet(i int) {
	a := &s.revisions[i]
	if a.read || a.refused {
		return
	}
	_, argument := s.push.revision(i)
	ids, working, err := s.ids(argument)
	if err != nil {
		a.refused = true
		return
	}
	a.set, a.read = make([]jjSent, len(ids)), true
	for k, id := range ids {
		a.set[k] = jjSent{id: id, working: id == working}
	}
}

type jjGiven struct {
	words []string
	ids   []string
	line  string
}

func (s *jjStep) given(moved bool) []jjGiven {
	given := make([]jjGiven, len(s.push.revisions))
	for i := range given {
		given[i] = s.revisionGiven(i, moved)
	}
	return given
}

func (s *jjStep) words(given []jjGiven, dry bool) []string {
	return s.appendWords(make([]string, 0, len(s.push.args)), given, dry, 0, len(s.push.args))
}

func (s *jjStep) appendWords(words []string, given []jjGiven, dry bool, from, to int) []string {
	next := 0
	for next < len(s.push.revisions) && s.push.revisions[next].index < from {
		next++
	}
	for j := from; j < to; j++ {
		if dry && s.push.pushOnly[j] {
			continue
		}
		if next == len(s.push.revisions) || s.push.revisions[next].index != j {
			words = append(words, s.push.args[j])
			continue
		}
		for w := range s.push.revisionWords(next, given[next].words) {
			words = append(words, w)
		}
		next++
	}
	return words
}

func (s *jjStep) revisionTerms(given []jjGiven) []string {
	var terms []string
	for i, g := range given {
		if g.ids != nil {
			terms = append(terms, g.ids...)
			continue
		}
		terms = append(terms, "("+g.words[0][s.push.revisions[i].offset:]+")")
	}
	return terms
}

func (s *jjStep) revisionGiven(i int, moved bool) jjGiven {
	a := s.revisions[i]
	var counted []*jjFollowed
	for _, f := range a.commits {
		if f.commit != f.origin && (f.moved || !moved) {
			counted = append(counted, f)
		}
	}
	if !a.read || len(counted) == 0 && !s.edited {
		return s.written(i)
	}
	prefix, argument := s.push.revision(i)
	send, sendIDs := s.sends(i, counted)
	now, _, err := s.ids(argument)
	if err == nil && jjSameSet(now, sendIDs) {
		return s.written(i)
	}
	given := jjIDsGiven(prefix, send)
	if len(send) == 0 {
		given.line = fmt.Sprintf("legion jj: revision `%s` names other commits after the step; it named no commit before the step, so the push gets none()", argument)
		return given
	}
	if err == nil && len(given.words) > 1 {
		if primary := s.checkedPrimary(prefix, argument, now, counted, send, sendIDs); primary != "" {
			return jjGiven{words: []string{prefix + primary}}
		}
	}
	given.line = fmt.Sprintf("legion jj: revision `%s` names other commits after the step; the push gets the %d commit(s) it named before the step, as the step left them, by their ids, in %d word(s) of its option, each under %d bytes", argument, len(given.ids), len(given.words), jjWordBound)
	return given
}

func (s *jjStep) written(i int) jjGiven {
	return jjGiven{words: []string{s.push.args[s.push.revisions[i].index]}}
}

func jjIDsGiven(prefix string, sent []jjSent) jjGiven {
	ids := make([]string, len(sent))
	for k, c := range sent {
		ids[k] = c.word()
	}
	if len(ids) == 0 {
		return jjGiven{words: []string{prefix + "none()"}, ids: ids}
	}
	return jjGiven{words: jjWords(prefix, ids, ""), ids: ids}
}

func (s *jjStep) checkedPrimary(prefix, argument string, now []string, counted []*jjFollowed, send []jjSent, sendIDs map[string]bool) string {
	var old, added []string
	isNew := map[string]bool{}
	for _, f := range counted {
		old = append(old, f.origin)
		if !isNew[f.commit] {
			isNew[f.commit] = true
			added = append(added, jjSent{id: f.commit, working: f.working}.word())
		}
	}
	less, left := "("+argument+")", now
	if len(old) > 0 {
		less += " ~ (" + strings.Join(old, " | ") + ")"
		if len(prefix)+len(less)+len(" | ")+len(strings.Join(added, " | ")) >= jjWordBound {
			return ""
		}
		var err error
		if left, _, err = s.ids(less); err != nil {
			return ""
		}
	}
	primary := jjPrimary(less, left, added, send, sendIDs, isNew)
	if len(prefix)+len(primary) >= jjWordBound {
		return ""
	}
	if got, _, err := s.ids(primary); err != nil || !jjSameSet(got, sendIDs) {
		return ""
	}
	return primary
}

func jjPrimary(less string, left, added []string, send []jjSent, sendIDs, isNew map[string]bool) string {
	inLeft := make(map[string]bool, len(left))
	for _, id := range left {
		inLeft[id] = true
	}
	var missing []string
	for _, c := range send {
		if !inLeft[c.id] && !isNew[c.id] {
			missing = append(missing, c.word())
		}
	}
	primary := less
	if extra := jjNotIn(left, sendIDs); len(extra) > 0 {
		primary += " ~ (" + strings.Join(extra, " | ") + ")"
	}
	for _, part := range [][]string{added, missing} {
		if len(part) > 0 {
			primary += " | " + strings.Join(part, " | ")
		}
	}
	return primary
}

func jjNotIn(ids []string, set map[string]bool) []string {
	var out []string
	for _, id := range ids {
		if !set[id] {
			out = append(out, id)
		}
	}
	return out
}

func (s *jjStep) checkArgMax() error {
	s.revisionSets()
	written := make([]jjGiven, len(s.push.revisions))
	extra, widest := 0, -1
	for i, a := range s.revisions {
		written[i] = s.written(i)
		if !a.read {
			continue
		}
		prefix, _ := s.push.revision(i)
		own := s.givenSize(i, written[i])
		extra += max(s.givenSize(i, jjIDsGiven(prefix, a.set)), own) - own
		if widest < 0 || len(a.set) > len(s.revisions[widest].set) {
			widest = i
		}
	}
	if widest < 0 || s.commandSize(written)+extra < jjArgMax {
		return nil
	}
	_, argument := s.push.revision(widest)
	return s.asWritten("set the author", fmt.Sprintf("revision `%s` would go to the push as the ids of its %d commits, and the push's arguments and environment would not be under %d bytes", argument, len(s.revisions[widest].set), jjArgMax))
}

func (s *jjStep) givenSize(i int, g jjGiven) int {
	size := 0
	for word := range s.push.revisionWords(i, g.words) {
		size += jjSize(word)
	}
	return size
}

func (s *jjStep) commandSize(given []jjGiven) int {
	return jjSize(s.words(given, false)...) + jjSize(jjDryRunFlags...) + jjSize(jjDryRunQuiet...) + jjSize(s.env...) +
		jjSize(s.next, wrappedJJStepped+"=") + hex.EncodedLen(sha256.Size)
}

func (s *jjStep) sends(i int, counted []*jjFollowed) (send []jjSent, sendIDs map[string]bool) {
	stands := make(map[string]*jjFollowed, len(counted))
	for _, f := range counted {
		stands[f.origin] = f
	}
	set := s.revisions[i].set
	sendIDs = make(map[string]bool, len(set))
	for _, c := range set {
		if f, ok := stands[c.id]; ok {
			c = jjSent{id: f.commit, working: f.working}
		}
		if !sendIDs[c.id] {
			sendIDs[c.id] = true
			send = append(send, c)
		}
	}
	return send, sendIDs
}

func jjSameSet(ids []string, set map[string]bool) bool {
	if len(ids) != len(set) {
		return false
	}
	for _, id := range ids {
		if !set[id] {
			return false
		}
	}
	return true
}
