package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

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
