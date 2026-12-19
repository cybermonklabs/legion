// reference_targets_stored_project_test.go holds both reference-targets reads to the project the
// target's own row stores, not to the issue or project key the reference writes. A reference
// names a comment by its id under an issue's key, and the read finds the comment by its id, so a
// reference can write a key that is not its comment's: a check of the written key would hide a
// public comment written under the private issue's key and answer a private comment written under
// the public issue's key. The rig is private_project_documents_test.go's.
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// TestAReferenceTargetIsHeldToItsRecordsProjectNotItsKey: GET /api/v1/reference-targets and GET
// /api/v2/reference-targets read two references whose key is not their comment's - a comment of
// the private project's issue named under the public issue's key (crossPrivate), and a comment of
// the public issue named under the private issue's key (crossPublic). Every credential that does
// not read the private project (deniedCallers, credentialCallers) gets crossPrivate answered gone,
// with only its reference and its kind, and crossPublic answered with its words; the request with
// no credential is refused 401 NO_IDENTITY. The owner is the control: both references resolve,
// each comment answered with its words.
func TestAReferenceTargetIsHeldToItsRecordsProjectNotItsKey(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	awaitSettled(t, rig.database, rig.private.document, rig.public.document)
	const privateWords, publicWords = "PRIVATECOMMENTWORDS", "PUBLICCOMMENTWORDS"
	privateComment, publicComment := uuid.NewString(), uuid.NewString()
	insert := `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`
	seedExec(t, rig.database, "a comment of the private project's issue", insert, privateComment, rig.private.issue, idPrefixAuthor, privateWords)
	seedExec(t, rig.database, "a comment of the public project's issue", insert, publicComment, rig.public.issue, idPrefixAuthor, publicWords)
	crossPrivate := "dispatch://" + rig.public.issue + "/comment/" + privateComment
	crossPublic := "dispatch://" + rig.private.issue + "/comment/" + publicComment
	query := url.Values{"ref": {crossPrivate, crossPublic}}.Encode()
	callers := append(rig.deniedCallers(t), rig.credentialCallers(t)...)
	for _, path := range []string{"/api/v1/reference-targets", "/api/v2/reference-targets"} {
		owner := rig.answer(shortIDOwner, http.MethodGet, path+"?"+query, "", "")
		requireTaken(t, "GET "+path+", "+shortIDOwner.name, owner, http.StatusOK)
		read := referenceTargetMembers(t, owner)
		if len(read) != 2 || read[0].Gone || !strings.Contains(read[0].Name, privateWords) || read[1].Gone || !strings.Contains(read[1].Name, publicWords) {
			t.Errorf("GET %s, %s: %s, want both comments answered with their words under the keys that are not theirs", path, shortIDOwner.name, owner.Body.String())
		}
		for _, caller := range callers {
			answer := rig.answer(caller, http.MethodGet, path+"?"+query, "", "")
			if caller.anonymous {
				requireRefused(t, answer, http.StatusUnauthorized, apicode.NoIdentity.Name())
				continue
			}
			requireTaken(t, "GET "+path+", "+caller.name, answer, http.StatusOK)
			got := referenceTargetMembers(t, answer)
			if len(got) != 2 {
				t.Errorf("GET %s, %s: %d members for 2 references: %s", path, caller.name, len(got), answer.Body.String())
				continue
			}
			if hidden := got[0]; hidden.Ref != crossPrivate || hidden.Kind != "comment" || carriedBeyondGone(t, hidden) != "" {
				t.Errorf("GET %s, %s: the private comment under the public issue's key is answered %+v, want only its reference, kind comment and gone",
					path, caller.name, hidden)
			}
			if shown := got[1]; shown.Gone || !strings.Contains(shown.Name, publicWords) {
				t.Errorf("GET %s, %s: the public comment under the private issue's key is answered %+v, want its words", path, caller.name, shown)
			}
		}
	}
}

// referenceTargetMembers is the members a reference-targets read answers: the targets of GET
// /api/v1/reference-targets, or the items of the page GET /api/v2/reference-targets answers.
func referenceTargetMembers(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.ReferenceTarget {
	t.Helper()
	answer := decodeBody[struct {
		Targets []displaymodel.ReferenceTarget `json:"targets"`
		Items   []displaymodel.ReferenceTarget `json:"items"`
	}](t, response)
	return append(answer.Targets, answer.Items...)
}

// carriedBeyondGone is member as JSON where it carries anything but its reference, its kind and
// gone, which is all a target no row holds is answered, and "" where it carries nothing more.
func carriedBeyondGone(t *testing.T, member displaymodel.ReferenceTarget) string {
	t.Helper()
	got, err := json.Marshal(member)
	if err != nil {
		t.Fatalf("encode %+v: %v", member, err)
	}
	want, err := json.Marshal(displaymodel.ReferenceTarget{Ref: member.Ref, Kind: member.Kind, Gone: true})
	if err != nil {
		t.Fatalf("encode the gone member of %s: %v", member.Ref, err)
	}
	if string(got) == string(want) {
		return ""
	}
	return string(got)
}
