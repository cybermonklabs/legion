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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/program"
)

const (
	everyIssue   = "notifications.dispatch.issue.>"
	privateTopic = "notifications.dispatch.issue." + privateProject + ".>"

	childSetting = "ENVOY_FOLLOW_TEST_CHILD"

	programAccounts = "system:serviceaccount:example-programs:"
)

func TestMain(m *testing.M) {
	if os.Getenv(childSetting) != "" {
		main()
	}
	os.Exit(testwait.Run(m))
}

func programOf(t *testing.T, account string) string {
	t.Helper()
	name, err := program.Name(testIssuer, account)
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func decidesPrograms(ctx context.Context, deps natscallout.Deps, services []config.NATSService, request natscallout.Request) (natscallout.Decision, error) {
	if request.User != natscred.ProgramUser {
		return natscallout.Decide(ctx, deps, services, request)
	}
	caller, err := deps.ServiceToken(ctx, request.Password)
	if err != nil || !strings.HasPrefix(caller.Account.Address, programAccounts) {
		return natscallout.Decision{}, &natscallout.Refusal{Label: "no_program", Reason: "this account is no program"}
	}
	name, err := program.Name(testIssuer, caller.Account.Address)
	if err != nil {
		return natscallout.Decision{}, err
	}
	contextID, err := program.Rights(name).ContextID(name)
	if err != nil {
		return natscallout.Decision{}, err
	}
	grant, err := natsgrant.Program(name, contextID)
	return natscallout.Decision{Name: name, Grant: grant, Expires: request.Received.Add(10 * time.Minute)}, err
}

type post struct {
	Kind    string `json:"kind"`
	EventID string `json:"event_id"`
	body    string
	isTaken bool
}

type receiver struct {
	account string
	url     string

	mu      sync.Mutex
	posts   []post
	takes   func(post) bool
	handles func(post)
}

func newReceiver(t *testing.T, name string) *receiver {
	t.Helper()
	p := &receiver{account: programAccounts + name}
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

func (p *receiver) set(takes func(post) bool, handles func(post)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.takes, p.handles = takes, handles
}

func (p *receiver) of(eventID string) (got []post) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, one := range p.posts {
		if one.EventID == eventID {
			got = append(got, one)
		}
	}
	return got
}

func (p *receiver) taken(kind string) (ids []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, one := range p.posts {
		if one.Kind == kind && one.isTaken {
			ids = append(ids, one.EventID)
		}
	}
	return ids
}

func (p *receiver) gaps() (got []post) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, one := range p.posts {
		if one.Kind == "gap" {
			got = append(got, one)
		}
	}
	return got
}

func (p *receiver) awaits(t *testing.T, what string, holds func() bool) {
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

func (e *envoy) starts(t *testing.T, p *receiver, topics ...string) *process {
	t.Helper()
	return e.startsWith(t, tokenFile(t, p.account), p, topics...)
}

func (e *envoy) startsWith(t *testing.T, token string, p *receiver, topics ...string) *process {
	t.Helper()
	out := &logtest.Buffer{}
	logsWhenFailed(t, "envoy-follow of "+p.account, out)
	c := e.startsInto(t, out, token, p, topics...)
	c.out = out
	return c
}

func (e *envoy) startsInto(t *testing.T, out io.Writer, token string, p *receiver, topics ...string) *process {
	t.Helper()
	if err := copyRefusal(); err != nil {
		t.Fatal(err)
	}
	c := &process{command: exec.Command(os.Args[0], append(topics, "--to", p.url)...), ended: make(chan error, 1)}
	c.command.Env = []string{
		childSetting + "=1", "TEST_TIMEOUT=", serversSetting + "=" + strings.Join(e.urls, ","), natscred.ServiceTokenFileEnvVar + "=" + token,
	}
	c.command.Stdout, c.command.Stderr = out, out
	if err := c.command.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { c.ended <- c.command.Wait() }()
	t.Cleanup(func() { _ = c.command.Process.Kill() })
	return c
}

func (e *envoy) startsFollowing(t *testing.T, p *receiver, topics ...string) *process {
	t.Helper()
	c := e.starts(t, p, topics...)
	c.says(t, "following as "+programOf(t, p.account))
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
	for name, run := range map[string]func(*testing.T, *envoy){
		"a program gets each message once, also those of a stop, and none of a private project": eachMessageOnce,
		"without the place that Envoy keeps, a program gets again what it has handled":          withoutItsPlace,
		"a message that was not confirmed comes again with its event_id":                        unconfirmed,
		"a gap that was not confirmed comes again with its event_id":                            unconfirmedGap,
		"an account that Envoy does not let in is named":                                        notLetIn,
		"a program gets its messages also where nobody reads what the command says":             unread,
		"a copy that signs in late is still older than one that started after it":               signsInLate,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, e)
		})
	}
}

