//go:build unix

package main

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/hosttool"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
)

const pathHostBundle = "CIPHERD_SESSION_PATH_HOST"

func pathHostProgram(t *testing.T) string {
	t.Helper()
	if bundle := os.Getenv(pathHostBundle); bundle != "" {
		return filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(bundle), "session-path-host.js")
	}
	return filepath.Join(testcheckout.RepositoryRoot(t), "scripts", "e2e", "session-path-host.ts")
}

type pathHost struct {
	*cmdtest.Process
}

type pathHostEvent struct {
	Event           string  `json:"event"`
	Path            string  `json:"path"`
	Problem         string  `json:"problem"`
	ListDiffers     string  `json:"listDiffers"`
	Trade           int     `json:"trade"`
	TradedAtMs      float64 `json:"tradedAtMs"`
	PublishesNative *bool   `json:"publishesNative"`
}

func (e pathHostEvent) admitted() bool { return e.Event == "connected" || e.Event == "reconnected" }

func (p pathSession) startHost(t *testing.T, broker *brokerProcess, keepsRefusedToken bool) *pathHost {
	t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(p.proof)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write := func(name string, content []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	config, err := json.Marshal(map[string]any{
		"broker": "http://" + broker.Addr, "hub": p.hub, "session": p.name,
		"keyFile":       write("key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})),
		"identityFile":  write("identity", []byte(p.podToken(t))),
		"nativeSubject": "test.native." + p.name + ".x", "keepsRefusedToken": keepsRefusedToken, "clockRate": max(p.clockRate, 1),
	})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bun, pathHostProgram(t), write("config.json", config))
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir, "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0"}
	return &pathHost{cmdtest.Start(t, "the host of "+p.name, cmd)}
}

func pathHostEvents(t *testing.T, log string) []pathHostEvent {
	t.Helper()
	var events []pathHostEvent
	for line := range strings.Lines(log) {
		if !strings.HasPrefix(line, `{"event":`) || !strings.HasSuffix(line, "\n") {
			continue
		}
		var event pathHostEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("the host's line %q: %v", line, err)
		}
		events = append(events, event)
	}
	return events
}

func (h *pathHost) await(t *testing.T, what string, find func([]pathHostEvent) int) (int, []pathHostEvent) {
	t.Helper()
	var at int
	var events []pathHostEvent
	testwait.UntilChanged(t, what, func() (string, bool, <-chan struct{}) {
		log, changed := h.Output.Snapshot()
		ended := false
		select {
		case <-h.Exited:
			log, ended = h.Output.String(), true
		default:
		}
		events = pathHostEvents(t, log)
		at = find(events)
		if at < 0 && ended {
			t.Fatalf("the host ended before %s; it said:\n%s", what, log)
		}
		return log, at >= 0, changed
	})
	return at, events
}

func (h *pathHost) admittedOn(t *testing.T, path string, after int) (int, []pathHostEvent) {
	t.Helper()
	at, events := h.await(t, "the host's connection on "+path, func(events []pathHostEvent) int {
		for i := after + 1; i < len(events); i++ {
			if events[i].admitted() && events[i].Path == path && events[i].PublishesNative != nil {
				return i
			}
		}
		return -1
	})
	if publishes := *events[at].PublishesNative; publishes != (path == "native") {
		t.Fatalf("the host was admitted with a token for %s, and the hub took its publish on a subject of the native grant: %t", path, publishes)
	}
	return at, events
}

func (h *pathHost) backOn(t *testing.T, path string, from int, asked time.Time) int {
	t.Helper()
	at, events := h.admittedOn(t, path, from)
	if took := time.Since(asked); took > time.Minute {
		t.Errorf("the host was back on %s %s after the change, want one minute at most", path, took)
	}
	if !slices.ContainsFunc(events[from:at], func(e pathHostEvent) bool { return e.Event == "refused" && e.Trade == events[from].Trade }) {
		t.Errorf("the host came back on %s and was never refused with its token from before the change: %+v", path, events[from:at+1])
	}
	return at
}

func (h *pathHost) end(t *testing.T) {
	t.Helper()
	if slices.ContainsFunc(pathHostEvents(t, h.Output.String()), func(e pathHostEvent) bool { return e.Event == "closed" }) {
		t.Errorf("the host's connection closed before the test stopped the host")
	}
	h.Terminate(t)
	h.WaitExit(t, "SIGTERM")
	events := pathHostEvents(t, h.Output.String())
	if code := h.Cmd.ProcessState.ExitCode(); code != 0 || events[len(events)-1].Event != "closed" {
		t.Errorf("the stopped host ended with the code %d after the event %q, want 0 after closed", code, events[len(events)-1].Event)
	}
}

