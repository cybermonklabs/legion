package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// TestALimitedMemberNamesAMovedPostsPersonThroughItsComment: a person the base names on a message
// of a private project's issue is named on the moved post's comment too, the comment_id row the
// bridge writes, and a limited member of the project may assign that person. A person named only
// on a message's row, whose comment row is taken away here, stays unnamed: the names a limited
// member reads come from the comments, which hold every moved post. Production change that fails
// it: a reader of the named people that reads the messages table and the message_id rows beside
// the comments.
func TestALimitedMemberNamesAMovedPostsPersonThroughItsComment(t *testing.T) {
	t.Parallel()
	const carried = "moved-named@example.com"
	const uncarried = "message-only@example.com"
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	f := accessFixture{handler: handler, database: database, deps: deps}
	for _, person := range []string{accessOwner, carried, uncarried} {
		seedMember(t, database, deps, person, "full", "")
	}
	seedMember(t, database, deps, accessRestricted, "restricted", "")
	issue := f.project(t, "MVNP")
	for _, person := range []string{accessRestricted, carried, uncarried} {
		namedPersonStatus(t, "list "+person, f.send(t, http.MethodPut, "/api/v2/projects/MVNP/access/persons/"+person, nil, accessOwner), http.StatusOK)
	}
	f.makePrivate(t, "MVNP")
	seedExec(t, database, "the base's message naming a person, whose comment the bridge makes", `
		with post as (
		  insert into messages (issue_key, author, body)
		  values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'For the moved reader.') returning id
		)
		insert into item_person_mentions (message_id, login, writer)
		select id, $3, jsonb_build_object('kind', 'user', 'id', $2::text) from post`, issue, accessOwner, carried)
	seedExec(t, database, "the base's message naming a second person", `
		with post as (
		  insert into messages (issue_key, author, body)
		  values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'For no reader.') returning id
		)
		insert into item_person_mentions (message_id, login, writer)
		select id, $3, jsonb_build_object('kind', 'user', 'id', $2::text) from post`, issue, accessOwner, uncarried)
	seedExec(t, database, "leave that person on the message's row alone", `
		delete from item_person_mentions where comment_id is not null and login = $1`, uncarried)

	wantAccess(t, "the limited member assigns the person named on the moved post's comment", f.send(t, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]string{"assignee": carried}, accessRestricted), http.StatusOK, apicode.Code{})
	wantAccess(t, "the limited member assigns a person named on a message's row alone", f.send(t, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]string{"assignee": uncarried}, accessRestricted), http.StatusBadRequest, apicode.AssigneeNotAllowed)
}
