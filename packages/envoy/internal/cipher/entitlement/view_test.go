package entitlement_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/entitlementwire"
	"github.com/sjawhar/envoy/internal/cipher/entitlement"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheListOfTheFixturesMembershipsIsTheWireFixture: the list the view keeps from the
// fixtures' Cloud Identity and Directory answers is entitlementwire's list.json but its as_of: a
// member with no end, one ended by the expiry of the MEMBER role, one by the trial.endDate
// attribute at midnight UTC, and one whose end is missing; the two service accounts and the nested
// group are no one. Each person is judged by the canonical form of the login.
func TestTheListOfTheFixturesMembershipsIsTheWireFixture(t *testing.T) {
	t.Parallel()
	r := start(t, fixtureGoogle(t))
	list := r.list()
	sameList(t, list, wireList(t, "list.json"))
	if !list.AsOf.Equal(t0) {
		t.Errorf("as_of is %s, want the view's clock, %s", list.AsOf, t0)
	}
	r.check(entitlement.Entitled, alice, bob, carol, dave, " Alice@Example.COM ")
	r.check(entitlement.NotEntitled, "robot@example.com", "erin@example.com")
}

// TestANotificationRereadsItsGroupAtOnce: a push naming a roster group reads that group again at
// once, with no full read, so a member Google removed is not entitled once it lands; the list
// changes (a Wait returns), the person is ended once, and the other processes are told to read
// the group.
func TestANotificationRereadsItsGroupAtOnce(t *testing.T) {
	t.Parallel()
	r := start(t, fixtureGoogle(t))
	before := r.list()
	r.google.removeBob(t)
	if status := r.push(channelToken, "exists", fixture(t, "push/admin-remove-group-member.json")); status != 200 {
		t.Fatalf("the push was answered %d, want 200", status)
	}
	after, err := r.view.Wait(testwait.Context(t), before.Digest)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	sameList(t, after, wireList(t, "list-after-removal.json"))
	r.check(entitlement.NotEntitled, bob)
	r.check(entitlement.Entitled, alice, carol, dave)
	if got := testwait.Receive(t, "the removed person to be ended", r.ended); got != bob {
		t.Fatalf("ended %s, want %s", got, bob)
	}
	if got := testwait.Receive(t, "the other processes to be told", r.notified); got != trial {
		t.Fatalf("told the other processes to reread %s, want %s", got, trial)
	}
	nothingIn(t, "a second end", r.ended)
}

// TestANotificationOfNoRosterGroupReadsNothing: a push whose every parameter names no roster
// group reads nothing. The reread of a roster group pushed after it proves the first was handled:
// the view reads the groups pushes name one after another, in the order they came.
func TestANotificationOfNoRosterGroupReadsNothing(t *testing.T) {
	t.Parallel()
	r := start(t, fixtureGoogle(t))
	skip := len(r.google.received())
	other := strings.ReplaceAll(string(fixture(t, "push/admin-remove-group-member.json")), trial, "finance@example.com")
	if status := r.push(channelToken, "exists", []byte(other)); status != 200 {
		t.Fatalf("the push naming another group was answered %d, want 200", status)
	}
	if status := r.push(channelToken, "exists", fixture(t, "push/groups-enterprise-add-member.json")); status != 200 {
		t.Fatalf("the push naming engineering@ was answered %d, want 200", status)
	}
	testwait.Until(t, "engineering@ to be read again", func() (int, bool) {
		n := len(r.google.membershipReads(t, skip, engineering))
		return n, n > 0
	})
	for _, read := range r.google.received()[skip:] {
		if read.path == lookupPath && read.query.Get("groupKey.id") != engineering || strings.Contains(read.path, "/memberships") && !strings.HasPrefix(read.path, "/v1/"+r.google.resource(t, engineering)) {
			t.Errorf("a push read %s %s?%s, want engineering@ alone", read.method, read.path, read.query.Encode())
		}
	}
}

