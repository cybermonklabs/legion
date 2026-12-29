package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheAnswerOfAWriteNamesNoAgentOfAHiddenProject: a comment on a public issue goes to an agent of the private project.
// Only a writer of that project reads so in the answer.
func TestTheAnswerOfAWriteNamesNoAgentOfAHiddenProject(t *testing.T) {
	t.Parallel()
	rig, f := newHiddenReadsRig(t)
	rig.makePrivate(t)
	rig.served.deps.ResolveWriteDestinations = func(_ context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		written := make([]model.WriteEventDestinations, len(ids))
		for index, id := range ids {
			written[index].Event.ID = id
			written[index].Items = []model.WriteRecipient{{Kind: "session", ID: readHidden, State: "routed"}}
		}
		return written, nil
	}
	for _, writer := range []struct {
		login string
		named bool
	}{{brokerTestPerson, true}, {followerReaders[0].login, false}, {followerReaders[1].login, false}} {
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": "On Friday."}, writer.login)
		requireTaken(t, "the comment of "+writer.login, response, http.StatusCreated)
		if named := strings.Contains(response.Body.String(), readHidden); named != writer.named {
			t.Errorf("the answer names the agent to %s: %t, want %t: %s", writer.login, named, writer.named, response.Body)
		}
	}
}
