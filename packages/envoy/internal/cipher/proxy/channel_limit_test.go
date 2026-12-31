package proxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

const limitGrantID = "grant-slack-unlimited"

// limitTo has the broker's reads of unlimitedPlaceholder's grant give the token limit from here on.
func limitTo(r *rig, limit requests.ChannelLimit) {
	r.grants.setConnection(unlimitedPlaceholder, requests.AirlockConnection{
		GrantID: limitGrantID, EnrollmentID: testEnrollID, RequestID: testRequest, Issue: testIssue,
		Names: map[string]requests.AirlockGrantName{slackName: {Slots: map[string]string{requests.SlotValue: unlimitedPlaceholder}, ChannelLimit: &limit}},
	})
}

// grantUnder gives unlimitedPlaceholder's grant the token, released under value and limited by limit on
// its connection.
func grantUnder(r *rig, value, limit requests.ChannelLimit) {
	grantSlack(r, unlimitedPlaceholder, limitGrantID, requests.AirlockSecret{
		Slots: map[string]string{requests.SlotValue: slackValue}, Limited: value.Limited, Channels: value.Channels,
	})
	limitTo(r, limit)
}

// TestASlackCallIsHeldToBothItsLimits: the value's limit and the connection's are each read before a
// change that the other can have seen, so a post goes only where both allow it.
func TestASlackCallIsHeldToBothItsLimits(t *testing.T) {
	to := func(channels ...string) requests.ChannelLimit {
		return requests.ChannelLimit{Limited: true, Channels: channels}
	}
	for _, c := range []struct {
		name         string
		value, limit requests.ChannelLimit
		served       []string
	}{
		{"the connection alone limits", requests.ChannelLimit{}, to(channelA), []string{channelA}},
		{"the value alone limits", to(channelA), requests.ChannelLimit{}, []string{channelA}},
		{"both limit", to(channelA, channelB), to(channelB, unlisted), []string{channelB}},
		{"the connection allows no channel", to(channelA), to(), nil},
		{"the value allows no channel", to(), to(channelA), nil},
		{"neither limits", requests.ChannelLimit{}, requests.ChannelLimit{}, []string{channelA, channelB, unlisted}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRuledRig(t, slackRules(), Options{})
			grantUnder(r, c.value, c.limit)
			for _, channel := range []string{channelA, channelB, unlisted} {
				post, reads := jsonPost(postTo(channel)), r.grants.connectionReads()
				got := sendSlack(t, r, r.client(unlimitedPlaceholder), unlimitedPlaceholder, post)
				if slices.Contains(c.served, channel) {
					got.served(t, c.name, post, slackValue)
					continue
				}
				got.refused(t, c.name, post)
				// The CONNECT and the start of the call. A third read is the one at the send.
				if reads = r.grants.connectionReads() - reads; reads != 2 {
					t.Errorf("a post to %s read its grant %d times; want it refused at its start, after two", channel, reads)
				}
			}
			if reads := r.grants.valueReads(limitGrantID); reads != 1 {
				t.Errorf("the token was read %d times; want once", reads)
			}
		})
	}
}

// TestALimitReadAtTheSendRefusesTheCallAlone: the broker's answer changes while the proxy dials. The call
// is answered for the new one and as a call that never left, and the command's connection carries its
// next call.
func TestALimitReadAtTheSendRefusesTheCallAlone(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(r *rig)
		status int
		code   string
		// removed is how many held values the answer says the read took out.
		removed string
	}{
		{"the token is limited", func(r *rig) { limitTo(r, requests.ChannelLimit{Limited: true, Channels: []string{channelA}}) }, http.StatusForbidden, codeChannelNotAllowed, ""},
		{"the token is withheld", func(r *rig) {
			r.grants.setConnection(unlimitedPlaceholder, requests.AirlockConnection{
				GrantID: limitGrantID, EnrollmentID: testEnrollID, RequestID: testRequest, Issue: testIssue,
				Names: map[string]requests.AirlockGrantName{peerName: {Slots: map[string]string{requests.SlotValue: peerPlaceholder}}},
			})
		}, http.StatusForbidden, codeNoBoundName, ""},
		{"the grant ends", func(r *rig) { r.grants.endGrant(unlimitedPlaceholder, limitGrantID) }, http.StatusProxyAuthRequired, codeGrantNotLive, "1"},
		{"the grant cannot be read", func(r *rig) { r.grants.refuseConnection(unlimitedPlaceholder, databaseDown) }, http.StatusServiceUnavailable, codeGrantUnreadable, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRuledRig(t, slackRules(), Options{})
			grantUnder(r, requests.ChannelLimit{}, requests.ChannelLimit{})
			var once sync.Once
			r.holdDial = func(ctx context.Context) context.Context {
				once.Do(func() { c.change(r) })
				return ctx
			}
			client, post := r.client(unlimitedPlaceholder), jsonPost(postTo(unlisted))
			answer, body := r.do(client, post.method, "https://"+boundHost+post.path, post.body,
				"Authorization", "Bearer "+unlimitedPlaceholder, "Content-Type", slackJSON)
			if answer.StatusCode != c.status || answer.Header.Get(codeHeader) != c.code {
				t.Errorf("the call answered %d %s %q; want %d %s", answer.StatusCode, answer.Header.Get(codeHeader), body, c.status, c.code)
			}
			if forwarded := answer.Header.Get(forwardedHeader); forwarded != "false" {
				t.Errorf("the refusal says %s: %s; want false, as nothing of the call left", forwardedHeader, forwarded)
			}
			if removed := answer.Header.Get(valuesRemovedHeader); removed != c.removed {
				t.Errorf("the refusal says %s: %q; want %q", valuesRemovedHeader, removed, c.removed)
			}
			if seen := r.requests(); len(seen) != 0 {
				t.Fatalf("Slack got %+v; want nothing", seen)
			}

			r.grants.liveAgain(unlimitedPlaceholder)
			limitTo(r, requests.ChannelLimit{})
			reads := r.grants.connectionReads()
			sendSlack(t, r, client, unlimitedPlaceholder, post).served(t, "the command's next call", post, slackValue)
			if reads = r.grants.connectionReads() - reads; reads != 2 {
				t.Errorf("the next call read its grant %d times; want twice, as it starts and at its send, on the connection the command kept", reads)
			}
		})
	}
}

