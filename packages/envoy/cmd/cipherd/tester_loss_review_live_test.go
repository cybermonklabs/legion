//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (m member) testerCredential(t *testing.T) string {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&m.key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return valueOf[string](t, m.cutStand, `select id::text from launcher_credentials where key_thumbprint = $1 and revoked_at is null`, thumbprint)
}

func (m member) testerRetires(t *testing.T, broker *brokerProcess) int {
	t.Helper()
	id := m.testerCredential(t)
	target := "http://" + broker.Addr + "/v1/operator/machines/" + id + "/retire"
	signed, err := proof.SignLauncher(m.key, id, http.MethodPost, target, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Proof", signed)
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("UNKNOWN: retire the machine login: %v", err)
	}
	defer answer.Body.Close()
	body, _ := io.ReadAll(answer.Body)
	if answer.StatusCode/100 != 2 {
		t.Fatalf("UNKNOWN: retiring the machine login = %d %s, want 2xx", answer.StatusCode, body)
	}
	return answer.StatusCode
}

func TestTesterARetiredLoginAndThenALoss(t *testing.T) {
	s := newLossStand(t)
	s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
	s.sendNotesTo(t, s.brokers[0])
	apiToken := accountToken(t, s.cluster, s.key, apiAccount)
	for i, loss := range []string{"IT LOSES THE PROJECT", "ITS PERSON BECOMES LIMITED", "THE PROJECT TURNS PRIVATE"} {
		for _, retires := range []bool{false, true} {
			if !retires && i > 0 {
				continue // The broker takes eleven machine logins from one address at once.
			}
			what := "MACHINE LOGIN RETIRED, THEN " + loss
			if !retires {
				what = "NEW MACHINE LOGIN, OLD ONE NOT RETIRED, THEN " + loss
			}
			name := fmt.Sprintf("retired-%d-%t", i, retires)
			old := s.member(t, name)
			var project string
			if i == 2 {
				project = s.publicProject(t)
			} else {
				project = s.privateProject(t, old)
			}
			by := old.enters(t, "ses_of_the_old_login_"+name, s.entrance(i), project)
			next := member{lossStand: s, name: old.name, key: proofKey(t)}
			next.login, _ = newLiveBroker(s.nextCopy().Addr, next.key).machineLoginAs(t, next.key, apiToken, next.name, "machine-of-"+name)
			after := next.enters(t, "ses_of_the_new_login_"+name, s.entrance(i+3), project)
			if retires {
				status := old.testerRetires(t, s.nextCopy())
				_, read := newPlainBroker(s.nextCopy().Addr).introspect(t, by.token, apiToken)
				time.Sleep(3 * time.Second)
				t.Logf("SEEN | %s: retiring = %d; the old session's token is live after it: %v; its connection still stands 3 s later: %t, its token's row is there: %t", what, status, read["active"], !by.conn.IsClosed(),
					valueOf[int](t, s.cutStand, `select count(*) from oauth_access_tokens where request #>> '{session,extra,session}' = $1`, by.name) > 0)
				if after.conn.IsClosed() {
					t.Errorf("UNMET | %s: retiring the old login cut the session of the new one", what)
				}
				if by.conn.IsClosed() {
					t.Logf("SEEN | %s: retiring the login cut its session, so the loss has nothing left to cut", what)
				}
			}
			var at time.Time
			switch i {
			case 0:
				at = s.dispatch.RemovePerson(t, project, old.name)
			case 1:
				at = s.dispatch.Limit(t, old.name)
			case 2:
				at = s.dispatch.MakePrivate(t, project)
			}
			testerCuts(t, what+", session of the new login", at, cutBound, []inside{after})
			testerCuts(t, what+", session of the old login", at, cutBound, []inside{by})
		}
	}
	s.testerErrors(t, "MACHINE LOGIN RETIRED")
}

