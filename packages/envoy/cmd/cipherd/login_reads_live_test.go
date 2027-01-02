//go:build unix

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func (s *pathStand) reads(t *testing.T) map[string]float64 {
	t.Helper()
	counts := map[string]float64{}
	for labels, count := range scrapeMetric(t, s.brokers[0].MetricsAddr(t), "broker_nats_callout_reads_total") {
		read, result, _ := strings.Cut(strings.TrimPrefix(labels, `read="`), `",result="`)
		counts[read+" "+strings.TrimSuffix(result, `"`)] = count
	}
	return counts
}

func (s *pathStand) requireMetricsOfThePool(t *testing.T, name string) {
	t.Helper()
	shown := scrapeMetric(t, s.brokers[0].MetricsAddr(t), "broker_nats_path_pool_connections")
	want := []string{`pool="` + name + `",state="busy"`, `pool="` + name + `",state="idle"`, `pool="` + name + `",state="opening"`}
	if got := slices.Sorted(maps.Keys(shown)); !slices.Equal(got, want) {
		t.Errorf("the metrics show the connections %v, want %v", got, want)
	}
}

func (s *pathStand) countedSince(t *testing.T, before map[string]float64) map[string]float64 {
	t.Helper()
	rose := map[string]float64{}
	for pair, count := range s.reads(t) {
		if more := count - before[pair]; more != 0 {
			rose[pair] = more
		}
	}
	return rose
}

func (s *pathStand) requireCounted(t *testing.T, what string, before, want map[string]float64) {
	t.Helper()
	if rose := s.countedSince(t, before); !maps.Equal(rose, want) {
		t.Errorf("%s raised the count of reads by %v, want %v", what, rose, want)
	}
}

// requireNoFailedRead allows one late read for each sign-in that a slow machine refused path_try_again, as
// the test then signs in again. The path and the project list each have a limit, so that read is either one.
func (s *pathStand) requireNoFailedRead(t *testing.T, when string) {
	t.Helper()
	failed := []string{"token no_answer", "token bad_row", "stop_record no_answer", "stop_record no_row", "stop_record bad_row",
		"path no_answer", "path bad_row", "project_list no_answer", "label_key no_answer", "label_key no_row", "label_key bad_row", "end no_answer"}
	late := map[string]bool{"path no_answer": true, "project_list no_answer": true}
	refused, counts := s.unreadPaths(t), s.reads(t)
	unread := 0.0
	for _, pair := range failed {
		count, stands := counts[pair]
		switch {
		case !stands:
			t.Errorf("%s the count of %s does not stand", when, pair)
		case late[pair]:
			unread += count
		case count != 0:
			t.Errorf("%s the count of %s is %v, want 0", when, pair, count)
		}
	}
	if unread != refused {
		t.Errorf("%s the counts of path and project_list no_answer add up to %v, want %v, one for each sign-in refused path_try_again", when, unread, refused)
	}
}

// requireRefusedAndCounted signs in again only where a slow machine missed the limit of a read, since such
// a read counts as no_answer in place of what the database holds.
func (p pathSession) requireRefusedAndCounted(t *testing.T, token, when string, want map[string]float64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a refused sign-in %s to raise the count of reads by %v", when, want), func() (map[string]float64, bool) {
		counted := p.reads(t)
		in := testwait.Receive(t, "the hub's answer to "+p.name, p.signInMeanwhile(token))
		p.requireRefused(t, in, when)
		rose := p.countedSince(t, counted)
		late := slices.ContainsFunc(slices.Collect(maps.Keys(rose)), func(pair string) bool {
			limit := hubPathLimit
			if strings.HasPrefix(pair, "stop_record ") {
				limit = natshold.ReadDeadline
			}
			return strings.HasSuffix(pair, " no_answer") && in.took >= limit
		})
		if !maps.Equal(rose, want) && !late {
			t.Fatalf("a refused sign-in %s raised the count of reads by %v after %s, want %v", when, rose, in.took, want)
		}
		return rose, maps.Equal(rose, want)
	})
}

