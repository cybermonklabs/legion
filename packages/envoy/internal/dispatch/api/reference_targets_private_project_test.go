// reference_targets_private_project_test.go holds both reference-targets reads to the one rule of
// who reads a project (access.Resolve): every target a reference names - an issue, its spec, an
// ask, a comment and a message of it, a block of a comment of it that its author deleted, a
// document of the project, a block of that document and a comment on it - answers a caller that
// does not read the target's project exactly as the same reference to a target no row holds
// answers: gone, with no name, status, author, document name or delete mark. The rig is
// private_project_documents_test.go's.
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// privateReference is one reference to a target of the private project, beside the same
// reference to a target no row holds. deleted says the target is a block of a post its author
// deleted, which a reader of the project is answered gone with the delete's mark.
type privateReference struct {
	name, private, missing string
	deleted                bool
}

// TestAReferenceTargetOfAPrivateProjectAnswersAsAMissingOne: GET /api/v1/reference-targets and
// GET /api/v2/reference-targets answer the private project's targets (privateReference), named
// together in one read, to every credential that does not read the project - the unlisted person
// at a browser and by a personal token, a request with no credential, the owner's broker token
// that names another project, and the unlisted person's broker token that names the private
// project - exactly as the same references to targets no row holds (answerDifferences), and no
// member carries more than its reference, its kind and gone. The owner and the person the
// project's access list names are the control: each target is answered for them, the issue with
// its title and its status, and the block of the deleted comment gone with the delete's mark.
func TestAReferenceTargetOfAPrivateProjectAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	awaitSettled(t, rig.database, rig.private.document)
	const title = "The documents of " + privateTestProject
	issue, handbook := "dispatch://"+rig.private.issue, rig.private.address()
	noIssue, noHandbook := "dispatch://"+missingIssue, "dispatch://"+missingProject+"/artifact/"+rig.private.documentSlug
	// pairs reads a missing answer as the private one: each id no row holds as the private
	// project's, then the missing issue's key and the missing project's.
	var pairs []string
	item := func(name, insert, owner string) (private, missing string) {
		t.Helper()
		private, missing = uuid.NewString(), uuid.NewString()
		seedExec(t, rig.database, name, insert, private, owner, idPrefixAuthor, "The "+name+".")
		pairs = append(pairs, missing, private)
		return private, missing
	}
	ask, noAsk := item("ask of the private project's issue",
		`insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, $4)`, rig.private.issue)
	seedAskOpenedEvent(t, rig.database, rig.private.issue, ask)
	comment, noComment := item("comment of the private project's issue",
		`insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`, rig.private.issue)
	message, noMessage := item("message of the private project's issue",
		`insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`, rig.private.issue)
	deleted, noDeleted := item("deleted comment of the private project's issue",
		`insert into comments (id, issue_key, author, body, deleted_at, deleted_by) values ($1::uuid, $2, $3::jsonb, $4, now(), $3::jsonb)`, rig.private.issue)
	onHandbook, noOnHandbook := item("comment on the private project's handbook",
		`insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`, rig.private.document)
	missingAsPrivate := strings.NewReplacer(append(pairs, missingIssue, rig.private.issue, missingProject, privateTestProject)...)
	references := []privateReference{
		{name: "the issue", private: issue, missing: noIssue},
		{name: "the issue's spec", private: issue + "/spec", missing: noIssue + "/spec"},
		{name: "an ask of the issue", private: issue + "/ask/" + ask, missing: noIssue + "/ask/" + noAsk},
		{name: "a comment of the issue", private: issue + "/comment/" + comment, missing: noIssue + "/comment/" + noComment},
		{name: "a message of the issue", private: issue + "/message/" + message, missing: noIssue + "/message/" + noMessage},
		{name: "a block of a comment of the issue its author deleted", private: issue + "/comment/" + deleted + "#b-b1",
			missing: noIssue + "/comment/" + noDeleted + "#b-b1", deleted: true},
		{name: "the project's document", private: handbook, missing: noHandbook},
		{name: "a block of the project's document", private: handbook + "#b-" + handbookQuestion, missing: noHandbook + "#b-" + handbookQuestion},
		{name: "a comment on the project's document", private: handbook + "/comment/" + onHandbook, missing: noHandbook + "/comment/" + noOnHandbook},
	}
	query := func(of func(privateReference) string) string {
		values := url.Values{}
		for _, reference := range references {
			values.Add("ref", of(reference))
		}
		return values.Encode()
	}
	privateQuery := query(func(reference privateReference) string { return reference.private })
	missingQuery := query(func(reference privateReference) string { return reference.missing })
	callers := append(rig.deniedCallers(t), rig.credentialCallers(t)[:2]...)
	members := []documentCaller{
		shortIDOwner,
		{name: "the person the access list names", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", listedPerson) }},
	}
	for _, path := range []string{"/api/v1/reference-targets", "/api/v2/reference-targets"} {
		for _, caller := range callers {
			hidden := rig.answer(caller, http.MethodGet, path+"?"+privateQuery, "", "")
			missing := rig.answer(caller, http.MethodGet, path+"?"+missingQuery, "", "")
			for _, difference := range answerDifferences(hidden, missing, missingAsPrivate) {
				t.Errorf("GET %s, %s: the private project's targets %s", path, caller.name, difference)
			}
			if hidden.Code != http.StatusOK {
				continue
			}
			for index, member := range referenceTargetMembers(t, hidden) {
				if carried := carriedBeyondGone(t, member); carried != "" {
					t.Errorf("GET %s, %s: %s (%s) is answered %s, want only its reference, its kind and gone",
						path, caller.name, references[index].name, member.Ref, carried)
				}
			}
		}
		for _, caller := range members {
			read := rig.answer(caller, http.MethodGet, path+"?"+privateQuery, "", "")
			requireTaken(t, "GET "+path+", "+caller.name, read, http.StatusOK)
			answered := referenceTargetMembers(t, read)
			if len(answered) != len(references) {
				t.Fatalf("GET %s, %s: %d members for %d references: %s", path, caller.name, len(answered), len(references), read.Body.String())
			}
			for index, member := range answered {
				reference := references[index]
				switch {
				case reference.deleted && (!member.Gone || member.DeletedAt == nil):
					t.Errorf("GET %s, %s: %s is answered %+v, want it gone with the delete's mark", path, caller.name, reference.name, member)
				case !reference.deleted && member.Gone:
					t.Errorf("GET %s, %s: %s is answered gone: %+v", path, caller.name, reference.name, member)
				}
			}
			if named := answered[0]; named.Name != title || named.Status == "" {
				t.Errorf("GET %s, %s: the issue is answered %+v, want its title %q and its status", path, caller.name, named, title)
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
