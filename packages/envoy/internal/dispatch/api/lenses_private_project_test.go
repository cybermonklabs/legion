// lenses_private_project_test.go holds the lens read, GET /api/v1/lenses and GET /api/v2/lenses,
// to the one rule of who reads a project (access.Resolve), as references_private_project_test.go
// holds the references reads: a lens read of a node of a private project answers a caller that does
// not read the project exactly as the same read of a node no row holds. The owner and the person the
// project's access list names are the control. The rig is private_project_documents_test.go's.
package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

const (
	// privateLensWords are words of the finding of the lens on the private project's issue alone,
	// which no answer to a caller that does not read the project may carry.
	privateLensWords = "PRIVATELENSWORDS"
	// publicLensWords are words of the finding of the lens on the public project's issue.
	publicLensWords = "PUBLICLENSWORDS"
	// missingLens is a lens id that no lens holds.
	missingLens = "6d1f0c2e-9b8a-4c7d-8e6f-5a4b3c2d1e0f"
)

// TestALensReadOfAPrivateProjectsNodeAnswersAsAMissingOne: GET /api/v1/lenses?on= and GET
// /api/v2/lenses?on= of the private project's issue and of the lens on it, and GET
// /api/v2/lenses?chain= of that lens, which a second lens on the issue was triggered by, answer each
// caller that does not read the private project exactly as the same read of a node no row holds
// (answerDifferences), status and body: the callers of deniedReaders, the deployment's shared
// session token, and a restricted member the project's list does not name. The owner and the listed
// person are shown the lens and its finding, the control that the read has them to leave out. The
// unlisted person at a browser is shown the lens on the public project's issue, the control that
// the read refuses that caller only the private project's node.
func TestALensReadOfAPrivateProjectsNodeAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := &privateReferencesRig{privateDocumentRig: newPrivateDocumentRig(t, testServerOptions{})}
	const restrictedPerson = "frank@example.com"
	seedMember(t, rig.database, rig.deps, restrictedPerson, "restricted", "")
	callers := append(rig.deniedReaders(t), rig.credentialCallers(t)[2], documentCaller{
		name:    "a restricted member the private project's list does not name, at a browser",
		present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", restrictedPerson) },
	})
	invoke := func(issue string, body map[string]any) lensInvoked {
		t.Helper()
		written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/lenses", body, brokerTestPerson)
		requireTaken(t, "a lens on "+issue, written, http.StatusCreated)
		return decodeBody[lensInvoked](t, written)
	}
	private := "dispatch://" + rig.private.issue
	first := invoke(rig.private.issue, map[string]any{"on": private, "kind": "botec", "findings": []string{privateLensWords + " holds."}})
	invoke(rig.private.issue, map[string]any{"on": private, "kind": "trade-off", "triggered_by": first.Address})
	invoke(rig.public.issue, map[string]any{"on": "dispatch://" + rig.public.issue, "kind": "botec", "findings": []string{publicLensWords + " holds."}})

	enc := url.QueryEscape
	noIssue, noLens := "dispatch://"+missingIssue, "dispatch://lens/"+missingLens
	reads := []struct{ private, missing string }{
		{"/api/v1/lenses?on=" + enc(private), "/api/v1/lenses?on=" + enc(noIssue)},
		{"/api/v2/lenses?on=" + enc(private), "/api/v2/lenses?on=" + enc(noIssue)},
		{"/api/v1/lenses?on=" + enc(first.Address), "/api/v1/lenses?on=" + enc(noLens)},
		{"/api/v2/lenses?chain=" + enc(first.Address), "/api/v2/lenses?chain=" + enc(noLens)},
	}
	asPrivate := strings.NewReplacer(missingLens, first.ID, missingIssue, rig.private.issue)
	for _, read := range reads {
		for _, login := range projectReaders {
			answer := dispatchRequest(t, rig.handler, http.MethodGet, read.private, nil, login)
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), privateLensWords) {
				t.Errorf("GET %s as %s: want the lens of the private project, carrying %q: %d %s", read.private, login, privateLensWords, answer.Code, answer.Body.String())
			}
		}
		for _, caller := range callers {
			hidden := rig.answer(caller, http.MethodGet, read.private, "", "")
			missing := rig.answer(caller, http.MethodGet, read.missing, "", "")
			for _, difference := range answerDifferences(hidden, missing, asPrivate) {
				t.Errorf("GET %s, %s: the private project's node %s", read.private, caller.name, difference)
			}
		}
	}
	public := "/api/v1/lenses?on=" + enc("dispatch://"+rig.public.issue)
	if answer := rig.answer(callers[0], http.MethodGet, public, "", ""); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), publicLensWords) {
		t.Errorf("GET %s, %s: want the lens of the public project, carrying %q: %d %s", public, callers[0].name, publicLensWords, answer.Code, answer.Body.String())
	}
}