// TestASlackCallIsHeldToTheLimitOfTheGrantItIsHandledFor: the connection's password proves one grant of
// the session, and the call carries the token of another, whose limit is read as the proxy dials.
func TestASlackCallIsHeldToTheLimitOfTheGrantItIsHandledFor(t *testing.T) {
	limited := requests.ChannelLimit{Limited: true, Channels: []string{channelA}}
	for _, c := range []struct {
		name    string
		limit   requests.ChannelLimit
		channel string
		served  bool
	}{
		{"the token stays unlimited", requests.ChannelLimit{}, unlisted, true},
		{"the token is limited to another channel", limited, unlisted, false},
		{"the token is limited to the channel of the post", limited, channelA, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRuledRig(t, slackRules(), Options{})
			grantUnder(r, requests.ChannelLimit{}, requests.ChannelLimit{})
			var once sync.Once
			r.holdDial = func(ctx context.Context) context.Context {
				once.Do(func() { limitTo(r, c.limit) })
				return ctx
			}
			post := jsonPost(postTo(c.channel))
			if got := sendSlack(t, r, r.client(workerPlaceholder), unlimitedPlaceholder, post); c.served {
				got.served(t, c.name, post, slackValue)
			} else {
				got.refused(t, c.name, post)
			}
		})
	}
}

// stalledAtSend is watchedGrants whose next connection read, once stall is set, answers nothing until its
// context ends, as a read of a stalled database does.
type stalledAtSend struct {
	*watchedGrants
	stall atomic.Bool
	began chan struct{}
}

func (g *stalledAtSend) AirlockConnection(ctx context.Context, placeholder string) (requests.AirlockConnection, error) {
	if !g.stall.CompareAndSwap(true, false) {
		return g.watchedGrants.AirlockConnection(ctx, placeholder)
	}
	close(g.began)
	<-ctx.Done()
	return requests.AirlockConnection{}, ctx.Err()
}

// TestACallEndedWhileItsLimitIsReadAtTheSendNeverLeft: the watch of the call's grant finds the grant ended
// while the proxy holds the call's connection and reads its limit. Nothing of the call has left, and its
// answer says so.
func TestACallEndedWhileItsLimitIsReadAtTheSendNeverLeft(t *testing.T) {
	watched, options, _ := carriedOptions()
	grants := &stalledAtSend{watchedGrants: watched, began: make(chan struct{})}
	watched.setRules(slackRules())
	options.Grants = grants
	r := newServedRig(t, nil, slackRules(), options)
	r.grants = watched.fakeGrants
	grantUnder(r, requests.ChannelLimit{}, requests.ChannelLimit{})
	r.holdDial = func(ctx context.Context) context.Context {
		grants.stall.Store(true)
		return ctx
	}
	post := jsonPost(postTo(unlisted))
	done := r.callInBackground(r.client(unlimitedPlaceholder), post.method, "https://"+boundHost+post.path, post.body,
		"Authorization", "Bearer "+unlimitedPlaceholder, "Content-Type", slackJSON)
	testwait.Receive(t, "the read of the limit at the send", grants.began)
	r.grants.endGrant(unlimitedPlaceholder, limitGrantID)
	r.watchTick(t)
	got := testwait.Receive(t, "the call to be answered", done)
	if got.err != nil {
		t.Fatal(got.err)
	}
	refusedEnded(t, "the call that the watch ended", got.answer, got.body, "")
	if seen := r.requests(); len(seen) != 0 {
		t.Errorf("Slack got %+v; want nothing", seen)
	}
}