type testerBetween struct {
	*httptest.Server
	answer atomic.Pointer[http.HandlerFunc]
	asked  atomic.Int64
}

func testerStandsBetween(t *testing.T, broker *brokerProcess) *testerBetween {
	t.Helper()
	to, err := url.Parse("http://" + broker.Addr)
	if err != nil {
		t.Fatal(err)
	}
	through := httputil.NewSingleHostReverseProxy(to)
	through.ErrorLog = log.New(io.Discard, "", 0)
	b := &testerBetween{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if answer := b.answer.Load(); answer != nil && r.URL.Path == "/v1/access-losses" {
			b.asked.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			(*answer)(w, r)
			return
		}
		through.ServeHTTP(w, r)
	}))
	t.Cleanup(b.Close)
	return b
}

func TestTesterAYesOfSomethingInBetween(t *testing.T) {
	s := newLossStand(t)
	s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
	between := testerStandsBetween(t, s.brokers[0])
	s.dispatch.SendTo(between.URL, writeTempFile(t, "broker-token", []byte(accountToken(t, s.cluster, s.key, apiAccount)+"\n")))
	var followed atomic.Int64
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(elsewhere.Close)
	status := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	redirect := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, elsewhere.URL+"/login", code) }
	}
	for i, way := range []struct {
		name   string
		answer http.HandlerFunc
	}{
		{"NOTHING BETWEEN", nil},
		{"AN EMPTY 200", status(http.StatusOK, "")},
		{"AN EMPTY 202", status(http.StatusAccepted, "")},
		{"AN EMPTY 206", status(http.StatusPartialContent, "")},
		{"A PAGE WITH 200", status(http.StatusOK, "<html>sign in</html>")},
		{"AN EMPTY 502", status(http.StatusBadGateway, "")},
		{"A 302 TO A 204", redirect(http.StatusFound)},
		{"A 303 TO A 204", redirect(http.StatusSeeOther)},
		{"A 307 TO A 204", redirect(http.StatusTemporaryRedirect)},
		{"A 308 TO A 204", redirect(http.StatusPermanentRedirect)},
	} {
		loses := s.member(t, fmt.Sprintf("between-%d", i))
		private := s.privateProject(t, loses)
		there := loses.enters(t, fmt.Sprintf("ses_between_%d", i), s.entrance(i), private)
		between.asked.Store(0)
		followed.Store(0)
		if way.answer != nil {
			between.answer.Store(&way.answer)
		}
		at := s.dispatch.RemovePerson(t, private, loses.name)
		if way.answer != nil {
			testwait.WithinPolling(t, 30*time.Second, 5*time.Millisecond, "the note to be sent", func() bool { return between.asked.Load() > 0 })
			time.Sleep(3500 * time.Millisecond)
			t.Logf("SEEN | %s: the note was sent %d times in the first %s, the redirect was followed %d times, and the connection stands: %t", way.name, between.asked.Load(), time.Since(at).Round(time.Millisecond), followed.Load(), !there.conn.IsClosed())
			if between.asked.Load() < 2 {
				t.Errorf("UNMET | %s: Dispatch took it for the broker's yes and sent the note no more", way.name)
			}
			if followed.Load() > 0 {
				t.Errorf("UNMET | %s: Dispatch sent its account's token or the note on to another address", way.name)
			}
			between.answer.Store(nil)
			at = time.Now()
		}
		testerCuts(t, way.name+", from the moment at which the broker can be reached", at, cutBound, []inside{there})
	}
}

