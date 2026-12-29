package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		want := "Waits on for now"
		if login == accessOwner {
			want = text
		}
		for what, got := range map[string]string{
			"a shipped pull request's title": shown.Runs[0].PRs[0].Title,
			"a session group's name":         shown.SessionGroups[0].Name,
			"a session's title":              shown.SessionTitles["session"],
			"the timeline's reconcile error": *shown.Freshness.LastError,
			"the measures' reconcile error":  *shown.Measures.Freshness.LastError,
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
