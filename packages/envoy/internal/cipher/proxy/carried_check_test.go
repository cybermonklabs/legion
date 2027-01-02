package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
)

// nextToken is the token a grant's next read answers once the token the watch held is spent.
const nextToken = "the-token-the-next-read-minted"

// tokenUntil is a grant's values as the fake answers them: workerName's one slot holding value,
// which stops working at expires, as a GitHub scope's token does an hour after its mint.
func tokenUntil(value string, expires time.Time) map[string]requests.AirlockSecret {
	return map[string]requests.AirlockSecret{workerName: {Slots: map[string]string{requests.SlotValue: value}, Expires: expires}}
}

// tokenCall is one WebSocket the proxy carries on a fake clock for testGrantID, whose one name
// releases a token that ends an hour after start, the moment the call opened and its own request
// read the token: the rig, its fake grants and clock, and the socket.
type tokenCall struct {
	r      *rig
	grants *watchedGrants
	fake   *clocktest.Fake
	conn   *websocket.Conn
	start  time.Time
}

// carryToken opens a tokenCall. source, where it is not nil, is the grant source the proxy reads in
// place of the fake grants, made from them.
func carryToken(t *testing.T, source func(*watchedGrants) GrantSource) tokenCall {
	t.Helper()
	watched, options, registry := carriedOptions()
	if source != nil {
		options.Grants = source(watched)
	}
	r := newServedRig(t, nil, testRules(), options)
	r.grants = watched.fakeGrants
	fake := r.fake(t)
	c := tokenCall{r: r, grants: watched, fake: fake, start: fake.Now()}
	watched.setValues(testGrantID, tokenUntil(workerValue, c.start.Add(time.Hour)))
	newSocketStand(r)
	c.conn, _ = dialSocket(t, r, workerPlaceholder)
	exchange(t, c.conn, websocket.TextMessage, "a message as the call opens")
	awaitCalls(t, registry, 1)
	return c
}

// carryUntil moves the fake clock one watch interval at a time until it reaches until, each once the
// reading that the last move woke has ended, its read of the values among it: the watch does not
// wait for a reading before it starts the next one.
func (c tokenCall) carryUntil(t *testing.T, until time.Time) {
	t.Helper()
	for c.fake.Now().Before(until) {
		c.r.watchTick(t)
		awaitWatchesArmed(t, c.r, c.fake.Now().Add(watchInterval))
	}
}

// firstCheck is the moment of the watch's first check of the grant: its first read within the
// token's last mintAgainBefore. secondCheck is the moment of its next one, its first read at least
// storedRecheck after the first.
func (c tokenCall) firstCheck() time.Time {
	return firstWatchFrom(c.start, c.start.Add(time.Hour-mintAgainBefore).Add(time.Nanosecond))
}

func (c tokenCall) secondCheck() time.Time {
	return firstWatchFrom(c.start, c.firstCheck().Add(storedRecheck))
}

// firstWatchFrom is the first moment of the watch grid from start, one watch interval apart, that
// is at or after at.
func firstWatchFrom(start, at time.Time) time.Time {
	n := (at.Sub(start) + watchInterval - 1) / watchInterval
	return start.Add(n * watchInterval)
}

// requested is one request of the grant through the proxy on a connection of its own, which the
// service answers 200, and the token it reached the service with.
func (c tokenCall) requested(t *testing.T, path string) string {
	t.Helper()
	answer, body := c.r.get(c.r.client(workerPlaceholder), "https://"+boundHost+path, "Authorization", "Bearer "+workerPlaceholder)
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("the request of %s answered %d %q; want 200", path, answer.StatusCode, body)
	}
	seen := c.r.requests()
	return seen[len(seen)-1].Header.Get("Authorization")
}

// ended fails t unless the proxy ended the socket, with no close frame, and logged the one line of
// its close with status and words that hold reason.
func (c tokenCall) ended(t *testing.T, status int, reason string) {
	t.Helper()
	if err := c.conn.SetReadDeadline(readDeadline(t)); err != nil {
		t.Fatalf("set the read deadline: %v", err)
	}
	_, _, err := c.conn.ReadMessage()
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatalf("the WebSocket was not ended at the watch's check: %v", err)
	}
	if err == nil || websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
		t.Fatalf("the command's read ended with %v; want the socket ended by the proxy, with no close frame", err)
	}
	joins := c.r.logs.joins()
	if len(joins) != 1 || joins[0].fields["status"] != int64(status) || fmt.Sprint(joins[0].fields["reason"]) != reason {
		t.Fatalf("the proxy logged %v for the close; want one line of status %d and reason %q", joins, status, reason)
	}
}