func TestTesterALimitedPersonWhileDispatchFailsOddly(t *testing.T) {
	const limitedAccount, fullAccount = "system:serviceaccount:example-ns:example-odd-limited", "system:serviceaccount:example-ns:example-odd-full"
	s := newLossStand(t)
	entry := map[string]listEntry{
		limitedAccount: {oauthwire.ProjectScopeNamed, "", "odd-limited@example.com"},
		fullAccount:    {oauthwire.ProjectScopeNamed, "", "odd-full@example.com"},
	}
	copies := s.withEntries(entry, entry)
	s.startCutting(t, copies...)
	s.sendNotesTo(t, s.brokers[0])
	apiToken := accountToken(t, s.cluster, s.key, apiAccount)
	type someone struct {
		member
		pod pathSession
	}
	limited := someone{s.member(t, "odd-limited"), s.sessionOf(t, limitedAccount, "ses_odd_limited_pod")}
	full := someone{s.member(t, "odd-full"), s.sessionOf(t, fullAccount, "ses_odd_full_pod")}
	boxes := 0
	ways := func(broker *brokerProcess, who someone) (good []string, answers []string) {
		boxes++
		own := signInForm(
			mintPersonToken(t, s.google, s.googleKey, who.name, deviceAudience, true, signInDomain),
			mintMachineToken(t, s.google, s.googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), fmt.Sprintf("odd-box-%d", boxes))
		for _, ask := range []struct {
			way  string
			on   *liveBroker
			form url.Values
		}{
			{"logged-in machine", newLiveBroker(broker.Addr, who.key), who.asks(fmt.Sprintf("ses_odd_%d", boxes))},
			{"pod", newLiveBroker(broker.Addr, who.pod.proof), who.pod.form(t)},
			{"own sign-in", newLiveBroker(broker.Addr, proofKey(t)), own},
		} {
			status, answer := ask.on.exchange(t, ask.form)
			token, _ := answer["access_token"].(string)
			live := false
			if token != "" {
				_, read := newPlainBroker(broker.Addr).introspect(t, token, apiToken)
				live = read["active"] == true
			}
			if live {
				good = append(good, ask.way)
			}
			answers = append(answers, fmt.Sprintf("%s %d (token %t, good %t)", ask.way, status, token != "", live))
		}
		return good, answers
	}
	for _, who := range []someone{limited, full} {
		if good, answers := ways(s.brokers[0], who); len(good) != 3 {
			t.Fatalf("UNKNOWN: %s, a full member, gets a good token without a project by %q alone: %q", who.name, good, answers)
		}
	}
	s.dispatch.Limit(t, limited.name)
	s.dispatch.AwaitTold(t)
	if good, answers := ways(s.brokers[1], limited); len(good) != 0 {
		t.Errorf("UNMET | DISPATCH ANSWERS: a limited person gets a good token by %q: %q", good, answers)
	} else {
		t.Logf("SEEN | DISPATCH ANSWERS: limited: %q", answers)
	}

	quiet := log.New(io.Discard, "", 0)
	page := func(code int, body string) string {
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}))
		server.Config.ErrorLog = quiet
		server.Start()
		t.Cleanup(server.Close)
		return server.URL
	}
	wrongCertificate := httptest.NewUnstartedServer(http.NotFoundHandler())
	wrongCertificate.Config.ErrorLog = quiet
	wrongCertificate.StartTLS()
	t.Cleanup(wrongCertificate.Close)
	nobody := httptest.NewServer(http.NotFoundHandler())
	nobody.Close()
	env := s.env
	for _, failure := range []struct {
		name, url string
		silent    bool
	}{
		{"NO CONNECTION", nobody.URL, true},
		{"ITS NAME IS NOT FOUND", "http://dispatch.tester.invalid", false},
		{"ITS CERTIFICATE IS WRONG", wrongCertificate.URL, false},
		{"A 404 WITHOUT A CODE", page(http.StatusNotFound, "404 page not found"), false},
		{"A 200 THAT CANNOT BE READ", page(http.StatusOK, "<html>"), false},
		{"A 200 THAT IS TOO LONG", page(http.StatusOK, `{"member_kind":"full","x":"`+strings.Repeat("x", 4<<20)+`"}`), false},
		{"AN EMPTY 200", page(http.StatusOK, ""), false},
		{"A 200 WITHOUT A KIND", page(http.StatusOK, "{}"), false},
		{"AN EMPTY 500", page(http.StatusInternalServerError, ""), false},
		{"A 503 WITH A PAGE", page(http.StatusServiceUnavailable, "<html>"), false},
	} {
		s.env = append(append([]string{}, env...), "BROKER_PROJECT_ACCESS_URL="+failure.url)
		s.start(t, copies...)
		for i, broker := range s.brokers {
			if good, answers := ways(broker, limited); len(good) > 0 {
				t.Errorf("UNMET | %s: copy %d gives a limited person a good token without a project by %q: %q", failure.name, i, good, answers)
			} else {
				t.Logf("SEEN | %s: copy %d, limited: %q", failure.name, i, answers)
			}
			good, answers := ways(broker, full)
			t.Logf("SEEN | %s: copy %d, full: %q", failure.name, i, answers)
			if failure.silent && len(good) != 3 {
				t.Errorf("UNMET | %s: copy %d gives a full member a good token by %q alone: %q", failure.name, i, good, answers)
			}
		}
		log := s.brokers[0].Log()
		t.Logf("SEEN | %s: the first copy's log names: no such host %t, a certificate %t", failure.name, strings.Contains(log, "no such host"), strings.Contains(log, "certificate"))
	}
}

