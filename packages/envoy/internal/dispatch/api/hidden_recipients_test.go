package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestACommentReachesAFollowerThatItsWriterMayNotSee: an agent of the private project follows a question on a public issue.
// A person outside the project comments in its thread. The agent gets the comment, and the answer of the write does not say so.
func TestACommentReachesAFollowerThatItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	rig, f := newHiddenReadsRig(t)
	question := f.ask(t, readShown, "Which day do we ship?")
	f.follow(t, http.MethodPut, question, readHidden)
	rig.makePrivate(t)
	rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		rows, err := rig.database.Pool.Query(ctx, `select event_id, array_agg(addressee order by place) from event_recipients
			where event_id = any($1) and addressee_kind = 'session' group by event_id order by event_id`, ids)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.WriteEventDestinations, error) {
			var written model.WriteEventDestinations
			var agents []string
			err := row.Scan(&written.Event.ID, &agents)
			for _, agent := range agents {
				written.Items = append(written.Items, model.WriteRecipient{Kind: "session", ID: agent, State: "routed"})
			}
			return written, err
		})
	}
	for _, writer := range []struct {
		login string
		named bool
	}{{brokerTestPerson, true}, {followerReaders[0].login, false}, {followerReaders[1].login, false}} {
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
			map[string]any{"body": "On Friday.", "ask_id": question}, writer.login)
		requireTaken(t, "the comment of "+writer.login, response, http.StatusCreated)
		var reached []string
		if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(r.addressee order by r.addressee), '{}')
			from events e join event_recipients r on r.event_id = e.id
			where e.type = 'comment.created' and e.payload->>'id' = $1 and r.addressee_kind = 'session'`,
			decodeBody[model.Comment](t, response).ID).Scan(&reached); err != nil {
			t.Fatal(err)
		}
		if want := []string{readHidden, readShown}; !slices.Equal(reached, want) {
			t.Errorf("the comment of %s reached %q, want the follower and the asker %q", writer.login, reached, want)
		}
		if named := strings.Contains(response.Body.String(), readHidden); named != writer.named {
			t.Errorf("the answer names the follower to %s: %t, want %t: %s", writer.login, named, writer.named, response.Body)
		}
	}
}

// TestAnAgentReadsItsOwnAnswersOnceItsPersonNoLongerSeesItsProject: its credential proves the agent, so the answers stay
// its own. The person whose token it works with gets what anybody gets for an id that nobody has.
func TestAnAgentReadsItsOwnAnswersOnceItsPersonNoLongerSeesItsProject(t *testing.T) {
	t.Parallel()
	rig, f := newHiddenReadsRig(t)
	question := f.ask(t, readHidden, "Which day do we ship?")
	f.answer(t, question, []string{"Postgres"}, "Postgres", nil)
	itself := liveNamedToken(rig.caller.jkt)
	itself.Session = readHidden
	rig.broker.Says(readHiddenToken, itself)
	makeProjectPrivateTo(t, rig.database, rig.deps.Events, privateTestProject, followerReaders[0].login)
	for _, reader := range []struct {
		name string
		get  func(path string) *httptest.ResponseRecorder
		want []string
	}{
		{"the agent", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, readHiddenToken, http.MethodGet, path, nil)
		}, []string{question}},
		{"its person", func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, brokerTestPerson)
		}, []string{}},
	} {
		for _, version := range []string{"v1", "v2"} {
			response := reader.get("/api/" + version + "/agents/" + readHidden + "/answers")
			requireTaken(t, reader.name+" reads the agent's answers on "+version, response, http.StatusOK)
			got := []string{}
			for _, item := range decodeBody[struct {
				Items []displaymodel.SessionAnswerWithTrees `json:"items"`
			}](t, response).Items {
				got = append(got, item.ID)
			}
			if !slices.Equal(got, reader.want) {
				t.Errorf("%s reads the answers %q on %s, want %q", reader.name, got, version, reader.want)
			}
		}
	}
}
