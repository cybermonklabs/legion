//go:build natslive

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cmd/envoy-follow/follow"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
)

const (
	everyIssue   = "notifications.dispatch.issue.>"
	privateTopic = "notifications.dispatch.issue." + privateProject + ".>"

	childSetting = "ENVOY_FOLLOW_TEST_CHILD"

	programUser     = "a-program"
	programAccounts = "system:serviceaccount:example-programs:"
)

func TestMain(m *testing.M) {
	if os.Getenv(childSetting) != "" {
		ctx, stop := serviceboot.SignalContext(context.Background())
		code := run(ctx, os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr, testLogin)
		stop()
		os.Exit(code)
	}
	os.Exit(testwait.Run(m))
}

var programRights = native.TokenAnswer{Scope: native.RoleScopePublic, OnBehalfOf: "service:a-program"}

func programOf(account string) string {
	return "program_" + account[strings.LastIndexByte(account, ':')+1:]
}

func testLogin(reader natscred.TokenReader) login {
	return login{
		signIn: func(context.Context) (follow.SignedIn, error) {
			token, err := reader.Read()
			if err != nil {
				return follow.SignedIn{}, err
			}
			account, _, _, err := accountOf(token)
			return follow.SignedIn{Program: programOf(account), Account: account, Options: []nats.Option{nats.UserInfo(programUser, token)}}, err
		},
		rights: func(string) native.TokenAnswer { return programRights },
	}
}

func decidesPrograms(ctx context.Context, deps natscallout.Deps, services []config.NATSService, request natscallout.Request) (natscallout.Decision, error) {
	if request.User != programUser {
		return natscallout.Decide(ctx, deps, services, request)
	}
	caller, err := deps.ServiceToken(ctx, request.Password)
	if err != nil || !strings.HasPrefix(caller.Account.Address, programAccounts) {
		return natscallout.Decision{}, &natscallout.Refusal{Label: "no_program", Reason: "this account is no program"}
	}
	name := programOf(caller.Account.Address)
	contextID, err := programRights.ContextID(name)
	if err != nil {
		return natscallout.Decision{}, err
	}
	grant, err := natsgrant.NativeSession(name, contextID)
	return natscallout.Decision{Name: name, Grant: grant, Expires: request.Received.Add(10 * time.Minute)}, err
}

type post struct {
	Kind    string `json:"kind"`
	EventID string `json:"event_id"`
	body    string
	isTaken bool
}

// program is what a person writes beside the command: it takes POSTs and answers them.
type program struct {
	account string
	url     string

	mu      sync.Mutex
	posts   []post
	takes   func(post) bool
	handles func(post)
}

func newProgram(t *testing.T, name string) *program {
	t.Helper()
	p := &program{account: programAccounts + name}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		got := post{body: string(raw)}
		if err != nil || json.Unmarshal(raw, &got) != nil {
			t.Errorf("the program gets %q (%v)", raw, err)
		}
		p.mu.Lock()
		got.isTaken = p.takes == nil || p.takes(got)
		p.posts = append(p.posts, got)
		handles := p.handles
		p.mu.Unlock()
		if handles != nil {
			handles(got)
		}
		if !got.isTaken {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(server.Close)
	p.url = server.URL + "/push"
	return p
}

func (p *program) set(takes func(post) bool, handles func(post)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.takes, p.handles = takes, handles
}

func (p *program) of(eventID string) (got []post) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, one := range p.posts {
		if one.EventID == eventID {
			got = append(got, one)
		}
	}
	return got
}

func (p *program) taken(kind string) (ids []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, one := range p.posts {
		if one.Kind == kind && one.isTaken {
			ids = append(ids, one.EventID)
		}
	}
	return ids
}

func (p *program) gaps() (got []post) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, one := range p.posts {
		if one.Kind == "gap" {
			got = append(got, one)
		}
	}
	return got
}

func (p *program) awaits(t *testing.T, what string, holds func() bool) {
	t.Helper()
	testwait.Eventually(t, "the program "+p.account+" to get "+what, holds)
}

type process struct {
	command *exec.Cmd
	out     *logtest.Buffer
	ended   chan error
}

func copyRefusal() error {
	if os.Getenv(childSetting) != "" {
		return errors.New("a started copy of these tests starts no copy of its own")
	}
	return nil
}

