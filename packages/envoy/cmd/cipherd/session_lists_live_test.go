//go:build unix

package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	otherProject       = "OTHER"
	otherAccessAccount = "system:serviceaccount:example-ns:example-other-access"
	otherPersonAccount = "system:serviceaccount:example-ns:example-other-person"
	allOtherAccount    = "system:serviceaccount:example-ns:example-all-other"
	refusedForItsList  = "path_another_list"
	refusedToTryAgain  = "path_try_again"
	shortLoginAndSpare = 7 * time.Second
)

type listEntry struct{ access, project, person string }

func (s *pathStand) startWithEntries(t *testing.T, processes ...map[string]listEntry) {
	t.Helper()
	var registrars []string
	settings := make([][]string, len(processes))
	for process, entries := range processes {
		var persons, jobs []string
		for _, account := range slices.Sorted(maps.Keys(entries)) {
			entry := entries[account]
			switch {
			case entry.person != "":
				persons = append(persons, account+"="+entry.project+"="+entry.person)
			case entry.access == oauthwire.ProjectScopePublic:
				jobs = append(jobs, account+"="+oauthwire.ProjectScopePublic+","+entry.project)
			default:
				jobs = append(jobs, account+"="+entry.project)
			}
			if process == 0 {
				registrars = append(registrars, registrarAccount+"="+account)
			}
		}
		settings[process] = []string{"BROKER_EXCHANGE_ACCOUNTS=" + strings.Join(persons, " "), "BROKER_EXCHANGE_JOB_ACCOUNTS=" + strings.Join(jobs, " "),
			offersNative, startsOnNative}
	}
	s.env = append(s.env, "BROKER_POD_REGISTRARS="+strings.Join(registrars, " "))
	s.start(t, settings...)
}

func twoLists() []map[string]listEntry {
	same := listEntry{oauthwire.ProjectScopeNamed, project, person}
	return []map[string]listEntry{
		{listedAccount: same, podAccount: same},
		{listedAccount: same, podAccount: {oauthwire.ProjectScopeNamed, otherProject, person}},
	}
}

type storedList struct {
	id   string
	list sessionlist.List
}

func storedListOf(t *testing.T, db *pgx.Conn, session string) *storedList {
	t.Helper()
	var stored storedList
	err := db.QueryRow(t.Context(), `select id, access, projects, identity from session_lists where session = $1`, session).
		Scan(&stored.id, &stored.list.Access, &stored.list.Projects, &stored.list.Identity)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return &stored
}

func movedListsEnd(t *testing.T, db *pgx.Conn, session string, by time.Duration) bool {
	t.Helper()
	moved, err := db.Exec(t.Context(), `update session_lists set ends_at = ends_at + $2::interval where session = $1`, session, by)
	if err != nil {
		t.Fatal(err)
	}
	return moved.RowsAffected() == 1
}

func moveListsEnd(t *testing.T, db *pgx.Conn, session string, by time.Duration) {
	t.Helper()
	if !movedListsEnd(t, db, session, by) {
		t.Fatalf("%s has no list whose end could be moved by %s", session, by)
	}
}

func (p pathSession) holdListForAnHour(t *testing.T, db *pgx.Conn) *storedList {
	t.Helper()
	const signIns = 3
	for range signIns {
		p.admittedOn(t, p.brokers[0], "native").Close()
		if movedListsEnd(t, db, p.name, time.Hour) {
			return storedListOf(t, db, p.name)
		}
	}
	t.Errorf("the database holds no list of %s after %d sign-ins on native, want the one that each of them stores", p.name, signIns)
	return nil
}

func endList(t *testing.T, db *pgx.Conn, session string) {
	t.Helper()
	moveListsEnd(t, db, session, -time.Hour)
}

func databaseTime(t *testing.T, db *pgx.Conn) time.Time {
	t.Helper()
	var now time.Time
	if err := db.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now
}

func (s *pathStand) listLabel(t *testing.T, conn *nats.Conn) string {
	t.Helper()
	label := s.labels(t, conn)["envoy-list"]
	if label == "" {
		t.Fatal("the hub lists a session's connection on native without a label of its list")
	}
	return label
}

