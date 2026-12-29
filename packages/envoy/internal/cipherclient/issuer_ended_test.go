package cipherclient

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

const endedPerson = "ada@example.com"

type renewalFailure struct {
	name         string
	issuerStatus int
	issuerCode   string
	held         bool
	final        bool
	trades       int
}

var renewalFailures = []renewalFailure{
	{name: "the issuer ends the sign-in", issuerStatus: 400, issuerCode: "invalid_grant", final: true, trades: 1},
	{name: "the issuer is down", issuerStatus: 503, issuerCode: "temporarily_unavailable", trades: 1},
	{name: "the issuer is down and names invalid_grant", issuerStatus: 503, issuerCode: "invalid_grant", trades: 1},
	{name: "the broker holds the person", held: true, trades: 2},
}

func newRenewalRig(t *testing.T, f renewalFailure) (rig *signInRig, record SignInRecord, renew func()) {
	t.Helper()
	rig = newSignInRig(t, func(n int, _ url.Values) (int, map[string]any) {
		if f.held && n > 0 {
			return 400, map[string]any{"error": oauthwire.MembershipHeld, "error_description": heldDescription}
		}
		answer := mintedToken(n + 1)
		answer["expires_in"] = 60
		return 200, answer
	})
	now := time.Now()
	rig.authority.now = func() time.Time { return now }
	renewal := now.Add(30 * time.Second)
	return rig, rig.signIn(t, endedPerson), func() { now = renewal }
}

func (f renewalFailure) apply(rig *signInRig) {
	if f.issuerStatus != 0 {
		rig.issuer.FailToken(f.issuerStatus, f.issuerCode)
	}
}