// TestAWatchChecksAGrantWhoseTokenIsSpentAndMintsNothing: a WebSocket carried for an hour and ten
// minutes of the proxy's clock, whose grant releases a token that ends an hour after the call's own
// request read it, as a GitHub scope's token ends an hour after its mint. The watch reads the grant
// every watch interval throughout. From its first read within the token's last five minutes
// (mintAgainBefore), and past the token's end, it reads no value of the grant (AirlockValues, whose
// read mints the scope's next token) and checks the grant with no value read (AirlockCheck) instead:
// at that read and at its first read ten minutes (storedRecheck) after it, two checks in all. The
// call is carried on throughout. The token the watch holds is still spent for requests: the first
// request after the checks reads the grant's values, once, and reaches the service with the new
// token, and the request after it reads nothing.
//
// The named revert: proxy-carry-reads-values-at-the-margin, which has the watch read the grant's
// values as a request does, so its read at the margin is a values read.
func TestAWatchChecksAGrantWhoseTokenIsSpentAndMintsNothing(t *testing.T) {
	c := carryToken(t, nil)
	c.carryUntil(t, c.start.Add(70*time.Minute))
	exchange(t, c.conn, websocket.TextMessage, "a message an hour and ten minutes on")
	if reads := c.grants.valueReads(testGrantID); reads != 1 {
		t.Fatalf("the grant's values were read %d times; want once, by the call's own request: the watch reads none, since that read mints the token again", reads)
	}
	if checks := c.grants.checkReads(testGrantID); checks != 2 {
		t.Fatalf("the watch checked the grant %d times; want twice, at its first read within the token's last five minutes and ten minutes after it", checks)
	}

	c.grants.setValues(testGrantID, tokenUntil(nextToken, c.fake.Now().Add(time.Hour)))
	for _, path := range []string{"/v1/after", "/v1/next"} {
		if got := c.requested(t, path); got != "Bearer "+nextToken {
			t.Fatalf("the request of %s reached the service with Authorization %q; want the token of the read after the checks", path, got)
		}
	}
	if reads := c.grants.valueReads(testGrantID); reads != 2 {
		t.Fatalf("the grant's values were read %d times; want twice: the first request after the watch's checks reads them once, and the next one reads nothing", reads)
	}
}

