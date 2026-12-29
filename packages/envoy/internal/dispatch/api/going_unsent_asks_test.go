package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestAnAnswersLinkAndAPlanReadTheAsksTheyName(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	type asked struct {
		ID       string `json:"id"`
		IssueKey string `json:"issue_key"`
		Question string `json:"question"`
	}
	asks := map[string]asked{}
	for _, project := range []string{brokerTestProject, privateTestProject} {
		issue := rig.issue(t, project, "The tents of "+project, nil)
		response := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which tents does " + project + " take?"})
		requireTaken(t, "ask on "+issue, response, http.StatusCreated)
		asks[project] = decodeBody[asked](t, response)
	}
	rig.makePrivate(t)
	for reader, sees := range map[string][]string{
		brokerTestPerson: {brokerTestProject, privateTestProject},
		unlistedPerson:   {brokerTestProject},
	} {
		actor := model.Actor{Kind: "user", ID: reader, Credential: personCredential, Proven: true}
		viewer, err := rig.served.viewerOf(t.Context(), actor)
		if err != nil {
			t.Fatalf("read what %s may see: %v", reader, err)
		}
		items := &goingAnswerItems{ctx: withHeldViewer(t.Context(), viewer), q: rig.database.Pool,
			reader: refs.VisibilityArg(actor), sees: access.VisibilityArgument(viewer)}
		public := asks[brokerTestProject]
		if written, found := items.ItemText("ask", public.IssueKey, public.ID); items.err != nil || !found || written != public.Question {
			t.Errorf("a link of %s to the ask on %s reads %q, %t, %v, want its question", reader, public.IssueKey, written, found, items.err)
		}
		if written, found := items.ItemText("ask", public.IssueKey, missingResult); items.err != nil || found {
			t.Errorf("a link of %s to an ask that does not exist reads %q, %t, %v, want none", reader, written, found, items.err)
		}
		plan, err := rig.served.goingPlanReader(t.Context(), rig.database.Pool, actor)
		if err != nil {
			t.Fatalf("read a plan as %s: %v", reader, err)
		}
		for project, ask := range asks {
			visible := slices.Contains(sees, project)
			for _, ref := range []string{ask.ID, strings.ToUpper(ask.ID), ask.ID[:8]} {
				named, err := plan.ask(t.Context(), ref)
				if visible {
					if err != nil || named.ID != ask.ID || named.IssueKey == nil || *named.IssueKey != ask.IssueKey {
						t.Errorf("a plan of %s names ask %s as %+v, %v, want %s on %s", reader, ref, named, err, ask.ID, ask.IssueKey)
					}
					continue
				}
				var refusal goingplan.Refusal
				if !errors.As(err, &refusal) || named.ID != "" {
					t.Errorf("a plan of %s names the hidden ask %s as %+v, %v, want the refusal of a missing target", reader, ref, named, err)
				}
			}
		}
	}
}
