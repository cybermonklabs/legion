//go:build natslive && testhooks

package main

import (
	"fmt"
	"io"
	"math"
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
	"github.com/sjawhar/envoy/topology"
)

const (
	killLimit = 15 * time.Second
	stopLimit = service.DrainLimit
)

type replica struct {
	of      *copying
	command *exec.Cmd
	logs    *logtest.Buffer
	address string
	ended   chan error
}

func (c *copying) start(t *testing.T, settings ...string) *replica {
	t.Helper()
	p := &replica{of: c, command: exec.Command(os.Args[0]), logs: &logtest.Buffer{}, ended: make(chan error, 1)}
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
		if t.Failed() {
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

func (p *replica) get(path string) (status int, body string) {
	response, err := http.Get(p.address + path)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(answer)
}

func (p *replica) awaitReadyz(t *testing.T, status int, says string) {
	t.Helper()
	await(t, p.of, fmt.Sprintf("/readyz to answer %d with %q", status, says), func() (string, bool) {
		got, body := p.get("/readyz")
		return body, got == status && strings.Contains(body, says)
	})
}

// pair starts two replicas that share the slices, with mail on its way to sessions of each slice. It returns
// them and the slices of the first.
func (c *copying) pair(t *testing.T) (first, second *replica, slicesOfFirst []int) {
	t.Helper()
	first = c.start(t)
	first.awaitReady(t)
	var own string
	await(t, c, "the first replica to hold each slice", func() (map[string][]int, bool) {
		held := c.owners(t)
		for process, of := range held {
			own = process
			return held, len(of) == native.FanoutSlices
		}
		return held, false
	})
	c.awaitPlaces(t)
	for session := range c.sessions {
		c.list(t, session)
	}
	c.keepSending(t)
	second = c.start(t)
	second.awaitReady(t)
	held := await(t, c, "the replicas to share the slices", func() (map[string][]int, bool) {
		held := c.owners(t)
		return held, len(held) == 2 && len(held[own]) == native.FanoutSlices/2
	})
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
		err := c.publish(session, "notifications.dispatch.issue.OPEN."+issue+".issue.updated", "dispatch", issue+" has changed",
			fmt.Sprintf(`{"project":"OPEN","type":"issue.updated","issue_key":%q,"actor":{"kind":"user","id":"alice"},"payload":{}}`, issue))
		if err != nil {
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
