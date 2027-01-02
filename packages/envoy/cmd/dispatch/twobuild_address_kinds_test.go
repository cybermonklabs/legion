//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const longestAddressSave = 3 * time.Second

func externalLinksIn(t *testing.T, value any) []model.ExternalLink {
	t.Helper()
	var found []model.ExternalLink
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			found = append(found, externalLinksIn(t, item)...)
		}
	case map[string]any:
		for name, item := range value {
			if name != "external_links" {
				found = append(found, externalLinksIn(t, item)...)
				continue
			}
			raw, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			var links []model.ExternalLink
			if err := json.Unmarshal(raw, &links); err != nil {
				t.Fatalf("read external_links %s: %v", raw, err)
			}
			found = append(found, links...)
		}
	}
	return found
}

func saveAddresses(t *testing.T, builds *twoBuilds, p *dispatchProcess, issue string, links ...map[string]string) []model.ExternalLink {
	t.Helper()
	body, err := json.Marshal(map[string]any{"external_links": links})
	if err != nil {
		t.Fatal(err)
	}
	began := testwait.Now()
	answer := p.send(t, http.MethodPatch, "/api/v1/issues/"+issue, string(body), asUser(dispatchTestLogin))
	if took := testwait.Now().Sub(began); took > longestAddressSave {
		t.Errorf("the %s took %s to save %v, want at most %s", builds.buildName(p), took, links, longestAddressSave)
	}
	var saved any
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &saved) != nil {
		t.Fatalf("the %s answers the save of %v with %s", builds.buildName(p), links, answer)
	}
	return externalLinksIn(t, saved)
}

func issueWithFourAddresses(t *testing.T, builds *twoBuilds) (project, issue string, reads []string) {
	t.Helper()
	previous := builds.previous()
	project = uniqueProjectKey(t, "KND")
	previous.createProject(t, project, "The kinds of addresses")
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ($1, 1, 'acme/widgets', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (910, $1, 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, snapshot_id, source_id) values ($1, 'store', 'Store', '', 910, 1)`,
	} {
		if _, err := builds.database.Pool.Exec(testwait.Context(t), statement, project); err != nil {
			t.Fatalf("give the project a component: %v\n%s", err, statement)
		}
	}
	parent, _ := previous.createIssueIn(t, project, "A parent", "One line.\n")
	issue, _ = previous.createIssueIn(t, project, "An issue with four addresses", "One line.\n")
	previous.call(t, http.MethodPatch, "/api/v1/issues/"+issue,
		`{"parent":"`+parent+`","components":{"mode":"explicit","ids":["store"]}}`, http.StatusOK)
	saveAddresses(t, builds, previous, issue,
		map[string]string{"url": "https://github.com/acme/widgets/pull/1", "kind": "url"},
		map[string]string{"url": "https://github.com/acme/widgets/issues/2", "kind": "url"},
		map[string]string{"url": "https://github.com/acme/widgets/issues/3", "kind": "github_issue"},
		map[string]string{"url": "https://widgets.example/4", "kind": "url"})
	var saved time.Time
	if err := builds.database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	at := "as_of=" + url.QueryEscape(saved.UTC().Format(time.RFC3339Nano))
	for _, target := range []string{"/api/v1/issues/" + issue, "/api/v2/issues/" + issue, "/api/v2/issues/" + parent + "?include=children"} {
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		reads = append(reads, target, target+separator+at)
	}
	return project, issue, append(reads, "/api/v1/projects/"+project+"/architecture", "/api/v2/projects/"+project+"/architecture")
}

// TestTheKindOfAnAddressComesFromTheAddressWhileTwoBuildsServe: the previous build stores addresses with the kinds that its
// callers send. Once the current build has migrated the database, both builds save and read addresses, and each answer and event of
// the current build gives the kind that the address has.
func TestTheKindOfAnAddressComesFromTheAddressWhileTwoBuildsServe(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	project, _, reads := issueWithFourAddresses(t, builds)
	want := []model.ExternalLink{
		{URL: "https://github.com/acme/widgets/issues/2", Kind: "github_issue"},
		{URL: "https://github.com/acme/widgets/issues/3", Kind: "github_issue"},
		{URL: "https://github.com/acme/widgets/pull/1", Kind: "github_pr"},
		{URL: "https://widgets.example/4", Kind: "url"},
	}
	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, nil)

	for _, target := range reads {
		var answer any
		getJSON(t, current, target, &answer)
		if got := externalLinksIn(t, answer); !slices.Equal(got, want) {
			t.Errorf("the %s answers GET %s with the links %+v, want %+v", builds.currentName(), target, got, want)
		}
	}

	number := 10
	for _, p := range []*dispatchProcess{previous, current} {
		for name, sent := range map[string]map[string]string{"no kind": {}, "another kind": {"kind": "github_issue"}} {
			number++
			sent["url"] = fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number)
			want := []model.ExternalLink{{URL: sent["url"], Kind: "github_pr"}}
			issue, _ := previous.createIssueIn(t, project, fmt.Sprintf("The %s saves an address with %s", builds.buildName(p), name), "One line.\n")
			if answered := saveAddresses(t, builds, p, issue, sent); p == current && !slices.Equal(answered, want) {
				t.Errorf("the %s answers a save with %s with %+v, want %+v", builds.currentName(), name, answered, want)
			}
			if p == current {
				recorded := queryRows(t, builds, "read the kinds in the events of "+issue, `select link->>'kind' from events e,
					jsonb_array_elements(e.payload->'external_links') link where e.issue_key = $1 and e.type = 'issue.updated'`, issue)
				if !slices.Equal(recorded, []string{"github_pr"}) {
					t.Errorf("the event of a save with %s on the %s has the kinds %q, want github_pr", name, builds.currentName(), recorded)
				}
			}
			for _, reader := range []*dispatchProcess{previous, current} {
				var read any
				getJSON(t, reader, "/api/v1/issues/"+issue, &read)
				links := externalLinksIn(t, read)
				if len(links) != 1 || links[0].URL != sent["url"] || reader == current && links[0] != want[0] {
					t.Errorf("the %s reads the address that the %s saved with %s as %+v, want %+v",
						builds.buildName(reader), builds.buildName(p), name, links, want)
				}
			}
		}
	}
}
