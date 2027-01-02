//go:build twobuild

package main

import (
	"net/http"
	"slices"
	"testing"
)

func TestTwoBuildsFollowAndUnfollowAQuestionInTurn(t *testing.T) {
	t.Parallel()
	s := newOneSourceServers(t)
	s.startOlder(t)
	s.startNewer(t)
	w := s.newWorld(t, s.older, "one follower through both builds")
	if err := w.ask(s.older, "quoting question", w.agent(), "issues/"+w.issue, map[string]any{"actor": w.session("asking")}); err != nil {
		t.Fatal(err)
	}
	question, follower := w.ids["quoting question"], w.session("follower")["id"]
	var since string
	for _, step := range []struct {
		name           string
		through        *dispatchProcess
		method         string
		follows, keeps bool
	}{
		{"the older build follows", s.older, http.MethodPut, true, false},
		{"the newer build unfollows", s.newer, http.MethodDelete, false, false},
		{"the older build follows again", s.older, http.MethodPut, true, false},
		{"the newer build follows for a session that follows", s.newer, http.MethodPut, true, true},
		{"the older build unfollows", s.older, http.MethodDelete, false, false},
		{"the newer build follows", s.newer, http.MethodPut, true, false},
		{"the older build follows for a session that follows", s.older, http.MethodPut, true, true},
	} {
		if err := w.take(oneSourceStep{name: step.name, do: following(step.method)}, step.through); err != nil {
			t.Fatal(err)
		}
		before := since
		for _, p := range s.running() {
			shown, err := w.question(p, question)
			if err != nil {
				t.Fatal(err)
			}
			since = ""
			if at := slices.IndexFunc(shown.Followers, func(one oneSourceFollower) bool { return one.SessionID == follower }); at >= 0 {
				since = shown.Followers[at].Since
			}
			if follows := since != ""; follows != step.follows {
				t.Errorf("after %s, the %s shows the follow: %t, want %t", step.name, s.builds.buildName(p), follows, step.follows)
			}
			if step.keeps && since != before {
				t.Errorf("after %s, the %s shows the follow since %q, want %q as before", step.name, s.builds.buildName(p), since, before)
			}
		}
	}
	requireCopiesEqualTheGraph(t, s.builds, "asks")
}