// TestAWatchsCheckEndsACarriedCallItsGrantNoLongerPasses: the watch's check of a grant whose token is
// spent runs the release checks a values read runs, so a grant those checks refuse once the token is
// in its last five minutes still ends its carried call at the watch's next check, in the status and
// the words a new call of the grant is refused with: a revoked grant, and a grant whose requesters
// tag no longer lists its session, each refused ten minutes after the first check passed, end at
// the second. A check that fails with no refusal of the grant, a database that did not answer,
// ends no call and leaves the values held where they are: the watch's next read checks the grant
// again rather than read its values, and once the database answers again a check passes and the
// values held serve the watch's reads after it, with no values read, whose read would mint the
// scope's next token for no request. A policy version that moves has the watch read the grant's
// values again at its next read, as it does whatever the token's time.
func TestAWatchsCheckEndsACarriedCallItsGrantNoLongerPasses(t *testing.T) {
	for _, row := range []struct {
		name string
		why  error
	}{
		{"a revoked grant", requests.ErrGrantNotLive},
		{"a grant whose requesters tag no longer lists its session", fmt.Errorf("%w: the requesters tag of %s no longer lists this session", requests.ErrGrantNotLive, workerName)},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := carryToken(t, nil)
			c.carryUntil(t, c.secondCheck().Add(-watchInterval))
			if checks := c.grants.checkReads(testGrantID); checks != 1 {
				t.Fatalf("the watch checked the grant %d times before its second check; want once", checks)
			}
			c.grants.refuseValues(row.why)
			exchange(t, c.conn, websocket.TextMessage, "a message after the release checks refused the grant")
			c.r.watchTick(t)
			c.ended(t, http.StatusProxyAuthRequired, row.why.Error())
			if checks, reads := c.grants.checkReads(testGrantID), c.grants.valueReads(testGrantID); checks != 2 || reads != 1 {
				t.Fatalf("the watch checked the grant %d times and read its values %d times; want the second check alone after the call's own read", checks, reads)
			}
		})
	}

	t.Run("a check the database does not answer", func(t *testing.T) {
		c := carryToken(t, nil)
		c.carryUntil(t, c.firstCheck().Add(-watchInterval))
		c.grants.refuseValues(databaseDown)
		c.carryUntil(t, c.firstCheck())
		if checks, reads := c.grants.checkReads(testGrantID), c.grants.valueReads(testGrantID); checks != 1 || reads != 1 {
			t.Fatalf("the watch checked the grant %d times and read its values %d times; want one failed check after the call's own read", checks, reads)
		}
		if names := cachedNames(c.r.proxy, testGrantID); len(names) != 1 {
			t.Errorf("the pod holds %v after the failed check; want the grant's one name, still held for the next check", names)
		}
		c.carryUntil(t, c.firstCheck().Add(watchInterval))
		if checks, reads := c.grants.checkReads(testGrantID), c.grants.valueReads(testGrantID); checks != 2 || reads != 1 {
			t.Errorf("the watch checked the grant %d times and read its values %d times; want its next read a second check, with no values read", checks, reads)
		}
		c.grants.refuseValues(nil)
		c.carryUntil(t, c.firstCheck().Add(3*watchInterval))
		exchange(t, c.conn, websocket.TextMessage, "a message after the database answered again")
		if checks, reads := c.grants.checkReads(testGrantID), c.grants.valueReads(testGrantID); checks != 3 || reads != 1 {
			t.Fatalf("the watch checked the grant %d times and read its values %d times; want a third check that passed and served the read after it, and the call's own read alone: a values read would mint the scope's next token for no request", checks, reads)
		}
	})

	t.Run("a policy version that moves", func(t *testing.T) {
		c := carryToken(t, nil)
		c.carryUntil(t, c.firstCheck())
		c.grants.setValues(testGrantID, tokenUntil(nextToken, c.fake.Now().Add(time.Hour)))
		c.grants.setPolicyVersion("policy-v2")
		c.carryUntil(t, c.firstCheck().Add(watchInterval))
		if checks, reads := c.grants.checkReads(testGrantID), c.grants.valueReads(testGrantID); checks != 1 || reads != 2 {
			t.Fatalf("the watch checked the grant %d times and read its values %d times; want its values read at the read after the version moved", checks, reads)
		}
		if got := c.requested(t, "/v1/after"); got != "Bearer "+nextToken {
			t.Fatalf("the request after the watch's read reached the service with Authorization %q; want the token that read holds", got)
		}
		if reads := c.grants.valueReads(testGrantID); reads != 2 {
			t.Fatalf("the grant's values were read %d times; want the request answered from the values the watch's read holds", reads)
		}
	})
}

// reloadedDuringCheck is the grants of a broker that takes a policy change while the proxy's first
// check of a grant runs: that check runs under the new version, and answers it.
type reloadedDuringCheck struct {
	*watchedGrants
	reloaded atomic.Bool
}

func (g *reloadedDuringCheck) AirlockCheck(ctx context.Context, grantID string) (string, error) {
	if g.reloaded.CompareAndSwap(false, true) {
		g.setPolicyVersion("policy-v2")
	}
	return g.fakeGrants.AirlockCheck(ctx, grantID)
}

// TestAWatchsCheckUnderAnotherVersionReadsTheValues: a check of the grant that ran under another
// policy version than the one its held token was read under is no check of those values, so the
// watch reads the grant's values at that same read, and holds what that read answers.
func TestAWatchsCheckUnderAnotherVersionReadsTheValues(t *testing.T) {
	c := carryToken(t, func(watched *watchedGrants) GrantSource { return &reloadedDuringCheck{watchedGrants: watched} })
	c.grants.setValues(testGrantID, tokenUntil(nextToken, c.start.Add(2*time.Hour)))
	c.carryUntil(t, c.firstCheck())
	if checks, reads := c.grants.checkReads(testGrantID), c.grants.valueReads(testGrantID); checks != 1 || reads != 2 {
		t.Fatalf("the watch checked the grant %d times and read its values %d times; want its values read at the check that answered another version", checks, reads)
	}
	if got := c.requested(t, "/v1/after"); got != "Bearer "+nextToken {
		t.Fatalf("the request after the watch's read reached the service with Authorization %q; want the token that read holds", got)
	}
}