func (s *pathStand) requireLabelLeadsTo(t *testing.T, db *pgx.Conn, conn *nats.Conn, stored *storedList) {
	t.Helper()
	var key []byte
	if err := db.QueryRow(t.Context(), `select key from connection_label_key`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	label, err := natscallout.NewLabel(key)
	if err != nil {
		t.Fatal(err)
	}
	if stored == nil {
		t.Fatal("no list is stored for a connected session")
	}
	if got, want := s.listLabel(t, conn), label("list", stored.id); got != want {
		t.Errorf("the hub lists the connection with %s, and the label of the stored list is %s", got, want)
	}
}

func (s *pathStand) listOfToken(t *testing.T, token string) sessionlist.List {
	t.Helper()
	answer := newPlainBroker(s.brokers[0].Addr).introspected(t, token, accountToken(t, s.cluster, s.key, apiAccount))
	return sessionlist.Of(answer)
}

func (s *pathStand) decisions(t *testing.T) []map[string]float64 {
	t.Helper()
	var decisions []map[string]float64
	for _, broker := range s.brokers {
		byReason := map[string]float64{}
		for labels, count := range scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_decisions_total") {
			_, reason, _ := strings.Cut(labels, `reason="`)
			reason, _, _ = strings.Cut(reason, `"`)
			byReason[reason] += count
		}
		decisions = append(decisions, byReason)
	}
	return decisions
}

func total(decisions map[string]float64) float64 {
	sum := 0.0
	for _, count := range decisions {
		sum += count
	}
	return sum
}

func (s *pathStand) decisionsSince(t *testing.T, before []map[string]float64, want int) []map[string]float64 {
	t.Helper()
	return testwait.Until(t, "the auth processes to count their decisions", func() ([]map[string]float64, bool) {
		since, decided := s.decisions(t), 0.0
		for process := range since {
			for reason, count := range before[process] {
				since[process][reason] -= count
			}
			decided += total(since[process])
		}
		return since, decided >= float64(want)
	})
}

func (p pathSession) requireRefusedAs(t *testing.T, token, reason, when string) {
	t.Helper()
	testwait.WithinPolling(t, time.Minute, pathAskEvery, p.name+" to be refused "+reason+" "+when, func() bool {
		before := p.decisions(t)
		in := testwait.Receive(t, "the hub's answer to "+p.name, p.signInMeanwhile(token))
		p.requireRefused(t, in, when)
		since := p.decisionsSince(t, before, 1)
		if since[0][reason]+since[1][reason] == 1 {
			return true
		}
		if since[0][refusedToTryAgain]+since[1][refusedToTryAgain] != 1 || in.took < hubPathLimit {
			t.Fatalf("the auth processes counted %v for the sign-in of %s %s after %s, want one %s", since, p.name, when, in.took, reason)
		}
		return false
	})
}

func (p pathSession) tokenWithAnotherList(t *testing.T, broker *brokerProcess, differs string) string {
	t.Helper()
	status, answer := newLiveBroker(broker.Addr, p.proof).exchange(t, p.form(t))
	token, _ := answer["access_token"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the token request of %s with another list = %d with an access token %t, want 200 with one", p.name, status, token != "")
	}
	if answer["envoy_path"] != "native" || answer["envoy_path_problem"] != "another_list" || answer["envoy_list_differs"] != differs {
		t.Errorf("the token of %s names the path %v, the problem %v and the parts %v, want native, another_list and %s", p.name,
			answer["envoy_path"], answer["envoy_path_problem"], answer["envoy_list_differs"], differs)
	}
	delete(answer, "access_token")
	for _, told := range []string{project, otherProject, person, p.account} {
		if strings.Contains(fmt.Sprint(answer), told) {
			t.Errorf("the answer about another list names %s: %v", told, answer)
		}
	}
	return token
}

func requireRunning(t *testing.T, conn *nats.Conn, whose string) {
	t.Helper()
	if err := conn.FlushTimeout(5 * time.Second); err != nil || conn.Stats().Reconnects != 0 {
		t.Errorf("the connection of %s was made anew %d times and answers %v, want the first one still there", whose, conn.Stats().Reconnects, err)
	}
}

