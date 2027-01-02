// Package follow is the logic of the command envoy-follow: it follows topics of Envoy for a program and hands the
// program each message by a POST.
//
// It stores nothing on a disk. Envoy keeps the program's list of topics, its place in them and what was sent while the
// program was away, so a restart goes on from there. What the program has answered with a 2xx status is confirmed to
// Envoy, and nothing else is. So a message can come a second time, and then it has the event_id that it had before.
//
// It holds no rule on topics: what Envoy answers says which of them count.
//
// Each time a topic of its own comes onto the list, the program gets a gap after it: what was sent on the topic before
// did not come, also while another copy of the program had taken the topic off. Where Envoy has no list of the program
// and asks for the whole one, as at the first start, it brings that gap itself.
//
// The command keeps that gap nowhere. So a start brings it again where the program has handled no message since the run
// before signed in or last changed the list, which Envoy's word on the last handled message shows. For that a handled
// message has to prove that the gap of its list was taken: a message waits until the command knows the list under which
// it came, and until that gap stands before it. It also waits while the list holds a topic of another copy. That copy
// can come back until then, find its topic on the list, and never learn of a message that this one has confirmed. A gap
// passes the messages that wait, since the library says nothing new of the list until the program has taken the gap.
// Two lists with the same topics do not show a list between them that lacked one, so the first list after the sign-in
// of another copy brings a gap too.
//
// One copy of a program does the work at a time: the one that started last. Each asks Envoy for a newer one before each
// POST and before each change of the list, since what an older copy confirmed would never reach the newer one. A copy
// that has heard of a newer one hands on nothing until it hears that the newer one has ended, and ends itself after ten
// minutes, also while Envoy is silent. A copy that has heard of none hands on messages of its own topics without a fresh
// word of Envoy, and the gaps that the command makes itself, since those confirm nothing to Envoy. A gap that Envoy
// brings, a message of another topic and a change of the list wait for that word, and so does each message that stands
// behind such a gap or message.
//
// The command holds no message back without an end, since a program that stands still is worse than a gap that is not
// told. One that has waited for its list for 30 seconds goes on, and what comes behind it waits no more until the list is
// right. What the library does not hand to the command, as where Envoy's read service is away, still waits. The
// time in which a newer copy runs does not count, or the older one would go on before the newer one's topic is off the
// list. A read service before release 104.0.0 never says whether a newer copy runs, so after 30 seconds without that word
// all goes on too. The command says both. It still changes no list without that word, and gives none where Envoy asks for
// the whole one.
//
// A program's rights name no project, so today the library never says to it that a project is gone
// (nativeclient.WordProjectGone) or that mail of one can be missing (nativeclient.SessionNews.Missing). The host answers
// both all the same, since nativeclient asks that of each host. The gap that it makes of such missing mail has an id of
// the times that the library names, and after a restart the library can name others. So that gap could come again under
// a second id.
package follow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/program"
)

const (
	command     = "envoy-follow"
	stopWithin  = 10 * time.Second
	saidAgainAt = 10 * time.Minute
)

// Settings are what the command is started with. Topics are the whole list of what the program follows. To is the
// address on this machine at which the program takes its messages. SignIn is asked before each connection.
type Settings struct {
	Topics  []string
	To      string
	Servers []string
	SignIn  func(ctx context.Context) (SignedIn, error)
	Out     io.Writer
	Log     *slog.Logger
	Clock   clock.Clock
}

// SignedIn is one sign-in: the name that Envoy gives the program, the account that the program showed for it, and the
// options that show that account to NATS.
type SignedIn struct {
	Program string
	Account string
	Options []nats.Option
}

// AccountError is the error of a SignIn that no later try can mend, since the program's own account or its token is at
// fault.
type AccountError struct {
	Account string
	Fault   string
}

func (e *AccountError) Error() string {
	return fmt.Sprintf("Envoy does not let in the account %s: %s", e.Account, e.Fault)
}

// CheckAddress says why a program cannot take its messages at the address to, and nil where it can. The address is one
// of this machine, since a message goes to it without encryption.
func CheckAddress(to string) error {
	address, err := url.Parse(to)
	if err != nil || address.Scheme != "http" || address.Host == "" {
		return fmt.Errorf("%q is no address of the form http://localhost:8080/path", to)
	}
	if ip := net.ParseIP(address.Hostname()); address.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("%q is not on this machine: the program takes its messages at localhost", to)
	}
	return nil
}

