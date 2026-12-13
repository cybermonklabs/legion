//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"
)

func init() {
	for _, name := range []string{
		"first-fetch", "own-cache", "other-process", "known-title", "uncached", "drain",
		"late-loser", "winner-read-failure", "store-failure", "pre-H-row", "ttl", "silence",
		"refill", "cancel", "lifetime", "shared-name", "layout", "exact-members", "transient-subscriber",
	} {
		registerR4Case(r4Case{
			Name: "roster/" + name, PRow: "P15", DRows: []string{"D24", "D38"},
			Run: func(t *testing.T, h *identifierRefusalsHarness) { r4PreparedRoster(t, h, name) },
		})
	}
}

// r4PreparedRosterSession is one native registration whose four prepared members and whose exact
// members a roster case reads back.
type r4PreparedRosterSession struct {
	id, title, dir, host string
	windowName, layout   string
	sessionName, socket  string
	serverPID, windowID  string
	paneID               string
	// prepared says which of title, dir, window name and layout hold a lone CR.
	prepared bool
}

func (s r4PreparedRosterSession) registration() map[string]any {
	return map[string]any{
		"title": s.title, "dir": s.dir, "host": s.host,
		"tmux_place": map[string]any{
			"socket": s.socket, "server_pid": s.serverPID, "session_name": s.sessionName,
			"window_id": s.windowID, "window_index": 1, "window_name": s.windowName,
			"pane_id": s.paneID, "pane_index": 0, "layout": s.layout, "zoomed": false,
		},
	}
}

func r4PreparedRosterSessions() []r4PreparedRosterSession {
	base := func(id, suffix string) r4PreparedRosterSession {
		return r4PreparedRosterSession{
			id: id, title: "R4ROSTER title" + suffix, dir: "/work/r4" + suffix, host: "r4-host",
			windowName: "r4-window" + suffix, layout: "bb62,80x24,0,0,1" + suffix,
			sessionName: "r4-tmux", socket: "/tmp/r4-tmux/default", serverPID: "4242", windowID: "@1", paneID: "%1",
		}
	}
	lone := base("r4p-roster-lone", "")
	lone.title, lone.dir = "R4ROSTERA\rR4ROSTERB", "/work/R4DIRA\rR4DIRB"
	lone.windowName, lone.layout = "R4WINA\rR4WINB", "bb62,80x24,0,0\r,1"
	lone.prepared = true
	mixed := base("r4p-roster-mixed", "")
	mixed.title, mixed.dir = "R4MIXA\r\r\nR4MIXB", "/work/R4MIX\r\r\ndir"
	mixed.windowName, mixed.layout = "R4MIXWIN\r\r\nX", "bb62,80x24,0,0\r\r\n,1"
	mixed.prepared = true
	exact := base("r4p-roster-exact", "")
	exact.host, exact.sessionName, exact.socket = "R4HOSTA\rR4HOSTB", "R4TSESSA\rR4TSESSB", "/tmp/R4SOCKA\rR4SOCKB"
	exact.serverPID, exact.windowID, exact.paneID = "42\r42", "@R4\r1", "%R4\r1"
	return []r4PreparedRosterSession{
		lone, mixed, exact,
		base("r4p-roster-plain", " plain"),
		base("r4p-roster-lf", "\nlf"),
		base("r4p-roster-crlf", "\r\ncrlf"),
		base("r4p-roster-literal", `\rliteral`),
	}
}

type r4PreparedRosterRow struct {
	Title     string `json:"title"`
	Dir       string `json:"dir"`
	Host      string `json:"host"`
	TmuxPlace *struct {
		Socket      string `json:"socket"`
		ServerPID   string `json:"server_pid"`
		SessionName string `json:"session_name"`
		WindowID    string `json:"window_id"`
		WindowName  string `json:"window_name"`
		PaneID      string `json:"pane_id"`
		Layout      string `json:"layout"`
	} `json:"tmux_place"`
}