// TestTheReceiverRefusesAWrongTokenAndAnswersASync: a push with a wrong token, or with none, is
// 403 and reads nothing; a channel's sync message is 200 and reads nothing; and a push of
// engineering@ after them, which is read, proves the earlier ones were handled first.
func TestTheReceiverRefusesAWrongTokenAndAnswersASync(t *testing.T) {
	t.Parallel()
	r := start(t, fixtureGoogle(t))
	skip := len(r.google.received())
	remove := fixture(t, "push/admin-remove-group-member.json")
	for _, token := range []string{"wrong-token", "", channelToken + "x"} {
		if status := r.push(token, "exists", remove); status != 403 {
			t.Errorf("a push with token %q was answered %d, want 403", token, status)
		}
	}
	if status := r.push(channelToken, "sync", nil); status != 200 {
		t.Errorf("a sync message was answered %d, want 200", status)
	}
	if status := r.push(channelToken, "exists", fixture(t, "push/groups-enterprise-add-member.json")); status != 200 {
		t.Fatalf("the push naming engineering@ was answered %d, want 200", status)
	}
	testwait.Until(t, "engineering@ to be read again", func() (int, bool) {
		n := len(r.google.membershipReads(t, skip, engineering))
		return n, n > 0
	})
	if reads := r.google.membershipReads(t, skip, trial); len(reads) != 0 {
		t.Fatalf("a refused push read trial@ %d times, want none", len(reads))
	}
	r.check(entitlement.Entitled, bob)
}

// TestALostNotificationEndsAtTheNextFullRead: a member Google removed with no push stays
// entitled until the hourly full read, and is not entitled, and ended, from that read on.
func TestALostNotificationEndsAtTheNextFullRead(t *testing.T) {
	t.Parallel()
	r := start(t, fixtureGoogle(t))
	r.google.removeBob(t)
	r.clock.Advance(entitlement.ReadEvery - tick)
	r.check(entitlement.Entitled, bob)
	nothingIn(t, "an end before the full read", r.ended)
	r.clock.Advance(tick)
	r.check(entitlement.NotEntitled, bob)
	r.check(entitlement.Entitled, alice, carol, dave)
	if got := testwait.Receive(t, "the removed person to be ended", r.ended); got != bob {
		t.Fatalf("ended %s, want %s", got, bob)
	}
}

// TestWithNoChannelTheViewFailsClosedFifteenMinutesAfterTheLastGoodRead: with every watch
// refused and every full read failing after a good one, each person keeps the last good read's
// verdict until fifteen minutes after it and is Unknown from that instant, a Wait under way
// returns ErrUnavailable at that moment, a person off the Workspace's domains is Unknown too, and a
// Google service account, which is no person, stays Entitled.
func TestWithNoChannelTheViewFailsClosedFifteenMinutesAfterTheLastGoodRead(t *testing.T) {
	t.Parallel()
	g := fixtureGoogle(t)
	g.watchFails = true
	r := start(t, g)
	g.set(func(g *google) { g.readFails = true })
	before := r.list()
	waited := make(chan error, 1)
	go func() {
		_, err := r.view.Wait(testwait.Context(t), before.Digest)
		waited <- err
	}()
	r.clock.Advance(entitlement.FailAfter - tick)
	r.check(entitlement.Entitled, alice, bob, carol, dave)
	r.check(entitlement.NotEntitled, "erin@example.com", "someone@elsewhere.example.org")
	r.clock.Advance(tick)
	r.check(entitlement.Unknown, alice, bob, carol, dave, "erin@example.com", "someone@sub.example.com", "someone@elsewhere.example.org")
	r.check(entitlement.Entitled, "builder@example-root.iam.gserviceaccount.com")
	if _, err := r.view.List(); !errors.Is(err, entitlement.ErrUnavailable) {
		t.Fatalf("List = %v, want ErrUnavailable", err)
	}
	if err := testwait.Receive(t, "the Wait under way to return", waited); !errors.Is(err, entitlement.ErrUnavailable) {
		t.Fatalf("Wait = %v, want ErrUnavailable", err)
	}
	if got := r.view.Check(alice); got.Reason == "" {
		t.Error("an Unknown verdict carries no reason")
	}
}

// TestLiveChannelsKeepTheViewUntilTheMaximumAge: with both channels live and silent and every
// full read failing after a good one, the view keeps the last good read for 75 minutes after it
// and is Unknown past that; a full read that succeeds again brings the verdicts back.
func TestLiveChannelsKeepTheViewUntilTheMaximumAge(t *testing.T) {
	t.Parallel()
	g := fixtureGoogle(t)
	r := start(t, g)
	g.set(func(g *google) { g.readFails = true })
	r.clock.Advance(entitlement.MaxAge - tick)
	r.check(entitlement.Entitled, alice, bob)
	r.clock.Advance(tick)
	r.check(entitlement.Unknown, alice, bob)
	g.set(func(g *google) { g.readFails = false })
	r.clock.Advance(entitlement.RetryAfter)
	r.check(entitlement.Entitled, alice, bob)
	sameList(t, r.list(), wireList(t, "list.json"))
}

