package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAKeyedRoleHolderRepeatFollowsWhatItsCallerSeesNow(t *testing.T) {
	t.Parallel()
	queries := &projectEventQueries{}
	rig := newHiddenHolderRig(t, testServerOptions{tracer: queries})
	both := []string{"architect " + hiddenHolder, "tester " + visibleHolder}
	send := func(t *testing.T, path string) *httptest.ResponseRecorder {
		t.Helper()
		request := brokerRequest(t, http.MethodPut, path, map[string]any{
			"holders": []issueRoleHolder{{Role: "architect", Session: hiddenHolder}, {Role: "tester", Session: visibleHolder}},
			"actor":   daemonSessionOf(brokerTestProject),
		}, "Bearer agent-token", "")
		request.Header.Set("Idempotency-Key", "role-holders-"+strings.ReplaceAll(path, "/", "-"))
		response := rig.serve(request)
		requireTaken(t, "publish "+path, response, http.StatusOK)
		return response
	}
	for _, route := range roleHolderReads[1:] {
		t.Run(route, func(t *testing.T) {
			path := strings.Replace(route, "{key}", rig.issue(t, brokerTestProject, "Holders published under a key", nil), 1)
			first := send(t, path)
			written := decodeBody[issueRoleHolderSet](t, first)
			if replayed(first) || !slices.Equal(rolesHeld(written.Holders), both) {
				t.Fatalf("the first publication answered %s, want its own answer with both sessions", first.Body.String())
			}
			rig.makePrivate(t)

			queries.take()
			repeat := send(t, path)
			if _, sessions := queries.take(); sessions != listReadsOf("") {
				t.Errorf("the repeat asked %d times which sessions its caller lists, want %d", sessions, listReadsOf(""))
			}
			requireNoHiddenHolder(t, "the repeat", repeat.Body.String())
			answer := decodeBody[issueRoleHolderSet](t, repeat)
			if !replayed(repeat) || answer.Issue != written.Issue ||
				!sameRoleHolderSetAnswer(answer, issueRoleHolderSet{Issue: written.Issue, Holders: written.Holders[1:]}) {
				t.Errorf("the repeat answers %s, want the kept answer without its first holder: %+v", repeat.Body.String(), written)
			}

			accessWrite(t, rig.database, "make the project public again", func(tx pgx.Tx) error {
				_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, privateTestProject, model.ProjectPublic,
					model.Actor{Kind: "user", ID: brokerTestPerson})
				return err
			})
			again := send(t, path)
			if !replayed(again) || !sameRoleHolderSetAnswer(decodeBody[issueRoleHolderSet](t, again), written) {
				t.Errorf("once the project is public, the repeat answers %s, want the whole kept answer %+v", again.Body.String(), written)
			}
		})
	}
}
