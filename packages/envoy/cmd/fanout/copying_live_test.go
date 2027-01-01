//go:build natslive && testhooks

package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	killLimit = 15 * time.Second
	stopLimit = service.DrainLimit
)

type replica struct {
	command *exec.Cmd
	logs    *logtest.Buffer
	address string
	ended   chan error
}

func (c *copying) start(t *testing.T, settings ...string) *replica {
	t.Helper()
	p := &replica{command: exec.Command(os.Args[0]), logs: &logtest.Buffer{}, ended: make(chan error, 1)}
	p.command.Env = append([]string{
		childSetting + "=" + childOfMain, "TEST_TIMEOUT=", "NATS_URLS=" + c.log.url, "ENVOY_FANOUT_NATS_TOKEN_FILE=" + c.token,
		fmt.Sprintf("ENVOY_FANOUT_HEALTH_PORT=%d", freePort(t)),
	}, settings...)
	p.command.Stdout, p.command.Stderr = io.Discard, p.logs
	if err := p.command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.ended <- p.command.Wait() }()
	t.Cleanup(func() {
		_ = p.command.Process.Kill()
		if true {
			t.Logf("process %d said:\n%s", p.command.Process.Pid, p.logs)
		}
	})
	p.address = testwait.Until(t, "the program to say where its health is", func() (string, bool) {
		found := regexp.MustCompile(`"health_listen":"[^"]*:(\d+)"`).FindStringSubmatch(p.logs.String())
		if found == nil {
			return p.logs.String(), false
		}
		return "http://127.0.0.1:" + found[1], true
	})
	return p
}

func (p *replica) awaitReady(t *testing.T) {
	t.Helper()
	p.awaitReadyz(t, http.StatusOK, "")
}

func (p *replica) awaitReadyz(t *testing.T, status int, says string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("/readyz to answer %d with %q", status, says), func() (string, bool) {
		response, err := http.Get(p.address + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return string(body), response.StatusCode == status && strings.Contains(string(body), says)
	})
}

// pair starts two replicas that share the slices, with mail on its way to sessions of each slice. It returns
// them and the slices of the first.
func (c *copying) pair(t *testing.T) (first, second *replica, slicesOfFirst []int) {
	t.Helper()
	first = c.start(t)
	first.awaitReady(t)
	var own string
	testwait.Until(t, "the first replica to hold each slice", func() (map[string][]int, bool) {
		held := c.owners(t)
		for process, of := range held {
			own = process
			return held, len(of) == native.FanoutSlices
		}
		return held, false
	})
	t.Logf("TMP %s places", time.Now())
	c.awaitPlaces(t)
	t.Logf("TMP %s lists", time.Now())
	for session := range c.sessions {
		c.list(t, session)
	}
	t.Logf("TMP %s sending", time.Now())
	c.keepSending(t)
	second = c.start(t)
	second.awaitReady(t)
	held := testwait.Until(t, "the replicas to share the slices", func() (map[string][]int, bool) {
		held := c.owners(t)
		return held, len(held) == 2 && len(held[own]) == native.FanoutSlices/2
	})
	t.Logf("TMP %s shared", time.Now())
	if c.awaitMail(t, time.Now(), 20*time.Second); t.Failed() {
		t.FailNow()
	}
	return first, second, held[own]
}

func TestTheOtherReplicaGoesOnWithinFifteenSecondsOfAKill(t *testing.T) {
	t.Parallel()
	c := newCopying(t, 1)
	c.createRecords(t)
	first, second, held := c.pair(t)
	killed := time.Now()
	t.Logf("TMP %s killed", killed)
	if err := first.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	t.Logf("each slice goes on %s after the kill of the owner of %v at the latest", c.awaitMail(t, killed, killLimit), held)
	t.Logf("TMP %s require", time.Now())
	c.requireEachOnce(t)
	t.Logf("TMP %s required", time.Now())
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
	t.Logf("TMP %s require", time.Now())
	c.requireEachOnce(t)
	t.Logf("TMP %s required", time.Now())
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
		if err := c.publish(session, instruction, "legion-daemon", "instruction"); err != nil {
			t.Fatal(err)
		}
	}
	c.mailboxes.holdAnswers(native.MailboxStream)
	sendEach("stored without an answer")
	testwait.Until(t, "copies that are stored and not answered", func() (int, bool) {
		held := c.mailboxes.answersHeld()
		return held, held > 0
	})
	c.mailboxes.end("")
	c.mailboxes.releaseAnswers()
	sendEach("after the connections were lost")
	t.Logf("TMP %s require", time.Now())
	c.requireEachOnce(t)
	t.Logf("TMP %s required", time.Now())
}