func TestTesterALossBesideTheEndOfAPersonsSignIns(t *testing.T) {
	const rounds, more = 40, 1500
	s := newLossStand(t)
	s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
	apiToken := accountToken(t, s.cluster, s.key, apiAccount)
	project := s.publicProject(t)
	post := func(broker *brokerProcess, path string, body any) (int, string) {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+broker.Addr+path, bytes.NewReader(raw))
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		request.Header.Set("Authorization", "Bearer "+apiToken)
		request.Header.Set("Content-Type", "application/json")
		answer, err := http.DefaultClient.Do(request)
		if err != nil {
			return 0, err.Error()
		}
		defer answer.Body.Close()
		text, _ := io.ReadAll(answer.Body)
		return answer.StatusCode, string(text)
	}
	failedRevokes, failedLosses, told := 0, 0, 0
	for round := range rounds {
		name := fmt.Sprintf("both-%d@example.com", round)
		s.dispatch.AddPeople(t, name)
		for box := range 2 {
			form := signInForm(
				mintPersonToken(t, s.google, s.googleKey, name, deviceAudience, true, signInDomain),
				mintMachineToken(t, s.google, s.googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), fmt.Sprintf("both-box-%d-%d", round, box))
			form.Set("projects", project)
			newLiveBroker(s.nextCopy().Addr, proofKey(t)).exchanged(t, form)
		}
		made, err := s.db.Exec(t.Context(), `insert into oauth_access_tokens
			select (jsonb_populate_record(t, jsonb_build_object('signature', md5(random()::text)||i, 'request_id', gen_random_uuid()::text))).*
			from oauth_access_tokens t, generate_series(1, $1::int) i where lower(request #>> '{session,extra,person}') = $2 and active`, more, name)
		if err != nil || made.RowsAffected() != 2*more {
			t.Fatalf("UNKNOWN: round %d made %d more tokens (%v), want %d", round, made.RowsAffected(), err, 2*more)
		}
		var both sync.WaitGroup
		var revoke, loss int
		var revokeText, lossText string
		first, second := time.Duration(rand.IntN(15))*time.Millisecond, time.Duration(rand.IntN(15))*time.Millisecond
		both.Go(func() {
			time.Sleep(first)
			revoke, revokeText = post(s.brokers[0], "/v1/person-subjects/revoke", map[string]any{
				"person": name, "issuer": s.google.URL(), "subject": "109" + name, "holder_subject": "209" + name, "session_generation": 1,
			})
		})
		note := map[string]any{"losses": []map[string]any{{"id": uuid.NewString(), "person": name, "project": project, "limited": false, "recorded_at": time.Now().UTC()}}}
		both.Go(func() {
			time.Sleep(second)
			loss, lossText = post(s.brokers[1], "/v1/access-losses", note)
		})
		both.Wait()
		if revoke != http.StatusOK {
			failedRevokes++
			t.Logf("SEEN | round %d: the end of the sign-ins = %d %.200s", round, revoke, revokeText)
		} else if !strings.Contains(revokeText, `"signins":2`) {
			t.Errorf("UNKNOWN: round %d ended other than two sign-ins: %.300s", round, revokeText)
		}
		if loss != http.StatusNoContent {
			failedLosses++
			t.Logf("SEEN | round %d: the loss = %d %.200s", round, loss, lossText)
			if loss, lossText = post(s.brokers[1], "/v1/access-losses", note); loss != http.StatusNoContent {
				t.Errorf("UNMET | round %d: the loss told again = %d %.200s", round, loss, lossText)
			}
		}
		if loss == http.StatusNoContent {
			told++
		}
		if left := valueOf[int](t, s.cutStand, `select count(*) from oauth_access_tokens where lower(request #>> '{session,extra,person}') = $1 and active`, name); left != 0 {
			t.Errorf("UNMET | round %d: %d tokens of the person are still live after both", round, left)
		}
	}
	t.Logf("SEEN | A LOSS BESIDE THE END OF TWO SIGN-INS: of %d rounds, %d ends of the sign-ins failed and %d losses failed at first; %d losses were taken", rounds, failedRevokes, failedLosses, told)
	if failedRevokes > 0 {
		t.Errorf("UNMET | A LOSS BESIDE THE END OF TWO SIGN-INS: %d of %d requests of the person failed", failedRevokes, rounds)
	}
	deadlocks := 0
	for _, broker := range s.brokers {
		deadlocks += strings.Count(broker.Log(), "deadlock detected")
	}
	t.Logf("SEEN | A LOSS BESIDE THE END OF TWO SIGN-INS: the brokers' logs name %d deadlocks", deadlocks)
}