func personClient(t *testing.T, rig *signInRig, record SignInRecord, after func(time.Duration) <-chan time.Time) *Client {
	t.Helper()
	client, err := New(Config{
		BrokerURL: rig.broker.Address(),
		Key:       testKey(t),
		Subject:   &PersonIdentity{Flow: rig.flow, RefreshToken: record.RefreshToken, Person: record.Person},
		Actor:     rig.authority.Machine,
		Session:   SessionFor(record),
		HTTP:      rig.authority.HTTP,
		Now:       rig.authority.now,
		After:     after,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return client
}

func TestASignInTheIssuerEndedIsNotServedFromTheTokenInHand(t *testing.T) {
	t.Parallel()
	for _, f := range renewalFailures {
		t.Run(f.name, func(t *testing.T) {
			rig, record, renew := newRenewalRig(t, f)
			client := personClient(t, rig, record, nil)
			ctx := context.Background()
			first, err := client.Token(ctx)
			if err != nil {
				t.Fatalf("the first trade of %s's sign-in: %v", endedPerson, err)
			}
			f.apply(rig)
			renew()
			token, err := client.Token(ctx)
			switch {
			case !f.final && (err != nil || token == nil || token.AccessToken != first.AccessToken):
				t.Fatalf("Token once %s = %+v, %v; want the token in hand, %q, which is still live: a later trade can cure this", f.name, token, err, first.AccessToken)
			case f.final && (token != nil || !errors.Is(err, ErrSignInEnded)):
				t.Fatalf("Token once the issuer ended the sign-in = %+v, %v; want no token and ErrSignInEnded: the sign-in is over, though the token in hand is still live", token, err)
			}
			if trades := len(rig.broker.Requests()); trades != f.trades {
				t.Errorf("the broker saw %d trades; want %d", trades, f.trades)
			}
			if !f.final {
				return
			}
			rig.issuer.FailToken(503, "temporarily_unavailable")
			if token, err := client.Token(ctx); token != nil || err == nil {
				t.Fatalf("Token after the sign-in ended, with the issuer then down = %+v, %v; want the failure: the client holds no token the ended sign-in traded for", token, err)
			}
		})
	}
}

func TestASignInTheIssuerEndedStopsTheRenewalLoop(t *testing.T) {
	t.Parallel()
	for _, f := range renewalFailures {
		t.Run(f.name, func(t *testing.T) {
			rig, record, _ := newRenewalRig(t, f)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var waits []time.Duration
			client := personClient(t, rig, record, func(d time.Duration) <-chan time.Time {
				waits = append(waits, d)
				if len(waits) == 1 {
					fired := make(chan time.Time, 1)
					fired <- time.Now()
					return fired
				}
				cancel()
				return make(chan time.Time)
			})
			landed := 0
			err := client.Run(ctx, func(context.Context, *Token) error {
				landed++
				f.apply(rig)
				return nil
			})
			if landed != 1 {
				t.Fatalf("Run handed its caller %d tokens; want one, the first trade's", landed)
			}
			switch {
			case f.final && (!errors.Is(err, ErrSignInEnded) || len(waits) != 1):
				t.Fatalf("Run once the issuer ended the sign-in = %v, after the waits %v; want ErrSignInEnded with no wait after the renewal: no retry cures it", err, waits)
			case !f.final && (err != nil || len(waits) != 2 || waits[1] != defaultRetryWait):
				t.Fatalf("Run once %s = %v, after the waits %v; want a wait of %s to trade again, and no error when its context ends", f.name, err, waits, defaultRetryWait)
			}
			if trades := len(rig.broker.Requests()); trades != f.trades {
				t.Errorf("the broker saw %d trades; want %d", trades, f.trades)
			}
			token, err := client.Token(context.Background())
			switch {
			case f.final && (token != nil || !errors.Is(err, ErrSignInEnded)):
				t.Errorf("Token after Run stopped on the ended sign-in = %+v, %v; want no token and ErrSignInEnded: Run drops the token the ended sign-in traded for", token, err)
			case !f.final && (err != nil || token == nil || token.AccessToken != "access-token-1"):
				t.Errorf("Token after Run ended once %s = %+v, %v; want the token in hand, access-token-1, which is still live: a later trade can cure this", f.name, token, err)
			}
			if trades := len(rig.broker.Requests()); trades != f.trades {
				t.Errorf("after Token, the broker saw %d trades; want %d: Token answers from the token in hand or the issuer's refusal, not a trade", trades, f.trades)
			}
		})
	}
}

func TestAnIssuerEndingASignInWhoseTokenIsStillLiveFallsBackToTheMachine(t *testing.T) {
	t.Parallel()
	const refusedLine = "this machine's sign-in was refused; sessions enrol under this machine's own authority"
	for _, f := range renewalFailures {
		t.Run(f.name, func(t *testing.T) {
			rig, _, renew := newRenewalRig(t, f)
			logged := &logtest.Recorder{}
			rig.authority.Log = slog.New(logged)
			ctx := context.Background()
			first, err := rig.authority.Current(ctx)
			if err != nil || first == nil || first.CredentialID != "credential-1" {
				t.Fatalf("the first enrolment answered %+v, %v; want credential-1", first, err)
			}
			f.apply(rig)
			renew()
			authority, err := rig.authority.Current(ctx)
			switch {
			case !f.final && (err != nil || authority == nil || authority.CredentialID != "credential-1" || authority.Operator != endedPerson):
				t.Fatalf("the enrolment once %s answered %+v, %v; want %s's credential-1, which is still live: a later trade can cure this", f.name, authority, err, endedPerson)
			case f.final && (authority != nil || err != nil):
				t.Fatalf("the enrolment once the issuer ended the sign-in answered %+v, %v; want no authority and no error, so the session enrols under this machine", authority, err)
			}
			if f.final {
				rig.issuer.FailToken(0, "")
				if authority, err := rig.authority.Current(ctx); authority != nil || err != nil {
					t.Fatalf("the issuer granting again answered %+v, %v; want the refusal remembered until somebody signs in afresh", authority, err)
				}
			}
			if trades := len(rig.broker.Requests()); trades != f.trades {
				t.Errorf("the broker saw %d trades; want %d", trades, f.trades)
			}
			var refusals []map[string]string
			for _, record := range logged.Records() {
				if record.Message == refusedLine {
					refusals = append(refusals, attrsOf(t, record))
				}
			}
			switch {
			case f.final && (len(refusals) != 1 || refusals[0]["person"] != endedPerson || refusals[0]["code"] != "invalid_grant"):
				t.Errorf("the authority logged the refusals %v; want one, naming %s and invalid_grant", refusals, endedPerson)
			case !f.final && len(refusals) != 0:
				t.Errorf("the authority logged the refusals %v once %s; want none", refusals, f.name)
			}
		})
	}
}