func TestATypeScriptHostComesBackOnItsSessionsPathByItself(t *testing.T) {
	t.Parallel()
	s := newPathStand(t)
	s.start(t, []string{offersNative}, []string{offersNative})
	session, keeping := s.session(t, "ses_host"), s.session(t, "ses_host_keeping_its_token")
	host, control := session.startHost(t, s.brokers[1], false), keeping.startHost(t, s.brokers[1], true)
	t.Cleanup(func() {
		t.Logf("the host said:\n%s", host.Output.String())
		t.Logf("the host that keeps its refused token said:\n%s", control.Output.String())
	})
	first, _ := host.admittedOn(t, "legacy", -1)
	control.admittedOn(t, "legacy", -1)

	status, answer := s.ask(t, keeping.name, pathAsked{Transfer: moveID(1), From: "legacy", To: "native"})
	if status != http.StatusOK || answer["path"] != "native" {
		t.Fatalf("the move of %s = %d %v, want 200 with native", keeping.name, status, answer)
	}
	asked := time.Now()
	s.moved(t, session.name, pathAsked{Transfer: moveID(2), From: "legacy", To: "native"})
	there := host.backOn(t, "native", first, asked)
	asked = time.Now()
	s.moved(t, session.name, pathAsked{Transfer: moveID(3), From: "native", To: "legacy"})
	host.backOn(t, "legacy", there, asked)

	control.await(t, "a third refusal of the token that its host keeps", func(events []pathHostEvent) int {
		refusals := 0
		return slices.IndexFunc(events, func(e pathHostEvent) bool {
			if e.Event == "refused" {
				refusals++
			}
			return refusals == 3
		})
	})
	refused := false
	for _, event := range pathHostEvents(t, control.Output.String()) {
		refused = refused || event.Event == "refused"
		if refused && event.admitted() {
			t.Errorf("the host that keeps its refused token came back on %q, so this run says nothing about the client's rule for refusals", event.Path)
		}
	}
	host.end(t)
	control.end(t)
}

func TestATypeScriptHostThatIsRestartedWithAnotherListIsInWithinTwentySeconds(t *testing.T) {
	t.Parallel()
	s := newListsStand(t)
	p := s.session(t, "ses_host_restarted")
	p.admittedOn(t, s.brokers[0], "native").Close()
	over := s.listIsOver(t, p.name)
	host := p.startHost(t, s.brokers[1], false)
	t.Cleanup(func() { t.Logf("the host said:\n%s", host.Output.String()) })
	refused, _ := host.await(t, "the hub to refuse the host's first try", func(events []pathHostEvent) int {
		return slices.IndexFunc(events, func(e pathHostEvent) bool { return e.Event == "refused" && e.Problem == "another_list" })
	})
	first := time.Now()
	host.admittedOn(t, "native", refused)
	in := time.Now()
	t.Logf("the host is in %s after its first try", in.Sub(first).Round(time.Millisecond))
	if took := in.Sub(first); took > otherListIsInWithin || !in.Before(over) {
		t.Errorf("the host was in %s after its first try, and the first list is over at %s; want it in within %s and before that", took, over, otherListIsInWithin)
	}
	s.requireNothingCut(t)
	host.end(t)
}

func TestATypeScriptHostWithAnotherListComesInByItselfOnceTheFirstOneIsFree(t *testing.T) {
	t.Parallel()
	const refusalsWhileItWaits, tokensAtItsStart, tokensAtItsSecondRefusal = 4, 1, 1
	s := newPathStandWithDeployedTimes(t)
	s.startWithEntries(t, twoLists()...)
	p, end := s.sessionWithAHeldList(t, "ses_host_that_waits")
	host := p.startHost(t, s.brokers[1], false)
	t.Cleanup(func() { t.Logf("the host said:\n%s", host.Output.String()) })

	waited, events := host.await(t, "the hub to refuse the waiting host again and again", func(events []pathHostEvent) int {
		refusals := 0
		return slices.IndexFunc(events, func(e pathHostEvent) bool {
			if e.Event == "refused" {
				refusals++
			}
			return refusals == refusalsWhileItWaits
		})
	})
	for _, event := range events[:waited+1] {
		if event.Event != "refused" || event.Path != "native" || event.Problem != "another_list" || event.ListDiffers != "projects" {
			t.Errorf("while the first list is held the host says %+v, want a refusal of a token for native that names another_list and projects", event)
		}
	}
	end()
	free := time.Now()
	in, events := host.admittedOn(t, "native", waited)
	if took := time.Since(free); took > time.Minute {
		t.Errorf("the host was in %s after the first list was free, want one minute at most", took)
	}
	if asked, want := events[in].Trade, tokensAtItsStart+tokensAtItsSecondRefusal; asked > want {
		t.Errorf("the host came in with its token %d, want at most %d: %d at its start and %d at its second refusal", asked, want, tokensAtItsStart, tokensAtItsSecondRefusal)
	}
	host.end(t)
}