// TestAnOpenWebSocketEndsOnceItsTokenIsLimited: the proxy reads no request in what crosses an open
// WebSocket, so it can hold none of it to a limit that comes later. A call that has left goes on.
func TestAnOpenWebSocketEndsOnceItsTokenIsLimited(t *testing.T) {
	r, _, registry := newCarriedRig(t, slackRules())
	grantUnder(r, requests.ChannelLimit{}, requests.ChannelLimit{})
	stand := newSocketStand(r)
	r.answerWith(func(w http.ResponseWriter, request *http.Request, seen proxyrulestest.Request) bool {
		if seen.Path == heldPath(0) {
			<-request.Context().Done()
			return true
		}
		return stand.Answer(w, request, seen)
	})
	held := startHeld(r, r.client(unlimitedPlaceholder), heldPath(0), "Authorization", "Bearer "+unlimitedPlaceholder)
	defer held.cancel()
	r.awaitSent(t, "the held call to reach the service")
	conn, _ := dialSocket(t, r, unlimitedPlaceholder)
	awaitCalls(t, registry, 2)
	r.watchTick(t)
	awaitWatchesArmed(t, r, r.fake(t).Now().Add(watchInterval))
	exchange(t, conn, websocket.TextMessage, "a message after a read that found no limit")

	limitTo(r, requests.ChannelLimit{Limited: true, Channels: []string{channelA}})
	r.watchTick(t)
	if err := conn.SetReadDeadline(readDeadline(t)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	_, _, err := conn.ReadMessage()
	var timeout net.Error
	if err == nil || errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatalf("the command's read ended with %v; want the socket ended by the proxy", err)
	}
	testwait.Receive(t, "the service's read to end once the proxy ended the socket", stand.ended)
	awaitCalls(t, registry, 1)
	joins := r.logs.joins()
	if len(joins) != 1 || joins[0].fields["status"] != int64(http.StatusForbidden) || joins[0].fields["grant"] != limitGrantID {
		t.Errorf("the proxy logged %v for the end of the socket; want one line, 403, that names its grant", joins)
	}
	stillCarried(t, r, registry, "a call that had left before the limit", limitGrantID, []*heldCall{held})
}

// TestALongSlackBodyEndsUnderTheLimitOfItsEnd: the proxy streams a body too long to hold. The token is
// limited after the start of it has left, so Slack never gets the last byte. The same call under no
// limit arrives byte for byte.
func TestALongSlackBodyEndsUnderTheLimitOfItsEnd(t *testing.T) {
	for _, limited := range []bool{false, true} {
		r, watched, registry := newCarriedRig(t, slackRules())
		grantUnder(r, requests.ChannelLimit{}, requests.ChannelLimit{})
		body := `{"channel":"` + channelA + `","text":"` + strings.Repeat("x", maxSlackPostBody+1<<16) + `"}`
		c := newGrantedCall(t, r, watched, registry, unlimitedPlaceholder, http.MethodPost, "https://"+boundHost+slackPostPath, body,
			"Authorization", "Bearer "+unlimitedPlaceholder, "Content-Type", slackJSON)
		call, sendLast := c.startAllButLast(t)
		// The CONNECT, the start of the call and its send.
		testwait.Until(t, "the proxy to read the grant at the send", func() (int, bool) {
			reads := r.grants.connectionReads()
			return reads, reads == 3
		})
		limitTo(r, requests.ChannelLimit{Limited: limited, Channels: []string{channelA}})
		sendLast()
		got := testwait.Receive(t, "the call to be answered", call.done)
		if got.err != nil {
			t.Fatalf("limited %v: %v", limited, got.err)
		}
		seen := r.requests()
		if !limited {
			if got.answer.StatusCode != http.StatusOK || len(seen) != 1 || seen[0].Body != body {
				t.Errorf("under no limit the call answered %d and Slack got %d calls; want 200 and the one call byte for byte", got.answer.StatusCode, len(seen))
			}
			continue
		}
		if got.answer.StatusCode != http.StatusForbidden || got.answer.Header.Get(codeHeader) != codeChannelNotAllowed || got.answer.Header.Get(forwardedHeader) != "unknown" {
			t.Errorf("the call answered %d %s, %s: %s; want 403 %s and unknown, as its start had left", got.answer.StatusCode, got.answer.Header.Get(codeHeader),
				forwardedHeader, got.answer.Header.Get(forwardedHeader), codeChannelNotAllowed)
		}
		if len(seen) != 0 {
			t.Errorf("Slack got %d whole calls; want none", len(seen))
		}
	}
}
