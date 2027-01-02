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
	answer := p.send(t, http.MethodPatch, "/api/v1/issues/"+issue, string(body), asUser(dispatchTestLogin))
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

// TestAddressesAreSavedAndReadWhileTheirStoredKindGoes: the release before takes the kind of an address from the address, and
// its table still has a column for it. That release saves addresses while the migration waits for the table, while it drops the
// column, and afterwards. Then both builds save addresses, and each of them reads every address with its kind.
func TestAddressesAreSavedAndReadWhileTheirStoredKindGoes(t *testing.T) {
	t.Parallel()
	builds := newTwoBuildsOnThePreviousSchema(t)
	if !migrateRead[bool](t, builds.database, `select exists (select from information_schema.columns
		where table_name = 'issue_external_links' and column_name = 'kind')`) {
		t.Skip("the earlier build stores no kind of an address")
	}
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	project, issue, reads := issueWithFourAddresses(t, builds)
	ctx := testwait.Context(t)
	if _, err := builds.database.Pool.Exec(ctx, `update issue_external_links set kind = 'github_issue'
		where issue_key = $1 and url like '%/issues/3'`, issue); err != nil {
		t.Fatal(err)
	}
	want := []model.ExternalLink{
		{URL: "https://github.com/acme/widgets/issues/2", Kind: "github_issue"},
		{URL: "https://github.com/acme/widgets/issues/3", Kind: "github_issue"},
		{URL: "https://github.com/acme/widgets/pull/1", Kind: "github_pr"},
		{URL: "https://widgets.example/4", Kind: "url"},
	}
	readAll := func(p *dispatchProcess, when string) {
		t.Helper()
		for _, target := range reads {
			var answer any
			getJSON(t, p, target, &answer)
			if got := externalLinksIn(t, answer); !slices.Equal(got, want) {
				t.Errorf("%s the migration, the %s answers GET %s with the links %+v, want %+v", when, builds.buildName(p), target, got, want)
			}
		}
	}
	readAll(previous, "before")

	busy, _ := previous.createIssueIn(t, project, "An issue that gets addresses all the time", "One line.\n")
	number := 10
	save := func(p *dispatchProcess) {
		t.Helper()
		number++
		sent := model.ExternalLink{URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), Kind: "github_pr"}
		if got := saveAddresses(t, builds, p, busy, map[string]string{"url": sent.URL}); !slices.Equal(got, []model.ExternalLink{sent}) {
			t.Errorf("the %s answers the save of %s with %+v", builds.buildName(p), sent.URL, got)
		}
	}
	save(previous)
	holder, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	for _, statement := range []string{
		`set local idle_in_transaction_session_timeout = 0`,
		`lock table issue_external_links in access share mode`,
	} {
		if _, err := holder.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	page := lanePage(t)
	step := startLaneMigrate(t, builds.executable, builds.databaseURL(t), page, nil)
	running := func() bool {
		select {
		case <-step.Exited:
			return false
		default:
			return true
		}
	}
	testwait.Eventually(t, "the migration to wait for the table of the addresses", func() bool {
		if !running() {
			t.Fatalf("the migration ended before it waited for the table:\n%s", step.Output)
		}
		return migrateRead[bool](t, builds.database, `select exists (select from pg_locks
			where relation = 'public.issue_external_links'::regclass and mode = 'AccessExclusiveLock' and not granted
			and database = (select oid from pg_database where datname = current_database()))`)
	})
	save(previous)
	if !running() {
		t.Fatalf("the migration ended while a reader held the table:\n%s", step.Output)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for running() {
		save(previous)
	}
	requireLaneMigrate(t, builds.database, page, step)

	current := builds.startCurrent(t, nil)
	for _, p := range []*dispatchProcess{previous, current} {
		readAll(p, "after")
		save(p)
		saved := []model.ExternalLink{{URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), Kind: "github_pr"}}
		for _, reader := range []*dispatchProcess{previous, current} {
			var read any
			getJSON(t, reader, "/api/v1/issues/"+busy, &read)
			if got := externalLinksIn(t, read); !slices.Equal(got, saved) {
				t.Errorf("the %s reads the address that the %s saved as %+v, want %+v", builds.buildName(reader), builds.buildName(p), got, saved)
			}
		}
	}
}