// TestAMembershipEndsAtItsExpiryWithNoNotification: a membership whose MEMBER role expires
// entitles its person up to the expiry and not at it, with no push and no read; the list changes
// at that instant, a Wait under way returns the list of that instant, and the person is ended
// once, though the next full read still lists the expired membership.
func TestAMembershipEndsAtItsExpiryWithNoNotification(t *testing.T) {
	t.Parallel()
	end := t0.Add(30 * time.Minute)
	g := codeGoogle(t, map[string][]member{
		engineering: {person(alice)},
		trial:       {person("erin@example.com").expiring(end)},
	})
	r := start(t, g)
	before := r.list()
	if ends := before.People[1].Memberships[0].EndsAt; ends == nil || !ends.Equal(end) {
		t.Fatalf("erin's membership ends at %v, want %s", ends, end)
	}
	r.clock.AwaitArmedAt(t, "the end of erin's membership", end)
	type waitResult struct {
		list entitlementwire.List
		err  error
	}
	waited := make(chan waitResult, 1)
	go func() {
		list, err := r.view.Wait(testwait.Context(t), before.Digest)
		waited <- waitResult{list, err}
	}()
	r.clock.Advance(end.Sub(t0) - tick)
	r.check(entitlement.Entitled, "erin@example.com")
	nothingIn(t, "a Wait before the end", waited)
	r.clock.Advance(tick)
	r.check(entitlement.NotEntitled, "erin@example.com")
	got := testwait.Receive(t, "the Wait under way to return at the end", waited)
	if got.err != nil || !got.list.AsOf.Equal(end) || len(got.list.People) != 1 || got.list.People[0].Person != alice {
		t.Fatalf("Wait returned %+v, %v; want the list of %s with alice alone", got.list, got.err, end)
	}
	if person := testwait.Receive(t, "erin to be ended", r.ended); person != "erin@example.com" {
		t.Fatalf("ended %s, want erin@example.com", person)
	}
	r.clock.Advance(entitlement.ReadEvery)
	r.check(entitlement.NotEntitled, "erin@example.com")
	nothingIn(t, "a second end of erin", r.ended)
}

// TestATrialMemberWithNoExpiryEndsAtTheEndAttribute: a trial@ member with no expiry ends at
// 00:00 UTC of the date the Directory's trial.endDate holds; one with neither an expiry nor the
// attribute, or whom the Directory does not hold, is listed with end_missing and stays entitled.
func TestATrialMemberWithNoExpiryEndsAtTheEndAttribute(t *testing.T) {
	t.Parallel()
	g := codeGoogle(t, map[string][]member{
		trial: {person(carol), person(dave), person("gail@example.com")},
	})
	g.users[carol] = userWithEnd(carol, "2026-12-18")
	g.users[dave] = userWithoutEnd(dave)
	r := start(t, g)
	end := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	list := r.list()
	encoded, _ := json.Marshal(list.People)
	want := `[{"person":"carol@example.com","memberships":[{"group":"trial@example.com","ends_at":"2026-12-18T00:00:00Z","end_missing":false}]},` +
		`{"person":"dave@example.com","memberships":[{"group":"trial@example.com","ends_at":null,"end_missing":true}]},` +
		`{"person":"gail@example.com","memberships":[{"group":"trial@example.com","ends_at":null,"end_missing":true}]}]`
	if string(encoded) != want {
		t.Fatalf("people are\n%s\nwant\n%s", encoded, want)
	}
	r.clock.Advance(end.Sub(t0) - tick)
	r.check(entitlement.Entitled, carol, dave)
	r.clock.Advance(tick)
	r.check(entitlement.NotEntitled, carol)
	r.check(entitlement.Entitled, dave, "gail@example.com")
	if got := testwait.Receive(t, "carol to be ended", r.ended); got != carol {
		t.Fatalf("ended %s, want %s", got, carol)
	}
}

// TestServiceAccountsAreNeverListed: a SERVICE_ACCOUNT member, and a USER member whose address
// is a service account's, an owner of trial@ among them, are never listed, so they entitle nobody
// of the Workspace's domains.
func TestServiceAccountsAreNeverListed(t *testing.T) {
	t.Parallel()
	owner := person("root-ci@example-root.iam.gserviceaccount.com")
	owner.Roles = append(owner.Roles, role{Name: "OWNER"})
	robot := person("robot@example.com")
	robot.Type = "SERVICE_ACCOUNT"
	g := codeGoogle(t, map[string][]member{
		engineering: {person(alice), robot},
		trial:       {owner, person("Builder@Example-Root.IAM.GServiceAccount.COM")},
	})
	r := start(t, g)
	list := r.list()
	if len(list.People) != 1 || list.People[0].Person != alice {
		t.Fatalf("the list holds %+v, want alice alone", list.People)
	}
	r.check(entitlement.NotEntitled, "robot@example.com")
}