func (e *envoy) starts(t *testing.T, p *program, topics ...string) *process {
	t.Helper()
	if err := copyRefusal(); err != nil {
		t.Fatal(err)
	}
	_, token := testnatscallout.ServiceToken(t, p.account, time.Now())
	c := &process{command: exec.Command(os.Args[0], append(topics, "--to", p.url)...), out: &logtest.Buffer{}, ended: make(chan error, 1)}
	c.command.Env = []string{
		childSetting + "=1", "TEST_TIMEOUT=", serversSetting + "=" + strings.Join(e.urls, ","), natscred.ServiceTokenFileEnvVar + "=" + token,
	}
	c.command.Stdout, c.command.Stderr = c.out, c.out
	if err := c.command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { c.ended <- c.command.Wait() }()
	t.Cleanup(func() { _ = c.command.Process.Kill() })
	logsWhenFailed(t, "envoy-follow of "+p.account, c.out)
	return c
}

func (e *envoy) startsFollowing(t *testing.T, p *program, topics ...string) *process {
	t.Helper()
	c := e.starts(t, p, topics...)
	c.says(t, "following as "+programOf(p.account))
	return c
}

func (c *process) says(t *testing.T, part string) {
	t.Helper()
	testwait.Eventually(t, "the command to say "+part, func() bool { return strings.Contains(c.out.String(), part) })
}

func (c *process) stops(t *testing.T) {
	t.Helper()
	if err := c.command.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the command to stop", c.ended); err != nil {
		t.Errorf("the command ends with %v at SIGTERM", err)
	}
}

func (c *process) isKilled(t *testing.T) {
	t.Helper()
	if err := c.command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Fatal(err)
	}
	_ = testwait.Receive(t, "the killed command to end", c.ended)
}

func TestFollow(t *testing.T) {
	t.Parallel()
	e := startEnvoy(t)
	// The subtests run before startEnvoy's cleanup, since a parent's cleanup waits for its parallel subtests.
	for name, run := range map[string]func(*testing.T, *envoy){
		"a program gets each message once, also those of a stop, and none of a private project": eachMessageOnce,
		"without the place that Envoy keeps, what was sent during a stop is missing":            withoutItsPlace,
		"a message that was not confirmed comes again with its event_id":                        unconfirmed,
		"a gap that was not confirmed comes again with its event_id":                            unconfirmedGap,
		"an account that Envoy does not let in is named":                                        notLetIn,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, e)
		})
	}
}

func eachMessageOnce(t *testing.T, e *envoy) {
	p := newProgram(t, "billing")
	c := e.startsFollowing(t, p, everyIssue, privateTopic)
	if !strings.Contains(c.out.String(), privateTopic+": it names a private project") {
		t.Errorf("the command does not say why a topic brings nothing:\n%s", c.out)
	}
	for _, instance := range e.copiesOf(t, programOf(p.account)) {
		if id, err := uuid.Parse(instance); err != nil || id.Version() != 7 {
			t.Errorf("the command runs as the copy %q (%v), and only a UUID of version 7 says which copy is newer", instance, err)
		}
	}
	sends := func(texts ...string) {
		for _, text := range texts {
			e.comments(t, privateProject, "secret-"+text)
			e.comments(t, "ACME", text)
		}
	}
	gets := func(text string) {
		t.Helper()
		p.awaits(t, text, func() bool { return slices.Contains(p.taken("message"), "e-"+text) })
	}
	sends("bill-1")
	gets("bill-1")
	c.stops(t)
	sends("bill-2", "bill-3")
	c = e.startsFollowing(t, p, everyIssue, privateTopic)
	gets("bill-3")
	sends("bill-4")
	gets("bill-4")
	c.stops(t)
	got := slices.DeleteFunc(p.taken("message"), func(id string) bool { return !strings.Contains(id, "bill") && !strings.Contains(id, "secret") })
	if want := []string{"e-bill-1", "e-bill-2", "e-bill-3", "e-bill-4"}; !slices.Equal(got, want) {
		t.Errorf("the program got %q, want %q", got, want)
	}
	if got := p.taken("gap"); len(got) != 1 {
		t.Errorf("the program got the gaps %q, want that of its first start alone", got)
	}
}

func withoutItsPlace(t *testing.T, e *envoy) {
	const topic = "notifications.dispatch.issue.BETA.>"
	p := newProgram(t, "forgotten")
	c := e.startsFollowing(t, p, topic)
	e.comments(t, "BETA", "before")
	p.awaits(t, "before", func() bool { return len(p.of("e-before")) == 1 })
	c.stops(t)
	e.comments(t, "BETA", "during")
	e.forgets(t, programOf(p.account))
	e.startsFollowing(t, p, topic)
	e.comments(t, "BETA", "after")
	p.awaits(t, "after", func() bool { return len(p.of("e-after")) > 0 })
	if got := p.taken("message"); !slices.Equal(got, []string{"e-before", "e-after"}) {
		t.Errorf("the program got %q, so this test would pass without the place that Envoy keeps", got)
	}
}