func (p pathSession) awaitAdmitted(t *testing.T, token string) {
	t.Helper()
	testwait.Until(t, "the hub to admit "+p.name+" again", func() (string, bool) {
		conn, err := p.signIn(token)
		if err != nil {
			return err.Error(), false
		}
		conn.Close()
		return "", true
	})
}

func (p pathSession) tokenRequest(ctx context.Context, t *testing.T, broker *brokerProcess) *http.Request {
	t.Helper()
	return tokenRequestOf(ctx, t, broker, p.form(t))
}

func tokenRequestOf(ctx context.Context, t *testing.T, broker *brokerProcess, form url.Values) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+broker.Addr+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", formContentType)
	return request
}

func (p pathSession) askForAToken(request *http.Request) (told, problem string, err error) {
	response, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(p.proof, brokerTransport)}).Do(request)
	if err != nil {
		return "", "", err
	}
	defer response.Body.Close()
	var answer struct {
		Token   string `json:"access_token"`
		Path    string `json:"envoy_path"`
		Problem string `json:"envoy_path_problem"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return "", "", err
	}
	if response.StatusCode != http.StatusOK || answer.Token == "" {
		return "", "", fmt.Errorf("the token request was answered %d with an access token %t", response.StatusCode, answer.Token != "")
	}
	return answer.Path, answer.Problem, nil
}

func (p pathSession) requireTokenWithoutAPath(t *testing.T, callerLeavesAfter time.Duration) {
	t.Helper()
	const tries = 3
	counted := p.reads(t)
	for try := 1; ; try++ {
		ctx, leave := context.WithTimeout(t.Context(), callerLeavesAfter)
		told, problem, err := p.askForAToken(p.tokenRequest(ctx, t, p.brokers[0]))
		leave()
		if err != nil && try < tries {
			continue
		}
		if err != nil {
			t.Errorf("a caller that hangs up after %s got no token in %d tries: %v", callerLeavesAfter, tries, err)
			return
		}
		if told != "" || problem != "try_again" {
			t.Errorf("during the outage a token names the path %q and the problem %q, want none and try_again", told, problem)
		}
		rose := p.countedSince(t, counted)
		if unread := rose["path no_answer"]; len(rose) != 1 || unread < 1 || unread > float64(try) {
			t.Errorf("%d token requests raised the count of reads by %v, want path no_answer alone, once for each that was answered", try, rose)
		}
		return
	}
}

const (
	hubPathLimit   = 200 * time.Millisecond
	tokenPathLimit = time.Second
)

func (p pathSession) requireCountOfAnsweredReads(t *testing.T, token string, want map[string]float64) {
	t.Helper()
	testwait.UntilPolling(t, pathAskEvery, "a sign-in and a token request whose reads are in time", func() (string, bool) {
		counted, began := p.reads(t), time.Now()
		conn, err := p.signIn(token)
		if took := time.Since(began); err != nil && took < hubPathLimit {
			t.Fatalf("the sign-in of %s ended after %s with %v, want a login", p.name, took, err)
		}
		if err != nil {
			return "the sign-in took too long: " + err.Error(), false
		}
		conn.Close()
		began = time.Now()
		_, told, problem := p.token(t, p.brokers[0])
		if took := time.Since(began); told == "" && took < tokenPathLimit {
			t.Errorf("a token request of %s was answered after %s without a path (%s)", p.name, took, problem)
			t.Fatalf("reads since the sign-in began: %v", p.countedSince(t, counted))
		}
		if told == "" {
			return "the token request took too long", false
		}
		p.requireCounted(t, "a sign-in and a token request", counted, want)
		return "", true
	})
}

func TestAnOutageOfTheLoginsDatabaseShowsInTheCountOfItsReads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		readsStops, stalls bool
		signIn             string
	}{
		{"refuses_with_the_stop_read", true, false, "stop_record no_answer"},
		{"hangs_with_the_stop_read", true, true, "stop_record no_answer"},
		{"refuses", false, false, "path no_answer"},
		{"hangs", false, true, "path no_answer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			through, address, database := awayFrom(t, storetest.DatabaseURL(t))
			through.route(database)
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			settings := []string{offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + address}
			holdKey, holdPublic := holdKeyText(t)
			if row.readsStops {
				settings = append(settings, "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS="+holdPublic)
			}
			s.start(t, settings)
			if row.readsStops {
				s.holdWriters(t, holdKey)
			}
			p := s.session(t, "ses_on_native")
			token, _, _ := p.token(t, s.brokers[0])
			p.admitted(t, token, "native").Close()
			s.requireNoFailedRead(t, "before the outage")

			through.takeAway(row.stalls)
			if row.readsStops {
				counted := s.reads(t)
				if err := connectService(t, s.hub, natscred.ServiceUser, s.operatorToken(t)); err != nil {
					t.Errorf("the hub refused the operator during the outage: %v", err)
				}
				s.requireCounted(t, "the operator's sign-in", counted, map[string]float64{"stop_record no_answer": 1})
			}
			counted := s.reads(t)
			p.refused(t, token, "during the outage")
			s.requireCounted(t, "the refused sign-in", counted, map[string]float64{"token ok": 1, row.signIn: 1})
			p.requireTokenWithoutAPath(t, 2*time.Second)

			through.route(database)
			p.awaitAdmitted(t, token)
			after := map[string]float64{"token ok": 1, "path ok": 2, "project_list ok": 2}
			if row.readsStops {
				after["stop_record ok"] = 1
			}
			p.requireCountOfAnsweredReads(t, token, after)
		})
	}
}

func (s *pathStand) requireCalloutRefusal(t *testing.T, reasons map[string]string) string {
	t.Helper()
	record := s.brokers[0].AwaitRecord(t, "natscallout: refused NATS connections", nil)
	for label, reason := range reasons {
		detail, _ := record[label+"_first"].(string)
		if record["count"] == float64(1) && record[label] == float64(1) &&
			strings.HasPrefix(detail, reason+" (session from ") {
			return detail
		}
	}
	t.Fatalf("the broker reported %v, want one session refusal for one of %v", record, reasons)
	return ""
}

func TestAnOutageOfTheOneDatabaseShowsInTheCountOfTheTokensReads(t *testing.T) {
	t.Parallel()
	for name, stalls := range map[string]bool{"refuses": false, "hangs": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			databaseURL := storetest.DatabaseURL(t)
			through, address, database := awayFrom(t, databaseURL)
			capped, err := url.Parse(address)
			if err != nil {
				t.Fatal(err)
			}
			query := capped.Query()
			query.Set("pool_max_conns", "4")
			capped.RawQuery = query.Encode()
			address = capped.String()
			through.route(database)
			s := newPathStandOn(t, address, pathBuild("7s"))
			s.start(t, []string{offersNative, startsOnNative})
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("the broker's log:\n%s", s.brokers[0].Output.String())
				}
			})
			p := s.session(t, "ses_on_native")
			token, _, _ := p.token(t, s.brokers[0])
			p.admitted(t, token, "native").Close()
			s.requireNoFailedRead(t, "before the outage")
			direct := connectTo(t, databaseURL)
			tokenRows := func() []string {
				var versions []string
				if err := direct.QueryRow(t.Context(), `select array(
					select 'access:' || xmin::text || ':' || ctid::text from oauth_access_tokens
					union all
					select 'narrowed:' || xmin::text || ':' || ctid::text from oauth_narrowed_access_tokens
					order by 1
				)`).Scan(&versions); err != nil {
					t.Fatalf("read access token row versions: %v", err)
				}
				return versions
			}
			before := tokenRows()
			if len(before) == 0 {
				t.Fatal("the issued token left no rows to check during the outage")
			}

			through.takeAway(stalls)
			counted := s.reads(t)
			p.refused(t, token, "during the outage")
			s.requireCounted(t, "the sign-in refused at the policy head", counted, nil)
			if stalls {
				testwait.Until(t, "the broker to open a connection into the silent database", func() (int, bool) {
					held := through.stalled()
					return held, held > 0
				})
			}
			reasons := map[string]string{"broker_unreachable": "broker unreachable: the committed policy could not be checked"}
			if stalls {
				reasons["budget"] = "decision exceeded its budget at the committed policy generation"
			}
			s.requireCalloutRefusal(t, reasons)
			if after := tokenRows(); !slices.Equal(after, before) {
				t.Errorf("the refused sign-in left access token row versions %v, want %v", after, before)
			}
			through.route(database)
			p.awaitAdmitted(t, token)
			p.requireCountOfAnsweredReads(t, token, map[string]float64{"token ok": 1, "path ok": 2, "project_list ok": 2})
		})
	}
	t.Run("token_read", func(t *testing.T) {
		t.Parallel()
		s := newPathStandOn(t, storetest.URL(t, "lock_timeout=100ms"), pathBuild("7s"))
		s.start(t, []string{offersNative, startsOnNative})
		p := s.session(t, "ses_on_native")
		token, _, _ := p.token(t, s.brokers[0])
		p.admitted(t, token, "native").Close()
		s.requireNoFailedRead(t, "before the token table is locked")

		locked := connectTo(t, s.databaseURL)
		if _, err := locked.Exec(t.Context(), `begin; lock table oauth_access_tokens in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		counted := s.reads(t)
		p.refused(t, token, "while the access token table is locked")
		detail := s.requireCalloutRefusal(t, map[string]string{
			"broker_unreachable": "broker unreachable: the token's introspection failed",
		})
		if !strings.Contains(detail, "read token session:") || !strings.Contains(detail, "SQLSTATE 55P03") {
			t.Errorf("the broker refused the sign-in with %q, want a lock timeout reading the token session", detail)
		}
		s.requireCounted(t, "the sign-in refused at the token read", counted, map[string]float64{"token no_answer": 1})
		if _, err := locked.Exec(t.Context(), `rollback`); err != nil {
			t.Fatal(err)
		}
		p.awaitAdmitted(t, token)
	})
}

