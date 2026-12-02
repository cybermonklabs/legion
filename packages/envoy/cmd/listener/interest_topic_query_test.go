package main

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestTheInterestsQueryForATopicEqualsTheMatchOverAllInterests compares the indexed list and
// single-session reads with a scan of the same stored topics, and checks their refusals.
func TestTheInterestsQueryForATopicEqualsTheMatchOverAllInterests(t *testing.T) {
	t.Parallel()
	const (
		route      = "/v1/interests/"
		legacy     = "notifications.dispatch.issue.OUT-1"
		project    = "notifications.dispatch.issue.OUT.OUT-1"
		allProject = "notifications.dispatch.issue.OUT.>"
		other      = "notifications.dispatch.issue.OTHER.OTHER-1"
		ownSession = "ses_interest_own"
		stopped    = "ses_interest_stopped"
		seed       = 7346
	)
	t.Logf("interest query seed: %d", seed)
	rng := rand.New(rand.NewPCG(seed, 1))
	pathFor := func(id, topic string) string { return route + id + "?topic=" + url.QueryEscape(topic) }
	held, release := newRelease(t)
	rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{"interest": held}})
	defer release()

	assertListRefilling(t, rig.get(pathFor("", project+".marker")))
	for _, id := range []string{"", ownSession} {
		for _, test := range []struct {
			query    string
			expected []string
		}{
			{"?topic=+", []string{"topic"}},
			{"?topic=one.*.two", []string{"topic"}},
			{"?topic=one.%3E", []string{"topic"}},
			{"?topic=one..two", []string{"topic"}},
			{"?topic=one&subject=two", []string{"topic", "subject"}},
			{"?topic=one&subject=", []string{"topic", "subject"}},
		} {
			path := route + id + test.query
			answer := readFilteredQuery[listenerwire.APIError](t, rig.get(path), path, http.StatusBadRequest)
			for _, field := range test.expected {
				if !strings.Contains(answer.Error, field) || !slices.Contains(answer.Expected, field) {
					t.Errorf("GET %s: %+v, want an error naming and expecting %s", path, answer, field)
				}
			}
			if len(answer.Expected) != len(test.expected) {
				t.Errorf("GET %s: expected fields %v, want %v", path, answer.Expected, test.expected)
			}
		}
	}
	// Edge refusal still comes before query validation for both reads.
	for _, path := range []string{pathFor("", project+".marker"), pathFor("", ""), pathFor(stopped, "")} {
		response := filteredQueryAtEdge(t, rig.handler, path, ownSession, "OUT")
		requireEdgeRefusal(t, response, http.StatusForbidden, "session_not_in_project", "GET "+path)
	}

	release()
	rig.awaitServed(t, "both copies to finish reading")
	if err := rig.sessions.Put(ownSession, session.SessionEntry{MachineID: "machine-a", Projects: []string{"OUT"}}); err != nil {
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
	}
	machines := []string{"machine-a", "machine-b", "machine-c"}
	for i := range 24 {
		item := listenerwire.Interest{SessionID: fmt.Sprintf("ses_interest_%02d", i), UpdatedAt: now + int64(i)}
		if item.Stopped = rng.IntN(4) == 0; !item.Stopped {
			item.MachineID = machines[rng.IntN(len(machines))]
		}
		for range 2 + rng.IntN(4) {
			issue := fmt.Sprintf("notifications.dispatch.issue.OUT-%d.%s", 1+rng.IntN(8), []string{"marker", "*", ">"}[rng.IntN(3)])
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

	subjects := []string{legacy + ".marker", project + ".marker", other + ".marker", legacy, "nothing.follows.this"}
	for range 24 {
		issue := fmt.Sprintf("notifications.dispatch.issue.OUT-%d.%s", 1+rng.IntN(12), []string{"marker", "marker.reply", "comment"}[rng.IntN(3)])
		forms := contracts.TopicForms(issue)
		subjects = append(subjects, forms[rng.IntN(len(forms))])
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
			row := listenerwire.InterestRow{Interest: item}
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
		path := pathFor("", " "+subject+" ")
		got := readFilteredQuery[[]listenerwire.InterestRow](t, rig.get(path), path, http.StatusOK)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("GET %s: %+v, want %+v", path, got, want)
		}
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
		response := filteredQueryAtEdge(t, rig.handler, path, ownSession, "OUT")
		got := readFilteredQuery[listenerwire.InterestRow](t, response.Result(), path, http.StatusOK)
		if got.SessionID != ownSession || !reflect.DeepEqual(got.Topics, test.want) {
			t.Errorf("GET %s at the edge: %+v, want %s with topics %q", path, got, ownSession, test.want)
		}
	}
}
