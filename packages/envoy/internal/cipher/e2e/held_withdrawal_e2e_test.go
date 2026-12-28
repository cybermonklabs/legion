package e2e

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sentStatements counts the statements a store sends.
type sentStatements struct{ sent atomic.Int64 }

func (s *sentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.sent.Add(1)
	return ctx
}

func (*sentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// heldRead is what one read through the proxy was answered: its status, and the headers of the proxy's own
// answer, its code and whether anything was forwarded, where the proxy refused it.
type heldRead struct {
	status          int
	code, forwarded string
	err             error
}

// readHeld sends one GET of path on client, with held as its token. A refusal of the CONNECT is an answer
// here as a refusal of the request is.
func readHeld(ctx context.Context, client *http.Client, held, path string) heldRead {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+gitHubAPIHost+path, nil)
	if err != nil {
		return heldRead{err: err}
	}
	request.Header.Set("Authorization", "Bearer "+held)
	answer, err := client.Do(request)
	var refused *tunnelRefused
	if errors.As(err, &refused) {
		return heldRead{status: refused.status, code: refused.code, forwarded: refused.forwarded}
	}
	if err != nil {
		return heldRead{err: err}
	}
	defer answer.Body.Close()
	_, err = io.Copy(io.Discard, answer.Body)
	return heldRead{status: answer.StatusCode, code: answer.Header.Get("Cipher-Proxy-Code"), forwarded: answer.Header.Get("Cipher-Proxy-Forwarded"), err: err}
}