func TestTheCountOfReadsTellsAMissingStopRowFromOneThatDoesNotVerify(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	holdKey, holdPublic := holdKeyText(t)
	s.start(t, []string{offersNative, startsOnNative, "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic})
	p := s.session(t, "ses_on_native")
	token, _, _ := p.token(t, s.brokers[0])
	p.requireRefusedAndCounted(t, token, "while the stop record has no row", map[string]float64{"token ok": 1, "stop_record no_row": 1})

	s.holdWriters(t, holdKey)
	database := connectTo(t, s.databaseURL)
	for _, row := range []struct{ damage, when string }{
		{`sig = 'AAAA'`, "while the stop record's row does not verify"},
		{`updated_at = 'infinity'`, "while the stop record's row does not scan"},
	} {
		if _, err := database.Exec(t.Context(), `update nats_hold set reason = 'example', `+row.damage); err != nil {
			t.Fatal(err)
		}
		p.requireRefusedAndCounted(t, token, row.when, map[string]float64{"token ok": 1, "stop_record bad_row": 1})
	}
}

func TestAStoredPathThatThisReleaseDoesNotKnowCountsAsABadRow(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	s.start(t, []string{offersNative, startsOnNative})
	p := s.session(t, "ses_on_native")
	token, _, _ := p.token(t, s.brokers[0])
	p.admitted(t, token, "native").Close()
	if _, err := connectTo(t, s.databaseURL).Exec(t.Context(), `update session_paths set path = 'example-later'`); err != nil {
		t.Fatal(err)
	}
	p.requireRefusedAndCounted(t, token, "while its stored path is unknown", map[string]float64{"token ok": 1, "path bad_row": 1})
	counted := s.reads(t)
	if _, told, problem := p.token(t, s.brokers[0]); told != "" || problem != "try_again" {
		t.Errorf("a token over an unknown path names the path %q and the problem %q, want none and try_again", told, problem)
	}
	s.requireCounted(t, "the token request", counted, map[string]float64{"path bad_row": 1})
}

func TestADispatchThatDoesNotAnswerIsNoFailedReadOfADatabase(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{project: {Visibility: "public"}}, map[string]string{person: projectaccess.MemberFull})
	dispatch.SetNotHeldUntil(person, time.Now().Add(time.Hour))
	settings := []string{offersNative, startsOnNative, "BROKER_HOLD_REQUIRES_DEADLINE=true", "BROKER_PROJECT_ACCESS_URL=" + dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE=" + writeTempFile(t, "dispatch-access-token", []byte(dispatch.Token+"\n"))}
	s.start(t, settings)
	p := s.session(t, "ses_on_native")
	token, _, _ := p.token(t, s.brokers[0])
	s.start(t, settings)
	kept := connectTo(t, s.databaseURL)
	for _, table := range []string{"person_standing", "person_member_kind"} {
		testwait.Eventually(t, table+" to forget Dispatch's answer about the person, since a kept one lets the session in", func() bool {
			forgotten, err := kept.Exec(t.Context(), `delete from `+table)
			if err != nil {
				t.Fatal(err)
			}
			return forgotten.RowsAffected() > 0
		})
	}
	dispatch.SetStall(time.Minute)
	asked, counted := dispatch.Calls(), s.reads(t)
	p.refused(t, token, "while Dispatch does not say whether its person is held")
	if dispatch.Calls() == asked {
		t.Fatal("the sign-in asked Dispatch nothing, so it proves nothing")
	}
	if ok := s.reads(t)["token ok"] - counted["token ok"]; ok != 1 {
		t.Errorf("a sign-in that waits on Dispatch raised token's ok by %v, want 1", ok)
	}
	s.requireNoFailedRead(t, "after a sign-in that waited on Dispatch")
}

func TestOneSlowReadCountsBesideThoseThatAreAnswered(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	s.start(t, []string{offersNative, startsOnNative})
	s.requireMetricsOfThePool(t, "paths")
	slow, moved, other := s.session(t, "ses_slow"), s.session(t, "ses_moved"), s.session(t, "ses_other")
	tokens := map[string]string{}
	for _, p := range []pathSession{slow, moved, other} {
		tokens[p.name], _, _ = p.token(t, s.brokers[0])
		p.admitted(t, tokens[p.name], "native").Close()
	}
	s.moved(t, moved.name, pathAsked{Transfer: moveID(1), From: "native", To: "legacy"})
	locked, watch := connectTo(t, s.databaseURL), connectTo(t, s.databaseURL)
	if _, err := locked.Exec(t.Context(), `begin; select from session_paths where session = 'ses_slow' for update`); err != nil {
		t.Fatal(err)
	}
	waits := func() bool { return len(storetest.LockWaitersBehind(t, watch, locked.PgConn().PID())) > 0 }
	testwait.UntilPolling(t, pathAskEvery, "two sign-ins that are answered while the path of a third one is read", func() (string, bool) {
		testwait.Until(t, "the read of the round before to end", func() (bool, bool) { return true, !waits() })
		counted, unread := s.reads(t), s.unreadPaths(t)
		signing := slow.signInMeanwhile(tokens[slow.name])
		over := testwait.UntilPolling(t, time.Millisecond, "the slow read to wait, or its sign-in to end", func() (*signedIn, bool) {
			select {
			case in := <-signing:
				return &in, true
			default:
				return nil, waits()
			}
		})
		if over != nil {
			slow.requireRefused(t, *over, "while its path takes longer than the read may")
			return "the slow read was over before it was seen", false
		}
		refusing, admitting := moved.signInMeanwhile(tokens[moved.name]), other.signInMeanwhile(tokens[other.name])
		refused := testwait.Receive(t, "the hub's answer to the session that moved", refusing)
		admitted := testwait.Receive(t, "the hub's answer to the other session", admitting)
		together := waits()
		slow.requireRefused(t, testwait.Receive(t, "the end of the slow sign-in", signing), "while its path takes longer than the read may")
		moved.requireRefused(t, refused, "with a token from before its move")
		if admitted.err == nil {
			admitted.conn.Close()
		}
		switch more := s.unreadPaths(t) - unread; {
		case !together:
			return "the slow read was over before the others were answered", false
		case more != 1:
			return fmt.Sprintf("%v sign-ins could not read their path", more), false
		case admitted.err != nil:
			t.Fatalf("the other session was refused beside the slow read: %v", admitted.err)
		}
		s.requireCounted(t, "one slow read beside two answered ones", counted, map[string]float64{"token ok": 3, "path no_answer": 1, "path ok": 2, "project_list ok": 1})
		return "", true
	})
}

func TestABrokerWithoutAHubCountsThePathsThatItReadsForTokens(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	withoutAHub := slices.DeleteFunc(slices.Clone(s.env), func(setting string) bool { return strings.HasPrefix(setting, "BROKER_NATS_") })
	s.brokers = []*brokerProcess{startBroker(t, brokerOptions{Binary: s.binary, Env: withoutAHub})}
	p := s.session(t, "ses_without_a_hub")
	s.requireNoFailedRead(t, "before a token")
	counted := s.reads(t)
	if _, told, problem := p.token(t, s.brokers[0]); told != "legacy" {
		t.Fatalf("a token names the path %q and the problem %q, want legacy", told, problem)
	}
	s.requireCounted(t, "the token request", counted, map[string]float64{"path ok": 1})
	s.requireMetricsOfThePool(t, "login")
}

func TestTheListOfProjectsCountsUnderAWordOfItsOwn(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	s.start(t, []string{offersNative, startsOnNative})
	before := s.reads(t)
	for _, pair := range []string{"project_list ok", "project_list no_answer"} {
		if count, stands := before[pair]; !stands || count != 0 {
			t.Errorf("before the first list the count of %s is %v (it stands: %t), want 0", pair, count, stands)
		}
	}
	p := s.session(t, "ses_on_native")
	token, _, _ := p.token(t, s.brokers[0])
	p.admitted(t, token, "native").Close()
	locked := connectTo(t, s.databaseURL)
	if _, err := locked.Exec(t.Context(), `update session_lists set projects = '{EXAMPLE}', ends_at = ends_at + interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	p.requireRefusedAndCounted(t, token, "while another list is held", map[string]float64{"token ok": 1, "path ok": 1, "project_list ok": 1})
	counted := s.reads(t)
	if _, told, problem := p.token(t, s.brokers[0]); told != "native" || problem != "another_list" {
		t.Errorf("while another list is held a token names the path %q and the problem %q, want native and another_list", told, problem)
	}
	s.requireCounted(t, "the token with another list", counted, map[string]float64{"path ok": 1, "project_list ok": 1})

	if _, err := locked.Exec(t.Context(), `begin; lock table session_lists in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	p.requireRefusedAndCounted(t, token, "while its list cannot be read", map[string]float64{"token ok": 1, "path ok": 1, "project_list no_answer": 1})
	counted = s.reads(t)
	if _, told, problem := p.token(t, s.brokers[0]); told != "" || problem != "try_again" {
		t.Errorf("while its list cannot be read a token names the path %q and the problem %q, want none and try_again", told, problem)
	}
	s.requireCounted(t, "the token request", counted, map[string]float64{"path ok": 1, "project_list no_answer": 1})
}

func TestACallerThatHangsUpDuringAReadRaisesNoCount(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	s.start(t, []string{offersNative, startsOnNative})
	p := s.session(t, "ses_on_native")
	p.requireAdmittedOn(t, "native")
	locked, watch := connectTo(t, s.databaseURL), connectTo(t, s.databaseURL)
	if _, err := locked.Exec(t.Context(), `begin; lock table session_paths in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	waiting := func() int { return len(storetest.LockWaitersBehind(t, watch, locked.PgConn().PID())) }
	counted := s.reads(t)
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	request := p.tokenRequest(ctx, t, s.brokers[0])
	ended := make(chan error, 1)
	go func() {
		told, problem, err := p.askForAToken(request)
		if err == nil {
			err = fmt.Errorf("the token request was answered with the path %q and the problem %q", told, problem)
		}
		ended <- err
	}()
	testwait.Until(t, "the read of the path to wait", func() (int, bool) {
		count := waiting()
		return count, count == 1
	})
	hangUp()
	if err := testwait.Receive(t, "the caller's end", ended); ctx.Err() == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("the caller's request ended with %v, want its own end", err)
	}
	testwait.Until(t, "the read of the path to end", func() (int, bool) {
		count := waiting()
		return count, count == 0
	})
	if _, err := locked.Exec(t.Context(), `rollback`); err != nil {
		t.Fatal(err)
	}
	s.requireCounted(t, "the caller that hung up", counted, map[string]float64{})
}