// Run follows the topics until ctx ends, and then returns nil. It gives back what the program has not taken before it
// returns.
//
// The copy's id is made before the first sign-in, which can wait for long: the id says which of two copies started last.
//
// It tells Envoy that the program was never moved from an old path: a program has none, and Envoy serves no session that
// leaves this out.
func Run(ctx context.Context, s Settings) error {
	list := newTopicList(s.Topics)
	if err := errors.Join(CheckAddress(s.To), CheckTopics(s.Topics)); err != nil {
		return err
	}
	instance := uuid.Must(uuid.NewV7()).String()
	f := &follower{Settings: s}
	first, err := f.firstSignIn(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	rights, err := nativeclient.NewRights(first.Program, program.Rights(first.Program))
	if err != nil {
		return err
	}
	rights.PathChange = new(uint64)
	f.program = first.Program
	f.dials = nativeclient.NATS(nativeclient.NATSConfig{Servers: s.Servers, Session: f.program, Name: command, NoRoles: true})

	run, fails := context.WithCancelCause(ctx)
	defer fails(nil)
	started, session := make(chan struct{}), (*nativeclient.Session)(nil)
	newer := newNewerCopy(s.Clock, f.say, fails, func(ctx context.Context, maxAge time.Duration) (bool, bool) { return session.NewerCopy(ctx, maxAge) })
	h := &host{
		program: f.program, rights: rights, list: list, say: f.say, fails: fails,
		out:     newHandover(s.To, &http.Transport{MaxIdleConnsPerHost: 1, IdleConnTimeout: time.Minute}, s.Clock, f.say, newer.letsPost),
		session: func() sessionOf { <-started; return session },
		newer:   newer, clock: s.Clock, isDue: make(chan struct{}, 1),
	}
	session, err = nativeclient.Start(nativeclient.Config{
		Session: f.program, ClientInstanceID: instance, Host: h, Rights: rights, Dial: f.dial, Clock: s.Clock, Log: s.Log,
		Presence: presence, Mail: &nativeclient.SessionMail{ListConfirmedAt: s.Clock.Now()}, NewerWanted: true,
	})
	if err != nil {
		return err
	}
	close(started)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		h.watches(run)
	}()
	h.out.run(run)
	<-watched
	last, cancel := s.Clock.WithTimeout(context.WithoutCancel(ctx), stopWithin)
	defer cancel()
	session.Stop(last)
	if ctx.Err() != nil {
		return nil
	}
	return context.Cause(run)
}

func presence() native.Presence {
	machine, _ := os.Hostname()
	dir, _ := os.Getwd()
	return native.FitPresence(native.Presence{
		Plugin: command, PluginVersion: cmp.Or(buildversion.ConnectionBuild(), buildversion.String()), MachineID: machine, Host: machine, Dir: dir, Title: command,
	})
}

type follower struct {
	Settings
	program string
	dials   nativeclient.Dial

	out sync.Mutex

	trouble   string
	troubleAt time.Time
}

func (f *follower) say(line string) {
	f.out.Lock()
	defer f.out.Unlock()
	fmt.Fprintln(f.Out, line)
}

func (f *follower) saysTrouble(line string) {
	now := f.Clock.Now()
	if line != f.trouble || now.Sub(f.troubleAt) >= saidAgainAt {
		f.say(line)
		f.trouble, f.troubleAt = line, now
	}
}

func (f *follower) signIn(ctx context.Context) (SignedIn, error) {
	in, err := f.SignIn(ctx)
	if _, isFinal := errors.AsType[*AccountError](err); err != nil && !isFinal && ctx.Err() == nil {
		f.saysTrouble(fmt.Sprintf("this program cannot sign in, and tries again: %v", err))
	}
	return in, err
}

func (f *follower) firstSignIn(ctx context.Context) (SignedIn, error) {
	for pause := firstPause; ; pause = min(2*pause, longestPause) {
		in, err := f.signIn(ctx)
		if _, isFinal := errors.AsType[*AccountError](err); err == nil || isFinal || ctx.Err() != nil {
			return in, err
		}
		if err := f.Clock.Sleep(ctx, pause); err != nil {
			return in, err
		}
	}
}

func (f *follower) dial(ctx context.Context, rights nativeclient.Rights, events nativeclient.Events) (nativeclient.Connection, error) {
	in, err := f.signIn(ctx)
	if err != nil {
		return nil, err
	}
	if in.Program != f.program {
		return nil, fmt.Errorf("the account is %s now, which is another program than %s", in.Account, f.program)
	}
	rights.NATS = slices.Concat(in.Options, []nats.Option{nats.IgnoreDiscoveredServers()})
	if slices.ContainsFunc(f.Servers, natsurl.AsksForTLS) {
		rights.NATS = append(rights.NATS, nats.Secure())
	}
	conn, err := f.dials(ctx, rights, events)
	switch {
	case err == nil && f.trouble != "":
		f.say("connected to Envoy again")
		f.trouble = ""
	case errors.Is(err, nats.ErrAuthorization):
		f.saysTrouble(fmt.Sprintf("Envoy does not let in the account %s, and the command tries again. Envoy's login can be down. "+
			"Or Envoy's settings do not name the cluster or the Google Cloud project of this account, or name the account as one of agents", in.Account))
	case err != nil && ctx.Err() == nil:
		f.saysTrouble(fmt.Sprintf("Envoy cannot be reached, and the command tries again: %v", err))
	}
	return conn, err
}