type firstLogins struct {
	session pathSession
	conns   []*nats.Conn
}

func (s *pathStand) firstLoginsAtOnce(t *testing.T, account, name string) firstLogins {
	t.Helper()
	holder, watcher := connectTo(t, s.databaseURL), connectTo(t, s.databaseURL)
	tries := 0
	return testwait.Until(t, "two first logins, one at each auth process, to wait at the table together", func() (firstLogins, bool) {
		tries++
		first := firstLogins{session: s.sessionOf(t, account, fmt.Sprintf("%s_%d", name, tries))}
		before := s.decisions(t)
		var tokens []string
		for _, broker := range s.brokers {
			token, told, problem := first.session.token(t, broker)
			if told != "native" || problem != "" {
				t.Fatalf("before its first login %s is told %q and the problem %q, want native and none", first.session.name, told, problem)
			}
			tokens = append(tokens, token)
		}
		table, err := holder.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := table.Exec(t.Context(), `lock table session_lists in share mode`); err != nil {
			t.Fatal(err)
		}
		one, other := first.session.signInMeanwhile(tokens[0]), first.session.signInMeanwhile(tokens[1])
		waiting := testwait.Until(t, "both logins to wait at the table, or one to be answered", func() (int, bool) {
			waiting := len(storetest.LockWaitersBehind(t, watcher, holder.PgConn().PID()))
			return waiting, waiting == 2 || len(one)+len(other) > 0
		})
		if err := table.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, answer := range []<-chan signedIn{one, other} {
			in := testwait.Receive(t, "the hub's answer to a first login", answer)
			if in.err == nil {
				t.Cleanup(in.conn.Close)
				first.conns = append(first.conns, in.conn)
			} else if !errors.Is(in.err, nats.ErrAuthorization) {
				t.Fatalf("a first login of %s ended with %v, want in or refused", first.session.name, in.err)
			}
		}
		since := s.decisionsSince(t, before, 2)
		return first, waiting == 2 && total(since[0]) == 1 && total(since[1]) == 1 && since[0][refusedToTryAgain]+since[1][refusedToTryAgain] == 0
	})
}

