//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func TestTheListenerIsAnsweredThePathThatIsStoredNow(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative, startsOnNative}, []string{offersNative})
	startsNative, startsLegacy := s.brokers[0], s.brokers[1]
	begun := func(p pathSession, broker *brokerProcess, want string) string {
		t.Helper()
		token, told, _ := p.token(t, broker)
		if told != want {
			t.Fatalf("a token of %s names the path %q, want %q", p.name, told, want)
		}
		p.admitted(t, token, want).Close()
		return token
	}
	legacy, native, none := s.session(t, "ses_on_legacy"), s.session(t, "ses_on_native"), s.session(t, "ses_without_a_path")
	old, moved := s.session(t, "ses_with_an_old_program"), s.session(t, "ses_moved")
	tokens := map[string]string{
		legacy.name: begun(legacy, startsLegacy, "legacy"),
		native.name: begun(native, startsNative, "native"),
		moved.name:  begun(moved, startsLegacy, "legacy"),
	}
	tokens[none.name], _, _ = none.token(t, startsNative)
	begun(old, startsNative, "native")
	tokens[old.name] = old.releasedToken(t, startsLegacy)
	if status, answer := s.ask(t, moved.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"}); status != http.StatusOK {
		t.Fatalf("the move of %s = %d %v, want 200", moved.name, status, answer)
	}
	for _, row := range []struct {
		session pathSession
		want    storedPathAnswer
	}{
		{legacy, storedPathAnswer{path: "legacy"}},
		{native, storedPathAnswer{path: "native"}},
		{none, storedPathAnswer{path: "none"}},
		{old, storedPathAnswer{path: "native", problem: "program_too_old", install: pathInstall}},
		{moved, storedPathAnswer{path: "native"}},
	} {
		t.Run(row.session.name, func(t *testing.T) {
			for process, broker := range s.brokers {
				if got := s.storedPathOf(t, broker, tokens[row.session.name]); got != row.want {
					t.Errorf("process %d answers the listener %+v, want %+v", process, got, row.want)
				}
			}
		})
	}
}

func (s *pathStand) labels(t *testing.T, conn *nats.Conn) map[string]string {
	t.Helper()
	return labelsAt(t, s.server.MonitorURL(), conn)
}

func labelsAt(t *testing.T, monitor string, conn *nats.Conn) map[string]string {
	t.Helper()
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, monitor+"/connz?auth=1&limit=1024", nil)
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
	for _, connection := range list.Conns {
		if connection.Cid != cid {
			continue
		}
		labels := map[string]string{}
		for _, tag := range connection.Tags {
			kind, _, _ := strings.Cut(tag, ":")
			if labels[kind] != "" {
				t.Fatalf("the hub lists two labels of the kind %s for one connection: %v", kind, connection.Tags)
			}
			labels[kind] = tag
		}
		return labels
	}
	t.Fatalf("the hub does not list the connection %d", cid)
	return nil
}

func (s *pathStand) pathLabel(t *testing.T, conn *nats.Conn) string {
	t.Helper()
	label := s.labels(t, conn)["envoy-path"]
	if label == "" {
		t.Fatal("the hub lists a session's connection without a label of its path")
	}
	return label
}

func timeOf(answer map[string]any, name string) time.Time {
	text, _ := answer[name].(string)
	at, _ := time.Parse(time.RFC3339Nano, text)
	return at
}

func (s *pathStand) ended(t *testing.T, cid uint64) *natsserver.ConnInfo {
	t.Helper()
	return testwait.Until(t, "the hub to end a login", func() (*natsserver.ConnInfo, bool) {
		for _, connection := range s.server.Connections(t) {
			if connection.Cid == cid && connection.Stop != nil {
				return connection, true
			}
		}
		return nil, false
	})
}