func unconfirmed(t *testing.T, e *envoy) {
	const topic = "notifications.dispatch.issue.GAMMA.>"
	p := newProgram(t, "careful")
	c := e.startsFollowing(t, p, topic)
	wantsSame := func(eventID string) {
		t.Helper()
		got := p.of(eventID)
		for _, one := range got {
			if one.body != got[0].body {
				t.Errorf("%s comes first as %s and again as %s", eventID, got[0].body, one.body)
			}
		}
	}

	p.set(func(one post) bool { return one.EventID != "e-refused" }, nil)
	e.comments(t, "GAMMA", "refused")
	p.awaits(t, "refused twice", func() bool { return len(p.of("e-refused")) > 1 })
	other := newProgram(t, "careful")
	second := e.startsFollowing(t, other, topic)
	other.awaits(t, "refused from a second copy of the command", func() bool { return len(other.of("e-refused")) > 0 })
	if first, again := p.of("e-refused")[0], other.of("e-refused")[0]; first.body != again.body {
		t.Errorf("one copy of the command hands on %s, and the other %s", first.body, again.body)
	}
	second.stops(t)
	c.isKilled(t)
	wantsSame("e-refused")

	p.set(nil, func(one post) {
		if one.EventID == "e-killed" {
			_ = c.command.Process.Kill()
		}
	})
	c = e.startsFollowing(t, p, topic)
	e.comments(t, "GAMMA", "killed")
	p.awaits(t, "killed", func() bool { return len(p.of("e-killed")) == 1 })
	c.isKilled(t)
	p.set(nil, nil)
	e.startsFollowing(t, p, topic)
	p.awaits(t, "killed again", func() bool { return len(p.of("e-killed")) == 2 })
	wantsSame("e-killed")
}

func unconfirmedGap(t *testing.T, e *envoy) {
	const topic = "notifications.dispatch.issue.DELTA.>"
	p := newProgram(t, "late")
	p.set(func(one post) bool { return one.Kind != "gap" }, nil)
	c := e.starts(t, p, topic)
	p.awaits(t, "the gap of its first start twice", func() bool { return len(p.gaps()) > 1 })
	c.isKilled(t)
	before := len(p.gaps())
	e.comments(t, "DELTA", "behind")
	p.set(nil, nil)
	e.startsFollowing(t, p, topic)
	p.awaits(t, "what is behind the gap", func() bool { return len(p.of("e-behind")) > 0 })
	all := p.gaps()
	if len(all) != before+1 {
		t.Errorf("after the restart the program gets %d gaps, want 1", len(all)-before)
	}
	for _, one := range all {
		if one.EventID == "" || one.body != all[0].body {
			t.Errorf("the gap comes first as %s and again as %s", all[0].body, one.body)
		}
	}
}

func TestFollow_AStopLongerThanEnvoyKeepsMailIsAGap(t *testing.T) {
	t.Parallel()
	e := startEnvoy(t)
	p := newProgram(t, "holidays")
	c := e.startsFollowing(t, p, everyIssue)
	e.comments(t, "ACME", "before")
	p.awaits(t, "before", func() bool { return len(p.of("e-before")) == 1 })
	c.stops(t)
	before := len(p.gaps())
	for _, text := range []string{"lost-1", "lost-2", "kept"} {
		e.comments(t, "ACME", text)
	}
	e.passes(t, 80*time.Hour, programOf(p.account), 3)

	p.set(func(one post) bool { return one.Kind != "gap" }, nil)
	c = e.startsFollowing(t, p, everyIssue)
	p.awaits(t, "the gap of the long stop twice", func() bool { return len(p.gaps()) > before+1 })
	c.isKilled(t)
	if len(p.of("e-kept")) != 0 {
		t.Error("a message comes before the program has taken the gap in front of it")
	}
	refused := len(p.gaps())
	p.set(nil, nil)
	e.startsFollowing(t, p, everyIssue)
	p.awaits(t, "what Envoy still keeps", func() bool { return len(p.of("e-kept")) > 0 })
	if got := p.taken("message"); !slices.Equal(got, []string{"e-before", "e-kept"}) {
		t.Errorf("the program got %q", got)
	}
	all := p.gaps()
	if len(all) != refused+1 {
		t.Errorf("after the restart the program gets %d gaps, want the one that it has not taken", len(all)-refused)
	}
	for _, one := range all[before:] {
		if one.EventID == "" || one.body != all[before].body {
			t.Errorf("the gap comes first as %s and again as %s", all[before].body, one.body)
		}
	}
}

func notLetIn(t *testing.T, e *envoy) {
	p := newProgram(t, "nobody")
	p.account = "system:serviceaccount:example-agents:nobody"
	c := e.starts(t, p, everyIssue)
	c.says(t, "Envoy does not let in the account "+p.account)
	c.stops(t)
}
