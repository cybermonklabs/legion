//go:build unix

package main

import (
	"crypto/x509"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/testpool"
)

func TestASessionThatAListenerServesStaysOnTheOldPathWhenNewOnesStartOnNative(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative})
	served := s.session(t, "ses_served")
	token := served.releasedToken(t, s.brokers[0])
	if got := s.storedPathOf(t, s.brokers[0], token); got != (storedPathAnswer{path: "none"}) {
		t.Fatalf("a listener that only asks is told %+v, want no path", got)
	}
	if got := s.storedPathOf(t, s.brokers[0], token, oauthwire.FormServesLegacy); got != (storedPathAnswer{path: "legacy"}) {
		t.Fatalf("a listener that serves a session without a path is told %+v, want legacy", got)
	}

	s.start(t, []string{offersNative, startsOnNative})
	served.admittedOn(t, s.brokers[0], "legacy").Close()

	fresh := s.session(t, "ses_not_served")
	token, path, problem := fresh.token(t, s.brokers[0])
	if path != "native" || problem != "" {
		t.Fatalf("a new session is told the path %q and the problem %q, want native", path, problem)
	}
	if got := s.storedPathOf(t, s.brokers[0], token, oauthwire.FormServesLegacy); got != (storedPathAnswer{path: "none", problem: "try_again"}) {
		t.Fatalf("a listener that would serve a session told native is told %+v, want no path and try_again", got)
	}
	fresh.admittedOn(t, s.brokers[0], "native").Close()
}

// A session whose entry leaves the hub out is served by the listener that the entry names, on legacy,
// also once new sessions start on native, and the hub refuses its token. When the entry names the hub
// too, the session's next token says legacy and the hub lets it in there.
func TestASessionThatOnlyAListenerMayServeIsOnTheOldPathWhenItsEntryNamesTheHub(t *testing.T) {
	t.Parallel()
	const binding = "BROKER_EXCHANGE_INTROSPECTORS=" + podAccount + "=" + listenerAccount
	s := newPathStand(t)
	s.start(t, []string{offersNative, startsOnNative, binding})
	away := s.session(t, "ses_away")
	token, path, problem := away.token(t, s.brokers[0])
	if path != "legacy" || problem != "" {
		t.Fatalf("a session that the hub does not take is told the path %q and the problem %q, want legacy", path, problem)
	}
	if got := s.storedPathOf(t, s.brokers[0], token, oauthwire.FormServesLegacy); got != (storedPathAnswer{path: "legacy"}) {
		t.Fatalf("the listener that serves it is told %+v, want legacy", got)
	}
	away.refused(t, token, "while its entry leaves the hub out")

	s.start(t, []string{offersNative, startsOnNative, binding + ",nats"})
	away.admittedOn(t, s.brokers[0], "legacy").Close()
	s.session(t, "ses_new").admittedOn(t, s.brokers[0], "native").Close()
}

func countedListQuestions(t *testing.T, dispatch *projectaccesstest.Server) (address string, asked *atomic.Int64) {
	t.Helper()
	behind, err := url.Parse(dispatch.URL)
	if err != nil {
		t.Fatal(err)
	}
	asked = &atomic.Int64{}
	proxy := httputil.NewSingleHostReverseProxy(behind)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/access/list" {
			asked.Add(1)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL, asked
}

