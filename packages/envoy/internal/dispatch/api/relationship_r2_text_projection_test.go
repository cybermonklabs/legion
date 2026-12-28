package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	textVisibleProject = "TEXTOPEN"
	textHiddenProject  = "TEXTHIDE"
	textAbsentProject  = "TEXTNONE"
)

type textProjectionRig struct {
	accessFixture
	served          *server
	visible, hidden string
}

func newTextProjectionRig(t *testing.T) textProjectionRig {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	for email, kind := range map[string]string{accessOwner: "full", accessFull: "full", accessRestricted: "restricted"} {
		seedMember(t, database, deps, email, kind, "")
	}
	rig := textProjectionRig{accessFixture: accessFixture{handler: handler, database: database, deps: deps}, served: served}
	rig.visible, rig.hidden = rig.project(t, textVisibleProject), rig.project(t, textHiddenProject)
	wantStatus(t, "list the limited member on the visible project", rig.send(t, http.MethodPut,
		"/api/v2/projects/"+textVisibleProject+"/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	return rig
}

func (rig textProjectionRig) read(login, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(displayTreesHeader, "1")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

func (rig textProjectionRig) patch(t *testing.T, login, target string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the write %v: %v", body, err)
	}
	request := httptest.NewRequest(http.MethodPatch, target, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(displayTreesHeader, "1")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

func requireTextAt(t *testing.T, what string, response *httptest.ResponseRecorder, path, want string) {
	t.Helper()
	raw, held := valueAt(t, response, path)
	var got string
	if !held || json.Unmarshal(raw, &got) != nil {
		t.Fatalf("%s: the answer holds no text at %s: %s", what, path, response.Body)
	}
	if got != want {
		t.Errorf("%s: %s is %q, want %q", what, path, got, want)
	}
}

func TestAHiddenReferenceIsBlankedWithoutReshapingItsMarkdown(t *testing.T) {
	t.Parallel()
	hidden := map[string]bool{"HID-1": true, "HID-2": true, "HIDP" + projectAloneSuffix: true}
	for _, row := range []struct{ name, text, want string }{
		{"a key between words", "failed beside HID-1 and OPEN-1", "failed beside and OPEN-1"},
		{"a key in a path", "acme/HID-1", "acme/"},
		{"a key at the start", "HID-1 blocks OPEN-1", "blocks OPEN-1"},
		{"a key at the end", "blocked by HID-1", "blocked by"},
		{"two keys at the end", "blocked by HID-1 HID-2", "blocked by"},
		{"a key alone", "HID-1", ""},
		{"a longer number", "HID-12 stays", "HID-12 stays"},
		{"an address before a full stop", "Read dispatch://HID-1/spec. Then wait.", "Read . Then wait."},
		{"an address in parentheses", "Read it (dispatch://HID-1/spec).", "Read it ()."},
		{"a link's address", "Read [the plan](dispatch://HID-1/spec) now.", "Read [the plan]() now."},
		{"an address of a visible issue", "Read dispatch://OPEN-1/spec  now, HID-1 later.", "Read dispatch://OPEN-1/spec  now, later."},
		{"a nested list", "- one HID-1 item\n    - two  items\n    - HID-2 item", "- one item\n    - two  items\n    - item"},
		{"indented code", "Run HID-1 so:\n\n    a  b\n        c", "Run so:\n\n    a  b\n        c"},
		{"a quote's line", "> HID-1\n> next", ">\n> next"},
		{"a hard break", "one HID-1  \ntwo", "one  \ntwo"},
		{"a key in emphasis", "Wait for _HID-1_ today.", "Wait for __ today."},
		{"keys that share an underscore", "_HID-1_HID-2_", "___"},
		{"an address in emphasis", "Wait for _dispatch://HID-1/spec_ today.", "Wait for __ today."},
		{"a hidden project's document", "Read dispatch://HIDP/artifact/handbook now.", "Read now."},
		{"a block of a hidden project's document", "Read dispatch://HIDP/artifact/handbook#b-intro@v2 now.", "Read now."},
		{"an ask on a hidden project's document", "Read dispatch://HIDP/artifact/handbook/ask/one now.", "Read now."},
		{"a hidden project's component", "Owned by dispatch://HIDP/component/api.", "Owned by ."},
		{"a dashboard page of a hidden project's document", "Read " + testServerURL + "/projects/HIDP/documents/handbook?version=2 now.", "Read now."},
		{"a dashboard page of a hidden issue", "Read [it](" + testServerURL + "/issues/HID-1/spec).", "Read [it]()."},
		{"the same page at another address", "Read https://elsewhere.example/projects/HIDP/documents/handbook now.", "Read https://elsewhere.example/projects/HIDP/documents/handbook now."},
		{"a visible project's document", "Read dispatch://OPENP/artifact/handbook now.", "Read dispatch://OPENP/artifact/handbook now."},
		{"lowercase words", "hid-1 and hidp-1 stay", "hid-1 and hidp-1 stay"},
	} {
		if got := readRelationshipText(row.text, testOrigins).without(hidden); got != row.want {
			t.Errorf("%s: %q is blanked to %q, want %q", row.name, row.text, got, row.want)
		}
	}
}

func TestATypedNameOfAHiddenIssueStaysAsTypedAndReadsAsNoIssue(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	rig := newTextProjectionRig(t)
	const priority, hiddenTitle = "typed-names", "Quokka ledger"
	absent := textAbsentProject + strings.TrimPrefix(rig.hidden, textHiddenProject)
	issueTitle := "Waits on " + rig.hidden + " for now"
	for key, title := range map[string]string{rig.hidden: hiddenTitle, rig.visible: issueTitle} {
		wantStatus(t, "title "+key, rig.patch(t, accessOwner, "/api/v1/issues/"+key, map[string]any{"title": title}), http.StatusOK)
	}
	title := "Finish " + rig.hidden + " first"
	description := "First, " + rig.hidden + " lands, then " + absent + ".\n\nSee [the plan](dispatch://" + rig.hidden + "/spec)."
	createTestPriority(t, rig.handler, map[string]any{"id": priority, "title": title, "description": description}, accessOwner)
	rig.makePrivate(t, textHiddenProject)

	requirePriority := func(what string, response *httptest.ResponseRecorder, at string) {
		t.Helper()
		wantStatus(t, what, response, http.StatusOK)
		requireTextAt(t, what, response, at+"title", title)
		requireTextAt(t, what, response, at+"description", description)
		tree, held := valueAt(t, response, at+"description_tree")
		if want := sameShape(t, pmdoc.DisplayJSON(description, pmdoc.DisplayLatest)); !held || string(tree) != string(want) {
			t.Errorf("%s: the description's tree is\n\t%s\nwant the tree of what was typed\n\t%s", what, tree, want)
		}
		if strings.Contains(response.Body.String(), hiddenTitle) {
			t.Errorf("%s adds the hidden issue's title: %s", what, response.Body)
		}
	}
	for _, api := range []struct{ version, list, rows string }{
		{"v1", "/api/v1/priorities", "priorities"},
		{"v2", "/api/v2/priorities?limit=50", "items"},
	} {
		target, row := "/api/"+api.version+"/priorities/"+priority, api.rows+".0."
		listed := rig.read(accessFull, api.list)
		requirePriority("GET "+api.list+" as the outsider", listed, row)
		raw, _ := valueAt(t, listed, row+"description_references")
		var cited []displaymodel.ReferenceTarget
		if err := json.Unmarshal(raw, &cited); err != nil {
			t.Fatalf("GET %s: decode what the description cites %s: %v", api.list, raw, err)
		}
		want := []string{"dispatch://" + rig.hidden, "dispatch://" + absent, "dispatch://" + rig.hidden + "/spec"}
		if len(cited) != len(want) {
			t.Fatalf("GET %s: the description cites %+v, want %q", api.list, cited, want)
		}
		for index, member := range cited {
			if carried := carriedBeyondGone(t, member); member.Ref != want[index] || carried != "" {
				t.Errorf("GET %s: the hover of %s is %+v, want what a name of no issue gets", api.list, want[index], member)
			}
		}

		began := title
		title = "Finish " + rig.hidden + " as the outsider edits it by " + api.version
		requirePriority("PATCH "+target+" over the title read", rig.patch(t, accessFull, target,
			map[string]any{"title": title, "expected": map[string]any{"title": began}}), "")
		began = description
		description += "\n\nThe outsider adds this by " + api.version + "."
		requirePriority("PATCH "+target+" over the description read", rig.patch(t, accessFull, target,
			map[string]any{"description": description, "expected": map[string]any{"description": began}}), "")

		began = title
		title = "Finish " + rig.hidden + " as its owner edits it by " + api.version
		requirePriority("PATCH "+target+" as the owner, while the outsider edits", rig.patch(t, accessOwner, target,
			map[string]any{"title": title}), "")
		stale := rig.patch(t, accessFull, target, map[string]any{"title": "Overwritten", "expected": map[string]any{"title": began}})
		code, message := refusalOf(t, stale)
		refusal := fmt.Sprintf("priority %q was written after this edit began, so nothing was written: its title is now %s",
			priority, priorityChangedQuote(title))
		if stale.Code != http.StatusConflict || code != apicode.PriorityChanged.Name() || message != refusal {
			t.Errorf("PATCH %s over a title the owner replaced answers %d %s %q, want 409 %s %q",
				target, stale.Code, code, message, apicode.PriorityChanged.Name(), refusal)
		}
		requirePriority("GET "+api.list+" after the refused edit", rig.read(accessFull, api.list), row)

		limited := rig.patch(t, accessRestricted, target, map[string]any{"title": "Overwritten", "expected": map[string]any{"title": title}})
		if code, _ := refusalOf(t, limited); limited.Code != http.StatusForbidden || code != apicode.RestrictedMember.Name() {
			t.Errorf("PATCH %s as the limited member answers %d %s, want 403 %s", target, limited.Code, code, apicode.RestrictedMember.Name())
		}
	}

	missingAsHidden := strings.NewReplacer(absent, rig.hidden)
	named := func(path, key string) string { return path + url.QueryEscape("dispatch://"+key) }
	for _, reader := range []struct{ name, login string }{{"the outsider", accessFull}, {"the limited member", accessRestricted}} {
		for _, version := range []string{"v1", "v2"} {
			target := "/api/" + version + "/issues/" + rig.visible
			what := target + " as " + reader.name
			requireTextAt(t, "GET "+what, wantStatus(t, "GET "+what, rig.read(reader.login, target), http.StatusOK), "title", issueTitle)
			issueTitle = "Waits on " + rig.hidden + " as " + reader.name + " edits it by " + version
			requireTextAt(t, "PATCH "+what, wantStatus(t, "PATCH "+what,
				rig.patch(t, reader.login, target, map[string]any{"title": issueTitle}), http.StatusOK), "title", issueTitle)
			list := "/api/" + version + "/issues?project=" + textVisibleProject + "&limit=50"
			listed := wantStatus(t, "GET "+list+" as "+reader.name, rig.read(reader.login, list), http.StatusOK)
			if !strings.Contains(listed.Body.String(), strconv.Quote(issueTitle)) || strings.Contains(listed.Body.String(), hiddenTitle) {
				t.Errorf("GET %s as %s is %s, want the typed title %q and nothing of the issue it names", list, reader.name, listed.Body, issueTitle)
			}
		}
		for _, path := range []string{
			"/api/v1/references?to=", "/api/v2/references?to=", "/api/v1/reference-targets?ref=", "/api/v2/reference-targets?ref=",
		} {
			hidden, missing := rig.read(reader.login, named(path, rig.hidden)), rig.read(reader.login, named(path, absent))
			status := http.StatusNotFound
			if strings.Contains(path, "reference-targets") {
				status = http.StatusOK
				for _, member := range referenceTargetMembers(t, hidden) {
					if carried := carriedBeyondGone(t, member); carried != "" {
						t.Errorf("GET %s as %s resolves the hidden issue: %s", path, reader.name, carried)
					}
				}
			}
			wantStatus(t, "GET "+path+" for the hidden issue as "+reader.name, hidden, status)
			wantStatus(t, "GET "+path+" for the missing issue as "+reader.name, missing, status)
			for _, difference := range answerDifferences(hidden, missing, missingAsHidden) {
				t.Errorf("GET %s as %s: the hidden issue's name %s", path, reader.name, difference)
			}
			leaked := httptest.NewRecorder()
			maps.Copy(leaked.Header(), hidden.Header())
			leaked.Code = hidden.Code
			leaked.Body.WriteString(strings.TrimSuffix(strings.TrimSpace(hidden.Body.String()), "}") + `,"name":` + strconv.Quote(hiddenTitle) + "}")
			if len(answerDifferences(leaked, missing, missingAsHidden)) == 0 {
				t.Errorf("GET %s as %s: the comparison takes an answer that adds the hidden issue's title %q", path, reader.name, hiddenTitle)
			}
		}
	}
	for _, path := range []string{"/api/v1/reference-targets?ref=", "/api/v2/reference-targets?ref="} {
		read := wantStatus(t, "GET "+path+" as the authorized reader", rig.read(accessOwner, named(path, rig.hidden)), http.StatusOK)
		if members := referenceTargetMembers(t, read); len(members) != 1 || members[0].Name != hiddenTitle {
			t.Errorf("GET %s as the authorized reader is %s, want the issue's title %q", path, read.Body, hiddenTitle)
		}
	}
}

func TestDeliveryBlanksHiddenReferencesBesideTypedIssueTitles(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	rig := newTextProjectionRig(t)
	const unlisted, missing = "TEXTAWAY", "no-such-document"
	rig.project(t, unlisted)
	handbook := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, wantStatus(t, "write the private project's document", rig.send(t, http.MethodPost, "/api/v1/projects/"+textHiddenProject+"/artifacts",
		map[string]string{"name": "handbook.md", "content": "# Handbook\n"}, accessOwner), http.StatusCreated)).Artifact.Slug
	document := func(project, slug string) string { return "dispatch://" + project + "/artifact/" + slug }
	dashboard := func(project, slug string) string {
		return testServerURL + "/projects/" + project + "/documents/" + slug
	}
	citations := []struct {
		name, address           string
		hidesFull, hidesLimited bool
	}{
		{"a private project's document", document(textHiddenProject, handbook), true, true},
		{"a private project's missing document", document(textHiddenProject, missing), true, true},
		{"a private project's component", "dispatch://" + textHiddenProject + "/component/api", true, true},
		{"a dashboard page of a private project's document", dashboard(textHiddenProject, handbook), true, true},
		{"a document of an open project that does not list the limited member", document(unlisted, handbook), false, true},
		{"a dashboard page of that project's document", dashboard(unlisted, handbook), false, true},
		{"a visible project's missing document", document(textVisibleProject, missing), false, false},
		{"a dashboard page of a visible project's missing document", dashboard(textVisibleProject, missing), false, false},
		{"a document of a project that does not exist", document(textAbsentProject, handbook), false, false},
		{"a dashboard page of a project that does not exist", dashboard(textAbsentProject, handbook), false, false},
		{"a lowercase word shaped like a hidden key", strings.ToLower(rig.hidden), false, false},
	}
	text := "Waits on " + rig.hidden + " for now"
	compute := func() deliveryTimelineWithMeasures {
		answer := deliveryTimelineWithMeasures{
			DeliveryTimelineResponse: delivery.DeliveryTimelineResponse{
				Runs:          []delivery.DeliveryRunView{{PRs: []delivery.DeliveryShippedPRView{{Title: text}}}},
				IssueTitles:   map[string]string{rig.visible: text},
				SessionGroups: []delivery.SessionGroup{{Name: text}},
				SessionTitles: map[string]string{"session": text},
				Freshness:     delivery.DeliveryFreshnessView{LastError: new(text)},
			},
			Measures: deliveryMeasuresResponse{
				UnownedP0: []delivery.UnownedIssue{{Key: rig.visible, Title: text}},
				Freshness: delivery.DeliveryFreshnessView{LastError: new(text)},
			},
		}
		for _, citation := range citations {
			answer.PRs = append(answer.PRs, delivery.DeliveryPRView{
				Title: "Read " + citation.address + " now.", IssueTitle: new(text), PriorityFrom: new(rig.hidden),
			})
		}
		return answer
	}
	rig.makePrivate(t, textHiddenProject)
	served, shared := directServer(rig.deps), compute()
	for _, login := range []string{accessFull, accessRestricted, accessOwner, accessFull} {
		viewer, err := rig.served.viewerAt(t.Context(), model.BrowserActor(login))
		if err != nil {
			t.Fatalf("read what %s sees: %v", login, err)
		}
		ctx := withHeldViewer(t.Context(), viewer)
		shown, err := served.projectDeliveryTimeline(ctx, shared)
		if err != nil {
			t.Fatal(err)
		}
		for index, citation := range citations {
			want, pull := shared.PRs[index].Title, shown.PRs[index]
			if login == accessFull && citation.hidesFull || login == accessRestricted && citation.hidesLimited {
				want = "Read now."
			}
			if pull.Title != want {
				t.Errorf("%s reads a pull request's title that names %s as %q, want %q", login, citation.name, pull.Title, want)
			}
			if pull.IssueTitle == nil || *pull.IssueTitle != text {
				t.Errorf("%s reads the pull request's issue as %v, want its title as typed %q", login, pull.IssueTitle, text)
			}
			if (pull.PriorityFrom != nil) != (login == accessOwner) {
				t.Errorf("%s reads the issue the priority comes from as %v, want it for the authorized reader alone", login, pull.PriorityFrom)
			}
		}
		frame, err := served.projectDeliveryFrame(ctx, queuedDeliveryFrame{wire: DeliveryLiveFreshness{Freshness: shared.Freshness}})
		if err != nil {
			t.Fatal(err)
		}
		want := "Waits on for now"
		if login == accessOwner {
			want = text
		}
		for what, got := range map[string]string{
			"a shipped pull request's title": shown.Runs[0].PRs[0].Title,
			"a session group's name":         shown.SessionGroups[0].Name,
			"a session's title":              shown.SessionTitles["session"],
		} {
			if got != want {
				t.Errorf("%s reads %s as %q, want %q", login, what, got, want)
			}
		}
		if login != accessOwner {
			want = scopedDeliveryFreshnessError
		}
		for what, got := range map[string]string{
			"the timeline's reconcile error":   *shown.Freshness.LastError,
			"the measures' reconcile error":    *shown.Measures.Freshness.LastError,
			"the live frame's reconcile error": *frame.(DeliveryLiveFreshness).Freshness.LastError,
		} {
			if got != want {
				t.Errorf("%s reads %s as %q, want %q", login, what, got, want)
			}
		}
		for what, got := range map[string]string{
			"an issue's title": shown.IssueTitles[rig.visible], "an unowned issue's title": shown.Measures.UnownedP0[0].Title,
		} {
			if got != text {
				t.Errorf("%s reads %s as %q, want it as typed %q", login, what, got, text)
			}
		}
		if !reflect.DeepEqual(shared, compute()) {
			t.Fatalf("the projection for %s changed the shared answer: %+v", login, shared)
		}
	}
}

func TestReferenceProjectionReadsOnlyForAReaderWithHiddenRows(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	t.Parallel()
	rig := newTextProjectionRig(t)
	written := rig.hidden + " waits on dispatch://" + textHiddenProject + "/artifact/handbook and " +
		testServerURL + "/projects/" + textHiddenProject + "/documents/handbook today."
	project := func() (string, []relationshipOwnerStatement) {
		t.Helper()
		viewer, err := rig.served.viewerAt(t.Context(), model.BrowserActor(accessFull))
		if err != nil {
			t.Fatalf("read what %s sees: %v", accessFull, err)
		}
		shown := written
		var statements []relationshipOwnerStatement
		q := relationshipOwnerReadQueryer{Queryer: rig.database.Pool, statements: &statements}
		if err := directServer(rig.deps).projectRelationshipText(withHeldViewer(t.Context(), viewer), q, &shown); err != nil {
			t.Fatal(err)
		}
		return shown, statements
	}
	if shown, statements := project(); shown != written || len(statements) != 0 {
		t.Errorf("with every project public the text is %q after the statements %+v, want %q and none", shown, statements, written)
	}
	rig.makePrivate(t, textHiddenProject)
	declared := relationshipDeclaredOwnerReads(t, rig.database).issueKeys
	if shown, statements := project(); shown != "waits on and today." || len(statements) != 1 || statements[0].sql != declared {
		t.Errorf("with a private project the text is %q after the statements %+v, want %q after the one declared read %q",
			shown, statements, "waits on and today.", declared)
	}
}
