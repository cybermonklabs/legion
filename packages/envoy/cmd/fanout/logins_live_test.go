//go:build natslive

package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
)

func TestNoLoginServesPastTheCapOrItsToken(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ token, want time.Duration }{
		"the_cap":   {time.Hour, natsgrant.MailLoginLife},
		"the_token": {5 * time.Minute, 5 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 1)
			r.log.expires.Store(int64(time.Hour))
			p := r.start(t, tokenUntil(t, start.Add(row.token)))
			p.awaitServing(t, native.FanoutSlices)
			on := p.stores(t)
			r.log.name(unlisted)
			p.at(t, row.want-time.Millisecond)
			if !on.Valid() {
				t.Fatalf("the login ended before %s", row.want)
			}
			p.at(t, row.want)
			if on.Valid() || p.ready() {
				t.Fatalf("fan-out serves on a login past %s", row.want)
			}
		})
	}
}

const fanoutAccount = "system:serviceaccount:example-ns:example-fanout"

// newAdmittedRig is one NATS server behind the real auth service, which admits the token in the file as
// fan-out's two logins alone, with the rights that production gives them.
func newAdmittedRig(t *testing.T) (r *rig, hub *testnatscallout.Hub, file, token string) {
	t.Helper()
	now := time.Now().Truncate(time.Second)
	file = tokenUntil(t, now.Add(time.Hour))
	read, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	token = string(read)
	hub = testnatscallout.Start(t, "fanout/-/*="+fanoutAccount+" fanout-answer/-/*="+fanoutAccount, func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
		account := fanoutAccount
		if raw != token {
			account = "system:serviceaccount:other-ns:example-fanout"
		}
		return account, false, now, now.Add(time.Hour), nil
	})
	n := &side{conn: hub.Admin(t), relay: startRelay(t, hub.URL())}
	n.createLogStores(t)
	n.createNativeStores(t, livenessAge)
	return &rig{log: n, mailboxes: n, draws: make(chan float64)}, hub, file, token
}

func TestTheProgramServesWithTheRightsOfItsLogins(t *testing.T) {
	t.Parallel()
	r, _, file, _ := newAdmittedRig(t)
	p := r.start(t, file)
	p.awaitServing(t, native.FanoutSlices)
	if got := r.ask(t, native.FanoutSlices, testwait.UntilGiveUp(t)); !slices.Equal(got, everySession()) {
		t.Fatalf("the followers are %v, want %v", got, everySession())
	}
	answers := r.answers(t, native.FanoutRequester{Sees: native.FanoutSeesPublic}, native.FanoutSlices, testwait.UntilGiveUp(t))
	for _, answer := range answers {
		if len(answer.Incomplete) != 0 {
			t.Errorf("slice %d could not judge by the list of private projects: %v", answer.Slice, answer.Incomplete)
		}
	}
}

func TestEachLoginIsRefusedWhatIsNotItsOwn(t *testing.T) {
	t.Parallel()
	_, hub, _, token := newAdmittedRig(t)
	connect := func(user, token string, options ...nats.Option) (*nats.Conn, error) {
		conn, err := nats.Connect(hub.URL(), append(options, nats.UserInfo(user, token), nats.NoReconnect(),
			nats.Timeout(testwait.UntilGiveUp(t)), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))...)
		if err == nil {
			t.Cleanup(conn.Close)
		}
		return conn, err
	}
	for _, user := range []string{natscred.FanoutUser, natscred.FanoutAnswerUser} {
		if _, err := connect(user, "e30.e30.c2ln"); !errors.Is(err, nats.ErrAuthorization) {
			t.Errorf("another account signed in as %s: %v", user, err)
		}
	}
	for _, row := range []struct{ name, user, subject string }{
		{"answers_a_question", natscred.FanoutUser, natsgrant.FanoutDispatchAnswers + ".question"},
		{"deletes_a_copy", natscred.FanoutUser, "$JS.API.STREAM.MSG.DELETE." + native.MailboxStream},
		{"gets_past_the_leader", natscred.FanoutUser, "$JS.API.DIRECT.GET.KV_" + native.FanoutBucket},
		{"asks_who_follows", natscred.FanoutUser, natsgrant.FanoutAsk},
		{"stores_a_copy", natscred.FanoutAnswerUser, native.SessionMailboxPrefix + "ses_a"},
		{"answers_anybody", natscred.FanoutAnswerUser, "_INBOX.anybody"},
		{"asks_for_its_end", natscred.FanoutAnswerUser, natsgrant.LoginSubject},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conn, err := connect(row.user, token, nats.CustomInboxPrefix(natsgrant.FanoutInbox))
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.Publish(row.subject, nil); err != nil {
				t.Fatal(err)
			}
			if err := conn.FlushTimeout(testwait.UntilGiveUp(t)); err != nil {
				t.Fatal(err)
			}
			if err := conn.LastError(); !errors.Is(err, nats.ErrPermissionViolation) {
				t.Fatalf("the login %s may publish on %s: %v", row.user, row.subject, err)
			}
		})
	}
}
