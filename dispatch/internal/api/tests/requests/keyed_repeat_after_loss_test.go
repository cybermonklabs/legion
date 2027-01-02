//go:build testhooks

package requests_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/internal/contracts"
)

// The repeat of these writes can read what the first request made as it stands by then, with what others wrote in it since.
// Whoever has lost the project is refused before that, as for a first write. The v1 writes and the v2 writes are a test each.
func TestAV1RepeatShowsWhoLostTheProjectNothingWrittenSince(t *testing.T) {
	t.Parallel()
	requireARepeatShowsWhoLostTheProject(t, "/api/v1")
}

func TestAV2RepeatShowsWhoLostTheProjectNothingWrittenSince(t *testing.T) {
	t.Parallel()
	requireARepeatShowsWhoLostTheProject(t, "/api/v2")
}

// requireARepeatShowsWhoLostTheProject sends the writes under version, in a world of its own.
func requireARepeatShowsWhoLostTheProject(t *testing.T, version string) {
	t.Helper()
	const (
		sentFirst    = "the words that the first request sent"
		writtenLater = "the words that somebody else wrote later"
		limited      = "limited@example.com"

		member       = "a member at their own sign-in"
		membersToken = "a member's token that names the project"
		left         = "who left, at their own sign-in"
		leftToken    = "a token that names the project, of who left"
		limitedLeft  = "a limited member who left, at their own sign-in"
		limitedToken = "a token that names the project, of a limited member who left"
	)
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.PrivateTestProject)
	signIns := map[string]string{member: apitest.BrokerTestPerson, left: apitest.ListedPerson, limitedLeft: limited}
	for token, person := range map[string]string{membersToken: apitest.BrokerTestPerson, leftToken: apitest.ListedPerson, limitedToken: limited} {
		names := apitest.LiveNamedToken(rig.Caller.Jkt)
		names.Session, names.Person, names.Projects = "ses_of_"+strings.ReplaceAll(person, "@", "_at_"), person, []string{apitest.PrivateTestProject}
		rig.Broker.Says(token, names)
	}
	members, leavers := []string{member, membersToken}, []string{left, leftToken, limitedLeft, limitedToken}

	later := func(statement string) func(t *testing.T, id string) {
		return func(t *testing.T, id string) {
			t.Helper()
			apitest.SeedExec(t, rig.Database, "write in it later", statement, id, writtenLater)
		}
	}
	reworded, edited := later(`update asks set question = $2 where id = $1::uuid`), later(`update comments set body = $2 where id = $1::uuid`)
	corrected, renamed := later(`update messages set body = $2 where id = $1::uuid`), later(`update artifacts set name = $2 where id = $1::uuid`)
	answered := func(t *testing.T, id string) {
		t.Helper()
		apitest.RequireTaken(t, "answer the question", rig.AsPerson(t, http.MethodPost, "/api/v1/asks/"+id+"/answer",
			map[string]any{"text": writtenLater, "expected_edited_at": nil}), http.StatusOK)
	}

	type write struct {
		name, path string
		body       map[string]any
		later      func(t *testing.T, id string)
		// keptToo is whether a repeat reads it anew even where the first answer was kept.
		keptToo bool
	}
	issue, document := rig.Private.Issue, rig.Private.Document
	question, remark := map[string]any{"question": sentFirst}, map[string]any{"body": sentFirst}
	onIssue, onDocument := version+"/issues/"+issue, version+"/artifacts/"+document
	writes := []write{
		{name: "a question on an issue, reworded", path: onIssue + "/asks", body: question, later: reworded},
		{name: "a question on an issue, answered", path: onIssue + "/asks", body: question, later: answered},
		{name: "a question on a document, reworded", path: onDocument + "/asks", body: question, later: reworded},
		{name: "a question on a document, answered", path: onDocument + "/asks", body: question, later: answered},
		{name: "a comment on an issue", path: onIssue + "/comments", body: remark, later: edited, keptToo: true},
		{name: "a comment on a document", path: onDocument + "/comments", body: remark, later: edited, keptToo: true},
		{name: "a message on an issue", path: onIssue + "/messages", body: remark, later: corrected, keptToo: true},
		{name: "a file on an issue", path: onIssue + "/artifacts", later: renamed},
		{name: "a file of the project", path: version + "/projects/" + apitest.PrivateTestProject + "/artifacts", later: renamed},
	}

	send := func(write write, caller, key string) *httptest.ResponseRecorder {
		t.Helper()
		login, signedIn := signIns[caller]
		var request *http.Request
		switch {
		case write.body == nil:
			request = rig.Caller.PresentingUpload(t, write.path, caller, sentFirst+" "+key+".bin", "application/octet-stream", []byte(key))
			if signedIn {
				request.Header.Del("Authorization")
				request.Header.Del("DPoP")
				request = apitest.WithPerson(request, login)
			}
		case signedIn:
			request = apitest.NewDispatchRequest(t, http.MethodPost, write.path, write.body, login)
		default:
			request = rig.Caller.Presenting(t, http.MethodPost, write.path, caller, write.body)
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	type sent struct {
		write
		what, caller, key, id string
		lost                  bool
	}
	var all []sent
	for _, write := range writes {
		for _, caller := range slices.Concat(members, leavers) {
			for lost, answer := range map[bool]string{true: "its answer lost", false: "its answer kept"} {
				one := sent{write: write, caller: caller, key: uuid.NewString(), lost: lost, what: write.path + ", " + write.name + ", by " + caller + ", " + answer}
				first := send(write, caller, one.key)
				apitest.RequireTaken(t, one.what, first, http.StatusCreated)
				made := apitest.DecodeBody[struct {
					ID       string              `json:"id"`
					Artifact struct{ ID string } `json:"artifact"`
				}](t, first)
				if one.id = made.ID; one.id == "" {
					one.id = made.Artifact.ID
				}
				if one.id == "" || !strings.Contains(first.Body.String(), sentFirst) {
					t.Fatalf("%s: %s, want an id and the words sent", one.what, first.Body)
				}
				all = append(all, one)
			}
		}
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	apitest.SeedExec(t, rig.Database, "both leave the project", `delete from project_access where project_key = $1 and principal = any($2)`,
		apitest.PrivateTestProject, []string{apitest.ListedPerson, limited})

	for _, one := range all {
		one.later(t, one.id)
		var again *httptest.ResponseRecorder
		if one.lost {
			again = repeatAfterLostAnswer(t, rig.Database, one.key, func() *httptest.ResponseRecorder { return send(one.write, one.caller, one.key) })
		} else {
			again = send(one.write, one.caller, one.key)
		}
		body := again.Body.String()
		if slices.Contains(members, one.caller) {
			if fresh := one.lost || one.keptToo; again.Code != http.StatusCreated || !apitest.Replayed(again) || strings.Contains(body, writtenLater) != fresh {
				t.Errorf("%s, repeats: %d (replayed %t) %s, want 201 again, with the words written later: %t",
					one.what, again.Code, apitest.Replayed(again), body, fresh)
			}
			continue
		}
		first := send(one.write, one.caller, uuid.NewString())
		if again.Code != http.StatusNotFound && again.Code != http.StatusForbidden || strings.Contains(body, writtenLater) || strings.Contains(body, sentFirst) {
			t.Errorf("%s, repeats: %d (replayed %t) %s, want a refusal without a word of it", one.what, again.Code, apitest.Replayed(again), body)
		}
		if first.Code != again.Code {
			t.Errorf("%s, repeats: %d, and a first write by the same caller: %d %s, want one refusal for both", one.what, again.Code, first.Code, first.Body)
		}
	}
}