// TestChannelsAreRenewedBeforeTheyExpireAndTheOldOneStopped: each application's channel is
// watched with the receiver's address and token for six hours, watched again thirty minutes
// before the expiration Google answered, and the old channel stopped once the new one is live.
func TestChannelsAreRenewedBeforeTheyExpireAndTheOldOneStopped(t *testing.T) {
	t.Parallel()
	r := start(t, fixtureGoogle(t))
	isWatch := func(read request) bool { return watchPath.MatchString(read.path) }
	first := r.google.where(0, isWatch)
	if len(first) != 2 {
		t.Fatalf("%d watches at the start, want one for each application", len(first))
	}
	apps := map[string]watchBody{}
	for _, read := range first {
		var body watchBody
		if err := json.Unmarshal(read.body, &body); err != nil {
			t.Fatal(err)
		}
		if body.ID == "" || body.Type != "web_hook" || body.Address != receiverURL || body.Token != channelToken ||
			body.Expiration != strconv.FormatInt(t0.Add(entitlement.ChannelLife).UnixMilli(), 10) {
			t.Errorf("watch body %+v, want a web_hook to %s with the channel token for six hours", body, receiverURL)
		}
		apps[watchPath.FindStringSubmatch(read.path)[1]] = body
	}
	if _, ok := apps["admin"]; !ok || len(apps) != 2 || apps["groups_enterprise"].ID == "" {
		t.Fatalf("watched %v, want admin and groups_enterprise", apps)
	}
	skip := len(r.google.received())
	renew := t0.Add(entitlement.ChannelLife - entitlement.RenewBefore)
	r.clock.Advance(renew.Sub(t0) - tick)
	if watches := r.google.where(skip, isWatch); len(watches) != 0 {
		t.Fatalf("%d watches before the renewal, want none", len(watches))
	}
	r.clock.Advance(tick)
	after := r.google.received()[skip:]
	for app, old := range apps {
		watchedAt, stoppedAt := -1, -1
		for i, read := range after {
			if isWatch(read) && watchPath.FindStringSubmatch(read.path)[1] == app {
				var body watchBody
				_ = json.Unmarshal(read.body, &body)
				if body.ID == old.ID || body.Expiration != strconv.FormatInt(renew.Add(entitlement.ChannelLife).UnixMilli(), 10) {
					t.Errorf("the renewal of %s watched %+v, want a new channel for six hours", app, body)
				}
				watchedAt = i
			}
			if read.path == stopPath {
				var body struct{ ID, ResourceID string }
				_ = json.Unmarshal(read.body, &body)
				if body.ID == old.ID {
					stoppedAt = i
					if !strings.HasPrefix(body.ResourceID, "resource-") {
						t.Errorf("the stop of %s names resource %q, want the one its watch answered", app, body.ResourceID)
					}
				}
			}
		}
		if watchedAt < 0 || stoppedAt < watchedAt {
			t.Errorf("%s: watched again at request %d and the old channel stopped at %d, want the stop after the watch", app, watchedAt, stoppedAt)
		}
	}
	r.clock.AwaitArmedCountAt(t, "each channel's next renewal", renew.Add(entitlement.ChannelLife-entitlement.RenewBefore), 2)
}

// TestAChannelPastItsExpirationIsNotLive: a channel keeps the view past fifteen minutes after
// its last good read only until the channel's expiration: with every renewal refused and every
// full read failing, the view is Unknown fifteen minutes after the later of the two.
func TestAChannelPastItsExpirationIsNotLive(t *testing.T) {
	t.Parallel()
	g := fixtureGoogle(t)
	expiration := t0.Add(40 * time.Minute)
	g.expiration = expiration
	r := start(t, g)
	g.set(func(g *google) { g.watchFails, g.readFails = true, true })
	r.clock.Advance(entitlement.FailAfter + tick)
	r.check(entitlement.Entitled, alice, bob)
	r.clock.Advance(expiration.Add(entitlement.FailAfter).Add(-tick).Sub(r.clock.Now()))
	r.check(entitlement.Entitled, alice, bob)
	r.clock.Advance(tick)
	r.check(entitlement.Unknown, alice, bob)
}

