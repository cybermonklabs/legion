package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAQuestionOfAnUnseenProjectIsRecordedAsOneOfAKeyNoProjectHolds (INFRA-7328, the architect's
// decision dispatch://INFRA-7328/comment/44075918-4176-4e55-8b32-8082c1e87472): rlsMember does not
// see rlsHush, a private project, so his question of it is recorded as his question of NOPE, a key
// no project holds, is: 201 on both versions, the run naming the key he asked of, stored of no
// project with the key in asked_project, so no row of rlsHush is written and going_requests'
// policy gives the run to him alone.
func TestAQuestionOfAnUnseenProjectIsRecordedAsOneOfAKeyNoProjectHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	server := newRLSServer(t, database, rlsServerConfig{})
	for _, project := range []string{rlsOpen, rlsHush} {
		server.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	makeRLSPrivate(t, database, server.deps.Events, rlsHush)
	for _, route := range []string{"/api/v1/going/requests", "/api/v2/going-requests"} {
		for _, project := range []string{rlsHush, "NOPE"} {
			asked := decodeBody[goingRequest](t, server.asOK(t, rlsMember, http.MethodPost, route,
				map[string]any{"words": "what moved this week?", "project": project}, http.StatusCreated))
			if asked.Project != project || asked.Words != "what moved this week?" || !asked.Author.SameAs(model.Actor{Kind: "user", ID: rlsMember}) {
				t.Fatalf("POST %s of %s answered the run %+v, want his question of %s", route, project, asked, project)
			}
			var stored, storedAsked string
			if err := database.Pool.QueryRow(context.Background(), `select project, coalesce(asked_project, '') from going_requests where id = $1::uuid`,
				asked.ID).Scan(&stored, &storedAsked); err != nil {
				t.Fatalf("read the run %s as the owner: %v", asked.ID, err)
			}
			if stored != "" || storedAsked != project {
				t.Fatalf("POST %s of %s stored the run of project %q asked of %q, want of no project asked of %q", route, project, stored, storedAsked, project)
			}
		}
	}
	var hushRows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from going_requests where project = $1`, rlsHush).Scan(&hushRows); err != nil || hushRows != 0 {
		t.Fatalf("going_requests holds %d rows of %s (%v), want none", hushRows, rlsHush, err)
	}
	// The control: a question of a project he sees is recorded of that project.
	open := decodeBody[goingRequest](t, server.asOK(t, rlsMember, http.MethodPost, "/api/v1/going/requests",
		map[string]any{"words": "what moved this week?", "project": rlsOpen}, http.StatusCreated))
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `select project from going_requests where id = $1::uuid`, open.ID).Scan(&stored); err != nil || stored != rlsOpen {
		t.Fatalf("his question of %s was stored of project %q (%v), want %s", rlsOpen, stored, err, rlsOpen)
	}
}
