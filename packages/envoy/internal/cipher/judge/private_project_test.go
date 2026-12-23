// packages/envoy/internal/cipher/judge/private_project_test.go
// The judge's project check: a secret of a private project, or of a project Dispatch does not
// hold, is left to a person, and an untagged request is judged as it was before the check existed.
package judge

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestTheJudgeLeavesAPrivateProjectsSecretToItsPerson: a request for a secret whose
// dispatch-project tag names a private project, or a project Dispatch does not hold, stops at the
// project check and is handed to its person: no refusal, since a person may decide it. The model
// is never asked and Dispatch is never read. A project whose state could not be read hands the
// request over too: the judge fails closed.
func TestTheJudgeLeavesAPrivateProjectsSecretToItsPerson(t *testing.T) {
	for _, c := range []struct {
		name, wantDetail string
		machine          func(*fakeRequests)
	}{
		{"a private project's secret", "belongs to a private project", func(f *fakeRequests) { f.private = true }},
		{"a project whose state could not be read", "could not be read", func(f *fakeRequests) { f.projectErr = errors.New("dispatch answered 503") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, verdictReply(Grant, "yes")), newRequests()
			c.machine(machine)
			New(t.Context(), testOptions(t, dispatch, model, machine)).consider(t.Context(), pending())

			row := theOneRow(t, machine)
			if got := failedCheck(t, row); got != checkProject {
				t.Fatalf("the row names %q as the check that failed; want %q: the judge decided a private project's secret", got, checkProject)
			}
			if detail := failedDetail(t, row); !strings.Contains(detail, testSecret) || !strings.Contains(detail, c.wantDetail) {
				t.Errorf("the project check reads %q; want it to name %s and say %q", detail, testSecret, c.wantDetail)
			}
			if row["asked"] != false || model.asked() != 0 {
				t.Errorf("the row reads asked %v, and the model got %d requests; want a hand-over the model was never asked for", row["asked"], model.asked())
			}
			if denied, _ := machine.refused(); len(denied) != 0 {
				t.Errorf("the judge refused the request (%v); want it handed to its person, who may decide it", denied)
			}
			if len(dispatch.got()) != 0 {
				t.Errorf("Dispatch got %v; want no read: the project check stops the run before the issue", dispatch.got())
			}
			if got := machine.projectsAsked(); !slices.Equal(got, []string{testSecret}) {
				t.Errorf("the judge asked the project of %v; want %s alone", got, testSecret)
			}
			if got := machine.reasonsAsked(); !slices.Equal(got, []string{pending().Reason}) {
				t.Errorf("the judge asked the project with reasons %q; want the request's own signed reason, whose issue keys can make it a private project's", got)
			}
		})
	}
}
