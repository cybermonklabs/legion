//go:build twobuild

package main

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFormCopiesOfABtwShownAsACard(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "FC33", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.session("S")
			post := c.comment("btw", s.target())
			s.expect("btw as the card", "btw@S#1")
			s.startsAgain()
			c.retry(post, s.target(), "btw")
			c.attemptReads(post, s.target(), 2, "sent btw duplicate with the line")
			s.expect("a Retry that the stream drops")
		}},
		{name: "FC34/one card and its line", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.session("S")
			s.hostDoes("silence")
			post := c.comment("btw", s.target())
			s.sees("btw@S#1")
			s.awaitUnheard()
			s.hostDoes("speak")
			s.expect("btw comes again")
			c.attemptReads(post, s.target(), 1, "sent btw with the line")
			c.requireNothingWithheld()
			c.retry(post, s.target(), "steer")
			c.attemptReads(post, s.target(), 2, "sent steer")
			s.expect("a Retry in steer", "steer@S#2 retry")
			c.hasNoLine(post, s.target(), 2)
		}},
		{name: "FC34/given back, then run on the current host", hosts: onTheOlderHost, run: func(c *copiesCase) {
			s := c.session("S")
			s.hostDoes("give-each-back")
			post := c.comment("btw", s.target())
			s.awaitGivenBack()
			s.startsOnTheCurrentHost()
			s.expect("btw comes to the current host", "btw@S#1")
			c.attemptReads(post, s.target(), 1, "sent btw")
			c.hasNoLine(post, s.target(), 1)
		}},
		{name: "FC39/a Retry in btw through the message route", hosts: onTheOlderHost, before: writesMessage, run: func(c *copiesCase) {
			s := c.session("S")
			reply := c.release1Reply("btw", s.target())
			c.attemptReads(reply, s.target(), 1, "sent btw with the line")
			s.expect("btw as the card", "btw@S#1")
			c.messageRetry(reply, "btw")
			c.attemptReads(reply, s.target(), 2, "sent btw duplicate with the line")
			c.attemptReads(reply, s.target(), 1, "sent btw with the line")
			s.expect("a Retry that the stream drops")
		}},
	})
}

func TestFormCopiesOfABtwRetriedBeforeItsReport(t *testing.T) {
	runCopiesRows(t, []copiesRow{
		{name: "FC34/a Retry before the report", hosts: onTheOlderHost, run: func(c *copiesCase) {
			held, release := c.reports.holdReports()
			defer release()
			s := c.session("S")
			post := c.comment("btw", s.target())
			s.sees("btw@S#1")
			testwait.Receive(c.t, "the listener's report of the card", held)
			c.hasNoLine(post, s.target(), 1)
			c.retry(post, s.target(), "btw")
			c.attemptReads(post, s.target(), 2, "sent btw duplicate")
			release()
			c.attemptReads(post, s.target(), 1, "sent btw with the line")
			c.attemptReads(post, s.target(), 2, "sent btw duplicate with the line")
			s.expect("no second card")
		}},
	})
}

func (c *copiesCase) requireNothingWithheld() {
	c.t.Helper()
	response, err := dispatchTestClient.Get(c.listener.URL + "/metrics")
	if err != nil {
		c.t.Fatalf("read the listener's metrics: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		c.t.Fatalf("the listener's metrics answered %d (%v)", response.StatusCode, err)
	}
	for line := range strings.Lines(string(body)) {
		series, value, counted := strings.Cut(strings.TrimSpace(line), "} ")
		withheld := strings.HasPrefix(series, "envoy_private_frames_withheld_total{") || strings.HasPrefix(series, "envoy_edge_github_withheld_total{")
		if counted && withheld && value != "0" {
			c.t.Errorf("the listener counts a withheld frame: %s", strings.TrimSpace(line))
		}
	}
}
