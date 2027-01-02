//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func withoutKinds(value any, inLinks bool) any {
	switch value := value.(type) {
	case []any:
		for at, item := range value {
			value[at] = withoutKinds(item, inLinks)
		}
	case map[string]any:
		if inLinks {
			delete(value, "kind")
		}
		for name, item := range value {
			value[name] = withoutKinds(item, name == "external_links")
		}
	}
	return value
}

func TestProofEachAnswerIsTheOlderOneButForTheKinds(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	_, _, reads := issueWithFourAddresses(t, builds)
	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, nil)
	t.Logf("older build %s, head %s", builds.build.commit, builds.executable.stamp)
	for _, target := range reads {
		var older, head any
		getJSON(t, previous, target, &older)
		getJSON(t, current, target, &head)
		t.Logf("GET %s\n  older: %+v\n  head:  %+v", target, externalLinksIn(t, older), externalLinksIn(t, head))
		older, head = withoutKinds(older, false), withoutKinds(head, false)
		if !reflect.DeepEqual(older, head) {
			a, _ := json.Marshal(older)
			b, _ := json.Marshal(head)
			t.Errorf("GET %s differs beside the kinds:\n  older: %s\n  head:  %s", target, a, b)
		}
	}
}

func TestProofTheOlderBuildCannotSaveWithoutTheColumn(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 1)
	previous := builds.startPrevious(t, nil)
	_, issue, _ := issueWithFourAddresses(t, builds)
	if _, err := builds.database.Pool.Exec(testwait.Context(t), `alter table issue_external_links drop column kind`); err != nil {
		t.Fatal(err)
	}
	answer := previous.send(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"external_links":[{"url":"https://github.com/acme/widgets/pull/1"}]}`, asUser(dispatchTestLogin))
	t.Logf("with the column deleted the older build answers the save with %s", answer)
	if answer.status < 500 {
		t.Error("the control did not fail")
	}
}

func TestProofTheOlderBuildCannotReadAnEmptyKind(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	project, _, _ := issueWithFourAddresses(t, builds)
	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, nil)
	if _, err := builds.database.Pool.Exec(testwait.Context(t), `alter table issue_external_links alter column kind drop default, alter column kind drop not null`); err != nil {
		t.Fatal(err)
	}
	issue, _ := previous.createIssueIn(t, project, "Saved by the head", "One line.\n")
	saveAddresses(t, builds, current, issue, map[string]string{"url": "https://github.com/acme/widgets/pull/30"})
	answer := previous.send(t, http.MethodGet, "/api/v1/issues/"+issue, "", asUser(dispatchTestLogin))
	t.Logf("with an empty kind the older build answers the read with %s", answer)
	if answer.status < 500 {
		t.Error("the control did not fail")
	}
}

func TestProofTheHeadReadsEachSpellingAsThePageDoes(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	project, _, _ := issueWithFourAddresses(t, builds)
	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, nil)
	want := map[string]string{
		" \thttps://github.com/acme/widgets/pull/41\n":                     "github_pr",
		"https://github.com:443/acme/widgets/pull/42":                      "github_pr",
		"https://user@github.com/acme/widgets/pull/43":                     "github_pr",
		"https://github.com:443/acme/widgets/issues/44":                    "github_issue",
		"https://github.com/acme/widgets/pull/45/files":                    "url",
		"https://github.com/acme/widgets/pull/46?u=https://github.com/x/y": "url",
	}
	var links []map[string]string
	for address := range want {
		links = append(links, map[string]string{"url": address, "kind": "ticket"})
	}
	issue, _ := previous.createIssueIn(t, project, "Each spelling", "One line.\n")
	saved := saveAddresses(t, builds, current, issue, links...)
	var read any
	getJSON(t, current, "/api/v2/issues/"+issue, &read)
	for name, answer := range map[string][]model.ExternalLink{"PATCH": saved, "GET": externalLinksIn(t, read)} {
		if len(answer) != len(want) {
			t.Errorf("%s answers %d links, want %d", name, len(answer), len(want))
		}
		for _, link := range answer {
			t.Logf("%s %q is %s", name, link.URL, link.Kind)
			if link.Kind != want[link.URL] {
				t.Errorf("%s %q is %s, want %s", name, link.URL, link.Kind, want[link.URL])
			}
		}
	}
	var older any
	getJSON(t, previous, "/api/v2/issues/"+issue, &older)
	if got := externalLinksIn(t, older); len(got) != len(want) {
		t.Errorf("the older build reads %d links, want %d", len(got), len(want))
	}
}
