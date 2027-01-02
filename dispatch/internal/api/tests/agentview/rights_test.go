//go:build testhooks

package agentview_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/agentstream"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/identity"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const (
	session = apitest.PlannerSessionID
	oldest  = "The oldest words."
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

type logins struct{ ended sync.Map }

func (l *logins) Login(r *http.Request) (string, error) {
	login := r.Header.Get(identity.UserHeader)
	if _, ended := l.ended.Load(login); login == "" || ended {
		return "", identity.ErrNoIdentity
	}
	return login, nil
}

type heldHistory struct {
	*agentstream.Memory
	asked chan chan struct{}
}

func (h heldHistory) History(ctx context.Context, sessionID, before string) (agentstream.Frame, error) {
	answer := make(chan struct{})
	select {
	case h.asked <- answer:
		<-answer
	case <-ctx.Done():
	}
	return h.Memory.History(ctx, sessionID, before)
}

func TestNobodyGetsEarlierRowsAfterTheirLoginEnded(t *testing.T) {
	t.Parallel()
	people := &logins{}
	source := heldHistory{Memory: agentstream.NewMemory(), asked: make(chan chan struct{})}
	source.SetHistory(session, "older", agentstream.Frame(
		`{"v":1,"kind":"history","session_id":"`+session+`","frames":[{"kind":"message","text":"`+oldest+`"}]}`))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Identity: people, AgentsTestOptions: testserver.AgentsTestOptions{AgentStream: source},
	})
	earlier := func(login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents/"+session+"/stream/history?before=older", nil, login)
	}
	for _, ends := range []bool{false, true} {
		answers := map[string]chan *httptest.ResponseRecorder{}
		for _, login := range []string{"alice", "bob"} {
			answer := make(chan *httptest.ResponseRecorder, 1)
			answers[login] = answer
			go func() { answer <- earlier(login) }()
		}
		held := []chan struct{}{
			testwait.Receive(t, "a request for earlier rows at the agent", source.asked),
			testwait.Receive(t, "the other request for earlier rows at the agent", source.asked),
		}
		if ends {
			people.ended.Store("alice", true)
		}
		for _, answer := range held {
			close(answer)
		}
		for _, login := range []string{"alice", "bob"} {
			got := testwait.Receive(t, "the answer to "+login, answers[login])
			shows := strings.Contains(got.Body.String(), oldest)
			if !ends || login == "bob" {
				if got.Code != http.StatusOK || !shows {
					t.Errorf("the earlier rows are answered %d %.300s to %s, whose login stands", got.Code, got.Body, login)
				}
				continue
			}
			again := earlier(login)
			if got.Code != http.StatusUnauthorized || shows || again.Code != http.StatusUnauthorized {
				t.Errorf("the earlier rows that came after the login ended are answered %d %.300s, and the next request %d %.300s",
					got.Code, got.Body, again.Code, again.Body)
				continue
			}
			code, _ := testserver.RefusalOf(t, got)
			if want, _ := testserver.RefusalOf(t, again); code != want {
				t.Errorf("the earlier rows that came after the login ended are refused with %s, and the next request with %s", code, want)
			}
		}
	}
}