func TestACopyWithoutAHubAnswersAListenerByTheAppliedListAsACopyAtTheHub(t *testing.T) {
	t.Parallel()
	const (
		noKind        = "no-kind@example.com"
		publicAccount = "system:serviceaccount:example-ns:example-public"
	)
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{
		project:      {Visibility: "private", Owner: person, Listed: []string{noKind}},
		otherProject: {Visibility: "public", Owner: person},
	}, map[string]string{person: projectaccess.MemberFull, keepsP: projectaccess.MemberFull, noKind: "a-kind-of-a-later-release"})
	address, listQuestions := countedListQuestions(t, dispatch)
	loginURL := storetest.DatabaseURL(t)
	login, err := testpool.NewPool(t.Context(), loginURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.Close)
	source := newDispatchSource(t, login, "public")
	public, err := x509.MarshalPKIXPublicKey(source.public)
	if err != nil {
		t.Fatal(err)
	}
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	s.env = append(s.env, "BROKER_PROJECT_ACCESS_URL="+address,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-access", []byte(dispatch.Token+"\n")),
		"BROKER_EXCHANGE_ACCOUNTS="+podAccount+"="+project+"="+person+" "+listedAccount+"="+project+"="+noKind+" "+publicAccount+"="+otherProject+"="+keepsP,
		"BROKER_POD_REGISTRARS="+registrarAccount+"="+podAccount+" "+registrarAccount+"="+listedAccount+" "+registrarAccount+"="+publicAccount)
	withoutKeys := []string{offersNative, startsOnNative, namesPrograms, config.NATSLoginDatabaseVariable + "=" + loginURL}
	settings := append(slices.Clone(withoutKeys), config.NATSAccessKeysVariable+"="+base64.StdEncoding.EncodeToString(public))
	db := connectTo(t, loginURL)
	execute := func(statement string) {
		t.Helper()
		if _, err := db.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	apply := func(number int64, named []string, held ...string) {
		t.Helper()
		source.applyList(t, number, accesswire.List{Projects: []accesswire.Project{
			{Key: project, State: accesswire.Private, Named: named}, {Key: otherProject, State: accesswire.Public},
		}, OnHold: held})
	}
	legacy, none := storedPathAnswer{path: "legacy"}, storedPathAnswer{path: "none", problem: "try_again"}
	answered := func(p pathSession, want storedPathAnswer, when string, copies ...*brokerProcess) {
		t.Helper()
		token := p.releasedToken(t, copies[0])
		for i, broker := range copies {
			if got := s.storedPathOf(t, broker, token, oauthwire.FormServesLegacy); got != want {
				t.Errorf("%s, copy %d answers a listener that would serve %s %+v, want %+v", when, i, p.name, got, want)
			}
			wantStored := "none"
			if want == legacy {
				wantStored = "legacy"
			}
			if stored := pathIn(t, db, p.name); stored != wantStored {
				t.Errorf("%s, the path %s is stored for %s after the answer of copy %d, want %s", when, stored, p.name, i, wantStored)
			}
		}
	}

	alone := s.startWithoutAHub(t, settings...)
	s.brokers = []*brokerProcess{alone}
	answered(s.session(t, "ses_before_a_hub"), none, "before a copy at the hub has started", alone)
	if asked := listQuestions.Load(); asked != 0 {
		t.Errorf("a copy without a hub asked Dispatch %d times for its list, want never", asked)
	}
	s.brokers = nil
	s.start(t, settings)
	copies := []*brokerProcess{alone, s.brokers[0]}

	nobodyYet := s.session(t, "ses_before_a_list")
	answered(nobodyYet, none, "before a list is applied", copies...)
	execute(`delete from dispatch_access_state`)
	answered(nobodyYet, none, "without the row of the list", copies...)
	execute(`insert into dispatch_access_state default values`)
	execute(`alter table dispatch_access_state rename to elsewhere`)
	answered(nobodyYet, storedPathAnswer{path: "unknown", problem: "try_again"}, "without the table of the list", copies...)
	execute(`alter table elsewhere rename to dispatch_access_state`)

	apply(10, []string{keepsP})
	refused := s.session(t, "ses_refused")
	answered(refused, none, "while the list refuses the person", copies...)
	answered(s.sessionOf(t, publicAccount, "ses_public"), legacy, "while the list permits the person", copies...)

	apply(11, []string{person, noKind})
	answered(s.session(t, "ses_private"), legacy, "once the list names the person", copies...)
	kindless := s.sessionOf(t, listedAccount, "ses_without_a_kind")
	answered(kindless, none, "while the person's member kind is not known", copies...)
	kindless.requireToldAlike(t, "native", "", alone, copies[1])

	apply(12, []string{person, noKind}, person)
	onHold := s.session(t, "ses_on_hold")
	answered(onHold, none, "while the list has the person on hold", copies...)
	onHold.requireToldAlike(t, "native", "", alone, copies[1])

	apply(13, []string{person, noKind})
	ageContact(t, login, -time.Second)
	answered(s.session(t, "ses_contact_lost"), none, "with a private project after the contact's end", copies...)
	answered(s.sessionOf(t, publicAccount, "ses_public_contact_lost"), legacy, "with a public project after the contact's end", copies...)

	released := s.startWithoutAHub(t, withoutKeys...)
	answered(s.session(t, "ses_asked_without_keys"), legacy, "without the keys, after the contact's end", released)
	for _, row := range []struct {
		broker *brokerProcess
		state  string
	}{{alone, "read"}, {copies[1], "on"}, {released, "off"}} {
		if lines := recordsWith(row.broker.Log(), accessListState, nil); len(lines) != 1 || lines[0]["state"] != row.state {
			t.Errorf("a start says %v of Dispatch's access list, want one line with the state %s", lines, row.state)
		}
	}
}