func TestASessionHasOneListOfProjectsAtATime(t *testing.T) {
	t.Parallel()
	s := newPathStandWithDeployedTimes(t)
	named, job := listEntry{oauthwire.ProjectScopeNamed, project, person}, listEntry{oauthwire.ProjectScopeNamed, project, ""}
	changes := []struct {
		differs, account string
		first, second    listEntry
	}{
		{"projects", podAccount, named, listEntry{oauthwire.ProjectScopeNamed, otherProject, person}},
		{"access", otherAccessAccount, job, listEntry{oauthwire.ProjectScopePublic, project, ""}},
		{"identity", otherPersonAccount, job, named},
		{"projects access identity", allOtherAccount, named, listEntry{oauthwire.ProjectScopePublic, otherProject, ""}},
	}
	entries := []map[string]listEntry{{listedAccount: named}, {listedAccount: named}}
	for _, change := range changes {
		entries[0][change.account], entries[1][change.account] = change.first, change.second
	}
	s.startWithEntries(t, entries...)
	db, dispatch := connectTo(t, s.databaseURL), s.dispatchCheck(t)

	for _, change := range changes {
		t.Run("another list that differs in "+change.differs, func(t *testing.T) {
			p := s.sessionOf(t, change.account, "ses_"+strings.ReplaceAll(change.differs, " ", "_"))
			firstToken, _, _ := p.token(t, s.brokers[0])
			var held atomic.Pointer[string]
			held.Store(&firstToken)
			back := make(chan struct{}, 1)
			first := p.releasedProgram(t, &held, nats.ReconnectHandler(func(*nats.Conn) { back <- struct{}{} }))
			firstLabel := s.listLabel(t, first)

			second := p.tokenWithAnotherList(t, s.brokers[1], change.differs)
			p.requireRefusedAs(t, second, refusedForItsList, "with another list")
			if caller, err := dispatch.Verify(t.Context(), presented(t, second, p.proof)); err != nil || caller.Session != p.name {
				t.Errorf("Dispatch's check of the refused program's token answers the session %q (%v), want %q", caller.Session, err, p.name)
			}
			requireRunning(t, first, "the first program")
			if err := first.ForceReconnect(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the next login of the first program", back)
			if got, err := pathOf(first, p.name); err != nil || got != "native" {
				t.Errorf("the next login of the first program has the rights of %q (%v), want native", got, err)
			}

			requireAnswered := func(when string, want storedPathAnswer) {
				t.Helper()
				for process, broker := range s.brokers {
					if got := s.storedPathOf(t, broker, second); got != want {
						t.Errorf("%s process %d answers the listener %+v, want %+v", when, process, got, want)
					}
				}
			}
			requireAnswered("while the first list is held", storedPathAnswer{path: "native", problem: "another_list", differs: change.differs})
			first.Close()
			endList(t, db, p.name)
			requireAnswered("once the first list is free", storedPathAnswer{path: "native"})
			if secondLabel := s.listLabel(t, p.admitted(t, second, "native")); secondLabel == firstLabel {
				t.Errorf("two lists have the one label %s", firstLabel)
			}
		})
	}

	t.Run("a second connection with the same list", func(t *testing.T) {
		p := s.sessionOf(t, listedAccount, "ses_with_two_programs")
		first := p.admittedOn(t, s.brokers[0], "native")
		second := p.admittedOn(t, s.brokers[1], "native")
		requireRunning(t, first, "the first program")
		if one, other := s.listLabel(t, first), s.listLabel(t, second); one != other {
			t.Errorf("two connections with one list have the labels %s and %s, want one", one, other)
		}
	})

	t.Run("a connection's label leads to the list of its token", func(t *testing.T) {
		p := s.session(t, "ses_with_a_label")
		token, _, _ := p.token(t, s.brokers[0])
		conn := p.admitted(t, token, "native")
		stored := storedListOf(t, db, p.name)
		s.requireLabelLeadsTo(t, db, conn, stored)
		if want := s.listOfToken(t, token); !reflect.DeepEqual(stored.list, want) || !slices.Equal(want.Projects, []string{project}) {
			t.Errorf("the stored list is %+v and the token's %+v, want one with the project %s", stored.list, want, project)
		}
	})

	t.Run("two first logins with different lists", func(t *testing.T) {
		first := s.firstLoginsAtOnce(t, podAccount, "ses_first_of_two_lists")
		if len(first.conns) != 1 {
			t.Fatalf("%d of two first logins with different lists were admitted, want one", len(first.conns))
		}
		s.requireLabelLeadsTo(t, db, first.conns[0], storedListOf(t, db, first.session.name))
	})

	t.Run("two first logins with one list", func(t *testing.T) {
		first := s.firstLoginsAtOnce(t, listedAccount, "ses_first_of_one_list")
		if len(first.conns) != 2 {
			t.Fatalf("%d of two first logins with one list were admitted, want both", len(first.conns))
		}
		stored := storedListOf(t, db, first.session.name)
		for _, conn := range first.conns {
			s.requireLabelLeadsTo(t, db, conn, stored)
		}
	})

	t.Run("a program that asks for a token and never connects", func(t *testing.T) {
		p := s.session(t, "ses_of_a_program_that_never_connects")
		if _, told, problem := p.token(t, s.brokers[0]); told != "native" || problem != "" {
			t.Fatalf("a first token names the path %q and the problem %q, want native and none", told, problem)
		}
		if stored := storedListOf(t, db, p.name); stored != nil {
			t.Errorf("a token request stored the list %+v, want none", stored.list)
		}
		p.admittedOn(t, s.brokers[1], "native")
	})

	t.Run("a program that is too old for native", func(t *testing.T) {
		p := s.session(t, "ses_with_a_program_too_old")
		p.admittedOn(t, s.brokers[0], "native").Close()
		if _, err := db.Exec(t.Context(), `delete from session_lists where session = $1`, p.name); err != nil {
			t.Fatal(err)
		}
		requireTwoSubscribes := func(when string) {
			t.Helper()
			old := p.admitted(t, p.releasedToken(t, s.brokers[1]), "legacy")
			if label := s.labels(t, old)["envoy-list"]; label != "" {
				t.Errorf("%s the program that is too old has the label %s of a list, want none", when, label)
			}
		}
		requireTwoSubscribes("before the good program")
		good := p.admittedOn(t, s.brokers[0], "native")
		held := storedListOf(t, db, p.name)
		requireTwoSubscribes("beside the good program")
		requireRunning(t, good, "the good program")
		if after := storedListOf(t, db, p.name); !reflect.DeepEqual(after, held) {
			t.Errorf("the list is %+v beside the program that is too old, want the good one's, %+v", after, held)
		}
	})

	t.Run("two lists on legacy", func(t *testing.T) {
		p := s.session(t, "ses_on_legacy")
		if status, answer := s.ask(t, p.name, pathAsked{From: "none", To: "legacy"}); status != http.StatusOK || answer["path"] != "legacy" {
			t.Fatalf("the operator's step = %d %v, want 200 with the path legacy", status, answer)
		}
		first := p.admittedOn(t, s.brokers[0], "legacy")
		p.admittedOn(t, s.brokers[1], "legacy")
		requireRunning(t, first, "the first program")
	})

	t.Run("the lists cannot be written or read", func(t *testing.T) {
		p := s.session(t, "ses_without_a_table")
		before, _, _ := p.token(t, s.brokers[0])
		rename := func(from, to string) {
			t.Helper()
			if _, err := db.Exec(t.Context(), `alter table `+from+` rename to `+to); err != nil {
				t.Fatal(err)
			}
		}
		rename("session_lists", "away_session_lists")
		p.requireRefusedAs(t, before, refusedToTryAgain, "while its list cannot be written")
		if stored := s.stored(t, p.name); stored != "native" {
			t.Errorf("the refused login left the path %s, want native: it was read before the list was written", stored)
		}
		for process, broker := range s.brokers {
			if _, told, problem := p.token(t, broker); told != "" || problem != "try_again" {
				t.Errorf("process %d tells the next token the path %q and the problem %q, want none and try_again", process, told, problem)
			}
			if got, want := s.storedPathOf(t, broker, before), (storedPathAnswer{path: "native", problem: "try_again"}); got != want {
				t.Errorf("process %d answers the listener %+v, want %+v", process, got, want)
			}
		}
		rename("away_session_lists", "session_lists")
		p.requireAdmittedOn(t, "native")
	})
}

func TestARenewedCredentialKeepsItsSessionsList(t *testing.T) {
	t.Parallel()
	const actorName = "ses_actor"
	s := newPathStandWithDeployedTimes(t)
	google, github := oidctest.New(t), oidctest.New(t)
	googleKey := google.PublishKey(t, "google-key")
	github.PublishKey(t, "github-key")
	s.env = append(append(s.env, googleExchangeEnv(t, s.databaseURL, s.cluster, github, google, longAccessSeconds)...),
		"BROKER_SERVICE_LOGINS="+registrarService+"="+registrarAccount+" legion-daemon-b="+secondRegistrarAccount)
	s.start(t, []string{offersNative, startsOnNative, pilotSetting(registrarAccount, "example-owner", actorName)},
		[]string{offersNative, startsOnNative, pilotSetting(secondRegistrarAccount, "another-owner", actorName)})
	requireBeside := func(t *testing.T, first, second *nats.Conn) {
		t.Helper()
		requireRunning(t, first, "the older credential")
		if one, other := s.listLabel(t, first), s.listLabel(t, second); one != other {
			t.Errorf("the older and the renewed credential have the lists %s and %s, want one", one, other)
		}
	}

	t.Run("a token that gained the scope approve", func(t *testing.T) {
		p := pathSession{pathStand: s, name: "ses_signed_in", proof: proofKey(t)}
		trade := func() url.Values {
			return with(signInForm(mintPersonToken(t, google, googleKey, person, deviceAudience, true, signInDomain),
				mintMachineToken(t, google, googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName),
				p.name), oauthwire.FormPaths, "legacy native")
		}
		status, answer := newLiveBroker(s.brokers[0].Addr, p.proof).exchange(t, with(trade(), oauthwire.FormApprove, "true"))
		firstToken, _ := answer["access_token"].(string)
		pending, _ := answer[oauthwire.ExtraApproveRequest].(map[string]any)
		code, _ := pending["code"].(string)
		if status != http.StatusOK || firstToken == "" || code == "" || answer["scope"] != nil {
			t.Fatalf("the sign-in that asks for approve = %d with a token %t, the scope %v and the request %v, want 200 with a token, no scope and a code",
				status, firstToken != "", answer["scope"], pending["state"])
		}
		first := p.admitted(t, firstToken, "native")

		live, apiToken := newLiveBroker(s.brokers[1].Addr, p.proof), accountToken(t, s.cluster, s.key, apiAccount)
		browser := http.Header{wire.HeaderApproverBrowser: {"true"}}
		status, found := live.postJSON(t, "/v1/machine-logins/lookup", map[string]any{"code": code}, apiToken, browser)
		id, _ := found["record_id"].(string)
		if status != http.StatusOK || id == "" {
			t.Fatalf("the look-up of the request = %d %v, want 200 with its record", status, found)
		}
		if status, approved := live.postJSON(t, "/v1/credential-requests/"+id+"/approve",
			map[string]any{"approver": person, "code": code, "scopes": []string{"approve"}}, apiToken, browser); status != http.StatusOK {
			t.Fatalf("the approval = %d %v, want 200", status, approved)
		}
		renewed, told, problem := p.tokenFor(t, s.brokers[1], trade())
		if told != "native" || problem != "" {
			t.Errorf("the renewed token names the path %q and the problem %q, want native and none", told, problem)
		}
		if scope := live.introspected(t, renewed, apiToken).Scope; scope != oauthwire.ScopePerson+" "+oauthwire.ScopeApprove {
			t.Fatalf("the renewed token has the scope %q, want person approve", scope)
		}
		requireBeside(t, first, p.admitted(t, renewed, "native"))
	})

	bound := func(t *testing.T, broker *brokerProcess, registrar string, number int) *nats.Conn {
		t.Helper()
		actor := pathSession{pathStand: s, name: actorName, proof: proofKey(t)}
		actor.bindActor(t, broker, registrar, number)
		token, told, problem := actor.actorToken(t, broker, google, googleKey)
		if told != "native" || problem != "" {
			t.Errorf("the token of the actor's binding %d names the path %q and the problem %q, want native and none", number, told, problem)
		}
		return actor.admitted(t, token, "native")
	}
	end := func(t *testing.T, number int) {
		t.Helper()
		live := newPlainBroker(s.brokers[0].Addr)
		if status, answer := live.send(t, live.plain, jsonCall(t, "/v1/oauth/exchange/actor-bindings/end",
			map[string]any{"session": actorName, "actor_uid": pilotUID, "binding_generation": number}, accountToken(t, s.cluster, s.key, registrarAccount))); status != http.StatusNoContent {
			t.Fatalf("the end of the actor's binding %d = %d %s, want 204", number, status, answer)
		}
	}
	oldest := bound(t, s.brokers[0], registrarAccount, 1)
	end(t, 1)
	var renumbered *nats.Conn
	t.Run("a binding with a new number", func(t *testing.T) {
		renumbered = bound(t, s.brokers[0], registrarAccount, 2)
		requireBeside(t, oldest, renumbered)
	})
	end(t, 2)
	t.Run("a binding of another daemon", func(t *testing.T) {
		requireBeside(t, oldest, bound(t, s.brokers[1], secondRegistrarAccount, 3))
	})
}

func TestATokenFromBeforeAMoveIsRefusedForItsPathWhicheverListIsHeld(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.startWithEntries(t, twoLists()...)
	p := s.session(t, "ses_moved_beside_another_list")
	if status, answer := s.ask(t, p.name, pathAsked{From: "none", To: "legacy"}); status != http.StatusOK || answer["path"] != "legacy" {
		t.Fatalf("the operator's step = %d %v, want 200 with the path legacy", status, answer)
	}
	before, _, _ := p.token(t, s.brokers[0])
	s.moved(t, p.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})
	p.admittedOn(t, s.brokers[1], "native")
	for process, broker := range s.brokers {
		if got, want := s.storedPathOf(t, broker, before), (storedPathAnswer{path: "native"}); got != want {
			t.Errorf("process %d answers the listener %+v, want %+v: the hub refuses the token for its path, whichever list is held", process, got, want)
		}
	}
	p.requireRefusedAs(t, before, "path_get_new_token", "with a token from before the move")
}

