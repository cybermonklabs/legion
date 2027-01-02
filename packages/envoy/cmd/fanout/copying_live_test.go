//go:build natslive && testhooks

package main

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	killLimit = 15 * time.Second
	stopLimit = service.DrainLimit
)

func TestTheOtherReplicaGoesOnWithinFifteenSecondsOfAKill(t *testing.T) {
	t.Parallel()
	c := newCopying(t, 1)
	c.createRecords(t)
	first, second, held := c.pair(t)
	killed := time.Now()
	if err := first.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	t.Logf("each slice goes on %s after the kill of the owner of %v at the latest", c.awaitMail(t, killed, killLimit), held)
	c.requireEachOnce(t)
	second.awaitReady(t)
}

func TestAReplicaThatIsStoppedHandsItsSlicesOverWithinTwentyFiveSeconds(t *testing.T) {
	t.Parallel()
	c := newCopying(t, 1)
	c.createRecords(t)
	first, _, held := c.pair(t)
	told := time.Now()
	if err := first.command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the replica to end", first.ended); err != nil {
		t.Errorf("the replica ended with %v, want every slice given back", err)
	}
	ended := time.Since(told)
	if ended > stopLimit {
		t.Errorf("the replica ended %s after the signal, want at most %s", ended, stopLimit)
	}
	t.Logf("the owner of %v ended %s after the signal, and each slice goes on %s after it at the latest", held, ended, c.awaitMail(t, told, stopLimit))
	c.requireEachOnce(t)
}

