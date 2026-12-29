//go:build unix

package main

import (
	"math"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

func TestASessionThatReplacesAMovedOneStartsOnItsPathForTheSamePersonAlone(t *testing.T) {
	t.Parallel()
	s := newPathStandWithDeployedTimes(t)
	s.start(t, []string{offersNative}, []string{offersNative})
	moved := func(p pathSession, move int) *nats.Conn {
		t.Helper()
		p.requireAdmittedOn(t, "legacy")
		s.move(t, p.name, pathAsked{Transfer: moveID(move), From: "legacy", To: "native"})
		return p.admittedOn(t, s.brokers[1], "native")
	}
	older, stranger := s.session(t, "ses_older"), s.sessionOf(t, listedAccount, "ses_of_another_person")
	olderConn := moved(older, 1)
	moved(stranger, 2)

	t.Run("the same person's session, still connected", func(t *testing.T) {
		newer := s.session(t, "ses_newer")
		token, told, problem := newer.token(t, s.brokers[0], older.name)
		if told != "native" || problem != "" {
			t.Fatalf("a token of the session that replaces a moved one names the path %q and the problem %q, want native and none", told, problem)
		}
		newer.admitted(t, token, "native")
		if err := olderConn.FlushTimeout(5 * time.Second); err != nil {
			t.Errorf("the older session's connection ended when the newer one connected: %v", err)
		}
	})

	t.Run("another person's session is answered as one that nobody has", func(t *testing.T) {
		asks := s.session(t, "ses_asks")
		began := time.Now()
		answers, lasts := make([]map[string]any, 2), make([]float64, 2)
		for i, replaced := range []string{stranger.name, "ses_that_nobody_has"} {
			status, answer := newLiveBroker(s.brokers[0].Addr, asks.proof).exchange(t, asks.form(t, replaced))
			token, _ := answer["access_token"].(string)
			if status != http.StatusOK || token == "" || answer["envoy_path"] != "legacy" {
				t.Errorf("the token request that names %s = %d with a token %t and the path %v, want 200 with one and legacy", replaced, status, token != "", answer["envoy_path"])
			}
			lasts[i], _ = answer["expires_in"].(float64)
			delete(answer, "access_token")
			delete(answer, "expires_in")
			answers[i] = answer
		}
		if !reflect.DeepEqual(answers[0], answers[1]) {
			t.Errorf("a replaced session of another person is answered %v and one that nobody has %v, want one answer", answers[0], answers[1])
		}
		if apart := math.Abs(lasts[0] - lasts[1]); apart > math.Ceil(time.Since(began).Seconds()) {
			t.Errorf("the two tokens last %v s and %v s, which the time between the requests does not explain", lasts[0], lasts[1])
		}
	})
}