func TestAMoveEndsTheOldLoginInTimeAndLabelsThePathAnew(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative})
	stays := s.session(t, "ses_never_moved")
	staysLabel := s.pathLabel(t, stays.admittedOn(t, s.brokers[0], "legacy"))

	var p pathSession
	var there pathAsked
	var oldLabel string
	tries := 0
	testwait.UntilPolling(t, pathAskEvery, "a session that is moved while its login lives", func() (string, bool) {
		tries++
		p, there = s.session(t, fmt.Sprintf("ses_moved_%d", tries)), pathAsked{Transfer: moveID(tries), From: "legacy", To: "native"}
		oldLabel = s.pathLabel(t, p.admittedOn(t, s.brokers[0], "legacy"))
		cid, err := p.admittedOn(t, s.brokers[0], "legacy").GetClientID()
		if err != nil {
			t.Fatal(err)
		}
		status, answer := s.ask(t, p.name, there)
		change, _ := answer["change"].(map[string]any)
		at, fromPathEnds := timeOf(change, "at"), timeOf(answer, "from_path_ends")
		if status != http.StatusOK || at.IsZero() || fromPathEnds.IsZero() {
			t.Fatalf("the move of %s = %d %v, want 200 with its time and from_path_ends", p.name, status, answer)
		}
		ended := s.ended(t, cid)
		if ended.Reason != "Authentication Expired" || ended.Stop.After(fromPathEnds) {
			t.Fatalf("the hub ended the login on the old path at %s (%s), want its expiry by from_path_ends, %s", ended.Stop.UTC(), ended.Reason, fromPathEnds)
		}
		return fmt.Sprintf("the login ended at %s and the move came at %s", ended.Stop.UTC(), at), ended.Stop.After(at)
	})

	s.moved(t, p.name, there)
	thereLabel := s.pathLabel(t, p.admittedOn(t, s.brokers[1], "native"))
	s.moved(t, p.name, pathAsked{Transfer: moveID(tries + 1), From: "native", To: "legacy"})
	backLabel := s.pathLabel(t, p.admittedOn(t, s.brokers[0], "legacy"))
	if thereLabel == oldLabel || backLabel == thereLabel || backLabel == oldLabel {
		t.Errorf("the path's labels before the move, after it and after the move back are %s, %s and %s, want three", oldLabel, thereLabel, backLabel)
	}
	if again := s.pathLabel(t, stays.admittedOn(t, s.brokers[1], "legacy")); again != staysLabel {
		t.Errorf("the path of a session that was never moved has the labels %s and %s, want one", staysLabel, again)
	}
}

// Each database is migrated by its own auth process: databases that are copied from one template
// share the template's key.
func TestTwoDatabasesLabelOnePersonAndOneServiceApart(t *testing.T) {
	t.Parallel()
	labels := make([]map[string]string, 2)
	for database := range labels {
		s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
		s.start(t, []string{offersNative})
		operator := func() *nats.Conn {
			conn, err := nats.Connect(s.hub, nats.UserInfo(natscred.ServiceUser, s.operatorToken(t)), nats.NoReconnect(), nats.Timeout(10*time.Second))
			if err != nil {
				t.Fatalf("the operator cannot connect: %v", err)
			}
			t.Cleanup(conn.Close)
			return conn
		}
		session := func(name string) *nats.Conn { return s.session(t, name).admittedOn(t, s.brokers[0], "legacy") }
		labels[database] = map[string]string{}
		for kind, conns := range map[string][]*nats.Conn{
			"envoy-person":  {session("ses_a"), session("ses_b")},
			"envoy-service": {operator(), operator()},
		} {
			first, second := s.labels(t, conns[0])[kind], s.labels(t, conns[1])[kind]
			if first == "" || first != second {
				t.Errorf("database %d gives two connections of one %s the labels %q and %q, want one label", database, kind, first, second)
			}
			labels[database][kind] = first
		}
	}
	for kind, label := range labels[0] {
		if label == labels[1][kind] {
			t.Errorf("two databases give one %s the same label %q", kind, label)
		}
	}
}
