//go:build testhooks

package graph_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func TestTheReferencesReadNamesWhereInTheIssueEachLinkEnds(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReasoningRig(t)
	commented := rig.Post("/comments", map[string]any{"body": "The second region costs twice as much."}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment: status=%d body=%s", commented.Code, commented.Body.String())
	}
	comment := "dispatch://" + rig.Issue + "/comment/" + apitest.DecodeBody[model.Comment](t, commented).ID
	issue := "dispatch://" + rig.Issue
	want := []string{"part_of " + rig.Invoke(issue, "trade-off", "alice", nil).Address + " at no place named"}
	for _, on := range []string{rig.Spec, rig.Requirement, comment} {
		want = append(want, "part_of "+rig.Invoke(on, "trade-off", "alice", nil).Address+" at "+on)
	}
	notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "notes.md", "The plan before this one.").Artifact
	onRetired := rig.Invoke("dispatch://"+rig.Issue+"/artifact/"+notes.Slug, "trade-off", "alice", nil)
	apitest.RetireTestDocument(t, rig.Database, notes.ID)
	want = append(want, "part_of "+onRetired.Address+" at "+issue)
	rig.Invoke(rig.Spec, "trade-off", "alice", map[string]any{"visibility": graphstore.VisibilityAuthor})
	premortem := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	want = append(want, "part_of "+premortem.Address+" at "+rig.Spec)
	written := rig.Post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "The migration locks the table.", "early_warning": "Writes queue.",
		"prevention": "Build the index concurrently.", "prevented_by": rig.Check,
	}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write the risk: status=%d body=%s", written.Code, written.Body.String())
	}
	want = append(want, "prevented_by "+apitest.DecodeBody[issues.RiskWrittenForTest](t, written).Address+" at "+rig.Check)
	slices.Sort(want)

	read := apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
		"/api/v2/references?"+url.Values{"to": {issue}, "within": {"true"}, "kind": {"prevented_by,part_of"}}.Encode(), nil, "bob")
	if read.Code != http.StatusOK {
		t.Fatalf("read: status=%d body=%s", read.Code, read.Body.String())
	}
	page := apitest.DecodeBody[struct {
		Items []struct {
			model.GraphEdge
			At *model.GraphNode `json:"at"`
		} `json:"items"`
		Total int `json:"total"`
	}](t, read)
	got := make([]string, len(page.Items))
	for index, edge := range page.Items {
		at := "no place named"
		if edge.At != nil {
			at = edge.At.Ref
		}
		got[index] = edge.Kind + " " + edge.Node.Ref + " at " + at
	}
	slices.Sort(got)
	if !slices.Equal(got, want) || page.Total != len(want) {
		t.Errorf("bob reads %d links:\n%s\nwant %d:\n%s", page.Total, strings.Join(got, "\n"), len(want), strings.Join(want, "\n"))
	}

	for query, names := range map[string]string{
		"":                                    "prevented_by,part_of",
		"&kind=part_of&dependency_kind=build": "dependency_kind",
	} {
		refused := apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
			"/api/v2/references?"+url.Values{"to": {issue}, "within": {"true"}}.Encode()+query, nil, "bob")
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "INVALID_REFERENCE") ||
			!strings.Contains(refused.Body.String(), names) {
			t.Errorf("a read with %q: status=%d body=%s, want 400 INVALID_REFERENCE that names %s", query, refused.Code, refused.Body.String(), names)
		}
	}
}
