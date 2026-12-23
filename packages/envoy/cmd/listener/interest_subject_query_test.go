package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestTheInterestsQueryForASubjectEqualsTheMatchOverAllInterests compares the indexed list and
// single-session reads with a scan of the same stored topics, and checks their refusals.
func TestTheInterestsQueryForASubjectEqualsTheMatchOverAllInterests(t *testing.T) {
	t.Parallel()
	const (
		route       = "/v1/interests/"
		legacy      = "notifications.dispatch.issue.TEST-1"
		project     = "notifications.dispatch.issue.TEST.TEST-1"
		allProject  = "notifications.dispatch.issue.TEST.>"
		other       = "notifications.dispatch.issue.OTHER.OTHER-1"
		ownSession  = "ses_interest_own"
		stopped     = "ses_interest_stopped"
		projectOnly = "ses_interest_project_only"
		seed        = 7346
	)
	t.Logf("interest query seed: %d", seed)
	rng := rand.New(rand.NewPCG(seed, 1))
	pathFor := func(id, subject string) string { return route + id + "?subject=" + url.QueryEscape(subject) }
	held, release := newRelease(t)
	rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{"interest": held}})
	defer release()

	assertListRefilling(t, rig.get(pathFor("", project+".marker")))
	// The edge refuses the list and other sessions before reading from the registry.
	for _, path := range []string{pathFor("", project+".marker"), pathFor("", "")} {
		response := filteredQueryAtEdge(t, rig.handler, path, ownSession, "TEST")
		requireEdgeRefusal(t, response, http.StatusForbidden, "session_not_in_project", "GET "+path)
	}
	foreign := pathFor(stopped, "")
	requireEdgeRefusal(t, filteredQueryAtEdge(t, rig.handler, foreign, ownSession, "TEST"), http.StatusForbidden, "session_not_bound", "GET "+foreign)

	release()
	rig.awaitServed(t, "both copies to finish reading")
	bound := session.SessionEntry{
		MachineID: "machine-a", Projects: []string{"TEST"},
		Edge: session.NewEdgeBinding("token-"+ownSession, "outside@example.com", time.Now().UnixMilli()),
	}
	if _, revision, err := rig.sessions.ReserveRegistration(t.Context(), ownSession, bound, func() error { return nil }, nil); err != nil || revision == 0 {
		t.Fatalf("bind %s: revision %d, error %v", ownSession, revision, err)
	}
	bound.Delivery = session.DeliveryConsumer
	if err := rig.sessions.Put(ownSession, bound); err != nil {
		t.Fatalf("register %s: %v", ownSession, err)
	}
	entry, err := rig.sessions.Get(ownSession)
	if err != nil {
		t.Fatalf("read %s's registration: %v", ownSession, err)
	}

	now := time.Now().UnixMilli()
	fixtures := []listenerwire.Interest{
		{SessionID: ownSession, MachineID: "machine-a", Topics: []string{other + ".>", project + ".*", allProject, legacy + ".marker"}, UpdatedAt: now},
		{SessionID: stopped, Stopped: true, Topics: []string{legacy + ".>", "notifications.team.side.>"}, UpdatedAt: now},
		{SessionID: projectOnly, MachineID: "machine-b", Topics: []string{allProject}, UpdatedAt: now},
	}
	machines := []string{"machine-a", "machine-b", "machine-c"}
	for i := range 24 {
		item := listenerwire.Interest{SessionID: fmt.Sprintf("ses_interest_%02d", i), UpdatedAt: now + int64(i)}
		if item.Stopped = rng.IntN(4) == 0; !item.Stopped {
			item.MachineID = machines[rng.IntN(len(machines))]
		}
		for range 2 + rng.IntN(4) {
			issue := fmt.Sprintf("notifications.dispatch.issue.TEST-%d.%s", 1+rng.IntN(8), []string{"marker", "*", ">"}[rng.IntN(3)])
			forms := contracts.TopicForms(issue)
			topic := forms[rng.IntN(len(forms))]
			if !slices.Contains(item.Topics, topic) {
				item.Topics = append(item.Topics, topic)
			}
		}
		fixtures = append(fixtures, item)
	}
	kv := rawInterestBucket(t, rig.client)
	for _, row := range fixtures {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("encode %s: %v", row.SessionID, err)
		}
		if _, err := kv.Put(row.SessionID, raw); err != nil {
			t.Fatalf("store %s: %v", row.SessionID, err)
		}
	}
	if _, err := kv.Put("ses_malformed", []byte("not JSON")); err != nil {
		t.Fatalf("store malformed interest: %v", err)
	}
	testwait.Eventually(t, "the interest copy to hold every fixture", func() bool {
		rows, err := rig.registry.List()
		return err == nil && len(rows) == len(fixtures)
	})
	all, err := rig.registry.List()
	if err != nil {
		t.Fatalf("read the unfiltered cache: %v", err)
	}
	whole := readFilteredQuery[[]listenerwire.InterestRow](t, rig.get(route), route, http.StatusOK)

	t.Run("project wildcard only matches the published form", func(t *testing.T) {
		for _, test := range []struct {
			subject string
			follows bool
		}{
			{"notifications.dispatch.issue.TEST-2.marker", false},
			{"notifications.dispatch.issue.TEST.TEST-2.marker", true},
		} {
			path := pathFor("", test.subject)
			rows := readFilteredQuery[[]listenerwire.InterestRow](t, rig.get(path), path, http.StatusOK)
			i := slices.IndexFunc(rows, func(row listenerwire.InterestRow) bool { return row.SessionID == projectOnly })
			if !test.follows && i != -1 {
				t.Errorf("GET %s: got %s with topics %q, want that row omitted", path, projectOnly, rows[i].Topics)
			}
			if test.follows && (i == -1 || !slices.Equal(rows[i].Topics, []string{allProject})) {
				t.Errorf("GET %s: want %s with only %q, got rows %+v", path, projectOnly, allProject, rows)
			}
		}
	})

	subjects := []string{legacy + ".marker", project + ".marker", other + ".marker", legacy, "nothing.follows.this", " " + legacy + ".marker"}
	for range 12 {
		issue := fmt.Sprintf("notifications.dispatch.issue.TEST-%d.%s", 1+rng.IntN(12), []string{"marker", "marker.reply", "comment"}[rng.IntN(3)])
		subjects = append(subjects, contracts.TopicForms(issue)...)
	}
	for _, subject := range subjects {
		// Both query paths use the literal subject, not its alternate form. The stored
		// patterns are what the scan expands, in their original order and spelling.
		want := make([]listenerwire.InterestRow, 0)
		for _, item := range all {
			topics := make([]string, 0)
			for _, topic := range item.Topics {
				for _, form := range contracts.TopicForms(topic) {
					if routing.Match(form, subject) {
						topics = append(topics, topic)
						break
					}
				}
			}
			item.Topics = topics
			row := listenerwire.InterestRow{Interest: item.Wire()}
			if item.SessionID == ownSession {
				row.LastSeen = entry.UpdatedAt
			}
			if len(topics) != 0 {
				want = append(want, row)
			}
			path := pathFor(item.SessionID, subject)
			got := readFilteredQuery[listenerwire.InterestRow](t, rig.get(path), path, http.StatusOK)
			if !reflect.DeepEqual(got, row) {
				t.Fatalf("GET %s: %+v, want %+v (topics must be an array)", path, got, row)
			}
		}
		path := pathFor("", subject)
		got := readFilteredQuery[[]listenerwire.InterestRow](t, rig.get(path), path, http.StatusOK)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("GET %s: %+v, want %+v", path, got, want)
		}
	}
	if path := pathFor("", ""); !reflect.DeepEqual(readFilteredQuery[[]listenerwire.InterestRow](t, rig.get(path), path, http.StatusOK), whole) {
		t.Errorf("GET %s: empty subject must return the whole list unchanged after filtering", path)
	}
	path := pathFor(ownSession, "")
	got := readFilteredQuery[listenerwire.InterestRow](t, rig.get(path), path, http.StatusOK)
	if !reflect.DeepEqual(got.Topics, fixtures[0].Topics) {
		t.Errorf("GET %s: topics = %q, want all stored topics %q", path, got.Topics, fixtures[0].Topics)
	}

	for _, test := range []struct {
		id     string
		status int
	}{
		{"ses_unknown", http.StatusNotFound},
		{"ses_malformed", listenerwire.FaultStatus},
	} {
		path := pathFor(test.id, project+".marker")
		readFilteredQuery[listenerwire.APIError](t, rig.get(path), path, test.status)
	}
	for _, test := range []struct {
		subject string
		want    []string
	}{
		{project + ".marker", []string{project + ".*", allProject, legacy + ".marker"}},
		{other + ".marker", []string{}},
	} {
		path := pathFor(ownSession, test.subject)
		response := filteredQueryAtEdge(t, rig.handler, path, ownSession, "TEST")
		got := readFilteredQuery[listenerwire.InterestRow](t, response.Result(), path, http.StatusOK)
		if got.SessionID != ownSession || !reflect.DeepEqual(got.Topics, test.want) {
			t.Errorf("GET %s at the edge: %+v, want %s with topics %q", path, got, ownSession, test.want)
		}
	}
}