func TestASessionsListOutlivesItsLoginsAndItsMoves(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.startWithEntries(t, twoLists()...)

	t.Run("another list once the last login and the reserve are over", func(t *testing.T) {
		t.Parallel()
		db, p := connectTo(t, s.databaseURL), s.session(t, "ses_with_two_logins")
		first := p.admittedOn(t, s.brokers[0], "native")
		cid, err := first.GetClientID()
		if err != nil {
			t.Fatal(err)
		}
		s.ended(t, cid)
		lastLogin := databaseTime(t, db)
		p.admittedOn(t, s.brokers[0], "native")
		other, _, _ := p.token(t, s.brokers[1])
		refusals := 0
		conn := testwait.UntilPolling(t, pathAskEvery, "the other list to be taken", func() (*nats.Conn, bool) {
			conn, err := p.signIn(other)
			if err == nil {
				return conn, true
			}
			if !errors.Is(err, nats.ErrAuthorization) {
				t.Fatalf("the sign-in with another list ended with %v, want in or refused", err)
			}
			refusals++
			return nil, false
		})
		taken := databaseTime(t, db)
		t.Cleanup(conn.Close)
		t.Logf("the other list was refused %d times and taken %s after the last login with the first one began", refusals, taken.Sub(lastLogin))
		if after := taken.Sub(lastLogin); after < shortLoginAndSpare {
			t.Errorf("the other list was taken %s after the last login with the first one began, want no sooner than %s, that login and the reserve", after, shortLoginAndSpare)
		}
	})

	t.Run("a move there and back", func(t *testing.T) {
		t.Parallel()
		db, p := connectTo(t, s.databaseURL), s.session(t, "ses_that_moves_there_and_back")
		t.Cleanup(func() {
			for i, broker := range s.brokers {
				profileFile, restoring := false, false
				for _, entry := range broker.Cmd.Environ() {
					key, value, _ := strings.Cut(entry, "=")
					switch key {
					case "BROKER_PROFILES_FILE":
						profileFile = value != ""
					case "BROKER_NATS_SESSION_PROFILES":
						restoring = value == "restore"
					}
				}
				output, _ := broker.Output.Snapshot()
				pathErrors, listErrors, timeouts := 0, 0, 0
				for _, line := range strings.Split(output, "\n") {
					if !strings.Contains(line, p.name) || !strings.Contains(line, "a token request could not be told its session's mail path") {
						continue
					}
					switch {
					case strings.Contains(line, "moveback_path_read"):
						pathErrors++
					case strings.Contains(line, "moveback_list_read"):
						listErrors++
					}
					if strings.Contains(line, "deadline exceeded") || strings.Contains(line, "timeout") {
						timeouts++
					}
				}
				t.Logf("move-back diagnostic broker=%d profiles_file=%t restoring=%t path_errors=%d list_errors=%d timeouts=%d", i, profileFile, restoring, pathErrors, listErrors, timeouts)
			}
		})
		before := p.holdListForAnHour(t, db)
		s.moved(t, p.name, pathAsked{Transfer: moveID(1), From: "native", To: "legacy"})
		s.moved(t, p.name, pathAsked{Transfer: moveID(2), From: "legacy", To: "native"})
		p.refused(t, p.tokenWithAnotherList(t, s.brokers[1], "projects"), "with another list after a move there and back")
		if after := storedListOf(t, db, p.name); !reflect.DeepEqual(after, before) {
			t.Errorf("after a move there and back the list is %+v, want the one from before, %+v", after, before)
		}
	})
}