func (r r4PreparedRosterRow) member(name string) string {
	switch name {
	case "title":
		return r.Title
	case "dir":
		return r.Dir
	case "host":
		return r.Host
	}
	if r.TmuxPlace == nil {
		return ""
	}
	switch name {
	case "window_name":
		return r.TmuxPlace.WindowName
	case "layout":
		return r.TmuxPlace.Layout
	case "session_name":
		return r.TmuxPlace.SessionName
	case "socket":
		return r.TmuxPlace.Socket
	case "server_pid":
		return r.TmuxPlace.ServerPID
	case "window_id":
		return r.TmuxPlace.WindowID
	case "pane_id":
		return r.TmuxPlace.PaneID
	}
	return ""
}

var (
	r4PreparedPreparedMembers = []string{"title", "dir", "window_name", "layout"}
	r4PreparedExactMembers    = []string{"host", "session_name", "socket", "server_pid", "window_id", "pane_id"}
)

// r4PreparedRowsOf reads an agents answer or a stored roster as rows by session id: a bare array,
// or an object whose items or agents member holds them.
func r4PreparedRowsOf(t *testing.T, body []byte) map[string]r4PreparedRosterRow {
	t.Helper()
	var raw json.RawMessage = body
	var wrapper map[string]json.RawMessage
	if json.Unmarshal(body, &wrapper) == nil {
		for _, key := range []string{"items", "agents", "sessions"} {
			if inner, ok := wrapper[key]; ok {
				raw = inner
				break
			}
		}
	}
	var listed []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &listed); err != nil {
		t.Fatalf("decode roster rows: %v", err)
	}
	rows := map[string]r4PreparedRosterRow{}
	for _, item := range listed {
		var id string
		_ = json.Unmarshal(item["session_id"], &id)
		encoded, _ := json.Marshal(item)
		var row r4PreparedRosterRow
		if err := json.Unmarshal(encoded, &row); err != nil {
			t.Fatalf("decode roster row: %v", err)
		}
		rows[id] = row
	}
	return rows
}

func r4PreparedAgents(t *testing.T, s *r4PreparedStack, path string) (int, map[string]r4PreparedRosterRow) {
	t.Helper()
	ans := s.call(t, credPersonalPerson, http.MethodGet, path, "", nil)
	if ans.status != http.StatusOK {
		return ans.status, nil
	}
	return ans.status, r4PreparedRowsOf(t, ans.body)
}

func r4PreparedStoredRoster(t *testing.T, s *r4PreparedStack) (answered bool, sentAt time.Time, rows map[string]r4PreparedRosterRow, found bool) {
	t.Helper()
	var sessions []byte
	err := s.Pool.QueryRow(context.Background(), `select answered, sent_at, sessions from route_roster`).Scan(&answered, &sentAt, &sessions)
	if err != nil {
		return false, time.Time{}, nil, false
	}
	return answered, sentAt, r4PreparedRowsOf(t, sessions), true
}

func r4PreparedWriteRoster(t *testing.T, s *r4PreparedStack, sessionsJSON string, sentOffset, expiresOffset time.Duration) {
	t.Helper()
	if _, err := s.Pool.Exec(context.Background(), `
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, $1::jsonb, now() + make_interval(secs => $2), now() + make_interval(secs => $3))
		on conflict (id) do update set answered = true, sessions = excluded.sessions,
			sent_at = excluded.sent_at, expires_at = excluded.expires_at`,
		sessionsJSON, sentOffset.Seconds(), expiresOffset.Seconds()); err != nil {
		t.Fatalf("%s write route_roster: %v", s.Role, err)
	}
}

func r4PreparedRawRosterJSON(t *testing.T, sessions []r4PreparedRosterSession) string {
	t.Helper()
	listed := make([]map[string]any, 0, len(sessions))
	for _, session := range sessions {
		row := session.registration()
		row["session_id"] = session.id
		row["state"] = "live"
		row["machine_id"] = "r4-raw-row"
		row["capabilities"] = []string{"aside"}
		listed = append(listed, row)
	}
	return r4PreparedJSON(t, listed)
}

