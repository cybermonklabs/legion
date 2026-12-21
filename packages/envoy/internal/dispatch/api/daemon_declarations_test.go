package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// declarationOf is the stored declaration of project's Legion daemon: its contract, "none" for a
// request with no header, and when a request last renewed it; recorded is false where it has none.
func declarationOf(t *testing.T, database *store.Store, project string) (contract string, renewed time.Time, recorded bool) {
	t.Helper()
	var stored *int
	switch err := database.Pool.QueryRow(context.Background(),
		`select contract, renewed_at from legion_daemon_declarations where project = $1`, project).Scan(&stored, &renewed); {
	case errors.Is(err, pgx.ErrNoRows):
		return "", time.Time{}, false
	case err != nil:
		t.Fatalf("read %s's declaration: %v", project, err)
	}
	if stored == nil {
		return "none", renewed, true
	}
	return strconv.Itoa(*stored), renewed, true
}

// daemonRig is a broker-token server whose project BRK has an issue, the caller holding BRK's
// Legion daemon's own token, and requests of the three kinds the rows send: the daemon's own,
// with or without its contract header, and the shared token's, which names the daemon's session
// in the body of a comment it writes.
type daemonRig struct {
	*brokerTokenRig
	caller *brokerCaller
	issue  string
}

func newDaemonRig(t *testing.T, serving testServerOptions) *daemonRig {
	t.Helper()
	rig := newBrokerTokenRigOn(t, serving)
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": brokerTestProject, "name": "Daemon"}); created.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", created.Code, created.Body.String())
	}
	issue := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": brokerTestProject, "title": "Declared", "spec": "A spec."})
	if issue.Code != http.StatusCreated {
		t.Fatalf("create issue: %d %s", issue.Code, issue.Body.String())
	}
	caller := newBrokerCaller(t)
	rig.broker.Says("daemon", liveDaemonToken(caller.jkt))
	return &daemonRig{brokerTokenRig: rig, caller: caller, issue: decodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key}
}

// whoami is the daemon's boot whoami with its own token, declaring contract where it is not "".
func (r *daemonRig) whoami(t *testing.T, contract string) *httptest.ResponseRecorder {
	t.Helper()
	request := r.caller.presenting(t, http.MethodGet, "/api/v1/whoami", "daemon", nil)
	if contract != "" {
		request.Header.Set(legionDaemonContractHeader, contract)
	}
	return r.serve(request)
}

// sharedNamingTheDaemon is a comment the shared token writes on the issue naming the daemon's
// session in its body, declaring contract where it is not "".
func (r *daemonRig) sharedNamingTheDaemon(t *testing.T, contract string) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/comments", map[string]any{
		"body": "Named as the daemon.", "actor": map[string]any{"kind": "session", "id": legionDaemonSessionPrefix + brokerTestProject},
	}, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	if contract != "" {
		request.Header.Set(legionDaemonContractHeader, contract)
	}
	return r.serve(request)
}

// Only a request that its project's Legion daemon made with its own broker token records a
// declaration: its whoami with Legion-Daemon-Contract: N records N, and with no header records
// none. The shared token, naming the daemon's session in its body, with and without the header,
// records nothing and does not renew the daemon's record.
func TestOnlyTheProjectDaemonsOwnRequestDeclares(t *testing.T) {
	t.Parallel()
	rig := newDaemonRig(t, testServerOptions{})
	n := strconv.Itoa(creationhold.GateBlocksFromDispatch)
	if response := rig.sharedNamingTheDaemon(t, n); response.Code != http.StatusCreated {
		t.Fatalf("the shared token's comment as the daemon: %d %s", response.Code, response.Body.String())
	}
	if contract, _, recorded := declarationOf(t, rig.database, brokerTestProject); recorded {
		t.Fatalf("the shared token naming the daemon's session recorded %s, want nothing", contract)
	}
	if response := rig.whoami(t, n); response.Code != http.StatusOK {
		t.Fatalf("the daemon's whoami: %d %s", response.Code, response.Body.String())
	}
	if contract, _, _ := declarationOf(t, rig.database, brokerTestProject); contract != n {
		t.Fatalf("the daemon's whoami declaring %s recorded %q", n, contract)
	}
	if response := rig.whoami(t, ""); response.Code != http.StatusOK {
		t.Fatalf("the daemon's whoami with no header: %d %s", response.Code, response.Body.String())
	}
	contract, renewed, _ := declarationOf(t, rig.database, brokerTestProject)
	if contract != "none" {
		t.Fatalf("the daemon's whoami with no header recorded %q, want none", contract)
	}
	if _, err := rig.database.Pool.Exec(context.Background(),
		`update legion_daemon_declarations set renewed_at = renewed_at - interval '1 hour' where project = $1`, brokerTestProject); err != nil {
		t.Fatal(err)
	}
	_, aged, _ := declarationOf(t, rig.database, brokerTestProject)
	for _, header := range []string{n, ""} {
		if response := rig.sharedNamingTheDaemon(t, header); response.Code != http.StatusCreated {
			t.Fatalf("the shared token's comment as the daemon: %d %s", response.Code, response.Body.String())
		}
		if after, at, _ := declarationOf(t, rig.database, brokerTestProject); after != "none" || !at.Equal(aged) {
			t.Fatalf("the shared token naming the daemon's session (header %q) left the record %s renewed %v, want none renewed %v (at first %v)", header, after, at, aged, renewed)
		}
	}
}

// The access line of a request its project's Legion daemon made with its own broker token
// carries daemon_session=legion-daemon:<P> and daemon_contract (its number, or none), right after
// github_calls; the line of the shared token's request naming that daemon's session in its body
// carries none, with or without the header.
func TestOnlyAnAcceptedDaemonRequestCarriesADaemonNote(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	rig := newDaemonRig(t, testServerOptions{logger: logger})
	n := strconv.Itoa(creationhold.GateBlocksFromDispatch)
	session := legionDaemonSessionPrefix + brokerTestProject
	for _, request := range []struct {
		name, contract, note string
		send                 func(*testing.T, string) *httptest.ResponseRecorder
	}{
		{name: "the daemon's whoami declaring N", contract: n, send: rig.whoami,
			note: " github_calls=0 daemon_session=" + session + " daemon_contract=" + n},
		{name: "the daemon's whoami with no header", send: rig.whoami,
			note: " github_calls=0 daemon_session=" + session + " daemon_contract=none"},
		{name: "the shared token naming the daemon, declaring N", contract: n, send: rig.sharedNamingTheDaemon},
		{name: "the shared token naming the daemon, with no header", send: rig.sharedNamingTheDaemon},
	} {
		mark := len(accessLines(t, logged))
		if response := request.send(t, request.contract); response.Code >= http.StatusBadRequest {
			t.Fatalf("%s: %d %s", request.name, response.Code, response.Body.String())
		}
		lines := accessLines(t, logged)[mark:]
		if len(lines) != 1 {
			t.Fatalf("%s wrote %d access lines, want one: %q", request.name, len(lines), lines)
		}
		line := lines[0]
		switch {
		case request.note == "" && strings.Contains(line, "daemon_"):
			t.Fatalf("%s's line %q carries a daemon note", request.name, line)
		case request.note != "" && !strings.Contains(line, request.note):
			t.Fatalf("%s's line %q does not carry %q right after github_calls", request.name, line, request.note)
		}
	}
}
