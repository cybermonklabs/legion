package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// loneCRForms is value, which holds no carriage return, with a lone carriage return inside it,
// before it and after it: a write refuses an identifier in each form and stores nothing. A trim
// would take the one before and the one after away, so each is refused before any trim.
func loneCRForms(value string) []string {
	middle := len(value) / 2
	return []string{value[:middle] + "\r" + value[middle:], "\r" + value, value + "\r"}
}

// lineEndingForms is value with a line feed inside it and with a CR LF inside it. Neither holds a
// lone carriage return, so a write takes each identifier as it took it before.
func lineEndingForms(value string) []string {
	middle := len(value) / 2
	return []string{value[:middle] + "\n" + value[middle:], value[:middle] + "\r\n" + value[middle:]}
}

// storedText answers the one text query reads from database, failing t where it reads none.
func storedText(t *testing.T, database *store.Store, what, query string, args ...any) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&text); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return text
}

// An issue's identifiers refuse a lone carriage return inside them, before them or after them,
// and store nothing: a label written, replaced or added (400 LABELS_INPUT), and a label a listing
// filters by; an external link's URL (400 INVALID_URL); and the check a fix run fixes (400
// STEP_INPUT). The same write with no carriage return is stored, and so is one with a line feed or
// a CR LF, as before, with its bytes as sent: a URL main takes with a line feed or a CR LF at its
// end is stored with them. Each runs through /api/v1 and /api/v2.
func TestIssueIdentifierWritesRefuseALoneCR(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return createInteractionIssue(t, handler, fmt.Sprintf("CI%c%c", 'A'+projects/26, 'A'+projects%26), "An issue's identifiers", "A spec\n").Key
	}
	projectOf := func(key string) string { return strings.Split(key, "-")[0] }
	labelsOf := func(t *testing.T, key string) []string {
		t.Helper()
		var labels []string
		if err := database.Pool.QueryRow(t.Context(), `select labels from issues where key = $1`, key).Scan(&labels); err != nil {
			t.Fatalf("read the labels of %s: %v", key, err)
		}
		return labels
	}
	const label = "Plain label"
	accepted := append([]string{label}, lineEndingForms(label)...)

	created := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			project := projectOf(issue(t))
			post := func(title, sent string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, prefix+"/issues", map[string]any{
					"project": project, "title": title, "force": true, "labels": []string{sent},
				}, "alice")
			}
			issues := func(t *testing.T) int64 {
				t.Helper()
				return countRows(t, database, `select count(*) from issues where project_key = $1`, project)
			}
			before := issues(t)
			beforeEvents := countRows(t, database, `select count(*) from events`)
			for _, sent := range loneCRForms(label) {
				expectRefusal(t, fmt.Sprintf("an issue labelled %q", sent), post("Refused label", sent), http.StatusBadRequest, "LABELS_INPUT")
				if issues(t) != before {
					t.Fatalf("the refused create labelled %q stored an issue", sent)
				}
				if countRows(t, database, `select count(*) from events`) != beforeEvents {
					t.Fatalf("the refused create labelled %q appended an event", sent)
				}
			}
			for index, sent := range accepted {
				key := decodeBody[model.Issue](t, wantStatus(t, fmt.Sprintf("an issue labelled %q", sent),
					post(fmt.Sprintf("Labelled %d", index), sent), http.StatusCreated)).Key
				if labels := labelsOf(t, key); !slices.Equal(labels, []string{sent}) {
					t.Errorf("the issue labelled %q holds the labels %q, want the label as sent", sent, labels)
				}
			}
		}
	}
	patched := func(prefix, field string) func(t *testing.T) {
		return func(t *testing.T) {
			key := issue(t)
			patch := func(sent string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+key, map[string]any{field: []string{sent}}, "alice")
			}
			beforeEvents := countRows(t, database, `select count(*) from events where issue_key = $1`, key)
			for _, sent := range loneCRForms(label) {
				expectRefusal(t, fmt.Sprintf("%s %q", field, sent), patch(sent), http.StatusBadRequest, "LABELS_INPUT")
				if labels := labelsOf(t, key); len(labels) != 0 {
					t.Fatalf("the refused %s %q left the labels %q, want none", field, sent, labels)
				}
				if countRows(t, database, `select count(*) from events where issue_key = $1`, key) != beforeEvents {
					t.Fatalf("the refused %s %q appended an event", field, sent)
				}
			}
			for _, sent := range accepted {
				wantStatus(t, fmt.Sprintf("%s %q", field, sent), patch(sent), http.StatusOK)
				labels := labelsOf(t, key)
				if !slices.Contains(labels, sent) || (field == "labels" && len(labels) != 1) {
					t.Errorf("%s %q left the labels %q, want the label as sent", field, sent, labels)
				}
			}
		}
	}
	filtered := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			key := issue(t)
			target := func(sent string) string {
				return prefix + "/issues?" + url.Values{"project": {projectOf(key)}, "label": {sent}}.Encode()
			}
			for _, sent := range loneCRForms(label) {
				expectRefusal(t, fmt.Sprintf("the label filter %q", sent),
					dispatchRequest(t, handler, http.MethodGet, target(sent), nil, "alice"), http.StatusBadRequest, "LABELS_INPUT")
			}
			for _, sent := range accepted {
				seedExec(t, database, "the issue's label", `update issues set labels = array[$2::text] where key = $1`, key, sent)
				var listed []string
				if prefix == "/api/v1" {
					listed = listedIssueKeys(t, handler, target(sent))
				} else {
					for _, row := range decodeBody[page[model.IssueSummary]](t, wantStatus(t, "list the issues",
						dispatchRequest(t, handler, http.MethodGet, target(sent), nil, "alice"), http.StatusOK)).Items {
						listed = append(listed, row.Key)
					}
				}
				if !slices.Equal(listed, []string{key}) {
					t.Errorf("GET %s lists %q, want %s, which holds the label %q", target(sent), listed, key, sent)
				}
			}
		}
	}
	linked := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			key := issue(t)
			// A URL links one issue (issue_external_links_url), so each issue's link is its own.
			address := "https://example.com/tracker/" + key
			patch := func(sent string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+key, map[string]any{
					"external_links": []map[string]string{{"url": sent}},
				}, "alice")
			}
			links := func(t *testing.T) []string {
				t.Helper()
				var urls []string
				if err := database.Pool.QueryRow(t.Context(), `
					select coalesce(array_agg(url), '{}') from issue_external_links where issue_key = $1
				`, key).Scan(&urls); err != nil {
					t.Fatalf("read the links of %s: %v", key, err)
				}
				return urls
			}
			beforeEvents := countRows(t, database, `select count(*) from events where issue_key = $1`, key)
			for _, sent := range loneCRForms(address) {
				expectRefusal(t, fmt.Sprintf("the link %q", sent), patch(sent), http.StatusBadRequest, "INVALID_URL")
				if urls := links(t); len(urls) != 0 {
					t.Fatalf("the refused link %q left the links %q, want none", sent, urls)
				}
				if countRows(t, database, `select count(*) from events where issue_key = $1`, key) != beforeEvents {
					t.Fatalf("the refused link %q appended an event", sent)
				}
			}
			for _, sent := range []string{address, address + "/lf\n", address + "/crlf\r\n"} {
				wantStatus(t, fmt.Sprintf("the link %q", sent), patch(sent), http.StatusOK)
				if urls := links(t); !slices.Equal(urls, []string{sent}) {
					t.Errorf("the link %q is stored as %q, want the URL as sent", sent, urls)
				}
			}
		}
	}
	fixCheck := func(prefix string) func(t *testing.T) {
		return func(t *testing.T) {
			// The Legion daemon of LEG writes the runs, as the commit-set route's own tests write
			// them, each the first run of an issue of its own.
			steps, stepDatabase := newTestHandlerWithStore(t)
			daemon := daemonSessionOf("LEG")
			key := createTestIssue(t, steps, "LEG", "A fix run's check")
			run := func(t *testing.T, key string) string {
				t.Helper()
				id := uuid.NewString()
				putStepOK(t, steps, key, id, implementerStart(daemon))
				return id
			}
			commits := func(key, id, sent string) *httptest.ResponseRecorder {
				return putCommits(t, steps, prefix, key, id, withFields(stepIdentity(daemon), map[string]any{"fix_check": sent}))
			}
			first := run(t, key)
			beforeTuples := countRows(t, stepDatabase, `select count(*) from workflow_tuples where from_id = $1`, first)
			for _, sent := range loneCRForms("k-ci") {
				expectRefusal(t, fmt.Sprintf("fix_check %q", sent), commits(key, first, sent), http.StatusBadRequest, contracts.StepInputCode)
				if countRows(t, stepDatabase, `select count(*) from workflow_tuples where from_id = $1`, first) != beforeTuples {
					t.Fatalf("the refused fix_check %q appended a workflow tuple", sent)
				}
			}
			// A record takes its fix_check once, from the first write that names it, so the check
			// it holds after this write shows that no refused write stored one.
			record := decodeBody[model.StepRecord](t, wantStatus(t, "fix_check k-ci", commits(key, first, "k-ci"), http.StatusOK))
			if ptrText(record.FixCheck) != "k-ci" {
				t.Fatalf("the record holds the fix_check %s, want k-ci", ptrText(record.FixCheck))
			}
			// Each further run is the first of an issue of its own. The issues' titles share no word,
			// so the near-copy gate of the issue create refuses none of them.
			titles := []string{"Gamma ledger rotation", "Orbit cache warmup"}
			for index, sent := range lineEndingForms("k-ci") {
				other := decodeBody[struct {
					Key string `json:"key"`
				}](t, wantStatus(t, "create an issue", dispatchRequest(t, steps, http.MethodPost, "/api/v1/issues", map[string]string{
					"project": "LEG", "title": titles[index],
				}, "alice"), http.StatusCreated)).Key
				record := decodeBody[model.StepRecord](t, wantStatus(t, fmt.Sprintf("fix_check %q", sent),
					commits(other, run(t, other), sent), http.StatusOK))
				if record.FixCheck == nil || *record.FixCheck != sent {
					t.Errorf("the record holds the fix_check %q, want %q as sent", ptrText(record.FixCheck), sent)
				}
			}
		}
	}

	for _, entry := range []struct {
		name  string
		write func(t *testing.T)
	}{
		{"POST /api/v1/issues: labels", created("/api/v1")},
		{"POST /api/v2/issues: labels", created("/api/v2")},
		{"PATCH /api/v1/issues/{key}: labels", patched("/api/v1", "labels")},
		{"PATCH /api/v2/issues/{key}: labels", patched("/api/v2", "labels")},
		{"PATCH /api/v1/issues/{key}: labels_add", patched("/api/v1", "labels_add")},
		{"PATCH /api/v2/issues/{key}: labels_add", patched("/api/v2", "labels_add")},
		{"GET /api/v1/issues: label filter", filtered("/api/v1")},
		{"GET /api/v2/issues: label filter", filtered("/api/v2")},
		{"PATCH /api/v1/issues/{key}: external_links url", linked("/api/v1")},
		{"PATCH /api/v2/issues/{key}: external_links url", linked("/api/v2")},
		{"PUT /api/v1/issues/{key}/steps/{id}/commit-set: fix_check", fixCheck("/api/v1")},
		{"PUT /api/v2/issues/{key}/steps/{id}/commit-set: fix_check", fixCheck("/api/v2")},
	} {
		t.Run(entry.name, entry.write)
	}
}

