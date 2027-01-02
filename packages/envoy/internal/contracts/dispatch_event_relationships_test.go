package contracts

import (
	"encoding/json"
	"testing"
)

// TestTheEventRoutesHideTheIssuesOfOtherProjectsAlone: what an event names of a project that the reader does not see goes, in the
// stored order of the rest. What has no project stays, as the marks of a cut do, and no other kind of event is read at all.
func TestTheEventRoutesHideTheIssuesOfOtherProjectsAlone(t *testing.T) {
	t.Parallel()
	for name, event := range map[string]struct{ kind, stored, shown string }{
		"an issue": {"issue.updated",
			`{"title":"Work","blocked_by":["PRIV-1","PUB-2"],"references_changed":[{"kind":"issue","id":"PRIV-1"},{"kind":"ask","id":"a"}],"references_changed_truncated":true,"id":"1"}`,
			`{"title":"Work","blocked_by":["PUB-2"],"references_changed":[{"kind":"ask","id":"a"}],"references_changed_truncated":true,"id":"1"}`},
		"a move of a pull request to an issue of another project": {"issue.pull_request_attribution_changed",
			`{"repo":"acme/gadgets","number":7,"from":"PUB-1","to":"PRIV-1","source":"title_body","reason":"PRIV-1 mentioned in the title"}`,
			`{"repo":"acme/gadgets","number":7,"from":"PUB-1","to":null,"source":"title_body"}`},
		"a move of a pull request from an issue of another project": {"issue.pull_request_attribution_changed",
			`{"repo":"acme/gadgets","number":7,"from":"PRIV-1","to":"PUB-1","source":"branch","reason":"the head branch fix/priv-1-pub-1"}`,
			`{"repo":"acme/gadgets","number":7,"from":null,"to":"PUB-1","source":"branch"}`},
		"a check result": {"result.recorded",
			`{"result_id":"r","issue":"PRIV-1","check_issue":"PUB-1","check_artifact_id":"d","check_block_id":"unit","check_version":3,"when":"before_merge","verdict":"fail","role":"tester","commit_sha":"c","request_id":"step/s","attempt_id":"step/s/PUB-1/unit/1","ran":false}`,
			`{"result_id":"r","check_issue":"PUB-1","check_artifact_id":"d","check_block_id":"unit","check_version":3,"when":"before_merge"}`},
		"a check result with a member that no reader's rule names": {"result.recorded",
			`{"result_id":"r","issue":"PRIV-1","check_block_id":"unit","later_member":"Private words"}`, `{"result_id":"r","check_block_id":"unit"}`},
		"a result taken back": {"result.retracted",
			`{"result_id":"r","issue":"PRIV-1","check_block_id":"unit","commit_sha":"c","reason":"Private words"}`, `{"result_id":"r","check_block_id":"unit"}`},
		"a result of the reader's own issue": {"result.recorded", `{"result_id":"r","issue":"PUB-1","verdict":"pass"}`, ""},
		"a comment of a person": {"comment.created",
			`{"author":{"kind":"user","id":"alice"},"references_changed":[{"kind":"issue","id":"PRIV-1"}]}`, ""},
		"a comment of Dispatch": {"comment.created",
			`{"author":{"kind":"system","id":"` + DispatchStatusCommentActor + `"},"references_changed":[{"kind":"issue","id":"PRIV-1"}],"id":"1"}`,
			`{"author":{"kind":"system","id":"` + DispatchStatusCommentActor + `"},"id":"1"}`},
		"a plan": {"plan.recorded",
			`{"tasks":[{"id":"a","child_issue":"PRIV-1"},{"id":"b"}],"issue":"PUB-1"}`, `{"tasks":[{"id":"a"},{"id":"b"}],"issue":"PUB-1"}`},
		"a document": {"artifact.created",
			`{"artifact":{"id":"d","created_by":{"kind":"session","id":"worker","project":"PRIV"},"versions":[]}}`,
			`{"artifact":{"id":"d","created_by":{"kind":"system","id":"dispatch"},"versions":[]}}`},
		"a task of the workflow": {"workflow.task.changed", `{"task":"a","session":"worker"}`, ""},
		"a question": {"ask.opened",
			`{"references_changed":[{"kind":"issue","id":"PRIV-1"}],"author":{"kind":"session","id":"worker","project":"PRIV"}}`, ""},
	} {
		for reader, sees := range map[string]func(string) bool{
			"who sees PUB alone": func(project string) bool { return project == "PUB" },
			"who sees both":      func(string) bool { return true },
		} {
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(event.stored), &payload); err != nil {
				t.Fatal(err)
			}
			want := event.shown
			if reader == "who sees both" {
				want = ""
			}
			shown, err := ProjectableDispatchRelationships(event.kind).Apply(json.RawMessage(event.stored), payload, "PUB", sees, nil)
			if err != nil || string(shown) != want {
				t.Errorf("%s is shown to a reader %s as %s, %v, want %q", name, reader, shown, err, want)
			}
		}
	}
}

func TestAnEventMemberThatDoesNotDecodeIsWithheldFromALimitedReader(t *testing.T) {
	t.Parallel()
	for name, event := range map[string]struct{ kind, stored, shown string }{
		"a reference": {"issue.updated",
			`{"title":"Work","references_changed":["PRIV-1",{"kind":"issue","id":"PRIV-1","ref":7},{"kind":7,"id":"a","issue_key":"PRIV-1"},{"kind":"issue","id":"PUB-2"}]}`,
			`{"title":"Work","references_changed":[{"kind":"issue","id":"PUB-2"}]}`},
		"references that are no list": {"issue.updated", `{"title":"Work","references_changed":{"id":"PRIV-1"}}`, `{"title":"Work"}`},
		"an issue of a list":          {"issue.updated", `{"title":"Work","blocked_by":[{"key":"PRIV-1"},"PUB-2"]}`, `{"title":"Work","blocked_by":["PUB-2"]}`},
		"issues that are no list":     {"issue.updated", `{"title":"Work","blocked_by":"PRIV-1"}`, `{"title":"Work","blocked_by":[]}`},
		"the parent":                  {"issue.updated", `{"title":"Work","parent":{"key":"PRIV-1"}}`, `{"title":"Work","parent":null}`},
		"the cause":                   {"issue.updated", `{"title":"Work","cause":"PRIV-1","reason":"PRIV-1 closed"}`, `{"title":"Work"}`},
		"the forced close":            {"issue.closed", `{"title":"Work","forced":"past PRIV-1"}`, `{"title":"Work"}`},
		"what a forced close passed":  {"issue.closed", `{"title":"Work","forced":{"by":"alice","past":"PRIV-1"}}`, `{"title":"Work","forced":{"by":"alice","past":[]}}`},
		"the issue of a check result": {"result.recorded", `{"result_id":"r","issue":["PRIV-1"]}`, `{"result_id":"r"}`},
	} {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(event.stored), &payload); err != nil {
			t.Fatal(err)
		}
		shown, err := ProjectableDispatchRelationships(event.kind).Apply(json.RawMessage(event.stored), payload, "PUB", func(project string) bool { return project == "PUB" }, nil)
		if err != nil || string(shown) != event.shown {
			t.Errorf("%s of %s is shown as %s, %v, want %s", name, event.stored, shown, err, event.shown)
		}
	}
}