// r4PreparedHoldSessions holds Dispatch's next listener session-list reads until release closes or
// the read's own request ends, and signals each read it holds.
func r4PreparedHoldSessions(s *r4PreparedStack) (held <-chan struct{}, release func()) {
	heldCh := make(chan struct{}, 8)
	releaseCh := make(chan struct{})
	var once sync.Once
	s.Hook.Set(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			return false
		}
		heldCh <- struct{}{}
		select {
		case <-releaseCh:
		case <-r.Context().Done():
			return true
		}
		return false
	})
	return heldCh, func() {
		once.Do(func() {
			close(releaseCh)
			s.Hook.Set(nil)
		})
	}
}

func r4PreparedRoster(t *testing.T, h *identifierRefusalsHarness, name string) {
	roles := r4PreparedRolesOf(h)
	sessions := r4PreparedRosterSessions()

	type observed map[string]r4PreparedRosterRow
	run := func(role r4PreparedRole) observed {
		env := map[string]string{"DISPATCH_TEST_ROUTE_ROSTER_TTL": "1h"}
		switch name {
		case "uncached":
			env["DISPATCH_TEST_ROSTER_UNCACHED"] = "1"
		case "ttl":
			env["DISPATCH_TEST_ROUTE_ROSTER_TTL"] = "2s"
		}
		a := r4PreparedStart(t, h, role, r4PreparedStackOptions{Listener: true, Env: env, Label: "roster-" + name})
		defer a.stop(t)
		issueKey := ""
		for _, session := range sessions {
			fields := session.registration()
			if name == "transient-subscriber" && session.id == "r4p-roster-lone" {
				issueKey = r4PreparedCreateIssue(t, a, "R4 roster subscriber")
				fields["topics"] = []string{"notifications.agent." + session.id, "notifications.dispatch.issue." + issueKey + ".>"}
			}
			r4PreparedRegister(t, a, session.id, fields)
		}
		if name == "shared-name" {
			r4PreparedRegister(t, a, "r4p-roster-shared-cr", map[string]any{"dir": "/work/R4SHARED\rdir"})
			r4PreparedRegister(t, a, "r4p-roster-shared-lf", map[string]any{"dir": "/work/R4SHARED\ndir"})
		}

		switch name {
		case "first-fetch", "shared-name", "layout", "exact-members":
			status, rows := r4PreparedAgents(t, a, "/api/v1/agents")
			if status != http.StatusOK {
				t.Fatalf("%s agents status=%d", role.Name, status)
			}
			_, _, stored, found := r4PreparedStoredRoster(t, a)
			if !found {
				t.Fatalf("%s first fetch stored no route_roster row", role.Name)
			}
			for id, row := range rows {
				if storedRow, ok := stored[id]; ok {
					for _, member := range append(r4PreparedPreparedMembers, r4PreparedExactMembers...) {
						if storedRow.member(member) != row.member(member) {
							t.Errorf("%s %s %s: stored roster differs from the first answer", role.Name, id, member)
						}
					}
				}
			}
			_, v2 := r4PreparedAgents(t, a, "/api/v2/agents")
			for id, row := range v2 {
				for _, member := range r4PreparedPreparedMembers {
					if rows[id].member(member) != row.member(member) {
						t.Errorf("%s %s %s: v2 agents differs from v1", role.Name, id, member)
					}
				}
			}
			return rows
		case "own-cache":
			r4PreparedAgents(t, a, "/api/v1/agents")
			before := a.Probes.ListenerProxy.totalRequests.Load()
			_, rows := r4PreparedAgents(t, a, "/api/v1/agents")
			if after := a.Probes.ListenerProxy.totalRequests.Load(); after != before {
				t.Errorf("%s own-cache read asked the listener again (%d -> %d)", role.Name, before, after)
			}
			return rows
		case "other-process":
			r4PreparedAgents(t, a, "/api/v1/agents")
			second := r4PreparedStart(t, h, role, r4PreparedStackOptions{Peer: a, Label: "roster-other"})
			defer second.stop(t)
			before := a.Probes.ListenerProxy.totalRequests.Load()
			_, rows := r4PreparedAgents(t, second, "/api/v1/agents")
			if after := a.Probes.ListenerProxy.totalRequests.Load(); after != before {
				t.Errorf("%s other process asked the listener instead of reading the stored row", role.Name)
			}
			return rows
		case "known-title":
			r4PreparedAgents(t, a, "/api/v1/agents")
			out := observed{}
			for _, session := range sessions {
				ans := a.call(t, credPersonalPerson, http.MethodGet, "/api/v1/agents/known?id="+url.QueryEscape(session.id), "", nil)
				if ans.status != http.StatusOK {
					t.Fatalf("%s known sessions status=%d", role.Name, ans.status)
				}
				var known struct {
					Sessions []struct {
						Title *string `json:"title"`
					} `json:"sessions"`
				}
				if err := json.Unmarshal(ans.body, &known); err != nil {
					t.Fatal(err)
				}
				if len(known.Sessions) == 1 && known.Sessions[0].Title != nil {
					out[session.id] = r4PreparedRosterRow{Title: *known.Sessions[0].Title}
				}
			}
			return out
		case "uncached":
			_, rows := r4PreparedAgents(t, a, "/api/v1/agents")
			if _, _, _, found := r4PreparedStoredRoster(t, a); found {
				t.Errorf("%s uncached listing stored a route_roster row", role.Name)
			}
			return rows
		case "drain":
			held, release := r4PreparedHoldSessions(a)
			defer release()
			type answer struct {
				status int
				body   []byte
			}
			done := make(chan answer, 1)
			req := r4PreparedRequest(t, a, http.MethodGet, "/api/v1/agents")
			go func() {
				ans, err := a.DirectHTTP.Do(req)
				if err != nil {
					done <- answer{}
					return
				}
				defer ans.Body.Close()
				body, _ := io.ReadAll(ans.Body)
				done <- answer{ans.StatusCode, body}
			}()
			<-held
			a.Hook.Set(nil)
			a.Process.Terminate(t)
			got := <-done
			if got.status != http.StatusOK {
				t.Fatalf("%s drain listing status=%d", role.Name, got.status)
			}
			return r4PreparedRowsOf(t, got.body)
		case "late-loser":
			winner := r4PreparedRawRosterJSON(t, sessions[:1])
			r4PreparedWriteRoster(t, a, winner, time.Hour, -time.Second)
			_, rows := r4PreparedAgents(t, a, "/api/v1/agents")
			_, _, stored, _ := r4PreparedStoredRoster(t, a)
			if rows[sessions[0].id].Title != sessions[0].title || stored[sessions[0].id].Title != sessions[0].title {
				t.Errorf("%s late loser did not serve the newer stored winner exactly", role.Name)
			}
			if len(rows) != 1 {
				t.Errorf("%s late loser served its own candidate (%d rows) over the stored winner", role.Name, len(rows))
			}
			return rows
		case "winner-read-failure":
			held, release := r4PreparedHoldSessions(a)
			defer release()
			type answer struct {
				status int
				body   []byte
			}
			done := make(chan answer, 1)
			req := r4PreparedRequest(t, a, http.MethodGet, "/api/v1/agents")
			go func() {
				ans, err := a.DirectHTTP.Do(req)
				if err != nil {
					done <- answer{}
					return
				}
				defer ans.Body.Close()
				body, _ := io.ReadAll(ans.Body)
				done <- answer{ans.StatusCode, body}
			}()
			<-held
			// A newer row whose one session cannot decode: the held fetch loses the sent_at race,
			// and its read of that winner fails, so it serves its own candidate.
			if _, err := a.Pool.Exec(context.Background(), `
				insert into route_roster (answered, sessions, sent_at, expires_at)
				values (true, '[{"session_id":123}]'::jsonb, now() + interval '1 hour', now() + interval '2 hours')
				on conflict (id) do update set answered = true, sessions = excluded.sessions,
					sent_at = excluded.sent_at, expires_at = excluded.expires_at`); err != nil {
				t.Fatalf("seed unreadable winner: %v", err)
			}
			release()
			got := <-done
			if got.status != http.StatusOK {
				t.Fatalf("%s winner-read-failure listing status=%d", role.Name, got.status)
			}
			return r4PreparedRowsOf(t, got.body)
		case "store-failure":
			if _, err := a.Pool.Exec(context.Background(), `
				create or replace function r4p15_refuse_roster() returns trigger language plpgsql as $$
				begin raise exception 'r4p15 roster store refused'; end $$;
				create trigger r4p15_refuse_roster_tr before insert or update on route_roster
					for each row execute function r4p15_refuse_roster();`); err != nil {
				t.Fatalf("install roster store refusal: %v", err)
			}
			_, rows := r4PreparedAgents(t, a, "/api/v1/agents")
			if _, _, _, found := r4PreparedStoredRoster(t, a); found {
				t.Errorf("%s refused store still left a route_roster row", role.Name)
			}
			second := r4PreparedStart(t, h, role, r4PreparedStackOptions{Peer: a, Label: "roster-store-fail-other"})
			defer second.stop(t)
			if status, _ := r4PreparedAgents(t, second, "/api/v1/agents"); status != http.StatusOK {
				t.Logf("%s second process read status=%d after the refused store", role.Name, status)
			}
			return rows
		case "pre-H-row":
			r4PreparedWriteRoster(t, a, r4PreparedRawRosterJSON(t, sessions), 0, time.Hour)
			_, rows := r4PreparedAgents(t, a, "/api/v1/agents")
			for _, session := range sessions {
				if rows[session.id].Title != session.title || rows[session.id].Dir != session.dir {
					t.Errorf("%s pre-H row was not served unchanged before its refresh (%s)", role.Name, session.id)
				}
			}
			return rows
		case "ttl":
			r4PreparedWriteRoster(t, a, r4PreparedRawRosterJSON(t, sessions), 0, time.Second)
			r4PreparedPoll(t, "stored roster expiry", r4PreparedWait, func() (string, bool) {
				var expired bool
				_ = a.Pool.QueryRow(context.Background(), `select expires_at < now() from route_roster`).Scan(&expired)
				return "not expired", expired
			})
			_, rows := r4PreparedAgents(t, a, "/api/v1/agents")
			_, _, stored, _ := r4PreparedStoredRoster(t, a)
			for id, row := range rows {
				if stored[id].Title != row.Title {
					t.Errorf("%s refreshed roster answer differs from stored refresh (%s)", role.Name, id)
				}
			}
			return rows
		case "silence", "refill":
			a.Hook.Set(func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/v1/sessions" {
					return false
				}
				if name == "refill" {
					w.Header().Set("Retry-After", "7")
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"error":"the session list is refilling","code":"refilling"}`))
					return true
				}
				w.WriteHeader(http.StatusBadGateway)
				return true
			})
			status, _ := r4PreparedAgents(t, a, "/api/v1/agents")
			var answered bool
			var reason, retryAfter string
			if err := a.Pool.QueryRow(context.Background(), `select answered, coalesce(reason, ''), coalesce(retry_after, '') from route_roster`).Scan(&answered, &reason, &retryAfter); err != nil {
				t.Fatalf("%s read stored silence: %v", role.Name, err)
			}
			return observed{"status": {Title: fmt.Sprintf("%d %t %s %s", status, answered, reason, retryAfter)}}
		case "cancel":
			held, release := r4PreparedHoldSessions(a)
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				req := r4PreparedRequest(t, a, http.MethodGet, "/api/v1/agents").WithContext(ctx)
				if resp, err := a.DirectHTTP.Do(req); err == nil {
					resp.Body.Close()
				}
			}()
			<-held
			cancel()
			release()
			var rows observed
			r4PreparedPoll(t, "cancelled read's fetch storing the roster", r4PreparedWait, func() (string, bool) {
				_, _, stored, found := r4PreparedStoredRoster(t, a)
				rows = stored
				return "no stored roster", found
			})
			return rows
		case "lifetime":
			held, release := r4PreparedHoldSessions(a)
			go func() {
				if resp, err := a.DirectHTTP.Do(r4PreparedRequest(t, a, http.MethodGet, "/api/v1/agents")); err == nil {
					resp.Body.Close()
				}
			}()
			<-held
			a.Process.Terminate(t)
			release()
			a.Process.WaitExit(t, "roster lifetime stop")
			if _, _, _, found := r4PreparedStoredRoster(t, a); found {
				t.Errorf("%s fetch cut by the server's lifetime still stored a roster", role.Name)
			}
			return observed{}
		case "transient-subscriber":
			r4PreparedAgents(t, a, "/api/v1/agents")
			ans := a.call(t, credPersonalPerson, http.MethodGet, "/api/v1/issues/"+url.PathEscape(issueKey)+"/subscribers", "", nil)
			if ans.status != http.StatusOK {
				t.Fatalf("%s subscribers status=%d", role.Name, ans.status)
			}
			var subscribers []struct {
				SessionID string `json:"session_id"`
				Title     string `json:"title"`
			}
			if err := json.Unmarshal(ans.body, &subscribers); err != nil {
				var wrapped struct {
					Subscribers []struct {
						SessionID string `json:"session_id"`
						Title     string `json:"title"`
					} `json:"subscribers"`
				}
				if err := json.Unmarshal(ans.body, &wrapped); err != nil {
					t.Fatalf("decode subscribers: %v", err)
				}
				subscribers = wrapped.Subscribers
			}
			out := observed{}
			for _, subscriber := range subscribers {
				out[subscriber.SessionID] = r4PreparedRosterRow{Title: subscriber.Title}
			}
			if out[sessions[0].id].Title != sessions[0].title {
				t.Errorf("%s transient subscriber title is not the listener's exact title", role.Name)
			}
			return out
		}
		t.Fatalf("unknown roster case %s", name)
		return nil
	}

	if roles.Warning != nil && (name == "first-fetch" || name == "known-title") {
		run(*roles.Warning)
	}
	var base observed
	if roles.Base != nil {
		base = run(*roles.Base)
	}
	head := run(roles.Head)

	switch name {
	case "silence", "refill", "lifetime":
		if base != nil {
			r4PreparedRequireSame(t, "roster/"+name, base["status"].Title, head["status"].Title)
		}
		return
	case "late-loser", "pre-H-row", "transient-subscriber":
		return
	case "shared-name":
		cr, lf := head["r4p-roster-shared-cr"].Dir, head["r4p-roster-shared-lf"].Dir
		if cr != lf {
			t.Errorf("roster/shared-name: prepared dir values differ, so the existing sharedName test reads them as different directories (%s vs %s)", r4PreparedShape(cr), r4PreparedShape(lf))
		}
	}
	for _, session := range sessions {
		got, ok := head[session.id]
		if !ok {
			continue
		}
		label := "roster/" + name + "/" + session.id
		members := r4PreparedPreparedMembers
		if name == "known-title" {
			members = []string{"title"}
		}
		for _, member := range members {
			if base == nil {
				if session.prepared && r4PreparedHoldsLoneCR(got.member(member)) {
					t.Errorf("%s %s: fresh roster member holds a lone CR", label, member)
				}
				continue
			}
			want := base[session.id].member(member)
			if session.prepared {
				r4PreparedRequirePrepared(t, label+"/"+member, want, got.member(member))
			} else {
				r4PreparedRequireSame(t, label+"/"+member, want, got.member(member))
			}
		}
		if name != "known-title" {
			for _, member := range r4PreparedExactMembers {
				if base != nil {
					r4PreparedRequireSame(t, label+"/"+member, base[session.id].member(member), got.member(member))
				}
			}
		}
	}
}

func r4PreparedRequest(t *testing.T, s *r4PreparedStack, method, path string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, s.Process.url(path), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = idRefCanonicalHost
	for key, values := range s.credentialHeaders(t, credPersonalPerson, method, path) {
		req.Header[key] = values
	}
	req.Header.Set("User-Agent", s.harness.nextUserAgent("r4p-roster-"+s.Role))
	return req
}
