//go:build unix

package main

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/signinlog"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const todayLetsInLegacy = "BROKER_NATS_PATHS_LET_IN=legacy"

// letsIn is one of the sets as a session meets it.
type letsIn struct{ name, url, hub string }

func (s *setsStand) todays() letsIn { return letsIn{"today's servers", s.hub, ""} }
func (s *setsStand) newServers() letsIn {
	return letsIn{"the new servers", s.native.url(), onNewServersLabel}
}

// otherThan is the set that is not at.
func (s *setsStand) otherThan(at letsIn) letsIn {
	if at == s.todays() {
		return s.newServers()
	}
	return s.todays()
}

func (s *setsStand) startForSessions(t *testing.T, settings ...string) {
	t.Helper()
	s.start(t, append(s.onBothSets(), settings...))
	s.awaitIn(t, s.hub, dispatcher)
	s.awaitIn(t, s.native.url(), dispatcher)
}

func (s *setsStand) tokenTold(t *testing.T, p pathSession, want string) string {
	t.Helper()
	token, told, problem := p.token(t, s.brokers[0])
	if told != want || problem != "" {
		t.Fatalf("the token of %s names the path %q and the problem %q, want %q and none", p.name, told, problem, want)
	}
	return token
}

// requireNotHere has p refused at a set because its servers do not let in the path that token was told.
func (s *setsStand) requireNotHere(t *testing.T, p pathSession, at letsIn, token string) {
	t.Helper()
	s.requireOneMoreRefusal(t, at.hub, "session", p.name, "path_not_here", "at "+at.name, func() (*nats.Conn, error) { return p.signInAt(at.url, token) })
}

func (s *setsStand) accountAt(t *testing.T, at letsIn, conn *nats.Conn) string {
	t.Helper()
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	connections := s.connectionsOfToday
	if at == s.newServers() {
		connections = s.native.connections
	}
	for _, listed := range connections(t) {
		if listed.Cid == cid {
			return listed.Account
		}
	}
	t.Fatalf("%s list no connection %d", at.name, cid)
	return ""
}

func (s *setsStand) awaitLinesOfSignIns(t *testing.T, p pathSession, at letsIn, path string, count int) {
	t.Helper()
	want := map[string]any{"program": "cipher", "name": "session/" + p.name, "answer": signinlog.Yes, "path": path}
	testwait.Until(t, "the log's line of each sign-in of "+p.name+" at "+at.name, func() ([]map[string]any, bool) {
		var lines []map[string]any
		for _, broker := range s.brokers {
			for _, record := range recordsWith(broker.Log(), signinlog.Message, nil) {
				line, _ := record[signinlog.Member].(map[string]any)
				hub, _ := line["hub"].(string)
				if carries(line, want) && (hub == "native") == (at == s.newServers()) {
					lines = append(lines, line)
				}
			}
		}
		return lines, len(lines) == count
	})
}

func TestEachSetLetsInItsOwnPaths(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		session, told string
		settings      []string
		in            func(*setsStand) letsIn
	}{
		"a session on native":                              {"ses_native", "native", []string{offersNative, startsOnNative}, (*setsStand).newServers},
		"a session on legacy":                              {"ses_legacy", "legacy", []string{offersNative}, (*setsStand).todays},
		"a session whose name the new servers cannot have": {"ses:colon", "legacy", []string{offersNative, startsOnNative}, (*setsStand).todays},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSetsStand(t)
			s.native.start(t)
			s.startForSessions(t, append(row.settings, todayLetsInLegacy)...)
			p := s.session(t, row.session)
			token := s.tokenTold(t, p, row.told)
			in := row.in(s)
			for range 2 {
				conn := p.letIn(t, func() (*nats.Conn, error) { return p.signInAt(in.url, token) })
				if account := s.accountAt(t, in, conn); in == s.newServers() && account != "SESSION" {
					t.Errorf("%s place the session in %s, want SESSION", in.name, account)
				}
				conn.Close()
				s.requireNotHere(t, p, s.otherThan(in), token)
			}
			s.awaitLinesOfSignIns(t, p, in, row.told, 2)
		})
	}
}

func TestWithoutTheListTodaysServersLetInBoth(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.native.start(t)
	s.startForSessions(t, offersNative)
	p := s.session(t, "ses_both")
	p.admitted(t, s.tokenTold(t, p, "legacy"), "legacy").Close()
	s.move(t, p.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})
	token := s.tokenTold(t, p, "native")
	p.admitted(t, token, "native").Close()
	p.admittedAt(t, s.native.url(), token, "native")
}

