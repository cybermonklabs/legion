//go:build unix

package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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

func (s *pathStand) requireCounted(t *testing.T, what string, before, want map[string]float64) {
	t.Helper()
	rose := map[string]float64{}
	for pair, count := range s.reads(t) {
		if more := count - before[pair]; more != 0 {
			rose[pair] = more
		}
	}
	if !maps.Equal(rose, want) {
		t.Errorf("%s raised the count of reads by %v, want %v", what, rose, want)
	}
}

func (s *pathStand) requireNoFailedRead(t *testing.T, when string) {
	t.Helper()
	failed := []string{"token no_answer", "token bad_row", "stop_record no_answer", "stop_record no_row", "stop_record bad_row",
		"path no_answer", "path bad_row", "project_list no_answer", "label_key no_answer", "label_key no_row", "label_key bad_row"}
	counts := s.reads(t)
	for _, pair := range failed {
		if count, stands := counts[pair]; !stands || count != 0 {
			t.Errorf("%s the count of %s is %v (it stands: %t), want 0", when, pair, count, stands)
		}
	}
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
			counted = s.reads(t)
			if _, told, problem := p.token(t, s.brokers[0]); told != "" || problem != "try_again" {
				t.Errorf("during the outage a token names the path %q and the problem %q, want none and try_again", told, problem)
			}
			s.requireCounted(t, "the token request", counted, map[string]float64{"path no_answer": 1})

			through.route(database)
			p.awaitAdmitted(t, token)
			counted = s.reads(t)
			p.admitted(t, token, "native").Close()
			after := map[string]float64{"token ok": 1, "path ok": 2, "project_list ok": 2}
			if row.readsStops {
				after["stop_record ok"] = 1
			}
			p.token(t, s.brokers[0])
			s.requireCounted(t, "a sign-in and a token request after the outage", counted, after)
		})
	}
}

func TestAnOutageOfTheOneDatabaseShowsInTheCountOfTheTokensReads(t *testing.T) {
	t.Parallel()
	for name, stalls := range map[string]bool{"refuses": false, "hangs": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			through, address, database := awayFrom(t, storetest.DatabaseURL(t))
			through.route(database)
			s := newPathStandOn(t, address, pathBuild("7s"))
			s.start(t, []string{offersNative, startsOnNative})
			p := s.session(t, "ses_on_native")
			token, _, _ := p.token(t, s.brokers[0])
			p.admitted(t, token, "native").Close()
			s.requireNoFailedRead(t, "before the outage")

			through.takeAway(stalls)
			counted := s.reads(t)
			p.refused(t, token, "during the outage")
			s.requireCounted(t, "the refused sign-in", counted, map[string]float64{"token no_answer": 1})
			through.route(database)
			p.awaitAdmitted(t, token)
		})
	}
}