func eachMessageOnce(t *testing.T, e *envoy) {
	p := newReceiver(t, "billing")
	c := e.startsFollowing(t, p, everyIssue, pushes, privateTopic)
	for _, says := range []string{privateTopic + ": it names a private project", pushes + "\n    leaves out: messages of private projects; CI events\n"} {
		if !strings.Contains(c.out.String(), says) {
			t.Errorf("the command does not say %q:\n%s", says, c.out)
		}
	}
	for _, instance := range e.copiesOf(t, programOf(t, p.account)) {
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
	c = e.startsFollowing(t, p, everyIssue, pushes, privateTopic)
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
	p := newReceiver(t, "forgotten")
	c := e.startsFollowing(t, p, topic)
	e.comments(t, "BETA", "before")
	p.awaits(t, "before", func() bool { return len(p.of("e-before")) == 1 })
	c.stops(t)
	e.comments(t, "BETA", "during")
	e.forgets(t, programOf(t, p.account))
	e.startsFollowing(t, p, topic)
	e.comments(t, "BETA", "after")
	p.awaits(t, "after", func() bool { return len(p.of("e-after")) > 0 })
	if got, want := p.taken("message"), []string{"e-before", "e-before", "e-during", "e-after"}; !slices.Equal(got, want) {
		t.Errorf("the program got %q, want %q: each message comes once only because Envoy keeps the program's place", got, want)
	}
}

func unconfirmed(t *testing.T, e *envoy) {
	const topic = "notifications.dispatch.issue.GAMMA.>"
	p := newReceiver(t, "careful")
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
	other := newReceiver(t, "careful")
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
	p := newReceiver(t, "late")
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
	p := newReceiver(t, "holidays")
	c := e.startsFollowing(t, p, everyIssue)
	e.comments(t, "ACME", "before")
	p.awaits(t, "before", func() bool { return len(p.of("e-before")) == 1 })
	c.stops(t)
	before := len(p.gaps())
	for _, text := range []string{"lost-1", "lost-2", "kept"} {
		e.comments(t, "ACME", text)
	}
	e.passes(t, 80*time.Hour, programOf(t, p.account), 3)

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

func unread(t *testing.T, e *envoy) {
	p := newReceiver(t, "unread")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = reader.Close()
	defer func() { _ = writer.Close() }()
	c := e.startsInto(t, writer, tokenFile(t, p.account), p, "notifications.dispatch.issue.EPSILON.>")
	p.awaits(t, "the gap of its first start", func() bool { return len(p.gaps()) == 1 })
	e.comments(t, "EPSILON", "unread")
	p.awaits(t, "unread", func() bool { return len(p.of("e-unread")) == 1 })
	c.stops(t)
}

func signsInLate(t *testing.T, e *envoy) {
	const topic, newerRuns = "notifications.dispatch.issue.ZETA.>", "a newer copy of this program runs"
	first, second := newReceiver(t, "waiting"), newReceiver(t, "waiting")
	token := filepath.Join(t.TempDir(), "token")
	older := e.startsWith(t, token, first, topic)
	older.says(t, "this program cannot sign in, and tries again")
	newer := e.startsFollowing(t, second, topic)
	writesToken(t, token, first.account)
	older.says(t, newerRuns)
	e.comments(t, "ZETA", "late")
	second.awaits(t, "late", func() bool { return len(second.of("e-late")) == 1 })
	if said := newer.out.String(); strings.Contains(said, newerRuns) {
		t.Errorf("the copy that started last says %q", said)
	}
	if got := first.of("e-late"); len(got) != 0 {
		t.Errorf("the older copy hands on %v too", got)
	}
}

func TestFollow_AnOlderCopyStandsBackWhileANewerOneRuns(t *testing.T) {
	t.Parallel()
	const ownTopic, oneMore, oneLess = "notifications.dispatch.issue.ACME.>", "notifications.dispatch.issue.BETA.>", "notifications.dispatch.issue.GAMMA.>"
	e := startEnvoy(t)
	first, second := newReceiver(t, "rolled"), newReceiver(t, "rolled")
	program := programOf(t, first.account)
	gets := func(p *receiver, text string) {
		t.Helper()
		p.awaits(t, text, func() bool { return slices.Contains(p.taken("message"), "e-"+text) })
	}
	hearsOf := func(p *receiver, when string, want int) {
		t.Helper()
		p.awaits(t, "a gap for "+when, func() bool { return len(p.taken("gap")) >= want })
		if got := len(p.taken("gap")); got != want {
			t.Errorf("for %s the program has %d gaps, want %d", when, got, want)
		}
	}
	older := e.startsFollowing(t, first, ownTopic, oneLess)
	e.comments(t, "ACME", "roll-1")
	gets(first, "roll-1")
	newer := e.startsFollowing(t, second, ownTopic, oneMore)
	changes := e.changesOfTheList(t, program)

	e.comments(t, "GAMMA", "less-1")
	e.comments(t, "BETA", "more-1")
	gets(second, "more-1")
	hearsOf(second, "the topic that the older copy does not follow", 1)
	older.says(t, "a newer copy of this program runs")
	for _, text := range []string{"roll-2", "roll-3"} {
		e.comments(t, "ACME", text)
		e.comments(t, "BETA", "more-of-"+text)
	}
	gets(second, "roll-3")
	gets(second, "more-of-roll-3")
	if got := second.taken("message"); !slices.Equal(got, []string{"e-more-1", "e-roll-2", "e-more-of-roll-2", "e-roll-3", "e-more-of-roll-3"}) {
		t.Errorf("the program gets %q from the newer copy", got)
	}
	if got := first.taken("message"); !slices.Equal(got, []string{"e-roll-1"}) {
		t.Errorf("the program gets %q from the older copy while the newer one runs", got)
	}
	if got := e.changesOfTheList(t, program); got != changes {
		t.Errorf("the list has changed %d times since the newer copy runs, and the older one leaves it alone", got-changes)
	}

	newer.isKilled(t)
	e.comments(t, "ACME", "roll-4")
	e.passes(t, 6*time.Minute, program, 0)
	gets(first, "roll-4")
	older.says(t, "the newer copy of this program has ended, so this one goes on")
	testwait.Eventually(t, "the older copy to take its own list back", func() bool { return slices.Equal(e.listOf(t, program), []string{ownTopic, oneLess}) })
	e.comments(t, "BETA", "more-2")
	e.comments(t, "GAMMA", "less-2")
	e.comments(t, "ACME", "roll-5")
	gets(first, "roll-5")
	gets(first, "less-2")
	hearsOf(first, "the time in which its own topic was off the list", 2)
	if len(first.of("e-more-2")) != 0 {
		t.Error("the program gets a message of a topic that only the newer copy followed")
	}

	e.startsFollowing(t, second, ownTopic, oneMore)
	e.comments(t, "BETA", "more-3")
	gets(second, "more-3")
	hearsOf(second, "the time in which the older copy had taken the topic off", 2)
	if len(second.of("e-more-2")) != 0 {
		t.Error("the message that was sent while the topic was off the list has come after all")
	}
}

func TestFollow_AGapThatIsNotTakenComesAgain(t *testing.T) {
	t.Parallel()
	const ownTopic, oneMore = "notifications.dispatch.issue.ACME.>", "notifications.dispatch.issue.BETA.>"
	e := startEnvoy(t)
	first, second := newReceiver(t, "returned"), newReceiver(t, "returned")
	program := programOf(t, first.account)
	older := e.startsFollowing(t, first, ownTopic)
	first.awaits(t, "the gap of its first start", func() bool { return len(first.taken("gap")) > 0 })
	first.set(nil, func(p post) {
		if p.EventID == "e-more-1" && slices.Contains(e.listOf(t, program), oneMore) {
			t.Error("the older version gets a message of the newer one's topic while the list holds that topic")
		}
	})
	second.set(func(post) bool { return false }, nil)
	newer := e.startsFollowing(t, second, ownTopic, oneMore)
	second.awaits(t, "a gap that it refuses", func() bool { return len(second.gaps()) > 0 })
	e.comments(t, "BETA", "more-1")
	e.comments(t, "ACME", "own-1")
	older.says(t, "a newer copy of this program runs")
	newer.stops(t)
	first.awaits(t, "own-1, which stands behind more-1", func() bool { return slices.Contains(first.taken("message"), "e-own-1") })
	if got := e.listOf(t, program); !slices.Equal(got, []string{ownTopic}) {
		t.Errorf("the list is %q once the older copy goes on, want its own", got)
	}

	refused := second.gaps()
	if slices.ContainsFunc(refused, func(p post) bool { return p.EventID != refused[0].EventID }) {
		t.Errorf("a program that refuses gets %v, want one gap again and again", refused)
	}
	newer = e.startsFollowing(t, second, ownTopic, oneMore)
	second.awaits(t, "the gap for more-1, which it refuses too", func() bool {
		return slices.ContainsFunc(second.gaps(), func(p post) bool { return p.EventID != refused[0].EventID })
	})
	newer.isKilled(t)
	if got := e.listOf(t, program); !slices.Contains(got, oneMore) {
		t.Errorf("the list is %q after the hard kill, want the newer one's topic still on it", got)
	}
	second.set(nil, nil)
	e.startsFollowing(t, second, ownTopic, oneMore)
	second.awaits(t, "the gap again, with its topic still on the list", func() bool { return len(second.taken("gap")) > 0 })
	if len(second.of("e-more-1")) != 0 {
		t.Error("a message of the topic comes before the gap that the program has not taken")
	}
	e.comments(t, "BETA", "more-2")
	second.awaits(t, "more-2", func() bool { return slices.Contains(second.taken("message"), "e-more-2") })
}

func TestFollow_ATopicThatEnvoyPutsOffStopsNothing(t *testing.T) {
	t.Parallel()
	const putOff, ofTheNewer = "notifications.dispatch.issue.BETA.>", "notifications.github.acme.site.>"
	e := startEnvoyAfter(t, func(e *envoy) { e.forgetsWhatIsPrivate(t) })
	first, second := newReceiver(t, "deferred"), newReceiver(t, "deferred")
	program := programOf(t, first.account)
	older := e.starts(t, first, pushes, putOff)
	first.awaits(t, "the gap of its first start", func() bool { return len(first.taken("gap")) > 0 })
	newer := e.startsFollowing(t, second, pushes, ofTheNewer)
	newer.stops(t)
	e.sends(t, "github", "notifications.github.acme.app.push", "push-1", "{}")

	testwait.Eventually(t, "the older copy to take the newer one's topic off", func() bool {
		return slices.Equal(e.listOf(t, program), []string{pushes})
	})
	first.awaits(t, "a gap for the time in which another copy had the list", func() bool { return len(first.taken("gap")) == 2 })
	first.awaits(t, "push-1 while Envoy puts the other topic off", func() bool { return slices.Contains(first.taken("message"), "e-push-1") })
	if strings.Contains(older.out.String(), "following as") {
		t.Errorf("the command says which topics it follows while one is put off:\n%s", older.out)
	}
}

func notLetIn(t *testing.T, e *envoy) {
	p := newReceiver(t, "nobody")
	p.account = "system:serviceaccount:example-agents:nobody"
	c := e.starts(t, p, everyIssue)
	c.says(t, "Envoy does not let in the account "+p.account)
	c.stops(t)
}
