package e2e

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyfile"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/testwait"
)

// tracedClient is a client of the proxy (policyRig.client) that counts the CONNECTs answered 200.
type tracedClient struct {
	*http.Client
	tunnels *atomic.Int64
}

func (r *policyRig) tracedClient(t *testing.T, password string) tracedClient {
	t.Helper()
	c := tracedClient{Client: r.client(password), tunnels: &atomic.Int64{}}
	transport := c.Transport.(*http.Transport)
	answered := transport.OnProxyConnectResponse
	transport.OnProxyConnectResponse = func(ctx context.Context, proxy *url.URL, connect *http.Request, answer *http.Response) error {
		if answer.StatusCode == http.StatusOK {
			c.tunnels.Add(1)
		}
		return answered(ctx, proxy, connect, answer)
	}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

// socket is one connection a request was given: the client's own address of it, and whether an earlier
// request had used it.
type socket struct {
	local  string
	reused bool
}

// tracedRead is one read through the proxy: its answer, each connection it was given, and how many CONNECTs
// were answered 200 for it. A refused CONNECT gives the read no connection.
type tracedRead struct {
	heldRead
	sockets []socket
	tunnels int64
}

func (c tracedClient) read(ctx context.Context, held, path string) tracedRead {
	var got tracedRead
	before := c.tunnels.Load()
	got.heldRead = readHeld(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(given httptrace.GotConnInfo) {
			got.sockets = append(got.sockets, socket{local: given.Conn.LocalAddr().String(), reused: given.Reused})
		},
	}), c.Client, held, path)
	got.tunnels = c.tunnels.Load() - before
	return got
}