// TestAnOutsideAccountIsEntitledOnlyAsARosterMember: a roster group can hold an account off the
// Workspace's domains; that account is entitled and listed as any member is, and an outside
// account no roster group holds is NotEntitled.
func TestAnOutsideAccountIsEntitledOnlyAsARosterMember(t *testing.T) {
	t.Parallel()
	const partner = "pat@partner.example.org"
	g := codeGoogle(t, map[string][]member{engineering: {person(alice), person(partner)}})
	r := start(t, g)
	r.check(entitlement.Entitled, alice, partner)
	r.check(entitlement.NotEntitled, "stranger@partner.example.org")
	var listed []string
	for _, p := range r.list().People {
		listed = append(listed, p.Person)
	}
	if !slices.Contains(listed, partner) {
		t.Fatalf("the list names %v, want the outside member %s among them", listed, partner)
	}
}

// TestTheFirstGoodReadEndsWhatEveryHolderNotEntitledHolds: at the first good full read the view
// asks who holds something at the broker and ends, once each, what every one it does not entitle
// holds (a person who left while no broker served, and an outside account no roster group holds),
// leaving an entitled holder and a service account alone; a later full read asks again no more. A
// read of the holders that fails is tried at the next good full read.
//
// Control: a view that never asks its holders ends nobody here, and the test fails waiting for the
// leaver.
func TestTheFirstGoodReadEndsWhatEveryHolderNotEntitledHolds(t *testing.T) {
	t.Parallel()
	const leaver, outsider = "gone@example.com", "stranger@partner.example.org"
	var asked atomic.Int32
	failFirst := atomic.Bool{}
	failFirst.Store(true)
	g := codeGoogle(t, map[string][]member{engineering: {person(alice)}})
	r := startWith(t, g, func(context.Context) ([]string, error) {
		asked.Add(1)
		if failFirst.CompareAndSwap(true, false) {
			return nil, errors.New("the database is away")
		}
		return []string{alice, leaver, outsider, "builder@example-root.iam.gserviceaccount.com"}, nil
	})
	nothingIn(t, "an end after a failed read of the holders", r.ended)
	r.clock.Advance(entitlement.ReadEvery)
	var ended []string
	for range 2 {
		ended = append(ended, testwait.Receive(t, "a holder not entitled to be ended", r.ended))
	}
	slices.Sort(ended)
	if want := []string{leaver, outsider}; !slices.Equal(ended, want) {
		t.Fatalf("the first good read after the holders were read ended %v, want %v", ended, want)
	}
	r.clock.Advance(entitlement.ReadEvery)
	r.clock.AwaitArmedAt(t, "the full read after that", t0.Add(3*entitlement.ReadEvery))
	nothingIn(t, "a second end of a holder", r.ended)
	if got := asked.Load(); got != 2 {
		t.Fatalf("the holders were asked %d times, want twice: the failed read and the one after it", got)
	}
}

// TestAFailedReadIsLoggedWithGooglesStatusAndReasonAlone: a full read Google refuses leaves every
// person of the Workspace Unknown, logs Google's status and reason and never its message, and is
// tried again a minute later rather than an hour.
func TestAFailedReadIsLoggedWithGooglesStatusAndReasonAlone(t *testing.T) {
	t.Parallel()
	g := fixtureGoogle(t)
	g.readFails = true
	r := start(t, g)
	r.check(entitlement.Unknown, alice, "erin@example.com")
	if _, err := r.view.List(); !errors.Is(err, entitlement.ErrUnavailable) {
		t.Fatalf("List before a good read = %v, want ErrUnavailable", err)
	}
	logged := r.log.String()
	if !strings.Contains(logged, "403 PERMISSION_DENIED ACCESS_TOKEN_SCOPE_INSUFFICIENT") {
		t.Errorf("the log holds no line naming Google's status and reason:\n%s", logged)
	}
	if strings.Contains(logged, "insufficient authentication scopes") {
		t.Errorf("the log quotes Google's message:\n%s", logged)
	}
	g.set(func(g *google) { g.readFails = false })
	r.clock.Advance(entitlement.RetryAfter)
	r.check(entitlement.Entitled, alice)
}