// A document's and the Delivery page's identifiers refuse a lone carriage return inside them,
// before them or after them, and store nothing: an upload's name, as JSON and as a multipart form
// (400 INVALID_ARTIFACT); a document's corrected title (400 INVALID_ARTIFACT), with no
// artifact.renamed event; a session group's name and sessions, created and edited (400
// SESSION_GROUP_INPUT); a deploy's url and config fingerprint (400 DEPLOY_INPUT); each path, job
// name, author and excluded repository of the delivery settings (400 DELIVERY_SETTINGS_INPUT); a
// broadcast's session id (400 BROADCAST_INPUT), with no broadcast and no recovery point under its
// key; and an issue's dismissed asks and pinned items (400 INVALID_STATE). The same write with no
// carriage return is stored, and so is one with a line feed or a CR LF, as before, with its bytes
// as sent. Each runs through /api/v1, and through /api/v2 where both serve it.
func TestDocumentAndDeliveryIdentifierWritesRefuseALoneCR(t *testing.T) {
	t.Parallel()
	live := true
	sends := []map[string]any{}
	listener := sessionListener(t, &live, &sends)
	t.Cleanup(listener.Close)
	options := architectureAppOptions(t, &fakeGitHubApp{installations: map[string]string{"acme/widgets": "read"}})
	options.envoyURL = listener.URL
	options.files = filestest.NewMemory()
	handler, database, _ := newTestServer(t, options)
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return createInteractionIssue(t, handler, fmt.Sprintf("CM%c%c", 'A'+projects/26, 'A'+projects%26), "A document's identifiers", "A spec\n").Key
	}
	stored := func(t *testing.T, what, query string, args ...any) string {
		t.Helper()
		return storedText(t, database, what, query, args...)
	}
	idOf := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	versionOf := func(prefix string) string { return strings.Split(prefix, "/")[2] }

	upload := func(prefix, target string, multipart bool) func(t *testing.T) {
		return func(t *testing.T) {
			key := issue(t)
			column, owner := "issue_key", key
			switch target {
			case "projects":
				column, owner = "project_key", strings.Split(key, "-")[0]
			case "agents":
				column, owner = "session_id", uuid.NewString()
			}
			path := prefix + "/" + target + "/" + owner + "/artifacts"
			file := func(name string) *httptest.ResponseRecorder {
				if target == "agents" {
					return multipartRequest(t, handler, path, map[string]string{"name": name},
						"notes.bin", "application/octet-stream", []byte("payload"), "alice")
				}
				return multipartRequest(t, handler, path, map[string]string{"name": name},
					"notes.md", "text/markdown", []byte("# Notes\n"), "alice")
			}
			send := func(name string) *httptest.ResponseRecorder {
				if multipart {
					return file(name)
				}
				return dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"name": name, "content": "# Notes\n"}, "alice")
			}
			rows := func(t *testing.T) string {
				t.Helper()
				return stored(t, "the owner's artifacts and versions", `
					select count(distinct a.id)::text || '|' || count(v.id)::text
					from artifacts a left join artifact_versions v on v.artifact_id = a.id where a.`+column+` = $1`, owner)
			}
			before := rows(t)
			beforeEvents := countRows(t, database, `select count(*) from events`)
			for _, sent := range loneCRForms("Plain notes") {
				expectRefusal(t, fmt.Sprintf("an upload named %q", sent), send(sent), http.StatusBadRequest, "INVALID_ARTIFACT")
				if after := rows(t); after != before {
					t.Fatalf("the refused upload named %q changed the owner's artifacts or versions from %s to %s", sent, before, after)
				}
				if countRows(t, database, `select count(*) from events`) != beforeEvents {
					t.Fatalf("the refused upload named %q appended an event", sent)
				}
			}
			for _, sent := range append([]string{"Plain notes"}, lineEndingForms("Line notes")...) {
				if target == "agents" && !multipart {
					// An agent conversation takes files, not JSON documents, as before. Its name
					// without a lone CR reaches that existing refusal; the same name uploads as
					// a file on this route.
					expectRefusal(t, fmt.Sprintf("a JSON document named %q", sent), send(sent), http.StatusBadRequest, "ARTIFACT_INPUT")
					wantStatus(t, fmt.Sprintf("a file named %q", sent), file(sent), http.StatusCreated)
				} else {
					wantStatus(t, fmt.Sprintf("an upload named %q", sent), send(sent), http.StatusCreated)
				}
				if named := countRows(t, database, `select count(*) from artifacts where `+column+` = $1 and name = $2`, owner, sent); named != 1 {
					t.Errorf("the upload named %q stored %d artifacts under that exact name, want 1", sent, named)
				}
			}
		}
	}
	rename := func(t *testing.T, prefix string) {
		document := uploadDocument(t, handler, "/api/v1/issues/"+issue(t), "plain.md", "# Plain\n").Artifact
		correct := func(name string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, prefix+"/artifacts/"+document.ID, map[string]any{"name": name}, "alice")
		}
		renames := func(t *testing.T) int64 {
			t.Helper()
			return countRows(t, database, `select count(*) from events where type = 'artifact.renamed' and payload->'artifact'->>'id' = $1`, document.ID)
		}
		name := func(t *testing.T) string {
			t.Helper()
			return stored(t, "the document's name", `select name from artifacts where id = $1::uuid`, document.ID)
		}
		held := name(t)
		for _, sent := range loneCRForms("Plain title") {
			expectRefusal(t, fmt.Sprintf("the title %q", sent), correct(sent), http.StatusBadRequest, "INVALID_ARTIFACT")
			if got := name(t); got != held || renames(t) != 0 {
				t.Fatalf("the refused title %q left the name %q or appended artifact.renamed, want %q as it stood", sent, got, held)
			}
		}
		for index, sent := range append([]string{"Plain title"}, lineEndingForms("Line title")...) {
			wantStatus(t, fmt.Sprintf("the title %q", sent), correct(sent), http.StatusOK)
			if got := name(t); got != sent || renames(t) != int64(index+1) {
				t.Errorf("the title %q left the name %q, want the title as sent and one artifact.renamed for it", sent, got)
			}
		}
	}
	groupName := func(t *testing.T, id string) string {
		t.Helper()
		return stored(t, "the group's name", `select name from delivery_session_groups where id = $1::uuid`, id)
	}
	groupMembers := func(t *testing.T, id string) string {
		t.Helper()
		return stored(t, "the group's sessions", `
			select string_agg(session_id, '|' order by session_id collate "C") from delivery_session_group_members
			where group_id = $1::uuid`, id)
	}
	groups := func(t *testing.T) string {
		t.Helper()
		return stored(t, "the groups and their sessions", `
			select (select count(*) from delivery_session_groups)::text || '|' || (select count(*) from delivery_session_group_members)::text`)
	}
	groupCreate := func(t *testing.T, path string) {
		version := versionOf(path)
		name, member := "Plain crew "+version, "crew-"+version
		create := func(name, member string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"name": name, "sessions": []string{member}}, "alice")
		}
		before := groups(t)
		for _, sent := range loneCRForms(name) {
			expectRefusal(t, fmt.Sprintf("a group named %q", sent), create(sent, member), http.StatusBadRequest, "SESSION_GROUP_INPUT")
		}
		for _, sent := range loneCRForms(member) {
			expectRefusal(t, fmt.Sprintf("a group of %q", sent), create(name, sent), http.StatusBadRequest, "SESSION_GROUP_INPUT")
		}
		if after := groups(t); after != before {
			t.Fatalf("the refused creates moved the groups and sessions from %s to %s", before, after)
		}
		names, members := append([]string{name}, lineEndingForms(name)...), append([]string{member}, lineEndingForms(member)...)
		for index := range names {
			id := idOf(t, wantStatus(t, fmt.Sprintf("a group named %q of %q", names[index], members[index]),
				create(names[index], members[index]), http.StatusCreated))
			if got, held := groupName(t, id), groupMembers(t, id); got != names[index] || held != members[index] {
				t.Errorf("the group is stored named %q holding %q, want %q holding %q as sent", got, held, names[index], members[index])
			}
		}
	}
	groupUpdate := func(t *testing.T, path string) {
		version := versionOf(path)
		first, kept := "crew-"+version+"-first", "crew-"+version+"-kept"
		id := idOf(t, wantStatus(t, "create the group", dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"name": "Crew to edit " + version, "sessions": []string{first, kept},
		}, "alice"), http.StatusCreated))
		edit := func(body map[string]any) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch, path+"/"+id, body, "alice")
		}
		snapshot := func(t *testing.T) string {
			t.Helper()
			return stored(t, "the group as it stands", `select name || '|' || updated_at::text from delivery_session_groups where id = $1::uuid`, id) +
				"|" + groupMembers(t, id)
		}
		before := snapshot(t)
		for _, refused := range []struct {
			field string
			forms []string
		}{
			{"name", loneCRForms("Edited crew " + version)},
			{"add", loneCRForms("crew-" + version + "-added")},
			{"remove", loneCRForms(first)},
		} {
			for _, sent := range refused.forms {
				var value any = sent
				if refused.field != "name" {
					value = []string{sent}
				}
				expectRefusal(t, fmt.Sprintf("%s %q", refused.field, sent), edit(map[string]any{refused.field: value}),
					http.StatusBadRequest, "SESSION_GROUP_INPUT")
				if after := snapshot(t); after != before {
					t.Fatalf("the refused %s %q moved the group from %q to %q", refused.field, sent, before, after)
				}
			}
		}
		added := "crew-" + version + "-added"
		wantStatus(t, "the edit", edit(map[string]any{"name": "Edited crew " + version, "add": []string{added}, "remove": []string{first}}), http.StatusOK)
		if name, members := groupName(t, id), groupMembers(t, id); name != "Edited crew "+version || members != added+"|"+kept {
			t.Errorf("the edit left the group named %q holding %q", name, members)
		}
		names := lineEndingForms("Renamed crew " + version)
		for index, sent := range lineEndingForms(added) {
			wantStatus(t, fmt.Sprintf("the add of %q", sent), edit(map[string]any{"add": []string{sent}}), http.StatusOK)
			if held := countRows(t, database, `select count(*) from delivery_session_group_members where group_id = $1::uuid and session_id = $2`, id, sent); held != 1 {
				t.Errorf("the add of %q stored %d members under that exact id, want 1", sent, held)
			}
			wantStatus(t, fmt.Sprintf("the rename and remove of %q", sent),
				edit(map[string]any{"name": names[index], "remove": []string{sent}}), http.StatusOK)
			if name := groupName(t, id); name != names[index] {
				t.Errorf("the renamed group is stored as %q, want %q as sent", name, names[index])
			}
			if held := countRows(t, database, `select count(*) from delivery_session_group_members where group_id = $1::uuid and session_id = $2`, id, sent); held != 0 {
				t.Errorf("the remove of %q left %d members under that exact id, want none", sent, held)
			}
		}
	}
	deploy := func(t *testing.T, prefix string) {
		// The App reads no acme/lone-cr, so the route cannot prove the commit absent and records
		// the deploy (recordDeploy).
		version := versionOf(prefix)
		program, address, fingerprint := "lone-cr-"+version, "https://deploys.example/runs/"+version, "config-"+version
		record := func(program, address, fingerprint string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, prefix+"/deploys", map[string]any{
				"repo": "acme/lone-cr", "program": program, "commit": afterMergeC1, "url": address, "config_fingerprint": fingerprint,
			}, "alice")
		}
		deploys := func(t *testing.T) int64 {
			t.Helper()
			return countRows(t, database, `select count(*) from deploys where repo = 'acme/lone-cr' and program like $1`, program+"%")
		}
		for _, sent := range loneCRForms(address) {
			expectRefusal(t, fmt.Sprintf("the url %q", sent), record(program, sent, fingerprint), http.StatusBadRequest, "DEPLOY_INPUT")
		}
		for _, sent := range loneCRForms(fingerprint) {
			expectRefusal(t, fmt.Sprintf("the config_fingerprint %q", sent), record(program, address, sent), http.StatusBadRequest, "DEPLOY_INPUT")
		}
		if recorded := deploys(t); recorded != 0 {
			t.Fatalf("the refused deploys stored %d deploys, want none", recorded)
		}
		addresses, fingerprints := append([]string{address}, lineEndingForms(address)...), append([]string{fingerprint}, lineEndingForms(fingerprint)...)
		for index := range addresses {
			named := fmt.Sprintf("%s-%d", program, index)
			wantStatus(t, fmt.Sprintf("the deploy at %q of %q", addresses[index], fingerprints[index]),
				record(named, addresses[index], fingerprints[index]), http.StatusCreated)
			kept := stored(t, "the deploy's url and config_fingerprint",
				`select url || '|' || config_fingerprint from deploys where repo = 'acme/lone-cr' and program = $1`, named)
			if want := addresses[index] + "|" + fingerprints[index]; kept != want {
				t.Errorf("the deploy is stored with %q, want %q as sent", kept, want)
			}
		}
	}
	settings := func(t *testing.T, prefix string) {
		texts := map[string]string{
			"deploy_workflow_path": "deploy.yaml", "pr_checks_workflow_path": "checks.yaml",
			"production_apply_step_name": "apply step", "staging_e2e_job_name": "e2e job",
			"staging_apply_job_name": "staging apply", "pr_checks_rollup_job_name": "rollup job",
		}
		lists := map[string]string{"production_job_names": "release job", "population_authors": "author", "excluded_repos": "acme/old"}
		body := func(field, value string) map[string]any {
			sent := map[string]any{"deploy_repo": "acme/widgets"}
			for column, text := range texts {
				sent[column] = text
			}
			for column, text := range lists {
				sent[column] = []string{text}
			}
			if _, list := lists[field]; list {
				sent[field] = []string{value}
			} else if field != "" {
				sent[field] = value
			}
			return sent
		}
		put := func(body map[string]any) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPut, prefix+"/settings/delivery", body, "alice")
		}
		row := func(t *testing.T) string {
			t.Helper()
			return stored(t, "the delivery settings", `select coalesce((select to_jsonb(d)::text from delivery_settings d), '')`)
		}
		before := row(t)
		for _, values := range []map[string]string{texts, lists} {
			for field, value := range values {
				for _, sent := range loneCRForms(value) {
					expectRefusal(t, fmt.Sprintf("%s %q", field, sent), put(body(field, sent)), http.StatusBadRequest, "DELIVERY_SETTINGS_INPUT")
					if after := row(t); after != before {
						t.Fatalf("the refused %s %q changed the delivery settings from %s to %s", field, sent, before, after)
					}
				}
			}
		}
		wantStatus(t, "the settings", put(body("", "")), http.StatusOK)
		for _, values := range []map[string]string{texts, lists} {
			for field, value := range values {
				for _, sent := range lineEndingForms(value) {
					wantStatus(t, fmt.Sprintf("%s %q", field, sent), put(body(field, sent)), http.StatusOK)
					if kept := stored(t, field, `select array_to_string(array[`+field+`]::text[], '|') from delivery_settings`); kept != sent {
						t.Errorf("%s %q is stored as %q, want it as sent", field, sent, kept)
					}
				}
			}
		}
	}
	broadcast := func(t *testing.T, prefix string) {
		gone := "gone-" + versionOf(prefix)
		send := func(key, body, session string) *httptest.ResponseRecorder {
			return keyedRequest(t, handler, http.MethodPost, prefix+"/broadcasts", map[string]any{
				"body": body, "delivery": "btw", "session_ids": []string{"s1", session},
			}, "alice", key)
		}
		beforeEvents := countRows(t, database, `select count(*) from events`)
		for index, sent := range loneCRForms(gone) {
			key, body := uuid.NewString(), fmt.Sprintf("Refused send %d to %s.", index, gone)
			expectRefusal(t, fmt.Sprintf("a send to %q", sent), send(key, body, sent), http.StatusBadRequest, "BROADCAST_INPUT")
			if countRows(t, database, `select count(*) from broadcasts where body = $1`, body) != 0 ||
				countRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and recovery is not null`, key) != 0 {
				t.Fatalf("the refused send to %q stored a broadcast or a recovery point", sent)
			}
			if countRows(t, database, `select count(*) from events`) != beforeEvents {
				t.Fatalf("the refused send to %q appended an event", sent)
			}
		}
		for index, sent := range append([]string{gone}, lineEndingForms(gone)...) {
			key := uuid.NewString()
			id := idOf(t, wantStatus(t, fmt.Sprintf("a send to %q", sent), send(key, fmt.Sprintf("Ship it, %d.", index), sent), http.StatusCreated))
			awaitBroadcastDeliveries(t, handler, id)
			if excluded := stored(t, "the key's recovery point",
				`select recovery->'excluded'->0->>'session_id' from request_keys where idempotency_key = $1`, key); excluded != sent {
				t.Errorf("the send's recovery point excludes %q, want %q as sent", excluded, sent)
			}
		}
	}
	markers := func(t *testing.T, field string) {
		key := issue(t)
		write := func(marker string) *httptest.ResponseRecorder {
			if field == "dismissed" {
				return dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]any{"dismissed": []string{marker}}, "alice")
			}
			return dispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/issue/"+key, map[string]any{"pinned_items": []string{marker}}, "alice")
		}
		beforeEvents := countRows(t, database, `select count(*) from events`)
		for _, sent := range loneCRForms("item-" + field) {
			expectRefusal(t, fmt.Sprintf("%s %q", field, sent), write(sent), http.StatusBadRequest, "INVALID_STATE")
			if rows := countRows(t, database, `select count(*) from user_issue_state where issue_key = $1 and dismissed <> '[]'::jsonb`, key); rows != 0 {
				t.Fatalf("the refused %s %q stored the issue's state", field, sent)
			}
			if countRows(t, database, `select count(*) from events`) != beforeEvents {
				t.Fatalf("the refused %s %q appended an event", field, sent)
			}
		}
		for _, sent := range append([]string{"item-" + field}, lineEndingForms("item-"+field)...) {
			wantStatus(t, fmt.Sprintf("%s %q", field, sent), write(sent), http.StatusOK)
			if kept := stored(t, "the issue's first marker", `select dismissed->>0 from user_issue_state where issue_key = $1`, key); kept != sent {
				t.Errorf("%s %q is stored as %q, want it as sent", field, sent, kept)
			}
		}
	}

	for _, entry := range []struct {
		name, at string
		write    func(t *testing.T, at string)
	}{
		{"POST /api/v1/issues/{key}/artifacts as JSON: name", "", func(t *testing.T, _ string) { upload("/api/v1", "issues", false)(t) }},
		{"POST /api/v2/issues/{key}/artifacts as JSON: name", "", func(t *testing.T, _ string) { upload("/api/v2", "issues", false)(t) }},
		{"POST /api/v1/issues/{key}/artifacts as a multipart form: name", "", func(t *testing.T, _ string) { upload("/api/v1", "issues", true)(t) }},
		{"POST /api/v2/issues/{key}/artifacts as a multipart form: name", "", func(t *testing.T, _ string) { upload("/api/v2", "issues", true)(t) }},
		{"POST /api/v1/projects/{key}/artifacts as JSON: name", "", func(t *testing.T, _ string) { upload("/api/v1", "projects", false)(t) }},
		{"POST /api/v2/projects/{key}/artifacts as JSON: name", "", func(t *testing.T, _ string) { upload("/api/v2", "projects", false)(t) }},
		{"POST /api/v1/projects/{key}/artifacts as a multipart form: name", "", func(t *testing.T, _ string) { upload("/api/v1", "projects", true)(t) }},
		{"POST /api/v2/projects/{key}/artifacts as a multipart form: name", "", func(t *testing.T, _ string) { upload("/api/v2", "projects", true)(t) }},
		{"POST /api/v1/agents/{session_id}/artifacts as JSON: name", "", func(t *testing.T, _ string) { upload("/api/v1", "agents", false)(t) }},
		{"POST /api/v2/agents/{session_id}/artifacts as JSON: name", "", func(t *testing.T, _ string) { upload("/api/v2", "agents", false)(t) }},
		{"POST /api/v1/agents/{session_id}/artifacts as a multipart form: name", "", func(t *testing.T, _ string) { upload("/api/v1", "agents", true)(t) }},
		{"POST /api/v2/agents/{session_id}/artifacts as a multipart form: name", "", func(t *testing.T, _ string) { upload("/api/v2", "agents", true)(t) }},
		{"PATCH /api/v1/artifacts/{id}: name", "/api/v1", rename},
		{"PATCH /api/v2/artifacts/{id}: name", "/api/v2", rename},
		{"POST /api/v1/delivery/session-groups: name and sessions", "/api/v1/delivery/session-groups", groupCreate},
		{"POST /api/v2/session-groups: name and sessions", "/api/v2/session-groups", groupCreate},
		{"PATCH /api/v1/delivery/session-groups/{id}: name, add and remove", "/api/v1/delivery/session-groups", groupUpdate},
		{"PATCH /api/v2/session-groups/{id}: name, add and remove", "/api/v2/session-groups", groupUpdate},
		{"POST /api/v1/deploys: url and config_fingerprint", "/api/v1", deploy},
		{"POST /api/v2/deploys: url and config_fingerprint", "/api/v2", deploy},
		{"PUT /api/v1/settings/delivery: paths, job names, authors and excluded repositories", "/api/v1", settings},
		{"PUT /api/v2/settings/delivery: paths, job names, authors and excluded repositories", "/api/v2", settings},
		{"POST /api/v1/broadcasts: session_ids", "/api/v1", broadcast},
		{"POST /api/v2/broadcasts: session_ids", "/api/v2", broadcast},
		{"PUT /api/v1/me/issues/{key}/state: dismissed", "dismissed", markers},
		{"PATCH /api/v2/me/marks/issue/{id}: pinned_items", "pinned_items", markers},
	} {
		t.Run(entry.name, func(t *testing.T) { entry.write(t, entry.at) })
	}
}

// A Stop's turn (400 INTERRUPT_INPUT), a design gate's document (400 INVALID_ISSUE) and a project
// controller's session (400 INVALID_PROJECT) refuse a lone carriage return inside them, before
// them or after them, and store nothing: no message.withdrawn event, no design gate row, and no
// change of the controller or project.controller_changed event. The same write with no carriage
// return is stored, and so is one with a line feed or a CR LF, as before, with its bytes as sent.
// Each runs through /api/v1 and /api/v2.
func TestSessionAndGateIdentifierWritesRefuseALoneCR(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	listener := newQueueingListener(t, map[string]fakeSession{
		interruptTestSession: {title: "stop target", capabilities: []string{"steer"}},
	})
	rig := newControllerAPIRig(t, testServerOptions{agentStream: stream, envoyURL: listener.url})
	handler, database := rig.handler, rig.database
	stored := func(t *testing.T, what, query string, args ...any) string {
		t.Helper()
		return storedText(t, database, what, query, args...)
	}
	projects := 0
	issue := func(t *testing.T) (key, primary string) {
		t.Helper()
		projects++
		created := createInteractionIssue(t, handler, fmt.Sprintf("CG%c%c", 'A'+projects/26, 'A'+projects%26), "A gate's identifiers", "A spec\n")
		return created.Key, created.PrimaryArtifactID
	}

	stop := func(t *testing.T, prefix string) {
		interrupt := func(turn string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, prefix+interruptTestPath, agentInterruptInput{TurnID: turn}, "alice")
		}
		withdrawn := func(t *testing.T, message string) int64 {
			t.Helper()
			return countRows(t, database, `select count(*) from events where type = 'message.withdrawn' and payload->>'message_id' = $1`, message)
		}
		message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
		setStopped(t, stream, interruptTestSession, message.ID)
		for _, sent := range loneCRForms("turn-plain") {
			expectRefusal(t, fmt.Sprintf("the turn %q", sent), interrupt(sent), http.StatusBadRequest, "INTERRUPT_INPUT")
			if withdrawn(t, message.ID) != 0 {
				t.Fatalf("the refused turn %q withdrew the message", sent)
			}
		}
		for index, sent := range append([]string{"turn-plain"}, lineEndingForms("turn-plain")...) {
			if index > 0 {
				message = sendWithdrawalMessage(t, handler, "", interruptTestSession)
				setStopped(t, stream, interruptTestSession, message.ID)
			}
			wantStatus(t, fmt.Sprintf("the turn %q", sent), interrupt(sent), http.StatusOK)
			if turn := stored(t, "the withdrawal's turn", `
				select payload->>'turn_id' from events where type = 'message.withdrawn' and payload->>'message_id' = $1
			`, message.ID); turn != sent {
				t.Errorf("the withdrawal names the turn %q, want %q as sent", turn, sent)
			}
		}
	}
	gate := func(t *testing.T, prefix string) {
		key, primary := issue(t)
		publish := func(document string) *httptest.ResponseRecorder {
			gates := []map[string]any{{"step": model.GatedStepSpec, "artifact_id": document}}
			if prefix == "/api/v1" {
				return publishDesignGatesResponse(t, handler, key, map[string]any{"gates": gates, "actor": sessionActor()})
			}
			return dispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+key, map[string]any{"design_gates": gates}, "alice")
		}
		beforeEvents := countRows(t, database, `select count(*) from events where issue_key = $1`, key)
		for _, sent := range loneCRForms(primary) {
			expectRefusal(t, fmt.Sprintf("the gate's document %q", sent), publish(sent), http.StatusBadRequest, "INVALID_ISSUE")
			if rows := countRows(t, database, `select count(*) from design_gates where issue = $1`, key); rows != 0 {
				t.Fatalf("the refused gate's document %q stored %d design gates, want none", sent, rows)
			}
			if countRows(t, database, `select count(*) from events where issue_key = $1`, key) != beforeEvents {
				t.Fatalf("the refused gate's document %q appended an event", sent)
			}
		}
		for _, sent := range append([]string{primary}, lineEndingForms(primary)...) {
			wantStatus(t, fmt.Sprintf("the gate's document %q", sent), publish(sent), http.StatusOK)
			if document := stored(t, "the gate's document", `select artifact_id from design_gates where issue = $1 and step = $2`,
				key, model.GatedStepSpec); document != sent {
				t.Errorf("the gate's document is stored as %q, want %q as sent", document, sent)
			}
		}
	}
	controller := func(t *testing.T, prefix string) {
		project := map[string]string{"/api/v1": brokerTestProject, "/api/v2": otherControllerProject}[prefix]
		path := prefix + "/projects/" + project + "/controller"
		revision := int64(0)
		publish := func(session string) *httptest.ResponseRecorder {
			revision++
			return rig.send(t, "daemon-"+project, http.MethodPut, path, map[string]any{"session": session, "revision": revision})
		}
		row := func(t *testing.T) string {
			t.Helper()
			return stored(t, "the controller", `
				select coalesce((select coalesce(session, '') || '|' || coalesce(published_session, '') from project_controllers where project_key = $1), '')
			`, project)
		}
		changes := func(t *testing.T) int64 {
			t.Helper()
			return countRows(t, database, `select count(*) from events where project_key = $1 and type = 'project.controller_changed'`, project)
		}
		before, changed := row(t), changes(t)
		for _, sent := range loneCRForms("controller-plain") {
			expectRefusal(t, fmt.Sprintf("the session %q", sent), publish(sent), http.StatusBadRequest, "INVALID_PROJECT")
			if after := row(t); after != before || changes(t) != changed {
				t.Fatalf("the refused session %q moved the controller from %q to %q or appended a change", sent, before, after)
			}
		}
		for _, sent := range append([]string{"controller-plain"}, lineEndingForms("controller-plain")...) {
			wantStatus(t, fmt.Sprintf("the session %q", sent), publish(sent), http.StatusOK)
			if after := row(t); after != sent+"|"+sent {
				t.Errorf("the controller is stored as %q, want %q as sent", after, sent)
			}
			if event := stored(t, "the change event's session", `
				select payload->>'session' from events where project_key = $1 and type = 'project.controller_changed'
				order by id desc limit 1`, project); event != sent {
				t.Errorf("the change event names the session %q, want %q as sent", event, sent)
			}
		}
	}

	for _, entry := range []struct {
		name, at string
		write    func(t *testing.T, at string)
	}{
		{"POST /api/v1/agents/{session_id}/interrupts: turn_id", "/api/v1", stop},
		{"POST /api/v2/agents/{session_id}/interrupts: turn_id", "/api/v2", stop},
		{"PUT /api/v1/issues/{key}/design-gates: artifact_id", "/api/v1", gate},
		{"PATCH /api/v2/issues/{key}: design_gates' artifact_id", "/api/v2", gate},
		{"PUT /api/v1/projects/{key}/controller: session", "/api/v1", controller},
		{"PUT /api/v2/projects/{key}/controller: session", "/api/v2", controller},
	} {
		t.Run(entry.name, func(t *testing.T) { entry.write(t, entry.at) })
	}
}