// testerWaiting answers how many backends of the database wait for a lock.
func (s *lossStand) testerWaiting(t *testing.T, want int, what string) {
	t.Helper()
	testwait.WithinPolling(t, 20*time.Second, 5*time.Millisecond, what, func() bool {
		return valueOf[int](t, s.cutStand, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`) >= want
	})
}

func TestTesterALossAndTheEndOfSignInsCross(t *testing.T) {
	const more = 5
	s := newLossStand(t)
	s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
	apiToken := accountToken(t, s.cluster, s.key, apiAccount)
	project := s.publicProject(t)
	type answer struct {
		status int
		text   string
	}
	post := func(broker *brokerProcess, path string, body any) answer {
		raw, err := json.Marshal(body)
		if err != nil {
			return answer{0, err.Error()}
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+broker.Addr+path, bytes.NewReader(raw))
		if err != nil {
			return answer{0, err.Error()}
		}
		request.Header.Set("Authorization", "Bearer "+apiToken)
		request.Header.Set("Content-Type", "application/json")
		got, err := http.DefaultClient.Do(request)
		if err != nil {
			return answer{0, err.Error()}
		}
		defer got.Body.Close()
		text, _ := io.ReadAll(got.Body)
		return answer{got.StatusCode, string(text)}
	}
	for round, holds := range []time.Duration{0, 1500 * time.Millisecond, 0, 1500 * time.Millisecond} {
		what := fmt.Sprintf("CROSSED LOCKS, ROUND %d", round)
		name := fmt.Sprintf("crossed-%d@example.com", round)
		s.dispatch.AddPeople(t, name)
		for box := range 2 {
			form := signInForm(
				mintPersonToken(t, s.google, s.googleKey, name, deviceAudience, true, signInDomain),
				mintMachineToken(t, s.google, s.googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), fmt.Sprintf("crossed-box-%d-%d", round, box))
			form.Set("projects", project)
			newLiveBroker(s.nextCopy().Addr, proofKey(t)).exchanged(t, form)
		}
		// The first sign-in that is ended gets the last tokens in the order of the locks, and the second one the first.
		for place, prefix := range []string{"zz", "00"} {
			made, err := s.db.Exec(t.Context(), `insert into oauth_access_tokens
				select (jsonb_populate_record(t, jsonb_build_object('signature', $1::text||md5(random()::text)||i, 'request_id', gen_random_uuid()::text))).*
				from oauth_access_tokens t, generate_series(1, $2::int) i
				where t.active and t.request #>> '{session,jwk_thumbprint}' = (select thumbprint from person_signins where person = $3 and revoked_at is null order by id offset $4 limit 1)`,
				prefix, more, name, place)
			if err != nil || made.RowsAffected() != more {
				t.Fatalf("UNKNOWN: %s: made %d more tokens (%v), want %d", what, made.RowsAffected(), err, more)
			}
		}
		held, err := s.db.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var last string
		if err := held.QueryRow(t.Context(), `select signature from oauth_access_tokens where active and lower(request #>> '{session,extra,person}') = $1
			order by signature desc limit 1 for update`, name).Scan(&last); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(last, "zz") {
			t.Fatalf("UNKNOWN: %s: the last token in order is %.6s..., want one of the first sign-in", what, last)
		}
		revoked, told := make(chan answer, 1), make(chan answer, 1)
		go func() {
			revoked <- post(s.brokers[0], "/v1/person-subjects/revoke", map[string]any{
				"person": name, "issuer": s.google.URL(), "subject": "109" + name, "holder_subject": "209" + name, "session_generation": 1,
			})
		}()
		s.testerWaiting(t, 1, what+": the end of the sign-ins to wait for the held token")
		note := map[string]any{"losses": []map[string]any{{"id": uuid.NewString(), "person": name, "project": project, "recorded_at": time.Now().UTC()}}}
		go func() { told <- post(s.brokers[1], "/v1/access-losses", note) }()
		s.testerWaiting(t, 2, what+": the loss to wait too")
		time.Sleep(holds)
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		ended, loss := testwait.Receive(t, "the end of the sign-ins", revoked), testwait.Receive(t, "the answer to the loss", told)
		t.Logf("SEEN | %s: the locks were let go %s after both waited; the end of the sign-ins = %d %.160s; the loss = %d %.160s; both were answered %s later", what, holds, ended.status, ended.text, loss.status, loss.text, time.Since(began).Round(time.Millisecond))
		if ended.status != http.StatusOK {
			t.Errorf("UNMET | %s: the end of the person's sign-ins failed with %d", what, ended.status)
		} else if !strings.Contains(ended.text, `"signins":2`) {
			t.Errorf("UNKNOWN: %s: it ended other than two sign-ins: %.300s", what, ended.text)
		}
		if loss.status != http.StatusNoContent {
			t.Logf("SEEN | %s: the loss failed at first with %d", what, loss.status)
			if again := post(s.brokers[1], "/v1/access-losses", note); again.status != http.StatusNoContent {
				t.Errorf("UNMET | %s: the loss told again = %d %.200s", what, again.status, again.text)
			}
		}
		if ended.status == http.StatusOK {
			if left := valueOf[int](t, s.cutStand, `select count(*) from oauth_access_tokens where lower(request #>> '{session,extra,person}') = $1 and active`, name); left != 0 {
				t.Errorf("UNMET | %s: %d tokens of the person are still live after both", what, left)
			}
		}
	}
	deadlocks := 0
	for _, broker := range s.brokers {
		deadlocks += strings.Count(broker.Log(), "deadlock detected")
	}
	t.Logf("SEEN | CROSSED LOCKS: the brokers' logs name %d deadlocks", deadlocks)
}