// TestRereadReadsARosterGroupAndIgnoresAnother: the reread the other processes ask for reads a
// roster group named in any case before it returns, and tells no one else, and a group that is no
// roster group reads nothing.
func TestRereadReadsARosterGroupAndIgnoresAnother(t *testing.T) {
	t.Parallel()
	r := start(t, fixtureGoogle(t))
	skip := len(r.google.received())
	r.view.Reread(testwait.Context(t), "finance@example.com")
	if reads := r.google.received()[skip:]; len(reads) != 0 {
		t.Fatalf("a reread of no roster group made %d requests, want none", len(reads))
	}
	r.google.removeBob(t)
	r.view.Reread(testwait.Context(t), "Trial@Example.com")
	r.check(entitlement.NotEntitled, bob)
	nothingIn(t, "a reread another process asked for told the others", r.notified)
}

// TestNewRefusesABadRoster: New refuses no groups, an address that is no lowercase group address,
// a group named twice, an end attribute that is no <schema>.<field>, no token source, and a
// receiver address that is empty or neither https nor http to a loopback host; it takes such a
// loopback http address, on which tests and a local broker serve, with no clock, log or Notify.
func TestNewRefusesABadRoster(t *testing.T) {
	t.Parallel()
	source := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: accessToken})
	good := func() entitlement.Config {
		return entitlement.Config{
			Groups:       []entitlement.GroupSpec{{Address: engineering}, {Address: trial, EndAttribute: "trial.endDate"}},
			Source:       source,
			ReceiverURL:  receiverURL,
			ChannelToken: channelToken,
		}
	}
	for _, receiver := range []string{receiverURL, "http://127.0.0.1:8443/v1/entitlement/notifications", "http://[::1]:8443/n", "http://localhost:8443/n"} {
		config := good()
		config.ReceiverURL = receiver
		if _, err := entitlement.New(config); err != nil {
			t.Errorf("New refused receiver %s: %v", receiver, err)
		}
	}
	for name, change := range map[string]func(*entitlement.Config){
		"no groups":            func(c *entitlement.Config) { c.Groups = nil },
		"an uppercase address": func(c *entitlement.Config) { c.Groups[0].Address = "Engineering@example.com" },
		"no at sign":           func(c *entitlement.Config) { c.Groups[0].Address = "engineering" },
		"two at signs":         func(c *entitlement.Config) { c.Groups[0].Address = "a@b@example.com" },
		"no local part":        func(c *entitlement.Config) { c.Groups[0].Address = "@example.com" },
		"no domain name":       func(c *entitlement.Config) { c.Groups[0].Address = "engineering@example" },
		"a duplicate":          func(c *entitlement.Config) { c.Groups[1].Address = engineering },
		"an attribute no dot":  func(c *entitlement.Config) { c.Groups[1].EndAttribute = "trial" },
		"an attribute 3 parts": func(c *entitlement.Config) { c.Groups[1].EndAttribute = "trial.end.date" },
		"an attribute space":   func(c *entitlement.Config) { c.Groups[1].EndAttribute = "trial.end date" },
		"no token source":      func(c *entitlement.Config) { c.Source = nil },
		"no receiver":          func(c *entitlement.Config) { c.ReceiverURL = "" },
		"an http receiver":     func(c *entitlement.Config) { c.ReceiverURL = "http://broker.example.com/n" },
		"a receiver no scheme": func(c *entitlement.Config) { c.ReceiverURL = "broker.example.com/n" },
		"an ftp receiver":      func(c *entitlement.Config) { c.ReceiverURL = "ftp://broker.example.com/n" },
		"an https no host":     func(c *entitlement.Config) { c.ReceiverURL = "https:///n" },
		"an http 127 lookalike": func(c *entitlement.Config) {
			c.ReceiverURL = "http://127.0.0.1.example.com/n"
		},
	} {
		config := good()
		change(&config)
		if _, err := entitlement.New(config); err == nil {
			t.Errorf("New took %s", name)
		}
	}
}

// TestWaitAnswersAtOnceForAnotherDigestAndAtTheContextsEnd: Wait answers the list at once when
// its digest is not the one asked after, and the same list once its context ends with no change.
func TestWaitAnswersAtOnceForAnotherDigestAndAtTheContextsEnd(t *testing.T) {
	t.Parallel()
	r := start(t, fixtureGoogle(t))
	current := r.list()
	got, err := r.view.Wait(testwait.Context(t), "another-digest")
	if err != nil || got.Digest != current.Digest {
		t.Fatalf("Wait after another digest = %s, %v; want %s at once", got.Digest, err, current.Digest)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	got, err = r.view.Wait(ctx, current.Digest)
	if err != nil || got.Digest != current.Digest {
		t.Fatalf("Wait with an ended context = %s, %v; want %s", got.Digest, err, current.Digest)
	}
}