func TestTheProgramCopiesOnTwoSetsOfServers(t *testing.T) {
	t.Parallel()
	c := newCopying(t, 2)
	p := c.start(t, "NATIVE_NATS_URLS="+c.mailboxes.url, "ENVOY_FANOUT_QUIET_COPIES=4",
		"ENVOY_FANOUT_INSTRUCTIONS_FROM="+time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
	p.awaitReadyz(t, http.StatusServiceUnavailable, "do not stand yet")
	c.createRecords(t)
	p.awaitReady(t)
	if said := p.logs.String(); !strings.Contains(said, `"allowed":4,"in_force":1`) {
		t.Error("the program does not say that the build of the mailboxes' server keeps its quiet copies at one")
	}
	c.awaitPlaces(t)
	sendEach := func(text string) {
		for session := range c.sessions {
			if err := c.mail(session, text); err != nil {
				t.Fatal(err)
			}
		}
	}
	for session := range c.sessions {
		c.list(t, session)
		instruction, err := native.AgentInputSubject("acme", session, native.AgentInputInstruction)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.publish(session, instruction, "legion-daemon", "instruction", ""); err != nil {
			t.Fatal(err)
		}
		if err := c.publish(session, contracts.AgentTopicPrefix+session, "dispatch", "no source is checked for "+session, ofOpenProject("OPEN-1")); err != nil {
			t.Fatal(err)
		}
	}
	c.mailboxes.holdAnswers(native.MailboxStream)
	sendEach("stored without an answer")
	await(t, c, "copies that are stored and not answered", func() (int, bool) {
		held := c.mailboxes.answersHeld()
		return held, held > 0
	})
	c.mailboxes.end("")
	c.mailboxes.releaseAnswers()
	sendEach("after the connections were lost")
	c.requireEachOnce(t)
	requireListedSeries(t, c.requireCounted(t, p))
}

func TestTheSourceCheckKeepsAMessageFromEverybodyWhoseSourceMayNotStandOnItsSubject(t *testing.T) {
	t.Parallel()
	c := newCopying(t, 1)
	c.createRecords(t)
	if err := c.logJS.PurgeStream("KV_" + topology.PrivateProjectsBucket); err != nil {
		t.Fatal(err)
	}
	p := c.start(t, "ENVOY_FANOUT_SOURCE_CHECK=true", "ENVOY_FANOUT_INSTRUCTIONS_FROM="+time.Now().Add(-time.Minute).UTC().Format(time.RFC3339))
	p.awaitReady(t)
	c.awaitPlaces(t)
	const waits, event, everybody = "ses_0", "notifications.dispatch.issue.OPEN.OPEN-1.issue.updated", "everybody"
	for session := range c.sessions {
		follows := []string{"notifications.team.alpha"}
		if session == waits {
			follows = append(follows, event)
		}
		c.list(t, session, follows...)
	}
	if err := c.publish(waits, event, "dispatch", "waits until somebody says which projects are private", ofOpenProject("OPEN-1")); err != nil {
		t.Fatal(err)
	}
	for _, forged := range []string{"notifications.team.alpha", contracts.AgentTopicPrefix + waits} {
		if err := c.publish(everybody, forged, "dispatch", "stated as Dispatch's on "+forged, ofOpenProject("OPEN-1")); err != nil {
			t.Fatal(err)
		}
	}
	lastForged := c.sent[everybody][1].logSeq
	delete(c.sent, everybody)
	for session := range c.sessions {
		instruction, err := native.AgentInputSubject("acme", session, native.AgentInputInstruction)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(c.publish(session, instruction, "legion-daemon", "instruction", ""), c.mail(session, "mail")); err != nil {
			t.Fatal(err)
		}
	}
	await(t, c, "the two messages to count as forged", func() (float64, bool) {
		_, body := p.get("/metrics")
		forged := 0.0
		for slice := range native.FanoutSlices {
			forged += servedValue(body, fmt.Sprintf(`envoy_fanout_forged_messages_total{partition="%d",reason=%q}`, slice, native.ForgedSourceReason))
		}
		return forged, forged == 2
	})
	keys := c.readState(t)
	await(t, c, fmt.Sprintf("the slice of %s to have read the log up to %d", waits, lastForged), func() (uint64, bool) {
		place, known := c.place(t, keys, c.sessions[waits])
		return place.LogSeq, known && place.LogSeq >= lastForged
	})
	await(t, c, waits+" to be behind", func() (string, bool) {
		mark, _, err := keys.ReadBehind(testwait.Context(t), c.sessions[waits], waits)
		return fmt.Sprintf("%s %v", mark.Reason, err), err == nil && mark.Reason == native.FanoutBehindRightsNotReadable
	})
	c.log.statePrivateProjects(t)
	c.requireEachOnce(t)
}

func ofOpenProject(issue string) string {
	return fmt.Sprintf(`{"project":"OPEN","type":"issue.updated","issue_key":%q,"actor":{"kind":"user","id":"alice"},"payload":{}}`, issue)
}

// requireCounted waits until each slice reports its ages and the slices count every copy that stands in the
// mailboxes. It wants no fault among them, and returns the answer of /metrics.
func (c *copying) requireCounted(t *testing.T, p *replica) string {
	t.Helper()
	stood := c.copies(t)
	answer := await(t, c, fmt.Sprintf("both ages of each slice and %d stored copies", stood), func() (string, bool) {
		_, body := p.get("/metrics")
		stored := 0.0
		for slice := range native.FanoutSlices {
			of := fmt.Sprintf(`{partition="%d"}`, slice)
			if math.IsNaN(servedValue(body, "envoy_fanout_partition_late_seconds"+of)) || math.IsNaN(servedValue(body, "envoy_fanout_partition_lag_seconds"+of)) {
				return body, false
			}
			stored += servedValue(body, "envoy_fanout_partition_copies_stored_total"+of)
		}
		return body, stored == float64(stood)
	})
	for line := range strings.Lines(answer) {
		if strings.HasPrefix(line, "envoy_fanout_partition_faults_total{") && !strings.HasSuffix(line, " 0\n") {
			t.Errorf("in good order the program counts a fault: %s", line)
		}
	}
	if limit, setting := servedValue(answer, "envoy_fanout_quiet_copies_limit"), servedValue(answer, "envoy_fanout_quiet_copies_setting"); limit != 1 || setting != 4 {
		t.Errorf("the program keeps to %v quiet copies and is set to %v, want one and four", limit, setting)
	}
	return answer
}

// Dispatch writes the list of private projects. Where nobody has, an event of a project waits, and mail of none goes out.
func TestWithoutDispatchTheProgramCopiesMailOfNoProject(t *testing.T) {
	t.Parallel()
	c := newCopying(t, 1)
	c.createRecords(t)
	if err := c.logJS.PurgeStream("KV_" + topology.PrivateProjectsBucket); err != nil {
		t.Fatal(err)
	}
	c.start(t).awaitReady(t)
	c.awaitPlaces(t)
	follows := map[string]string{}
	for session := range c.sessions {
		follows[session] = fmt.Sprintf("OPEN-%d", len(follows)+1)
		c.list(t, session, "notifications.dispatch.issue.OPEN."+follows[session]+".issue.updated")
		if err := c.mail(session, session+" names no project"); err != nil {
			t.Fatal(err)
		}
	}
	c.requireEachOnce(t)

	withoutProject := c.copies(t)
	for session, issue := range follows {
		if err := c.publish(session, "notifications.dispatch.issue.OPEN."+issue+".issue.updated", "dispatch", issue+" has changed", ofOpenProject(issue)); err != nil {
			t.Fatal(err)
		}
	}
	keys := c.readState(t)
	for session, slice := range c.sessions {
		await(t, c, session+" to wait until somebody says which projects are private", func() (string, bool) {
			mark, _, err := keys.ReadBehind(testwait.Context(t), slice, session)
			return fmt.Sprintf("%s %v", mark.Reason, err), err == nil && mark.Reason == native.FanoutBehindRightsNotReadable
		})
	}
	if got := c.copies(t); got != withoutProject {
		t.Errorf("%d events of a project were copied although nobody has said which projects are private", got-withoutProject)
	}
	c.log.statePrivateProjects(t)
	c.requireEachOnce(t)
}
