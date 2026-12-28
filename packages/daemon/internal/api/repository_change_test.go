package api

import (
	"testing"
)

var repositoryCorrectionKeys = []string{"repoBefore", "repoCorrectedAt", "repoChangePending", "repoChangeReason"}

func TestTheStateShowsARepositoryCorrectionAndAChangeStillToBeApplied(t *testing.T) {
	t.Parallel()
	body := stateFrom(t, populatedState(t), "192.0.2.1:41000", podClaims(DaemonAPIVersion()))
	issues := issueViews(t, body)

	corrected, shown := issues["LEGION-210"]
	if !shown {
		t.Fatalf("the state %s carries no issue LEGION-210", body)
	}
	for field, want := range map[string]any{
		"repo":            "zeta/tools",
		"repoBefore":      "acme/widgets",
		"repoCorrectedAt": "2126-09-22T07:40:00Z",
	} {
		if corrected[field] != want {
			t.Errorf("LEGION-210's %s = %v, want %v", field, corrected[field], want)
		}
	}
	for _, field := range []string{"repoChangePending", "repoChangeReason"} {
		if value, carried := corrected[field]; carried {
			t.Errorf("LEGION-210, whose correction was applied, carries %s = %v", field, value)
		}
	}

	for _, field := range []string{"pullRequest", "pullRequests"} {
		if value, carried := corrected[field]; carried {
			t.Errorf("LEGION-210 carries %s = %v, want none: its pull request open on acme/widgets, the repository it left, is in no view", field, value)
		}
	}

	waiting, shown := issues["LEGION-212"]
	if !shown {
		t.Fatalf("the state %s carries no issue LEGION-212", body)
	}
	for field, want := range map[string]any{
		"repo":              "acme/widgets",
		"repoChangePending": "acme/gadgets",
		"repoChangeReason":  "the review App is not installed on acme/gadgets",
	} {
		if waiting[field] != want {
			t.Errorf("LEGION-212's %s = %v, want %v", field, waiting[field], want)
		}
	}
	for _, field := range []string{"repoBefore", "repoCorrectedAt"} {
		if value, carried := waiting[field]; carried {
			t.Errorf("LEGION-212, which no correction reached, carries %s = %v", field, value)
		}
	}

	for _, field := range repositoryCorrectionKeys {
		if value, carried := issues["LEGION-211"][field]; carried {
			t.Errorf("LEGION-211, whose repository nothing changed, carries %s = %v", field, value)
		}
	}
}

func TestACallerBelowTheRepositoryCorrectionEntryIsServedNoneOfItsKeys(t *testing.T) {
	t.Parallel()
	added := entryNumber(repositoryCorrectionContract)
	if added > DaemonAPIVersion() {
		t.Fatalf("the repository correction's entry is numbered %d, above DaemonAPIVersion %d: no caller could be served the four keys",
			added, DaemonAPIVersion())
	}
	handler := stateServer(t, populatedState(t), podClaims(pauseContract))
	behind := map[string][]byte{
		"a caller stating the contract below": stateStating(t, handler, "192.0.2.1:41000", added-1),
		"a pod below shapedAnswersContract":   stateAsked(t, handler, statePodAddr+":41000"),
	}
	for caller, body := range behind {
		for key, view := range issueViews(t, body) {
			for _, field := range repositoryCorrectionKeys {
				if value, carried := view[field]; carried {
					t.Errorf("the issue %s served to %s carries %s = %v", key, caller, field, value)
				}
			}
			if view["repo"] == nil {
				t.Errorf("the issue %s served to %s carries no repo; the strip takes the four keys and leaves the repository the issue works", key, caller)
			}
		}
	}
}