func TestTheCountOfReadsTellsAMissingStopRowFromOneThatDoesNotVerify(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	holdKey, holdPublic := holdKeyText(t)
	s.start(t, []string{offersNative, startsOnNative, "BROKER_NATS_HOLD_READ=true", "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic})
	p := s.session(t, "ses_on_native")
	token, _, _ := p.token(t, s.brokers[0])
	counted := s.reads(t)
	p.refused(t, token, "while the stop record has no row")
	s.requireCounted(t, "the sign-in without a row", counted, map[string]float64{"token ok": 1, "stop_record no_row": 1})

	s.holdWriters(t, holdKey)
	if _, err := connectTo(t, s.databaseURL).Exec(t.Context(), `update nats_hold set reason = 'example', sig = 'AAAA'`); err != nil {
		t.Fatal(err)
	}
	counted = s.reads(t)
	p.refused(t, token, "while the stop record's row does not verify")
	s.requireCounted(t, "the sign-in over a row that does not verify", counted, map[string]float64{"token ok": 1, "stop_record bad_row": 1})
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
	counted := s.reads(t)
	p.refused(t, token, "while its stored path is unknown")
	s.requireCounted(t, "the refused sign-in", counted, map[string]float64{"token ok": 1, "path bad_row": 1})
	counted = s.reads(t)
	if _, told, problem := p.token(t, s.brokers[0]); told != "" || problem != "try_again" {
		t.Errorf("a token over an unknown path names the path %q and the problem %q, want none and try_again", told, problem)
	}
	s.requireCounted(t, "the token request", counted, map[string]float64{"path bad_row": 1})
}

func TestADispatchThatDoesNotAnswerIsNoFailedReadOfADatabase(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{project: {Visibility: "public"}}, map[string]string{person: projectaccess.MemberFull})
	settings := []string{offersNative, startsOnNative, "BROKER_PROJECT_ACCESS_URL=" + dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE=" + writeTempFile(t, "dispatch-access-token", []byte(dispatch.Token+"\n"))}
	s.start(t, settings)
	p := s.session(t, "ses_on_native")
	token, _, _ := p.token(t, s.brokers[0])
	s.start(t, settings)
	dispatch.SetStall(time.Minute)
	asked, counted := dispatch.Calls(), s.reads(t)
	if conn, err := p.signIn(token); err == nil {
		conn.Close()
	}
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
	slow, moved, other := s.session(t, "ses_slow"), s.session(t, "ses_moved"), s.session(t, "ses_other")
	tokens := map[string]string{}
	for _, p := range []pathSession{slow, moved, other} {
		tokens[p.name], _, _ = p.token(t, s.brokers[0])
		p.admitted(t, tokens[p.name], "native").Close()
	}
	s.moved(t, moved.name, pathAsked{Transfer: moveID(1), From: "native", To: "legacy"})
	locked := connectTo(t, s.databaseURL)
	if _, err := locked.Exec(t.Context(), `begin; select from session_paths where session = 'ses_slow' for update`); err != nil {
		t.Fatal(err)
	}
	counted := s.reads(t)
	slow.refused(t, tokens[slow.name], "while its path takes longer than the read may")
	moved.refused(t, tokens[moved.name], "with a token from before its move")
	other.admitted(t, tokens[other.name], "native").Close()
	s.requireCounted(t, "one slow read beside two answered ones", counted, map[string]float64{"token ok": 3, "path no_answer": 1, "path ok": 2, "project_list ok": 1})
}

func TestTheListOfProjectsCountsUnderAWordOfItsOwn(t *testing.T) {
	t.Parallel()
	s := newPathStandOn(t, storetest.DatabaseURL(t), pathBuild("7s"))
	s.start(t, []string{offersNative, startsOnNative})
	p := s.session(t, "ses_on_native")
	token, _, _ := p.token(t, s.brokers[0])
	p.admitted(t, token, "native").Close()
	locked := connectTo(t, s.databaseURL)
	if _, err := locked.Exec(t.Context(), `update session_lists set projects = '{EXAMPLE}', ends_at = ends_at + interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	counted := s.reads(t)
	p.refused(t, token, "while another list is held")
	s.requireCounted(t, "the sign-in with another list", counted, map[string]float64{"token ok": 1, "path ok": 1, "project_list ok": 1})
	counted = s.reads(t)
	if _, told, problem := p.token(t, s.brokers[0]); told != "native" || problem != "another_list" {
		t.Errorf("while another list is held a token names the path %q and the problem %q, want native and another_list", told, problem)
	}
	s.requireCounted(t, "the token with another list", counted, map[string]float64{"path ok": 1, "project_list ok": 1})

	if _, err := locked.Exec(t.Context(), `begin; lock table session_lists in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	counted = s.reads(t)
	p.refused(t, token, "while its list cannot be read")
	s.requireCounted(t, "the refused sign-in", counted, map[string]float64{"token ok": 1, "path ok": 1, "project_list no_answer": 1})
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
	waiting := func() (int, error) {
		var count int
		err := watch.QueryRow(t.Context(), `select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like '%session_paths%'`).Scan(&count)
		return count, err
	}
	counted := s.reads(t)
	ctx, hangUp := context.WithCancel(t.Context())
	defer hangUp()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+s.brokers[0].Addr+"/v1/oauth/token", strings.NewReader(p.form(t).Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	ended := make(chan error, 1)
	go func() {
		response, err := newLiveBroker(s.brokers[0].Addr, p.proof).dpop.Do(request)
		if err == nil {
			_ = response.Body.Close()
			err = fmt.Errorf("the token request was answered %d", response.StatusCode)
		}
		ended <- err
	}()
	testwait.Until(t, "the read of the path to wait", func() (int, bool) {
		count, err := waiting()
		return count, err == nil && count == 1
	})
	hangUp()
	if err := testwait.Receive(t, "the caller's end", ended); ctx.Err() == nil || !strings.Contains(err.Error(), context.Canceled.Error()) {
		t.Fatalf("the caller's request ended with %v, want its own end", err)
	}
	testwait.Until(t, "the read of the path to end", func() (int, bool) {
		count, err := waiting()
		return count, err == nil && count == 0
	})
	if _, err := locked.Exec(t.Context(), `rollback`); err != nil {
		t.Fatal(err)
	}
	s.requireCounted(t, "the caller that hung up", counted, map[string]float64{})
}
