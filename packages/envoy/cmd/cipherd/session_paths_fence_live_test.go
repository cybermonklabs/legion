//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (s *pathStand) readPath(t *testing.T, broker *brokerProcess, session string) map[string]any {
	t.Helper()
	status, answer := newPlainBroker(broker.Addr).callAs(t, http.MethodGet, "/v1/nats/sessions/"+session+"/path", s.operatorToken(t), "", "")
	if status != http.StatusOK {
		t.Fatalf("the stored path of %s = %d %v, want 200", session, status, answer)
	}
	return answer
}

func (s *pathStand) asRead(t *testing.T, broker *brokerProcess, session string, asked pathAsked) pathAsked {
	t.Helper()
	if asked.After != "" || asked.From != "legacy" && asked.From != "native" {
		return asked
	}
	if asked.After, _ = s.readPath(t, broker, session)["link"].(string); asked.After == "" {
		asked.After = strings.Repeat("0", 64)
	}
	return asked
}

func (s *pathStand) giveNewLink(t *testing.T, broker *brokerProcess, session string) {
	t.Helper()
	s.giveNewLinkAs(t, broker, s.operatorToken(t), session)
}

func (s *pathStand) giveNewLinkAs(t *testing.T, broker *brokerProcess, token, session string) {
	t.Helper()
	before := s.readPath(t, broker, session)
	path, _ := before["path"].(string)
	present, _ := before["link"].(string)
	status, answer := s.askAs(t, broker, token, session, pathAsked{From: "any", To: path, After: present})
	link, _ := answer["link"].(string)
	if want := map[string]any{"path": path, "link": link}; status != http.StatusOK || !maps.Equal(answer, want) || len(link) != 64 || link == present {
		t.Fatalf("the request for a new link of %s = %d %v, want 200 with the path %s and another link than %s alone", session, status, answer, path, present)
	}
	before["link"] = link
	for process, broker := range s.brokers {
		if after := s.readPath(t, broker, session); !reflect.DeepEqual(after, before) {
			t.Fatalf("process %d answers %v after the new link, want %v", process, after, before)
		}
	}
}

func (s *pathStand) listedAs(t *testing.T, session string) []uint64 {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, s.server.MonitorURL()+"/connz?auth=1&limit=1024", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := brokerHTTP.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var list natsserver.Connz
	if err := json.NewDecoder(response.Body).Decode(&list); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("the hub's list of connections = %d (%v), want 200 with a list", response.StatusCode, err)
	}
	var cids []uint64
	for _, connection := range list.Conns {
		if connection.AuthorizedUser == "session/"+session {
			cids = append(cids, connection.Cid)
		}
	}
	return cids
}

func TestASessionWithANewLinkSignsInWithItsTokenUnderANewLabel(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative})
	for i, row := range []struct {
		name, path string
		deleted    bool
	}{
		{"ses_never_moved", "legacy", false},
		{"ses_moved", "native", false},
		{"ses_moved_and_without_a_row", "native", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := s.session(t, row.name)
			p.requireAdmittedOn(t, "legacy")
			if row.path == "native" {
				s.move(t, p.name, pathAsked{Transfer: moveID(i), From: "legacy", To: "native"})
			}
			token, _, _ := p.token(t, s.brokers[0])
			connected := p.admitted(t, token, row.path)
			before := s.pathLabel(t, connected)
			if row.deleted {
				if _, err := connectTo(t, s.databaseURL).Exec(t.Context(), `delete from session_paths where session = $1`, p.name); err != nil {
					t.Fatal(err)
				}
			}

			s.giveNewLink(t, s.brokers[1], p.name)
			var labels []string
			for range s.brokers {
				labels = append(labels, s.pathLabel(t, p.admitted(t, token, row.path)))
			}
			if labels[0] == before || labels[1] != labels[0] {
				t.Errorf("the path's label is %s before the new link and %v after it, want one other label", before, labels)
			}
		})
	}
}

func (s *pathStand) oldLoginIsListedAfterAMove(t *testing.T, number int) bool {
	t.Helper()
	p := s.session(t, fmt.Sprintf("ses_moved_%d", number))
	cid, err := p.admittedOn(t, s.brokers[0], "legacy").GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	s.giveNewLink(t, s.brokers[0], p.name)
	there := s.asRead(t, s.brokers[0], p.name, pathAsked{Transfer: moveID(number), From: "legacy", To: "native"})
	status, answer := s.ask(t, p.name, there)
	fromPathEnds := timeOf(answer, "from_path_ends")
	if status != http.StatusOK || fromPathEnds.IsZero() {
		t.Fatalf("the move of %s = %d %v, want 200 with from_path_ends", p.name, status, answer)
	}
	asked := time.Now()
	listed := slices.Contains(s.listedAs(t, p.name), cid)

	ended := s.ended(t, cid)
	if ended.Reason != "Authentication Expired" || ended.Stop.After(fromPathEnds) {
		t.Fatalf("the hub ended the login from before the new link at %s (%s), want its expiry by from_path_ends, %s", ended.Stop.UTC(), ended.Reason, fromPathEnds)
	}
	if !listed && ended.Stop.After(asked) {
		t.Fatalf("right after the move, at %s, the hub does not list the connection %d under its session, and it lived until %s", asked.UTC(), cid, ended.Stop.UTC())
	}
	s.moved(t, p.name, there)
	if left := s.listedAs(t, p.name); len(left) != 0 {
		t.Errorf("after from_path_ends the hub still lists the connections %v under the session, want none", left)
	}
	return listed
}

func TestAConnectionFromBeforeANewLinkIsListedUnderItsSessionUntilFromPathEnds(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative})
	const sessions = 4
	for number := range sessions {
		if s.oldLoginIsListedAfterAMove(t, number) {
			return
		}
	}
	t.Fatalf("the login from before the new link ended before the hub was asked for its list in each of %d sessions", sessions)
}