// TestAnAccessChangeHoldsAtBothBrokers: two brokers serve one database behind one address, so a session's
// call can reach either. An owner makes a profile at the first broker and permits a member to use it. The
// member's grants are carried at each broker, though the second has read nothing of the change. The owner then
// withdraws the permit at the first broker. The next call of a grant is refused inside its connection with 407,
// Cipher-Proxy-Code GRANT_NOT_LIVE and Cipher-Proxy-Forwarded false, which ends the grant, and a further
// CONNECT with it is refused with the same words. GitHub is sent nothing.
//
// It holds at each of the two brokers, on the connection the grant has open and on a new one. Each of the four
// has a grant that nothing else has asked for, and a pair of brokers of its own for each kind of connection, so
// the second broker has not read the withdrawal when its grant is asked for. A grant of another profile, which
// the change leaves alone, is served there right after on the same kind of connection.
//
// Its controls are the source mutants e2e-refusal-names-no-code and e2e-unread-profile-not-held-to-the-head.
func TestAnAccessChangeHoldsAtBothBrokers(t *testing.T) {
	t.Parallel()
	const added, permit = "WIDGETS_READ_ADDED", "widgets/added"
	const kept, keptPermit = "WIDGETS_READ_KEPT", "widgets/kept"
	for _, kind := range []struct {
		name string
		open bool
	}{{"on the connection the grant has open", true}, {"on a new connection", false}} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			writer := newPolicyRig(t, policyRigOptions{})
			other := newPolicyRig(t, policyRigOptions{store: writer.Store})
			brokers := []struct {
				name string
				*policyRig
			}{{"the broker that took the change", writer}, {"the other broker", other}}
			requireOtherBehind := func(when string) {
				t.Helper()
				if published, head := other.Policy.Get().Head.Revision, writer.head(t).Revision; published >= head {
					t.Fatalf("%s the other broker publishes revision %d; this test rests on it being behind %d", when, published, head)
				}
			}

			withdrawn, control := writer.repairRow(t, profileP), writer.repairRow(t, profileP)
			withdrawn.Name, control.Name = added, kept
			writer.proposeAndConfirm(t, "two new profiles and their permits", policyOwner, policyfile.File{
				Format: policyfile.Format, Profiles: []policyrev.ProfileRow{withdrawn, control},
				Policies: []policyfile.Policy{
					permitUse(permit, policyMember, added, targetIsWidgets), permitUse(keptPermit, policyMember, kept, targetIsWidgets),
				},
			})
			requireOtherBehind("after the permits")

			// used is a grant one broker has carried a call of, with the connection it was carried on.
			type used struct {
				heldGrant
				client tracedClient
				first  socket
			}
			// carried requires that a call of grant at broker reached GitHub once under a minted token, on one
			// connection, and answers that connection.
			carried := func(what string, broker *policyRig, client tracedClient, grant heldGrant) socket {
				t.Helper()
				sent := len(broker.Stand.Calls())
				got := client.read(ctx, grant.placeholder, readWidgets)
				if reached := broker.requestsSince(t, sent); got.err != nil || got.status != http.StatusOK || len(reached) != 1 || !reached[0].Minted || len(got.sockets) != 1 {
					t.Fatalf("%s = %+v and reached GitHub as %+v; want 200 on one connection, from one call under a token the broker minted", what, got, reached)
				}
				return got.sockets[0]
			}
			serve := func(at int, profile string) used {
				t.Helper()
				broker := brokers[at]
				grant := writer.hold(t, writer.enrol(t, policyMember), profile)
				client := broker.tracedClient(t, grant.password)
				return used{heldGrant: grant, client: client, first: carried("the first call of a grant of "+profile+" at "+broker.name, broker.policyRig, client, grant)}
			}
			var measured, controls []used
			for at := range brokers {
				measured, controls = append(measured, serve(at, added)), append(controls, serve(at, kept))
			}

			writer.proposeAndConfirm(t, "the withdrawal of the permit", policyOwner, policyfile.File{
				Format: policyfile.Format, Remove: policyfile.Remove{Policies: []string{permit}},
			})
			refusal := heldRead{status: http.StatusProxyAuthRequired, code: "GRANT_NOT_LIVE", forwarded: "false"}
			for at, broker := range brokers {
				grant := measured[at]
				writer.requireGrantLive(t, "the withdrawal", grant.id)
				if broker.policyRig == other {
					requireOtherBehind("before its first call after the withdrawal")
				}
				// onKind is the client of the next call of u, and requireKind that the call went on the one
				// connection this kind says.
				onKind := func(u used) tracedClient {
					if kind.open {
						return u.client
					}
					return broker.tracedClient(t, u.password)
				}
				requireKind := func(what string, u used, sockets []socket) {
					t.Helper()
					if kind.open && !slices.Equal(sockets, []socket{{local: u.first.local, reused: true}}) ||
						!kind.open && (len(sockets) != 1 || sockets[0].reused || sockets[0].local == u.first.local) {
						t.Fatalf("%s at %s was given the connections %+v, and the grant's first call had %+v; want one, %s", what, broker.name, sockets, u.first, kind.name)
					}
				}
				sent := len(broker.Stand.Calls())
				got := onKind(grant).read(ctx, grant.placeholder, readWidgets)
				if got.heldRead != refusal {
					t.Fatalf("the first call after the withdrawal at %s = %+v; want %+v", broker.name, got.heldRead, refusal)
				}
				requireKind("the first call after the withdrawal", grant, got.sockets)
				opened := int64(1)
				if kind.open {
					opened = 0
				}
				if got.tunnels != opened {
					t.Fatalf("the first call after the withdrawal at %s had %d CONNECTs answered 200; want %d: the refusal is of the request inside", broker.name, got.tunnels, opened)
				}
				writer.requireEndedByPolicy(t, grant.id)

				further := broker.tracedClient(t, grant.password).read(ctx, grant.placeholder, readWidgets)
				if further.heldRead != refusal || len(further.sockets) != 0 || further.tunnels != 0 {
					t.Fatalf("a further CONNECT with the ended grant at %s = %+v; want %+v from the CONNECT itself, and no connection", broker.name, further, refusal)
				}
				if reached := broker.requestsSince(t, sent); len(reached) != 0 {
					t.Fatalf("after the withdrawal the grant's calls at %s reached GitHub as %+v; want none", broker.name, reached)
				}

				control := controls[at]
				requireKind("the call of the grant the change leaves alone", control,
					[]socket{carried("the call of the grant the change leaves alone at "+broker.name, broker.policyRig, onKind(control), control.heldGrant)})
			}
		})
	}
}