func TestASessionThatWasInIsRefusedOnceTheListChanges(t *testing.T) {
	t.Parallel()
	s := newSetsStand(t)
	s.native.start(t)
	s.startForSessions(t, offersNative, startsOnNative)
	p := s.session(t, "ses_was_in")
	p.admitted(t, s.tokenTold(t, p, "native"), "native")

	s.startForSessions(t, offersNative, startsOnNative, todayLetsInLegacy)
	token := s.tokenTold(t, p, "native")
	s.requireNotHere(t, p, s.todays(), token)
	if stored := s.stored(t, p.name); stored != "native" {
		t.Errorf("%s is stored on %s after the refusal, want native", p.name, stored)
	}
	p.admittedAt(t, s.native.url(), token, "native")
}

// rowsOfSession is everything that the login's tables hold of a session, its times included.
func (s *setsStand) rowsOfSession(t *testing.T, session string) map[string]string {
	t.Helper()
	db, rows := connectTo(t, s.databaseURL), map[string]string{}
	for _, table := range []string{"session_paths", "session_path_changes", "session_path_refusals", "session_lists"} {
		var held string
		if err := db.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(r))::text, 'none') from `+table+` r where r.session = $1`, session).Scan(&held); err != nil {
			t.Fatal(err)
		}
		rows[table] = held
	}
	return rows
}

func TestARefusalByTheListStoresNothing(t *testing.T) {
	t.Parallel()
	const none = "none"
	for name, row := range map[string]struct {
		told   string
		starts []string
		wrong  func(*setsStand) letsIn
		// before gives the session what the refusal could change, and names the table that holds it.
		before func(t *testing.T, s *setsStand, p pathSession) string
	}{
		"no stored path told native": {"native", []string{startsOnNative}, (*setsStand).todays, nil},
		"no stored path told legacy": {"legacy", nil, (*setsStand).newServers, nil},
		"a stored path that is about to count as none": {"legacy", nil, (*setsStand).newServers, func(t *testing.T, s *setsStand, p pathSession) string {
			p.admitted(t, s.tokenTold(t, p, "legacy"), "legacy").Close()
			s.alter(t, `update session_paths set used_at = clock_timestamp() - interval '791 hours' where session = $1`, p.name)
			return "session_paths"
		}},
		"a list of projects that is about to run out": {"native", []string{startsOnNative}, (*setsStand).todays, func(t *testing.T, s *setsStand, p pathSession) string {
			p.admittedAt(t, s.native.url(), s.tokenTold(t, p, "native"), "native").Close()
			s.alter(t, `update session_lists set ends_at = clock_timestamp() + interval '1 minute' where session = $1`, p.name)
			return "session_lists"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSetsStand(t)
			s.native.start(t)
			s.startForSessions(t, append(row.starts, offersNative, todayLetsInLegacy)...)
			p := s.session(t, "ses_refused")
			held := ""
			if row.before != nil {
				held = row.before(t, s, p)
			}
			token := s.tokenTold(t, p, row.told)
			before := s.rowsOfSession(t, p.name)
			if held != "" && before[held] == none {
				t.Fatalf("%s holds nothing of %s before the refusal, so this run shows nothing", held, p.name)
			}
			s.requireNotHere(t, p, row.wrong(s), token)
			for table, after := range s.rowsOfSession(t, p.name) {
				if after != before[table] {
					t.Errorf("the refusal changed %s from\n%s\nto\n%s", table, before[table], after)
				}
				if row.before == nil && after != none {
					t.Errorf("the refusal of a first sign-in left in %s\n%s", table, after)
				}
			}
		})
	}
}

func (s *setsStand) alter(t *testing.T, statement, session string) {
	t.Helper()
	changed, err := connectTo(t, s.databaseURL).Exec(t.Context(), statement, session)
	if err != nil {
		t.Fatal(err)
	}
	if changed.RowsAffected() != 1 {
		t.Fatalf("%q changed %d rows, want 1", statement, changed.RowsAffected())
	}
}

func TestAProgramTooOldForNativeStillRegisters(t *testing.T) {
	t.Parallel()
	for name, paths := range map[string]string{"a request that names no paths": "", "a request that names legacy": "legacy"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSetsStand(t)
			s.native.start(t)
			s.startForSessions(t, offersNative, startsOnNative, todayLetsInLegacy)
			p := s.session(t, "ses_old_program")
			p.admittedAt(t, s.native.url(), s.tokenTold(t, p, "native"), "native").Close()

			form, wantTold, wantProblem := exchangeForm(p.podToken(t), p.name), "", ""
			if paths != "" {
				form.Set(oauthwire.FormPaths, paths)
				wantTold, wantProblem = "native", "program_too_old"
			}
			token, told, problem := p.tokenFor(t, s.brokers[0], form)
			if told != wantTold || problem != wantProblem {
				t.Fatalf("the program's token names the path %q and the problem %q, want %q and %q", told, problem, wantTold, wantProblem)
			}
			s.requireNotHere(t, p, s.newServers(), token)

			service, err := testnats.ConnectSeed(t, s.hub, s.makerSeed)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(service.Close)
			conn := p.letIn(t, func() (*nats.Conn, error) { return p.signInAt(s.hub, token) })
			contextID, err := p.contextOf(token)
			if err != nil {
				t.Fatal(err)
			}
			hub, own := hubReach{session: conn, service: service}, ".session."+p.name+"."+contextID
			for _, subject := range []string{"agentstream." + p.name + ".control", "notifications.envoy.deliver." + p.name} {
				if !hub.hears(t, subject, "") {
					t.Errorf("the program does not hear %s", subject)
				}
			}
			for _, subject := range []string{"envoy.live" + own, "notifications.agent." + p.name} {
				if hub.hears(t, subject, "") {
					t.Errorf("the program hears %s", subject)
				}
			}
			for _, subject := range []string{"envoy.catchup.v1.heartbeat" + own, "envoy.roles.v1.send" + own, "agentstream." + p.name + ".frames", "notifications.envoy.deliver." + p.name} {
				if hub.publishes(t, subject) {
					t.Errorf("the program sends on %s", subject)
				}
			}
		})
	}
}

func TestASessionThatMovesSignsInOnTheOtherSet(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		from, to string
		starts   []string
	}{
		{"legacy", "native", nil},
		{"native", "legacy", []string{startsOnNative}},
	} {
		t.Run("to "+row.to, func(t *testing.T) {
			t.Parallel()
			s := newSetsStand(t)
			mail := s.withSendersOfMail(t)
			s.startForSessions(t, append(row.starts, offersNative, todayLetsInLegacy)...)
			at := map[string]letsIn{"legacy": s.todays(), "native": s.newServers()}
			first, other := at[row.from], at[row.to]
			p := s.session(t, "ses_moves")
			before := s.tokenTold(t, p, row.from)
			p.admittedAt(t, first.url, before, row.from)

			s.move(t, p.name, pathAsked{Transfer: moveID(1), From: row.from, To: row.to})
			token := s.tokenTold(t, p, row.to)
			s.requireNotHere(t, p, first, token)
			conn := p.admittedAt(t, other.url, token, row.to)
			contextID, err := p.contextOf(token)
			if err != nil {
				t.Fatal(err)
			}
			subject := map[string]string{"legacy": "notifications.envoy.deliver." + p.name, "native": "envoy.live.session." + p.name + "." + contextID}[row.to]
			if !(hubReach{session: conn, service: mail[row.to]}).hears(t, subject, "") {
				t.Errorf("the session does not hear its live mail at %s", other.name)
			}
			s.requireNotHere(t, p, first, s.tokenTold(t, p, row.to))
		})
	}
}

// withSendersOfMail starts the new servers with a user in the account of the sessions' mail store, whose
// stream repeats each message of a session on its live subject, and connects what sends live mail on each set.
func (s *setsStand) withSendersOfMail(t *testing.T) map[string]*nats.Conn {
	t.Helper()
	seed, key := testnats.User(t)
	s.native.startOn(t, withUsers(t, s.native.file, map[string]string{"MAILBOXES": key}))
	mail := map[string]*nats.Conn{}
	for path, at := range map[string]struct{ url, seed string }{"legacy": {s.hub, s.makerSeed}, "native": {s.native.url(), seed}} {
		conn, err := testnats.ConnectSeed(t, at.url, at.seed)
		if err != nil {
			t.Fatalf("connect the sender of mail to sessions on %s: %v", path, err)
		}
		t.Cleanup(conn.Close)
		mail[path] = conn
	}
	return mail
}

// withUsers is the file of the new servers with one more user in each of the accounts, by its key.
func withUsers(t *testing.T, file string, users map[string]string) string {
	t.Helper()
	for account, key := range users {
		file = replaceOnce(t, file, "  "+account+" {\n", "  "+account+" {\n    users: [ { nkey: \""+key+"\" } ]\n")
		file = replaceOnce(t, file, `auth_users: ["`, `auth_users: ["`+key+`", "`)
	}
	return file
}