// TestAWithdrawalDuringAStalledReadStopsTheHeldToken: the proxy holds a token of a grant, the policy moves,
// and the read that is to replace the token stalls in the secret store. What happens while it waits decides
// the call that waits:
//
//   - The read fails, and nothing else happened. The call is refused as unreadable, the held token is not
//     spent, and the grant goes on at the next call.
//   - The grant's permission is withdrawn, and the read then succeeds. The call is refused and ends the grant,
//     whether or not a call of another session brought this process to the withdrawal meanwhile. The value it
//     read is not recorded as released.
//   - The permission is withdrawn in a policy this process cannot load, since the store does not list. The
//     call is refused as stale and the grant is left live. Once the store lists, the next call ends it.
//   - Nothing is withdrawn and the read succeeds. The call is carried, with one release recorded.
//
// Calls of the other session go on while the read waits. A call at the head costs what it cost before the
// stall, in statements and in reads of the store, and one that finds a change reads its own value once more.
// The stalled call reads its value once.
//
// Its control is the source mutant e2e-release-ignores-a-withdrawal-under-its-read.
func TestAWithdrawalDuringAStalledReadStopsTheHeldToken(t *testing.T) {
	t.Parallel()
	const unrelated = "ADA_UNRELATED_KEY"
	withdrawal := policyfile.Policy{ID: "widgets/none-of-the-token",
		Text: `forbid (principal, action == Action::"use", resource == Profile::"` + profileToken + `");`}
	refused := func(status int, code string) heldRead {
		return heldRead{status: status, code: code, forwarded: "false"}
	}
	unrelatedSecret := func() memory.Secret {
		return policytest.Secret(unrelated, policyOwner, policy.TierAgent, "a-value-no-grant-holds")
	}
	retagged := func() memory.Secret {
		secret := unrelatedSecret()
		secret.Tags[policy.TagMaxGrant] = "1h"
		return secret
	}
	for _, row := range []struct {
		name string
		// answer is what the stalled read answers once it is let go; with none, the real read goes on.
		answer error
		// withdrawn has the permission withdrawn while the read waits, adopted has a call of the other
		// session find that, and unlisted has it follow a change that this process cannot list.
		withdrawn, adopted, unlisted bool
		// want is the stalled call's answer, a refusal or 200.
		want heldRead
	}{
		{name: "nothing is withdrawn, and the read fails", answer: errors.New("fixture: the secret store does not answer"),
			want: refused(http.StatusServiceUnavailable, "GRANT_UNREADABLE")},
		{name: "withdrawn, and not found yet", withdrawn: true, want: refused(http.StatusProxyAuthRequired, "GRANT_NOT_LIVE")},
		{name: "withdrawn, and found by another session's call", withdrawn: true, adopted: true,
			want: refused(http.StatusProxyAuthRequired, "GRANT_NOT_LIVE")},
		{name: "withdrawn in a policy this process cannot load", withdrawn: true, unlisted: true,
			want: refused(http.StatusServiceUnavailable, "POLICY_STALE")},
		{name: "nothing is withdrawn, and the read succeeds", want: heldRead{status: http.StatusOK}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			counted := &sentStatements{}
			traced, err := store.Open(ctx, storetest.URL(t), func(c *pgxpool.Config) { c.ConnConfig.Tracer = counted })
			if err != nil {
				t.Fatalf("open the traced store: %v", err)
			}
			t.Cleanup(traced.Close)
			options := policyRigOptions{profiles: allProfileForms, store: traced, secrets: []memory.Secret{unrelatedSecret()}}
			r := newPolicyRig(t, options)
			// peer is a second process over the same database, for the change this one cannot load.
			var peer *policyRig
			if row.unlisted {
				options.secrets = []memory.Secret{unrelatedSecret()}
				peer = newPolicyRig(t, options)
			}

			holder, other := r.enrol(t, policyOwner), r.enrol(t, policyOwner)
			grantID, password, held, _ := r.under(t, holder, profileToken)
			_, otherPassword, otherHeld, _ := r.under(t, other, profileQ)
			client, otherClient := r.client(password), r.client(otherPassword)
			t.Cleanup(client.CloseIdleConnections)
			t.Cleanup(otherClient.CloseIdleConnections)
			reached := func(path string) (n int) {
				for _, call := range r.Stand.Calls() {
					if call.Host == gitHubAPIHost && call.Path == path {
						n++
					}
				}
				return n
			}
			loads := func() int { return r.Secrets.Calls("list") + r.Secrets.Calls("describe") }
			releases := func() (n int) {
				t.Helper()
				if err := r.Store.Pool.QueryRow(ctx, `select count(*) from audit where kind='grant.used' and grant_id=$1`, grantID).Scan(&n); err != nil {
					t.Fatalf("count the grant's releases: %v", err)
				}
				return n
			}
			// triedSince is how many reads of the token's own source were tried after the first n reads.
			source := policytest.Source(appToken)
			triedSince := func(n int) (tried int) {
				for _, read := range r.reads.since(n) {
					if read == source {
						tried++
					}
				}
				return tried
			}

			// otherCall is one call of the other session, which is carried: the statements it cost, and the
			// sources its values were read at.
			otherCall := func(what string) (statements int64, sources []string) {
				t.Helper()
				from, reads, listed, before := counted.sent.Load(), r.reads.count(), loads(), reached(readGadgets)
				answer := readHeld(ctx, otherClient, otherHeld, readGadgets)
				statements = counted.sent.Load() - from
				if answer.err != nil || answer.status != http.StatusOK || reached(readGadgets) != before+1 {
					t.Fatalf("%s = %d %s, %v, with %d requests at the stand; want 200 and one", what, answer.status, answer.code, answer.err, reached(readGadgets)-before)
				}
				if got := loads() - listed; got != 0 {
					t.Fatalf("%s listed or described the store %d times; want none", what, got)
				}
				return statements, r.reads.since(reads)
			}
			// atTheHead is the fewest statements of three calls that find no change and read no value, so
			// that a statement of something else in the same moment is not counted as a call's own.
			atTheHead := func(when string) int64 {
				t.Helper()
				var fewest int64
				for i := range 3 {
					statements, sources := otherCall("a call of the other session at the head, " + when)
					if len(sources) != 0 {
						t.Fatalf("a call of the other session at the head, %s, read the values at %v; want none", when, sources)
					}
					if i == 0 || statements < fewest {
						fewest = statements
					}
				}
				return fewest
			}

			if first := readHeld(ctx, client, held, readWidgets); first.err != nil || first.status != http.StatusOK {
				t.Fatalf("the first call = %d %s, %v; want 200", first.status, first.code, first.err)
			}
			_, ofTheOther := otherCall("the first call of the other session")
			if len(ofTheOther) == 0 {
				t.Fatal("the first call of the other session read no value, so this test cannot say which later call reads one")
			}
			usual := atTheHead("before the stall")

			// A change of another profile moves the policy, so the next call reads the token's source again,
			// and there it waits.
			r.addPolicies(t, policyfile.Policy{ID: idForbidWidgets, Text: forbidWidgets})
			waiting, answer := make(chan struct{}), make(chan struct{})
			enter, letGo := sync.OnceFunc(func() { close(waiting) }), sync.OnceFunc(func() { close(answer) })
			t.Cleanup(letGo)
			r.reads.stallAt(source, func(ctx context.Context) error {
				enter()
				select {
				case <-answer:
					return row.answer
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			from, used, sent := r.reads.count(), releases(), reached(readWidgets)
			stalled := make(chan heldRead, 1)
			go func() { stalled <- readHeld(ctx, client, held, readWidgets) }()
			select {
			case <-waiting:
			case early := <-stalled:
				t.Fatalf("the call after the change = %d %s, %v, before its read of the store; want it to wait there", early.status, early.code, early.err)
			case <-ctx.Done():
				t.Fatal("the call after the change never read the store")
			}

			if _, sources := otherCall("the other session's call after the change, during the stall"); !slices.Equal(sources, ofTheOther) {
				t.Fatalf("the other session's call after the change read the values at %v; want %v, as its first call did", sources, ofTheOther)
			}
			if during := atTheHead("during the stall"); during != usual {
				t.Fatalf("a call of the other session at the head sent %d statements during the stall and %d before it; want the same", during, usual)
			}
			if row.unlisted {
				before := peer.head(t).Revision
				peer.Secrets.Put(retagged())
				if err := peer.Policy.Refresh(ctx); err != nil {
					t.Fatalf("load the retag at the second process: %v", err)
				}
				if now := peer.head(t).Revision; now <= before {
					t.Fatalf("the head is at revision %d after the retag and was at %d; want it moved", now, before)
				}
				peer.addPolicies(t, withdrawal)
				r.Secrets.Fail("list", errors.New("fixture: the secret store does not list"))
			} else if row.withdrawn {
				r.addPolicies(t, withdrawal)
			}
			if row.adopted {
				if _, sources := otherCall("the other session's call after the withdrawal"); !slices.Equal(sources, ofTheOther) {
					t.Fatalf("the other session's call after the withdrawal read the values at %v; want %v", sources, ofTheOther)
				}
			}
			atHead := !row.withdrawn || row.adopted
			if published, head := r.Policy.Get().Head.Revision, r.head(t).Revision; (published == head) != atHead {
				t.Fatalf("the process publishes revision %d and the head is %d before the read is let go; want it at the head: %t", published, head, atHead)
			}
			r.requireGrantLive(t, "what happened during the stall", grantID)

			listed := loads()
			letGo()
			var got heldRead
			select {
			case got = <-stalled:
			case <-ctx.Done():
				t.Fatal("the stalled call was never answered")
			}
			carried := 0
			if row.want.status == http.StatusOK {
				carried, got = 1, heldRead{status: got.status, err: got.err}
			}
			if got != row.want || reached(readWidgets)-sent != carried {
				t.Fatalf("the stalled call = %+v with %d requests at the stand; want %+v and %d", got, reached(readWidgets)-sent, row.want, carried)
			}
			if tried, recorded := triedSince(from), releases()-used; tried != 1 || recorded != carried {
				t.Fatalf("the stalled call read its value %d times and recorded %d releases; want one and %d", tried, recorded, carried)
			}
			if more := loads() - listed; !row.unlisted && more != 0 {
				t.Fatalf("the stalled call listed or described the store %d times; want none: a change of policy alone is in the database", more)
			}

			// The next call finds the store as it was before the stall.
			r.reads.stallAt("", nil)
			from, used, sent = r.reads.count(), releases(), reached(readWidgets)
			switch {
			case row.unlisted:
				r.requireGrantLive(t, "the stalled call", grantID)
				r.Secrets.Put(retagged())
				r.Secrets.Fail("list", nil)
				if next, want := readHeld(ctx, client, held, readWidgets), refused(http.StatusProxyAuthRequired, "GRANT_NOT_LIVE"); next != want || reached(readWidgets) != sent {
					t.Fatalf("the next call = %+v with %d requests at the stand; want %+v and none", next, reached(readWidgets)-sent, want)
				}
				r.requireEndedByPolicy(t, grantID)
			case row.withdrawn:
				r.requireEndedByPolicy(t, grantID)
			default:
				r.requireGrantLive(t, "the stalled call", grantID)
				// After a failed read the value is still to be read; after a good one it is held.
				reads := 1 - carried
				next := readHeld(ctx, client, held, readWidgets)
				if next.err != nil || next.status != http.StatusOK || reached(readWidgets) != sent+1 {
					t.Fatalf("the next call = %+v with %d requests at the stand; want 200 and one", next, reached(readWidgets)-sent)
				}
				if tried, recorded := triedSince(from), releases()-used; tried != reads || recorded != reads {
					t.Fatalf("the next call read its value %d times and recorded %d releases; want %d of each", tried, recorded, reads)
				}
			}
			otherCall("the other session's call after the stall")
		})
	}
}
